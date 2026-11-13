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
	// ErrCycleDetected 节点依赖成环（含自依赖）
	ErrCycleDetected = errors.New("pipeline node dependency cycle detected")
	// ErrUnknownDependency depends_on 引用了未定义的节点名
	ErrUnknownDependency = errors.New("pipeline node depends on unknown node")
	// ErrDuplicateNode 同一编排内节点名重复
	ErrDuplicateNode = errors.New("pipeline node name duplicated")
	// ErrInvalidNode 节点结构性非法（空节点名等）
	ErrInvalidNode = errors.New("pipeline node invalid")
)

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

// TaskContext 节点执行所需的全部上下文
type TaskContext struct {
	RunID     uuid.UUID
	NodeRunID uuid.UUID // 定位 pipeline_run_nodes 行（状态上报、日志、外部引用都挂它）
	Node      *model.PipelineNode
	// Variables 全局变量 + 触发参数 + 上游节点 outputs 的合并视图（后者覆盖前者）
	Variables map[string]string
	// ReportStatus 上报节点状态：running/success/failed/aborted
	// （skipped 由引擎在未调度时直接落库，不经执行器）
	ReportStatus func(status string)
	// WriteLog 追加节点日志；引擎侧负责时间戳前缀、截断、落 log_snapshot 并推日志流
	WriteLog func(content string)
	// SetExternalRef 执行器拉起 K8s Job 后回报引用（namespace/job-name），前端日志流凭它定位
	SetExternalRef func(ref string)
	// ReportOutput 写入节点产出，落 pipeline_run_nodes.outputs；
	// 调度后继节点前由引擎合并进其 TaskContext.Variables
	ReportOutput func(key, value string)
}

// RunEventSink 引擎 → 外部的事件出口；实现方负责广播 eventbus / 日志流，
// 引擎不直接依赖具体推送设施
type RunEventSink interface {
	NodeStatusChanged(ctx context.Context, runID uuid.UUID, nodeRunID uuid.UUID, status string)
	LogAppended(ctx context.Context, runID uuid.UUID, nodeRunID uuid.UUID, line string)
}

// RunStore 引擎所需的持久化契约（实现落 repository 层）
type RunStore interface {
	// LoadRunGraph 加载运行记录、节点定义与运行时节点行（run_nodes 已按 defs 快照生成）。
	// 恢复重放/重试基于 run_nodes 的不可变快照重建 defs，不再读活定义；
	// 返回的 run.Parameters 是节点 Variables 的冻结基底：实现方在首次执行时把
	// pipeline.variables 合并其中并落库（触发参数优先级更高，上游 outputs 由引擎依次覆盖），
	// 重放只读冻结值，不吸收后续图级变量修改
	LoadRunGraph(ctx context.Context, runID uuid.UUID) (
		run *model.PipelineRun, defs []*model.PipelineNode, runNodes []*model.PipelineRunNode, err error)
	// MarkRunStarted 启动运行：置 running 并落 started_at；已 running 时幂等返回 nil
	MarkRunStarted(ctx context.Context, runID uuid.UUID, startedAt time.Time) error
	// UpdateNodeStatus 落节点状态；startedAt/finishedAt 非 nil 才更新对应时间，
	// externalRef 非空才覆盖外部引用；duration_seconds 由实现方按起止时间推算
	UpdateNodeStatus(ctx context.Context, nodeRunID uuid.UUID, status string, startedAt, finishedAt *time.Time, externalRef string) error
	// AppendNodeLog 追加节点日志内容
	AppendNodeLog(ctx context.Context, nodeRunID uuid.UUID, content string) error
	// SaveNodeOutputs 覆盖写节点产出
	SaveNodeOutputs(ctx context.Context, nodeRunID uuid.UUID, outputs model.JSONMap) error
	// FinishRun 聚合终态落 pipeline_runs（status ∈ success/failed/aborted）
	FinishRun(ctx context.Context, runID uuid.UUID, status string) error
	// PrepareRunRetry 失败重试前置：run 置回 running、清 failure_detail，
	// 并把非 success 的 run_nodes 重置为 pending（清日志/产出/外部引用/起止时间）。
	// 返回是否发生重置；仅 failed/aborted 的 run 可重试
	PrepareRunRetry(ctx context.Context, runID uuid.UUID) (bool, error)
}

// Engine DAG 调度器
type Engine interface {
	// Run 执行整条流水线：拓扑解析 → 就绪层并发调度 → 聚合终态。
	// 可接受的状态：pending（首次执行）、running（重启重放：已 success 节点复用
	// 产出跳过、已 failed/aborted 直接收敛）、failed/aborted（重试：仅重跑未成功节点）。
	// 重复 Run（success/skipped 等终态或未知状态）返回 ErrRunNotRunnable
	Run(ctx context.Context, runID uuid.UUID) error
	// RegisterExecutor 注册节点执行器（按 Type() 去重，后注册覆盖先注册）
	RegisterExecutor(executor TaskExecutor)
	// Cancel 取消运行：在跑节点收取消信号（→ aborted），未跑节点标 skipped
	Cancel(ctx context.Context, runID uuid.UUID) error
}
