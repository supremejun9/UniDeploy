// Package pipeline 实现 DAG 流水线的调度引擎契约与拓扑解析。
// 第一阶段仅包含接口契约、错误定义与图构建算法；
// 调度主循环（Engine.Run）与具体 TaskExecutor 在后续阶段实现。
package pipeline

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// 引擎契约错误：调用方以 errors.Is 判别
var (
	// ErrRunNotRunnable 运行不处于可启动状态（重复 Run、终态运行重放等）
	ErrRunNotRunnable = errors.New("pipeline run not runnable")
	// ErrRunNotFound 运行记录不存在
	ErrRunNotFound = errors.New("pipeline run not found")
	// ErrRunAlreadyRunning 同一 engine 实例对该 run 重入：执行权已被本实例持有，
	// 二次 Run 拒绝且不得覆盖/注销首次执行的取消句柄
	ErrRunAlreadyRunning = errors.New("pipeline run already running on this engine")
	// ErrLeaseHeld 租约认领冲突：run 已被其他实例持有且租约未过期
	ErrLeaseHeld = errors.New("pipeline run lease held by another owner")
	// ErrLeaseLost 租约 fencing 拒绝：落库 WHERE 的 owner/generation 不匹配
	//（失租后旧主的节点/终态写入），调用方必须停止调度而非重试
	ErrLeaseLost                 = errors.New("pipeline run lease lost")
	ErrRunCancellationRequested  = errors.New("pipeline run cancellation requested")
	ErrNodeStateChanged          = errors.New("pipeline node is no longer in the expected state")
	ErrApprovalHistoryUnverified = errors.New("历史审批轮次不可核验")
	// ErrRunSnapshotIncomplete 运行节点缺少初始化快照且定义行已缺失（无法重建拓扑）
	ErrRunSnapshotIncomplete = errors.New("pipeline run snapshot incomplete")
	// ErrCycleDetected 节点依赖成环（含自依赖）
	ErrCycleDetected = errors.New("pipeline node dependency cycle detected")
	// ErrUnknownDependency depends_on 引用了未定义的节点名
	ErrUnknownDependency = errors.New("pipeline node depends on unknown node")
	// ErrDuplicateNode 同一编排内节点名重复
	ErrDuplicateNode = errors.New("pipeline node name duplicated")
	// ErrInvalidNode 节点结构性非法（空节点名等）
	ErrInvalidNode = errors.New("pipeline node invalid")
)

// AdvisoryWarningError 旁路安全告警非阻断错误（对齐原 Jenkins catchError(stageResult: 'UNSTABLE')）：
// 执行器返回该错误时，引擎将节点终态置为 NodeStatusWarning，保留全部 outputs 并正常调度下游节点，
// 不触发全图 fail-fast，同时在 pipeline_runs 聚合标记 has_warning=true / warning_count。
type AdvisoryWarningError struct {
	Summary string
	Cause   error
}

func (e *AdvisoryWarningError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil && e.Summary != "" {
		return e.Summary + ": " + e.Cause.Error()
	}
	if e.Summary != "" {
		return e.Summary
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "节点执行完成但存在安全/质量告警"
}

func (e *AdvisoryWarningError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// NewAdvisoryWarning 构造旁路告警返回错误
func NewAdvisoryWarning(summary string, cause error) error {
	return &AdvisoryWarningError{Summary: summary, Cause: cause}
}

// IsAdvisoryWarning 判断错误是否为旁路告警错误（注意 context.Canceled 仍由调用方优先判为 aborted）
func IsAdvisoryWarning(err error) (*AdvisoryWarningError, bool) {
	var target *AdvisoryWarningError
	if errors.As(err, &target) && target != nil {
		return target, true
	}
	return nil, false
}

// RunLease 租约凭据：ClaimRun 认领时取得，之后所有落库凭它 fencing——
// 实现方 WHERE 校验 owner/generation，0 行即失租（ErrLeaseLost）
type RunLease struct {
	Owner      string
	Generation int64
}

// LeaseConfig 租约参数。Owner 必须区分进程实例（装配层注入进程级随机 UUID，
// 留空则引擎自生成）；间隔零值走生产默认，测试注入毫秒级短周期。
// 生产默认值（10s/30s/连续 2 次）待真实双副本演练确认前不调整
type LeaseConfig struct {
	Owner             string
	HeartbeatInterval time.Duration
	LeaseTTL          time.Duration
	// MaxMissedHeartbeats 连续续租失败（DB 错误）容忍次数，达到即失租自杀
	MaxMissedHeartbeats int
}

// TaskExecutor 每种节点类型的执行器（插件化扩展点）
type TaskExecutor interface {
	// Type 返回该执行器对应的节点类型（如 "shell", "buildkit"）
	Type() string
	// Execute 执行具体的任务逻辑；阻塞至任务终态或 ctx 取消
	Execute(ctx context.Context, taskCtx *TaskContext) error
}

// ResourceCanceler 执行器可选实现的统一取消接口。执行器内部 watch 循环的取消
// 自清理不经此接口（各自在 ctx.Done 分支处理）；引擎在恢复重放（进程重启前
// 节点处于 running）时凭落库 ExternalRef 代调一次，回收重启前拉起的孤儿外部
// 资源（如 K8s Job）。实现须自带短超时且幂等容资源不存在
type ResourceCanceler interface {
	CancelExternal(ctx context.Context, taskCtx *TaskContext, externalRef string)
}

// ResourceResumer 可恢复执行器标记接口：实现者声明支持凭落库 ExternalRef
// 恢复进行中的外部资源（而非回收后重跑）。恢复重放时引擎据此分流：
// 可恢复执行器的 running 节点携 TaskContext.ResumeRef 重跑（部署记录不能删，
// 重跑即重复部署）；不可恢复的（Job 类）维持 cancelRestoredExternal 回收语义
type ResourceResumer interface {
	// Resumable 报告执行器能否凭 ResumeRef 恢复（持久能力，恒定返回值）
	Resumable() bool
}

// TaskContext 节点执行所需的全部上下文
type TaskContext struct {
	RunID     uuid.UUID
	NodeRunID uuid.UUID // 定位 pipeline_run_nodes 行（状态上报、日志、外部引用都挂它）
	// ApplicationID 流水线所属应用：节点配置中的应用名仅作展示/解析，
	// 涉及应用级副作用（如部署）的执行器必须校验解析结果与之相同，
	// 防止节点配置被改成其他应用后跨应用操作
	ApplicationID string
	// EnvironmentID 流水线绑定环境（为空表示历史未绑定环境的流水线）：
	// 部署节点执行器在非空时强校验目标环境与之一致，防止跨环境越权部署
	EnvironmentID string
	Node          *model.PipelineNode
	// Variables 全局变量 + 触发参数 + 上游节点 outputs 的合并视图（后者覆盖前者）
	Variables map[string]string
	// ResumeRef 恢复重放时携带的重启前外部引用（仅可恢复执行器的 running 节点
	// 非空）：执行器凭它复用原外部资源（如原部署记录）而非新建；其余场景恒空
	ResumeRef string
	// Attempt 节点执行代次（失败重试重置时 +1，恢复重放不变）：
	// 部署幂等键 dag:<node_run_id>:<attempt> 的代次成分
	Attempt int
	Lease   RunLease
	// WriteLog 追加节点日志；引擎侧负责时间戳前缀、截断、落 log_snapshot 并推日志流
	WriteLog func(content string)
	// SetExternalRef 执行器拉起 K8s Job 后回报引用（namespace/job-name），前端日志流凭它定位
	SetExternalRef func(ref string)
	// ReportOutput 写入节点产出，落 pipeline_run_nodes.outputs；
	// 调度后继节点前由引擎合并进其 TaskContext.Variables
	ReportOutput func(key, value string)
}

// RunEventSink 仅推送日志；状态事件由 RunStore 在状态事务中记录。
type RunEventSink interface {
	LogAppended(ctx context.Context, runID uuid.UUID, nodeRunID uuid.UUID, line string)
}

// RunStore 引擎所需的持久化契约（实现落 repository 层）。
// 带 lease 参数的方法均为租约 fencing 写：实现方 WHERE 校验 owner/generation，
// 0 行必须返回 ErrLeaseLost 类错误（失租后旧主落库被拒，禁止覆盖接管方状态）
type RunStore interface {
	// LoadRunGraph 加载运行记录、节点定义与运行时节点行（run_nodes 已按 defs 快照生成）。
	// 恢复重放/重试基于 run_nodes 的不可变快照重建 defs，不再读活定义；
	// 返回的 run.Parameters 是节点 Variables 的冻结基底：实现方在首次执行时把
	// pipeline.variables 合并其中并落库（触发参数优先级更高，上游 outputs 由引擎依次覆盖），
	// 重放只读冻结值，不吸收后续图级变量修改
	LoadRunGraph(ctx context.Context, runID uuid.UUID) (
		run *model.PipelineRun, defs []*model.PipelineNode, runNodes []*model.PipelineRunNode, err error)
	// ClaimRun 认领租约（数据库 now() 判过期）：pending/running 且无有效租约的 run
	// 原子置 owner/generation+1/到期时间；已被他人持有返回 ErrLeaseHeld。
	// 认领成功是启动调度与一切外部副作用的前置条件
	ClaimRun(ctx context.Context, runID uuid.UUID, owner string, ttl time.Duration) (RunLease, error)
	// RenewRunLease 续租并回收取消请求：owner/generation 匹配且 status=running 才生效。
	// renewed=false 表示租约已失（他人接管或已终态）；cancelRequested=true 表示
	// 存在未消费的持久化取消请求，引擎须取消运行并以 aborted 收敛（FinishRun 清位）
	RenewRunLease(ctx context.Context, runID uuid.UUID, lease RunLease, ttl time.Duration) (renewed bool, cancelRequested bool, err error)
	// MarkRunStarted 启动运行：置 running 并落 started_at（fencing）
	MarkRunStarted(ctx context.Context, runID uuid.UUID, startedAt time.Time, lease RunLease) error
	// UpdateNodeStatus 落节点状态（fencing）；startedAt/finishedAt 非 nil 才更新对应时间，
	// externalRef 非空才覆盖外部引用；duration_seconds 由实现方按起止时间推算
	UpdateNodeStatus(ctx context.Context, nodeRunID uuid.UUID, status string, startedAt, finishedAt *time.Time, externalRef string, lease RunLease) error
	// AppendNodeLog 追加节点日志内容（fencing）
	AppendNodeLog(ctx context.Context, nodeRunID uuid.UUID, content string, lease RunLease) error
	// SaveNodeOutputs 覆盖写节点产出（fencing）
	SaveNodeOutputs(ctx context.Context, nodeRunID uuid.UUID, outputs model.JSONMap, lease RunLease) error
	// SkipNodePassThrough 条件直通跳过（fencing）：pending → skipped 并原子写入跳过模式与原因，
	// 引擎递减下游节点入度以继续执行汇合节点（如 CodeQL 未开启但下游 SonarQube 照常运行）
	SkipNodePassThrough(ctx context.Context, nodeRunID uuid.UUID, reason string, finishedAt time.Time, lease RunLease) error
	// FinishRun 聚合终态落 pipeline_runs（fencing；仅 active 可收敛，幂等防覆盖），
	// 返回实际提交的终态；已持久化的取消优先于执行器的本地聚合结果。
	FinishRun(ctx context.Context, runID uuid.UUID, status string, lease RunLease) (string, error)
}

// Engine DAG 调度器
type Engine interface {
	// Run 执行整条流水线：拓扑解析 → 就绪层并发调度 → 聚合终态。
	// 只执行 pending/running；重试必须先显式重置，恢复扫描不得重启终态运行。
	Run(ctx context.Context, runID uuid.UUID) error
	// RegisterExecutor 注册节点执行器（按 Type() 去重，后注册覆盖先注册）
	RegisterExecutor(executor TaskExecutor)
	// Cancel 取消运行：在跑节点收取消信号（→ aborted），未跑节点标 skipped
	Cancel(ctx context.Context, runID uuid.UUID) error
	// SetWorkspaceReleaser 注入工作区回收通道（19e）：仅 run 成功终态即时回收；
	// 失败/中止保留重试窗口，由周期补偿 GC 回收
	SetWorkspaceReleaser(releaser WorkspaceReleaser)
}
