package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/poller"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

type ArgoCDClientFactory func(env *model.Environment) *argocd.Client

func DefaultArgoCDClientFactory(env *model.Environment) *argocd.Client {
	return argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
}

// ApprovedExecuteTimeout 审批通过后允许的执行窗口：
// 审批单已置 approved 但执行 goroutine 丢失（进程崩溃/重启窗口）时，
// 记录会永久停留在 approved 并占用 app+env 在途部署互斥索引；
// 超过该窗口仍为 approved 即判定执行丢失，收敛为 failed
const ApprovedExecuteTimeout = 30 * time.Minute

type DeploymentService struct {
	applicationSvc *ApplicationService
	apps           *repository.ApplicationRepository
	envs           *repository.EnvironmentRepository
	deploys        *repository.DeploymentRepository
	approvals      *repository.ApprovalRepository
	argo           ArgoCDClientFactory
	events         *repository.PlatformEventRepository
	perms          *PermissionService
	pollInterval   time.Duration
	pollTimeout    time.Duration
	// approvalExpire 新建审批单的过期窗口（纳秒）：平台设置可运行期热更新，
	// 已创建审批单按创建时窗口判定
	approvalExpire atomic.Int64

	// pollers 轮询生命周期管理（R10 收拢自本文件与 pipeline_service 的复制实现）
	pollers *poller.Manager[string]
	// pollingGate 轮询准入（D8 可选装配）：多副本非 leader 副本返回 false，
	// 不本地拉起部署轮询（由 leader 消费部署事件经 EnsurePolling 拉起）；
	// 单实例/leader off 不装配，保持本地轮询现状。事件链路延迟最多让
	// 终态收敛慢一拍，正确性由条件写 UpdateStatusIfActive 兜底
	pollingGate func() bool
	// graduator 接管毕业执行器（可选装配）：部署成功终态后自动归属转移
	graduator TakeoverGraduator
	// inflight 全局执行信号量（批次 3.5）：并发执行上限，超出的受理记录在后台链
	// 排队等待槽位；进程级实现（单副本语义，多副本全局上限需 Redis 分布式信号量，
	// 见 spec 风险对策）。通过 ensureInflight 单例懒初始化（默认不限流 cap=1<<30），
	// 运行期热调整只调 resize，避免指针替换 Data Race 及从不限流切限流时的计数变负
	inflightOnce sync.Once
	inflight     *inflightLimiter
	// executing 本实例正在后台执行的记录（发现 42 周期孤儿恢复的本地跳过集）：
	// goExecuteDeployment 启动时登记、执行 goroutine 退出时清除
	executing sync.Map // recordID -> struct{}
	// statusCache 部署状态页 ArgoCD 双调缓存（spec 3.2）：详情页高频刷新
	// 不再每次实时打 ArgoCD；record/环境加载不缓存
	statusCache *argoStatusCache
	// prodOpsEnabled 生产环境 Pod 日志/事件读取全局开关（默认禁用，与 PodService 同口径）
	prodOpsEnabled bool
	// onDriftChanged 部署/Webhook 推进状态后的漂移缓存失效回调（可选）
	onDriftChanged func(envID string)
}

func NewDeploymentService(
	apps *repository.ApplicationRepository,
	envs *repository.EnvironmentRepository,
	deploys *repository.DeploymentRepository,
	argo ArgoCDClientFactory,
	approvals *repository.ApprovalRepository,
	events *repository.PlatformEventRepository,
	approvalExpire time.Duration,
) *DeploymentService {
	if approvalExpire <= 0 {
		approvalExpire = 48 * time.Hour
	}
	svc := &DeploymentService{
		apps:         apps,
		envs:         envs,
		deploys:      deploys,
		approvals:    approvals,
		argo:         argo,
		events:       events,
		pollInterval: 5 * time.Second,
		pollTimeout:  10 * time.Minute,
		pollers:      poller.NewManager[string]("deployment"),
		statusCache:  newArgoStatusCache(4 * time.Second),
	}
	svc.approvalExpire.Store(int64(approvalExpire))
	return svc
}

// UpdateApprovalExpire 运行期热更新审批过期窗口（平台设置保存路径）
func (s *DeploymentService) UpdateApprovalExpire(d time.Duration) {
	if d <= 0 {
		return
	}
	s.approvalExpire.Store(int64(d))
}

func (s *DeploymentService) approvalExpireWindow() time.Duration {
	return time.Duration(s.approvalExpire.Load())
}

func (s *DeploymentService) SetApplicationService(apps *ApplicationService) { s.applicationSvc = apps }

// envBinding 按目标环境显式解析部署链使用的 GitOps 绑定（取代历史的
// scopeAppToTargetEnv 就地变异 app.GitOps）。语义与 ScopeAppToEnv 时期的
// 变异终值完全一致：绑定表行优先，回退主绑定（环境命中或存量全局绑定）；
// 无绑定返回 nil，resolveDeploymentTarget 走标准路径。applicationSvc 未装配
// 时（部分单测场景）按主绑定回退口径原地解析，行为与旧 no-op scope 相同。
func (s *DeploymentService) envBinding(ctx context.Context, app *model.Application, envID string) (*model.GitOpsBinding, error) {
	if app == nil {
		return nil, nil
	}
	if s.applicationSvc != nil {
		return s.applicationSvc.GitOpsBindingForEnv(ctx, app, envID)
	}
	if app.GitOps != nil && (app.GitOps.EnvironmentID == envID || app.GitOps.EnvironmentID == "") {
		return app.GitOps, nil
	}
	return nil, nil
}

// SetPermissionService 装配权限解析（B9 可选注入）：生产环境下自定义角色的
// 部署/回滚发起需经显式权限判定；未装配时生产环境对自定义角色 fail-closed
// （内置 admin/ops/developer 语义不依赖本装配，行为不变）
func (s *DeploymentService) SetPermissionService(p *PermissionService) { s.perms = p }

// SetProdOpsEnabled 装配生产环境 Pod 日志/事件全局开关（与 PodService 同口径，默认禁用）
func (s *DeploymentService) SetProdOpsEnabled(enabled bool) { s.prodOpsEnabled = enabled }

// SetEvents 注入平台事件发布器（R27，可选）：注入后部署生命周期事件写入
// platform_events（通知/Webhook/SSE 订阅者消费）；未注入时跳过（部分测试场景）
func (s *DeploymentService) SetEvents(e *repository.PlatformEventRepository) {
	s.events = e
}

// SetPollingGate 装配轮询准入（D8）：多副本部署下仅 leader 副本本地拉起
// 部署轮询，非 leader 副本请求路径直接返回（leader 消费部署事件拉起）；
// 单实例/leader off 不装配，行为不变
func (s *DeploymentService) SetPollingGate(g func() bool) { s.pollingGate = g }

// TakeoverGraduator 接管毕业执行器（ApplicationService 实现，main 装配）：
// 接管应用部署成功后自动归属转移（毕业）
type TakeoverGraduator interface {
	GraduateDeployment(ctx context.Context, record *model.DeploymentRecord) (bool, error)
}

// SetTakeoverGraduator 装配毕业执行器（可选）：未装配时接管应用部署成功不自动毕业
func (s *DeploymentService) SetTakeoverGraduator(g TakeoverGraduator) { s.graduator = g }

// SetOnDriftChanged 装配漂移缓存失效回调（main 装配点）
func (s *DeploymentService) SetOnDriftChanged(f func(envID string)) { s.onDriftChanged = f }

func (s *DeploymentService) notifyDriftChanged(envID string) {
	if s.onDriftChanged != nil {
		s.onDriftChanged(envID)
	}
}

// SetStatusCacheTTLForTest 仅测试装配：覆盖状态缓存 TTL，
// 集成测试用短 TTL（如 200ms）替代生产 4s，消除长 sleep 等待
func (s *DeploymentService) SetStatusCacheTTLForTest(ttl time.Duration) {
	if s.statusCache != nil {
		s.statusCache.ttl = ttl
	}
}

// inflightLimiter 容量可运行期调整的信号量：替代 channel 信号量——channel
// 容量创建后不可变，运行期换新 channel 会让仍阻塞在旧 channel 的 acquire
// 永久挂起。等待者经 wake 广播唤醒后重查容量；调大即时放行排队者，调小
// 不抢占已获槽位的执行
type inflightLimiter struct {
	mu   sync.Mutex
	cap  int
	used int
	wake chan struct{}
}

func newInflightLimiter(n int) *inflightLimiter {
	return &inflightLimiter{cap: n, wake: make(chan struct{})}
}

// resize 调整容量并唤醒全部等待者重查（等待者自行竞争，不保证 FIFO）
func (l *inflightLimiter) resize(n int) {
	l.mu.Lock()
	l.cap = n
	close(l.wake)
	l.wake = make(chan struct{})
	l.mu.Unlock()
}

// acquire 获取槽位：等待上限为调用方 ctx 预算，容量变化即时重查
func (l *inflightLimiter) acquire(ctx context.Context) error {
	for {
		l.mu.Lock()
		if l.used < l.cap {
			l.used++
			l.mu.Unlock()
			return nil
		}
		wake := l.wake
		l.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

const inflightUnlimited = 1 << 30

func (l *inflightLimiter) release() {
	l.mu.Lock()
	if l.used > 0 {
		l.used--
	}
	close(l.wake)
	l.wake = make(chan struct{})
	l.mu.Unlock()
}

func (s *DeploymentService) ensureInflight() *inflightLimiter {
	s.inflightOnce.Do(func() {
		if s.inflight == nil {
			s.inflight = newInflightLimiter(inflightUnlimited)
		}
	})
	return s.inflight
}

// SetMaxInflight 装配全局并发执行上限（0 或负数 = 不限流）。
// 启动期（main.go）与测试装配；运行期调整经 UpdateMaxInflight 热更新
func (s *DeploymentService) SetMaxInflight(n int) {
	s.UpdateMaxInflight(n)
}

// UpdateMaxInflight 运行期热更新并发上限（平台设置保存路径）：
// 调大即时放行排队中的受理，调小不抢占已获槽位的在途执行，仅挡新受理；
// 0 或负数 = 切换为不限流（排队中的等待者随之放行）
func (s *DeploymentService) UpdateMaxInflight(n int) {
	if n <= 0 {
		n = inflightUnlimited
	}
	s.ensureInflight().resize(n)
}

// acquireInflight 获取全局执行槽位：未限流（cap=1<<30）时同样计入在途数，
// 确保运行期从不限流热切到限流时既无 Data Race，也不会在 release 时把 used 减成负数。
// 等待上限为调用方的后台链 ctx 预算（pollTimeout+30s），超预算返回 ctx 错误，
// 由 executeDeployment 翻译为「排队超时」的 409 语义
func (s *DeploymentService) acquireInflight(ctx context.Context) error {
	return s.ensureInflight().acquire(ctx)
}

// releaseInflight 释放执行槽位：仅在 acquire 成功后的 defer 中调用
func (s *DeploymentService) releaseInflight() {
	s.ensureInflight().release()
}

func (s *DeploymentService) EnsurePolling(ctx context.Context, deploymentID string) error {
	if s.pollers.Running(deploymentID) {
		return nil
	}
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if errors.Is(err, model.ErrDeploymentNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !deploymentCanTrack(record) {
		return nil
	}
	s.startPolling(record)
	return nil
}

func deploymentCanTrack(record *model.DeploymentRecord) bool {
	return (record.Status == model.DeploymentStatusPending || record.Status == model.DeploymentStatusRunning) &&
		record.StartedAt != nil && !record.RollbackSyncUnconfirmed() && (record.Target == nil || record.AppliedAt != nil)
}

// publishDeploymentEvent 发布部署生命周期事件（R27）：事件写失败仅记日志，
// 不影响部署主流程（分发订阅者的可靠性由事件总线重试保证）。
// app/env 为调用点已加载的关联（Create/Rollback 传入；Terminal 记录已 Preload 可传 nil），
// 用于 payload 补充应用名/环境名/命名空间等可读字段（D9）
func (s *DeploymentService) publishDeploymentEvent(ctx context.Context, topic string, record *model.DeploymentRecord, app *model.Application, env *model.Environment) {
	if s.events == nil {
		return
	}
	payload := model.JSONValue{
		"deployment_id":  record.ID,
		"application_id": record.ApplicationID,
		"environment_id": record.EnvironmentID,
		"image_tag":      record.ImageTag,
		"operator":       record.Operator,
		"status":         record.Status,
		"namespace":      record.Namespace,
	}
	if record.Application != nil {
		payload["application_name"] = record.Application.Name
	} else if app != nil {
		payload["application_name"] = app.Name
	} else {
		payload["application_name"] = record.AppName()
	}
	if record.Environment != nil {
		payload["environment_name"] = record.Environment.Name
	} else if env != nil {
		payload["environment_name"] = env.Name
	}
	if record.RollbackFrom != nil {
		payload["rollback_from"] = *record.RollbackFrom
	}
	if err := s.events.PublishDeploymentOnce(ctx, topic, record.ID, payload); err != nil {
		logger.L.Warn("部署事件发布失败",
			zap.String("deployment", record.ID), zap.String("topic", topic), zap.Error(err))
	}
}

// expandApprovalChain 展开环境审批链配置为步骤模板（R22）：
// 配置为空返回 nil（走单级路径）；配置经 Validate 后按 order 升序物化
