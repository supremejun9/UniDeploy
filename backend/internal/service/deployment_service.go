package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/poller"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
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
func expandApprovalChain(env *model.Environment) []model.ApprovalStep {
	if len(env.ApprovalStepsConfig) == 0 {
		return nil
	}
	if err := env.ApprovalStepsConfig.Validate(); err != nil {
		// 配置非法按无链处理并留痕（保存入口已前置校验，此处为兜底）
		logger.L.Warn("环境审批链配置非法，回退单级审批路径",
			zap.String("environment", env.Name), zap.Error(err))
		return nil
	}
	sorted := make(model.ApprovalStepConfigList, len(env.ApprovalStepsConfig))
	copy(sorted, env.ApprovalStepsConfig)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Order < sorted[j].Order })
	steps := make([]model.ApprovalStep, 0, len(sorted))
	for _, cfg := range sorted {
		roles := cfg.Roles
		if roles == nil {
			roles = []string{}
		}
		userIDs := cfg.UserIDs
		if userIDs == nil {
			userIDs = []string{}
		}
		steps = append(steps, model.ApprovalStep{
			StepOrder:       cfg.Order,
			ApproverUserIDs: model.StringList(userIDs),
			ApproverRoles:   model.StringList(roles),
			Mode:            cfg.Mode,
			Status:          model.StepStatusPending,
			ApprovedByList:  model.StringList{},
		})
	}
	return steps
}

// chainApproverUnion 全链审批成员并集（user_ids + roles，头表 approvers 展示用）
func chainApproverUnion(env *model.Environment, steps []model.ApprovalStep) model.StringList {
	seen := map[string]struct{}{}
	out := make(model.StringList, 0, 8)
	add := func(items []string) {
		for _, item := range items {
			if item == "" {
				continue
			}
			if _, dup := seen[item]; dup {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	for _, step := range steps {
		add(step.ApproverUserIDs)
		add(step.ApproverRoles)
	}
	if len(out) == 0 {
		return env.DefaultApprovers
	}
	return out
}

type CreateDeploymentInput struct {
	ApplicationID  string
	EnvironmentID  string
	ImageTag       string
	TargetRevision string
	Path           string
	Description    string
	// ImageRepository 上游构建产物的镜像仓库（不含 tag，DAG 部署节点透传
	// IMAGE_REF 仓库段）：非空时受理校验 values 镜像仓库与其一致，
	// 防止只改 image.tag 沿用旧仓库部署到非本次构建的镜像
	ImageRepository string
	// Force 用户确认接管应用迁移首部署的工作负载差异（40901 确认后重提交）
	Force bool
	// IdempotencyKey DAG 部署节点的创建幂等键（dag:<node_run_id>:<attempt>）：
	// 非空时随记录落库，崩溃窗口后凭键查回原部署，不产生第二条记录
	IdempotencyKey string
	// 零等待节点不能先成功、再让尚可执行的审批脱离该次运行。
	DisallowPendingApproval bool
}

// idempotencyKeyPtr 幂等键入参 → 模型指针：空串落 NULL（人工部署不受唯一索引约束）
func idempotencyKeyPtr(key string) *string {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	k := strings.TrimSpace(key)
	return &k
}

// FindDeploymentRecordByIdempotencyKey 凭 DAG 部署幂等键查回原部署记录
// （崩溃窗口恢复）；不存在返回 ErrDeploymentNotFound
func (s *DeploymentService) FindDeploymentRecordByIdempotencyKey(ctx context.Context, key string) (*model.DeploymentRecord, error) {
	return s.deploys.FindByIdempotencyKey(ctx, key)
}

type ArgoCDLiveStatus struct {
	Health string `json:"health"`
	Sync   string `json:"sync"`
}

type DeploymentStatusResult struct {
	Record           *model.DeploymentRecord `json:"record"`
	Argocd           *ArgoCDLiveStatus       `json:"argocd,omitempty"`
	Resources        []argocd.ResourceNode   `json:"resources,omitempty"`
	Error            string                  `json:"error,omitempty"`
	AppliedAt        *time.Time              `json:"applied_at,omitempty"`
	UnconfirmedWrite string                  `json:"unconfirmed_write,omitempty" enums:"application_create,rollback_sync"`
}

func (s *DeploymentService) CreateDeployment(ctx context.Context, in CreateDeploymentInput, user middleware.CurrentUser) (*model.DeploymentRecord, error) {
	if strings.TrimSpace(in.EnvironmentID) == "" {
		return nil, errx.Validation("请选择目标环境")
	}
	imageTag := strings.TrimSpace(in.ImageTag)
	if imageTag == "" {
		return nil, errx.Validation("镜像版本不能为空")
	}
	app, err := s.apps.FindByID(ctx, in.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, in.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("环境不存在")
		}
		return nil, err
	}
	if !env.IsActive {
		return nil, errx.Validation("环境已停用: " + env.Name)
	}
	if err := s.authorize(ctx, env, user); err != nil {
		return nil, err
	}
	if env.IsProduction && !env.RequireApproval && in.IdempotencyKey != "" {
		return nil, errx.Validation("生产环境需开启部署审批后流水线才能部署")
	}
	if env.RequireApproval && in.DisallowPendingApproval {
		return nil, errx.Validation("目标环境需要审批，部署节点的 wait_timeout_hours 必须大于 0")
	}
	// 部署并发互斥：同应用同环境只允许一条在途部署（审批流/执行中均算在途）
	if active, err := s.deploys.FindActiveByAppAndEnv(ctx, app.ID, env.ID); err != nil {
		return nil, err
	} else if active != nil {
		return nil, errx.Conflict("该应用在此环境已有进行中的部署（" + active.Status + "），请等待其结束后再发起")
	}

	binding, err := s.envBinding(ctx, app, env.ID)
	if err != nil {
		return nil, err
	}
	target, err := resolveDeploymentTarget(app, env, in.Path, in.TargetRevision, binding)
	if err != nil {
		return nil, err
	}
	if target.ValuesPath != "" && !imageTagPattern.MatchString(imageTag) {
		return nil, errx.Validation("镜像 Tag 格式无效")
	}
	if in.ImageRepository != "" && target.ValuesPath != "" && s.applicationSvc != nil {
		repo, err := s.applicationSvc.ValuesImageRepositoryForEnv(ctx, app.ID, env.ID)
		if err != nil {
			return nil, err
		}
		if !sameImageRepository(repo, in.ImageRepository) {
			return nil, errx.Validation("流水线构建产物仓库 " + in.ImageRepository + " 与部署配置镜像仓库 " + repo +
				" 不一致；请先在部署配置把 image.repository 改为构建推送仓库，再重新运行流水线")
		}
	}
	var chainSteps []model.ApprovalStep
	if env.RequireApproval {
		chainSteps = expandApprovalChain(env)
		if len(chainSteps) == 0 && len(env.DefaultApprovers) == 0 {
			return nil, errx.Validation("该环境已开启审批，但未配置审批人（default_approvers 或审批链）")
		}
	}
	if err := s.pinDeploymentTarget(ctx, app, env, &target); err != nil {
		return nil, err
	}
	argoName := target.Name
	// 同集群同名环境软删重建后 argoName/path 与历史记录相同，仅告警提示人工核对归属
	if hit, err := s.recreatedEnvHistoryExists(ctx, env, argoName); err != nil {
		logger.L.Warn("同名环境软删重建检测失败", zap.String("env", env.Name), zap.Error(err))
	} else if hit {
		logger.L.Warn("检测到同名环境软删重建，历史记录与新环境共用 argoName/path，请核对 ArgoCD 应用归属",
			zap.String("env", env.Name), zap.String("envID", env.ID), zap.String("argoName", argoName))
	}

	// 需要审批的环境：developer 发起后进入审批流，由审批人放行。
	// 配置了审批链（approval_steps_config，R22）时按链展开；否则走单级 default_approvers
	if env.RequireApproval {
		record := &model.DeploymentRecord{
			ApplicationID:         app.ID,
			EnvironmentID:         env.ID,
			ImageTag:              imageTag,
			Status:                model.DeploymentStatusPendingApproval,
			Description:           in.Description,
			Operator:              user.Username,
			ArgoCDApplicationName: argoName,
			Namespace:             target.Namespace,
			TargetRevision:        &target.Revision,
			Path:                  &target.Path,
			Target:                &target,
			Force:                 in.Force,
			IdempotencyKey:        idempotencyKeyPtr(in.IdempotencyKey),
		}
		// 审批头表 approvers = 全链成员并集（user_ids + roles，展示用；
		// 权威校验在审批事务内按当前步骤细粒度判定）
		approvers := chainApproverUnion(env, chainSteps)
		// 部署记录与审批单原子创建：审批单写入失败时整体回滚，
		// 避免孤儿 pending_approval 卡死 app+env 并发互斥索引；
		// deployment.created / approval.requested / 首步 step_requested 事件随同一事务发布
		if err := s.approvals.CreateWithDeploymentTx(ctx, record, func(rec *model.DeploymentRecord) *model.DeploymentApproval {
			return &model.DeploymentApproval{
				DeploymentID: rec.ID,
				Approvers:    approvers,
				Status:       model.ApprovalStatusPending,
				ExpiresAt:    time.Now().Add(s.approvalExpireWindow()),
			}
		}, app, env, chainSteps...); err != nil {
			if errors.Is(err, model.ErrObsoleteDAGDeployment) {
				return nil, errx.Conflict("流水线部署节点已失效，不能发起部署")
			}
			if repository.IsDuplicateActiveDeployment(err) {
				return nil, errx.Conflict("该应用在此环境已有进行中的部署，请等待其结束后再发起")
			}
			return nil, err
		}
		logger.L.Info("部署已提交审批",
			zap.String("deployment", record.ID),
			zap.Strings("approvers", approvers),
			zap.String("operator", user.Username),
		)
		return record, nil
	}

	// 先落库（pending）再触发执行：本地创建失败时 ArgoCD 侧尚未变更，
	// 不会产生「ArgoCD 已改镜像但平台无记录、无人跟踪」的孤儿；
	// StartedAt 为空兼作两层判据：列表侧「排队/待执行」推导 +
	// 重启恢复「尚未开始执行、需重建执行链」的判定（见 RecoverActiveDeployments）
	record := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ImageTag:              imageTag,
		Status:                model.DeploymentStatusPending,
		Description:           in.Description,
		Operator:              user.Username,
		ArgoCDApplicationName: argoName,
		Namespace:             target.Namespace,
		TargetRevision:        &target.Revision,
		Path:                  &target.Path,
		Target:                &target,
		Force:                 in.Force,
		IdempotencyKey:        idempotencyKeyPtr(in.IdempotencyKey),
	}
	if err := s.deploys.Create(ctx, record); err != nil {
		if errors.Is(err, model.ErrObsoleteDAGDeployment) {
			return nil, errx.Conflict("流水线部署节点已失效，不能发起部署")
		}
		if repository.IsDuplicateActiveDeployment(err) {
			return nil, errx.Conflict("该应用在此环境已有进行中的部署，请等待其结束后再发起")
		}
		return nil, err
	}
	// 受理即返回（spec 3.1）：镜像拉取 Secret 下发与 ArgoCD 写入转后台补偿链，
	// 失败统一收敛 failed 并推送终态事件，不悬挂占用 app+env 在途互斥索引
	s.goExecuteDeployment(record.ID)
	// 受理响应即含排队位次（批次 3.5）：并发受理窗口内为临时快照，
	// 权威值随列表/详情接口刷新
	s.attachQueuePosition(ctx, record)
	return record, nil
}

// attachQueuePosition 为排队中的受理记录装配全局位次（批次 3.5，仅展示用途）：
// 仅命中 status=pending 且 started_at 为空的记录；查询失败忽略（位次缺省不展示）
func (s *DeploymentService) attachQueuePosition(ctx context.Context, record *model.DeploymentRecord) {
	if record.Status != model.DeploymentStatusPending || record.StartedAt != nil {
		return
	}
	if positions, err := s.deploys.QueuePositions(ctx); err == nil {
		record.QueuePosition = positions[record.ID]
	}
}

// goExecuteDeployment 受理后的后台执行链：脱离请求生命周期（请求返回后仍需完成
// ArgoCD 写入），总预算 pollTimeout+30s 兜底；safego.Go 隔离 panic 防止拖垮进程。
// 执行失败统一 finish(failed) 补偿收敛（终态时间 + 事件 + 打点）
func (s *DeploymentService) goExecuteDeployment(recordID string) {
	ctx, cancel := context.WithTimeout(context.Background(), s.pollTimeout+30*time.Second)
	s.executing.Store(recordID, struct{}{})
	safego.Go("deployment.execute", func() {
		defer cancel()
		defer s.executing.Delete(recordID)
		chainCtx := logger.WithDeploymentID(ctx, recordID)
		if err := s.executeDeployment(chainCtx, recordID); err != nil {
			s.finish(recordID, model.DeploymentStatusFailed, err.Error())
		}
	})
}

// executeDeployment 受理记录的后台执行：首次启动 CAS（复核 + started_at 条件写，
// 非幂等入口）→ 幂等 apply-and-track 链（applyAndTrack）。
// 业务错误（40901 等）原样收敛；ArgoCD 调用类裸错误包装为 503 语义
func (s *DeploymentService) executeDeployment(ctx context.Context, recordID string) error {
	// 全局并发上限（批次 3.5）：排队等待发生在 started_at 写入之前，等待中的
	// 记录保持 pending 且 started_at 为空（列表按此装配「排队中 #N」位次）；
	// 排队超过后台链预算（pollTimeout+30s）即放弃，收敛 failed
	if err := s.acquireInflight(ctx); err != nil {
		return errx.Conflict("部署并发已满，排队超时，请稍后重试")
	}
	defer s.releaseInflight()
	record, err := s.deploys.FindByID(ctx, recordID)
	if err != nil {
		return err
	}
	// 执行前复核（批次 3.5 排队窗口防误执行，第一道防线）：排队等待期间记录可能
	// 已脱离 pending（如 Webhook 携带外部 sync 旧终态误收敛），已非 pending 时
	// 快速放弃执行——不写 ArgoCD、不写 started_at、不发布事件，同时省信号量占用
	if record.Status != model.DeploymentStatusPending || record.StartedAt != nil {
		return nil
	}
	app, env := record.Application, record.Environment
	if app == nil || env == nil {
		return errx.Conflict("应用或环境已删除，无法执行部署")
	}
	binding, err := s.envBinding(ctx, app, record.EnvironmentID)
	if err != nil {
		return err
	}
	if _, err := deploymentTargetForRecord(record, app, env, binding); err != nil {
		return err
	}
	// 执行起点落库（第二道防线，TOCTOU 条件写闭环）：仅当记录仍为 pending 且
	// started_at 为空时写入——覆盖复核通过后、ArgoCD 写入前 Webhook 将记录标
	// 终态的并发窗口；耗时统计（finish/轮询终态与 Webhook 快速终态的
	// duration_seconds 均以 started_at 为基准）+ 记录脱离「排队」态（重启恢复
	// 改走幂等 apply-and-track 而非仅重挂轮询）。命中 0 行即记录已脱离可执行态，
	// 放弃执行（不写 ArgoCD、不 finish），与复核失败路径同处理
	started, err := s.deploys.UpdateStartedAtIfPending(ctx, recordID, time.Now())
	if err != nil {
		return err
	}
	if !started {
		logger.L.Info("部署记录已脱离排队态（条件写未命中），放弃执行",
			zap.String("deployment", recordID))
		return nil
	}
	return s.applyAndTrack(ctx, recordID, false)
}

func (s *DeploymentService) applyAndTrack(ctx context.Context, recordID string, approved bool) error {
	record, err := s.deploys.FindByID(ctx, recordID)
	if err != nil {
		return err
	}
	if record.StartedAt == nil || (record.Status != model.DeploymentStatusPending && record.Status != model.DeploymentStatusRunning) {
		return nil
	}
	if record.UnconfirmedArgoWrite() != "" {
		uid, err := s.confirmArgoWrite(ctx, record, nil)
		if uid != "" {
			s.mirrorConfirmedDeploymentImage(ctx, record, uid)
			err = s.trackConfirmedArgoWrite(ctx, record.ID, approved)
		}
		return err
	}
	app, env := record.Application, record.Environment
	if app == nil || env == nil {
		return errx.Conflict("应用或环境已删除，无法执行部署")
	}
	binding, err := s.envBinding(ctx, app, env.ID)
	if err != nil {
		return err
	}
	target, err := deploymentTargetForRecord(record, app, env, binding)
	if err != nil {
		return err
	}
	rollback := record.RollbackFrom != nil
	if record.AppliedAt == nil {
		applied, noChange, err := s.applyDeployment(ctx, record, app, env, target, approved)
		if err != nil || !applied {
			return err
		}
		record, err = s.deploys.FindByID(ctx, recordID)
		if err != nil {
			return err
		}
		// 同 Tag 重部署没有新 rollout：若 ArgoCD 当前已 Healthy+Synced，
		// 直接以成功收敛，避免轮询按镜像列表匹配失败后误判超时失败（B12）
		if noChange && s.finishNoChangeDeployment(ctx, record) {
			return nil
		}
	}
	s.trackAppliedDeployment(ctx, record, approved, rollback)
	return nil
}

// finishNoChangeDeployment 处理「spec 未改动」的部署：仅当 ArgoCD 已成功终态时立即收敛成功，
// 其余状态（Progressing / Degraded）仍交回轮询继续跟踪。返回是否已收敛。
func (s *DeploymentService) finishNoChangeDeployment(ctx context.Context, record *model.DeploymentRecord) bool {
	binding, err := s.envBinding(ctx, record.Application, record.EnvironmentID)
	if err != nil {
		return false
	}
	target, err := deploymentObservationTarget(record, binding)
	if err != nil {
		return false
	}
	live, _, err := readDeploymentApplication(ctx, s.argo(record.Environment), record, target)
	if err != nil {
		return false
	}
	status := argocd.StatusFromApplication(live)
	if status.Health != model.ArgoHealthHealthy || status.Sync != model.ArgoSyncSynced {
		return false
	}
	now := time.Now()
	updated, err := s.deploys.UpdateObservedStatus(ctx, record.ID, model.DeploymentStatusSuccess, &now)
	if err != nil || !updated {
		return false
	}
	record.Status, record.FinishedAt = model.DeploymentStatusSuccess, &now
	s.onDeploymentTerminal(record, now)
	return true
}

func (s *DeploymentService) trackConfirmedArgoWrite(ctx context.Context, id string, approved bool) error {
	record, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if deploymentCanTrack(record) {
		s.trackAppliedDeployment(ctx, record, approved, record.RollbackFrom != nil)
	}
	return nil
}

func (s *DeploymentService) trackAppliedDeployment(ctx context.Context, record *model.DeploymentRecord, approved, rollback bool) {
	topic := model.TopicDeploymentCreated
	if approved {
		topic = model.TopicDeploymentStarted
	} else if rollback {
		topic = model.TopicDeploymentRolledBack
	}
	s.publishDeploymentEvent(ctx, topic, record, record.Application, record.Environment)
	if !s.pollers.Running(record.ID) {
		s.startPolling(record)
	}
}

// applyDeployment 写入 ArgoCD 应用并标记 applied。noChange 表示本次 spec 未发生改动
// （同 Tag 重部署），调用方无需等待新 rollout，可直接按当前 ArgoCD 健康状态收敛（B12）。
func (s *DeploymentService) applyDeployment(ctx context.Context, record *model.DeploymentRecord, app *model.Application, env *model.Environment, target model.DeploymentTarget, approved bool) (applied bool, noChange bool, err error) {
	client := s.argo(env)
	spec := deploymentSpec(target, app, record.ImageTag)
	rollback := record.RollbackFrom != nil
	if target.ArgoUID == "" {
		if !rollback && app.Takeover == nil && target.ArgoCreateState == model.ArgoCreateAllowed {
			ok, err := s.createDeploymentApplication(ctx, client, record, app, env, target, spec)
			return ok, false, err
		}
		return false, false, errx.Conflict("发布记录缺少受理时的 ArgoCD 应用身份，请重新发起")
	}
	// B14 live 预检条件按目标环境构建配置判定，与应用级初始值解耦：
	// 环境级配了凭证时也须校验 ArgoCD 应用 UID / 源，避免跳过预检
	envHasPullCredential := false
	if s.applicationSvc != nil {
		cfg, cerr := s.applicationSvc.effectiveBuildConfig(ctx, app, env.ID)
		if cerr != nil {
			return false, false, errx.InternalDetail("读取目标环境构建配置失败: ", cerr)
		}
		envHasPullCredential = cfg.RegistryCredentialID != ""
	}
	precheckedTakeoverDiff := false
	if rollback || envHasPullCredential || spec.PureGitOps {
		live, err := client.GetApplicationInProject(ctx, spec.Name, spec.Project)
		if err != nil {
			return false, false, deploymentArgoWriteError(err)
		}
		if err := checkDeploymentArgoUID(live, target.ArgoUID); err != nil {
			return false, false, err
		}
		if rollback {
			if _, err := rollbackDeploymentSource(live, spec, true, app.Takeover != nil); err != nil {
				return false, false, err
			}
			if takeoverArgoOperationActive(live) {
				return false, false, errx.Conflict("ArgoCD 应用正在执行其他操作，暂不能回滚")
			}
		} else {
			if _, err := liveDeploymentSource(live, spec, app.Takeover != nil || approved); err != nil {
				return false, false, err
			}
			// S5 纯 GitOps 接管首部署：在写 Git values.yaml 前先做工作负载差异干跑，
			// 避免 409 差异拦截前已经污染 Git 历史
			if spec.PureGitOps && app.Takeover != nil && !liveHasAutomatedSync(live) && !record.Force {
				if err := s.checkTakeoverWorkloadDiff(ctx, app, env, spec.ImageTag); err != nil {
					return false, false, err
				}
				precheckedTakeoverDiff = true
			}
		}
	}
	pullSecret, err := s.ensureRegistryPullSecret(ctx, app, env, target.Namespace)
	if err != nil {
		return false, false, err
	}
	spec.ImagePullSecret = pullSecret
	if pullSecret != "" {
		index, err := s.pullSecretParamIndex(ctx, app, target)
		if err != nil {
			return false, false, err
		}
		spec.ImagePullSecretIndex = index
	}
	// S5 纯 GitOps 单一真相源：Git values.yaml 优先强一致提交；失败直接中止部署，不触碰 ArgoCD
	gitChanged := false
	if spec.PureGitOps {
		gitChanged, err = s.commitPureGitOpsImageTag(ctx, app, target, record)
		if err != nil {
			return false, false, err
		}
	}
	patchTag := spec.ImageTag
	if spec.PureGitOps {
		patchTag = ""
	}
	specChanged := false
	if rollback {
		err = client.EnsureApplicationChecked(ctx, spec, false, func(live, _ map[string]any) (bool, error) {
			change, err := func() (bool, error) {
				source, err := rollbackDeploymentSource(live, spec, true, app.Takeover != nil)
				if err != nil {
					return false, err
				}
				if err := checkDeploymentArgoUID(live, target.ArgoUID); err != nil {
					return false, err
				}
				if takeoverArgoOperationActive(live) {
					return false, errx.Conflict("ArgoCD 应用正在执行其他操作，暂不能回滚")
				}
				return argocd.PatchDeploymentImage(source, patchTag, spec.ImagePullSecret, spec.ImagePullSecretIndex)
			}()
			if err == nil && change {
				specChanged = true
			}
			return change, err
		}, func(live map[string]any) error {
			if err := checkDeploymentArgoUID(live, target.ArgoUID); err != nil {
				return err
			}
			if _, err := rollbackDeploymentSource(live, spec, true, app.Takeover != nil); err != nil {
				return err
			}
			return verifyDeploymentImageSpec(live, spec)
		})
	} else {
		specChanged, err = s.updateDeploymentApplication(ctx, client, app, env, spec, target.ArgoUID, record.Force || precheckedTakeoverDiff, approved)
	}
	if err != nil {
		return false, false, deploymentArgoWriteError(err)
	}
	// S5 纯 GitOps：Git 提交后通知 ArgoCD 硬刷新，秒级感知新 commit 而不干等 3 分钟默认轮询
	if spec.PureGitOps && gitChanged {
		if rerr := client.RefreshApplicationInProject(ctx, target.Name, target.Project); rerr != nil {
			logger.WithCtx(ctx).Warn("纯 GitOps 触发 ArgoCD 刷新失败（等待 ArgoCD 定时轮询收敛）",
				zap.String("deployment", record.ID), zap.String("argocd_app", target.Name), zap.Error(rerr))
		}
	}
	if rollback && app.Takeover == nil {
		live, err := readAppliedDeployment(ctx, client, record, spec)
		if err != nil {
			return false, false, err
		}
		if !liveHasAutomatedSync(live) {
			if takeoverArgoOperationActive(live) {
				return false, false, errx.Conflict("ArgoCD 应用正在执行其他操作，未发送回滚同步")
			}
			claimed, err := s.deploys.ClaimRollbackSync(ctx, record.ID, time.Now())
			if err != nil || !claimed {
				return false, false, err
			}
			sendErr := client.SyncApplicationTracked(ctx, target.Name, target.Project, "rollback:"+record.ID)
			ok, err := s.confirmAfterArgoDispatch(ctx, record.ID, sendErr)
			return ok, false, err
		}
	}
	ok, err := s.deploys.MarkApplied(ctx, record.ID, time.Now())
	return ok, !specChanged && !gitChanged, err
}

func checkDeploymentArgoUID(live map[string]any, uid string) error {
	meta, _ := live["metadata"].(map[string]any)
	if uid != "" && meta["uid"] != uid {
		return errx.Conflict("ArgoCD 应用在受理后已被替换")
	}
	return nil
}

func readAppliedDeployment(ctx context.Context, client *argocd.Client, record *model.DeploymentRecord, spec argocd.ApplicationSpec) (map[string]any, error) {
	live, err := client.GetApplicationInProject(ctx, spec.Name, spec.Project)
	if err != nil {
		return nil, errx.ServiceUnavailableDetail("无法读取 ArgoCD 应用: ", err)
	}
	if record.Target != nil {
		if err := checkDeploymentArgoUID(live, record.Target.ArgoUID); err != nil {
			return nil, err
		}
	}
	source, err := liveDeploymentSource(live, spec, true)
	if err != nil {
		return nil, err
	}
	paramTag := helmSourceParameter(source, "image.tag")
	if spec.PureGitOps {
		// 纯 GitOps 允许无 image.tag 参数（标准态）或与本次一致的旧在途兼容态，
		// 仅拒绝残留其他版本的覆盖参数
		if paramTag != "" && paramTag != record.ImageTag {
			return nil, errx.Conflict("ArgoCD 仍存在与本次部署不一致的 image.tag 参数覆盖")
		}
	} else if paramTag != record.ImageTag {
		return nil, errx.Conflict("本次部署的目标镜像尚未写入 ArgoCD")
	}
	return live, nil
}

func deploymentArgoWriteError(err error) error {
	var appErr *errx.AppError
	if errors.As(err, &appErr) {
		return err
	}
	if errors.Is(err, argocd.ErrApplicationExists) || errors.Is(err, argocd.ErrConflict) {
		return errx.Conflict("ArgoCD 应用已存在或正在被修改，请核对发布目标后重试")
	}
	return errx.ServiceUnavailableDetail("ArgoCD 调用失败: ", err)
}

func (s *DeploymentService) SyncDeployment(ctx context.Context, id string, user middleware.CurrentUser) (*model.DeploymentRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	record, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	if !model.CanTransition(model.DeploymentStatus(record.Status), model.DeploymentStatusRunning) {
		return nil, errx.Conflict("部署记录当前状态为 " + record.Status + "，不允许手动同步")
	}
	if record.Target == nil {
		return nil, errx.Conflict("历史发布记录缺少目标快照，只能查看状态；请重新发起部署")
	}
	if record.Application == nil {
		return nil, errx.NotFound("应用不存在，无法同步")
	}
	if record.Environment == nil {
		return nil, errx.ServiceUnavailable("环境已删除，无法同步")
	}
	if err := s.authorize(ctx, record.Environment, user); err != nil {
		return nil, err
	}
	if record.Status == model.DeploymentStatusApproved {
		binding, err := s.envBinding(ctx, record.Application, record.EnvironmentID)
		if err != nil {
			return nil, err
		}
		if _, err := deploymentTargetForRecord(record, record.Application, record.Environment, binding); err != nil {
			return nil, err
		}
		return s.ExecuteApprovedDeployment(ctx, record.ID)
	}
	deadline, _ := ctx.Deadline()
	_, release, err := claimApplicationWrite(ctx, s.apps, record.ApplicationID, deadline, true)
	if err != nil {
		return nil, err
	}
	defer release()

	record, err = s.deploys.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	app, env := record.Application, record.Environment
	if app == nil || env == nil || !deploymentCanTrack(record) || record.Target == nil || record.Target.ArgoUID == "" {
		return nil, errx.Conflict("发布不再处于可同步状态，或尚未确认 ArgoCD 应用身份")
	}
	if err := s.authorize(ctx, env, user); err != nil {
		return nil, err
	}
	binding, err := s.envBinding(ctx, app, env.ID)
	if err != nil {
		return nil, err
	}
	target, err := deploymentTargetForRecord(record, app, env, binding)
	if err != nil {
		return nil, err
	}
	client := s.argo(env)
	live, err := readAppliedDeployment(ctx, client, record, deploymentSpec(target, app, record.ImageTag))
	if err != nil {
		return nil, err
	}
	if takeoverArgoOperationActive(live) {
		return nil, errx.Conflict("ArgoCD 应用正在执行操作，不能重复同步")
	}
	current, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !deploymentCanTrack(current) || current.Application == nil || current.Environment == nil || current.ImageTag != record.ImageTag ||
		current.Target == nil || *current.Target != target || !current.AppliedAt.Equal(*record.AppliedAt) ||
		current.Environment.ArgoCDToken != env.ArgoCDToken {
		return nil, errx.Conflict("发布状态或目标已变化，不能同步")
	}
	binding, err = s.envBinding(ctx, current.Application, current.EnvironmentID)
	if err != nil {
		return nil, err
	}
	if _, err := deploymentTargetForRecord(current, current.Application, current.Environment, binding); err != nil {
		return nil, err
	}
	if err := s.authorize(ctx, current.Environment, user); err != nil {
		return nil, err
	}
	if err := client.SyncApplicationInProject(ctx, target.Name, target.Project); err != nil {
		return nil, deploymentArgoWriteError(err)
	}
	updated, err := s.deploys.UpdateStatusIfActive(ctx, record.ID, model.DeploymentStatusRunning, nil)
	if err != nil {
		return nil, err
	}
	if !updated {
		return s.deploys.FindByID(ctx, record.ID)
	}
	record.Status = model.DeploymentStatusRunning
	// 多副本非 leader 副本 startPolling 被 gate 拦截，轮询由 leader 消费部署
	// 事件拉起（D8）：手动同步发布独立 synced 主题——同一记录的 created 事件
	// 已存在，PublishDeploymentOnce 按 (topic, aggregate) 去重会吞掉重复的
	// created，leader 永远收不到唤醒；失败路径不发布（与受理路径语义一致）
	s.publishDeploymentEvent(ctx, model.TopicDeploymentSynced, record, app, env)
	s.startPolling(record)
	return record, nil
}

type RollbackInput struct {
	Reason string
}

// CancelDeployment 仅撤回待审或已批准但尚未领取的部署。
func (s *DeploymentService) CancelDeployment(ctx context.Context, id string, user middleware.CurrentUser) (*model.DeploymentRecord, error) {
	record, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeCancel(ctx, env, record, user); err != nil {
		return nil, err
	}
	switch record.Status {
	case model.DeploymentStatusPendingApproval:
		updated, err := s.deploys.WithdrawPendingApproval(ctx, id, time.Now())
		if err != nil {
			return nil, err
		}
		if !updated {
			return nil, errx.Conflict("部署状态已变更，请刷新后重试")
		}
		s.publishTerminalEvent(id, model.DeploymentStatusRejected)
	case model.DeploymentStatusApproved:
		updated, err := s.deploys.TransitionToFailedWithMessage(ctx, id, model.DeploymentStatusApproved, time.Now(), "部署已取消")
		if err != nil {
			return nil, err
		}
		if !updated {
			return nil, errx.Conflict("部署状态已变更，请刷新后重试")
		}
		s.publishTerminalEvent(id, model.DeploymentStatusFailed)
	default:
		return nil, errx.Conflict("仅待审批或已批准的部署可取消")
	}
	return s.deploys.FindByID(ctx, id)
}

// authorizeCancel 取消授权（3.2）：取消是审批链的旁路动作，门槛不得低于对应操作本身——
//   - pending_approval（撤回待审申请）：发起人本人，或通过环境部署授权
//     （s.authorize 与发起同门槛；审批人拒绝走既有 reject 入口）
//   - approved（撤销已批准待执行的部署=否决审批）：仅管理员/运维或该部署的审批人，
//     developer 不得取消他人的已批准部署
func (s *DeploymentService) authorizeCancel(ctx context.Context, env *model.Environment, record *model.DeploymentRecord, user middleware.CurrentUser) error {
	if user.HasRole(model.RoleAdmin) || user.HasRole(model.RoleOps) {
		return nil
	}
	if record.Status == model.DeploymentStatusPendingApproval {
		if record.Operator == user.Username {
			return nil
		}
		return s.authorize(ctx, env, user)
	}
	approval, err := s.approvals.FindByDeploymentID(ctx, record.ID)
	if err == nil && approval != nil {
		for _, approver := range approval.Approvers {
			if approver == user.Username {
				return nil
			}
		}
	}
	return errx.Forbidden("仅管理员、运维或审批人可取消已批准的部署")
}

// RollbackDeployment 回滚镜像，不重放历史 spec；只有确认工作负载成功后才改写历史。
func (s *DeploymentService) RollbackDeployment(ctx context.Context, id string, in RollbackInput, user middleware.CurrentUser) (*model.DeploymentRecord, error) {
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return nil, errx.Validation("回滚原因不能为空")
	}
	target, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	if target.Status == model.DeploymentStatusPending || target.Status == model.DeploymentStatusRunning {
		return nil, errx.Conflict("部署正在进行中（" + target.Status + "），不能回滚")
	}
	// 回滚语义是「回到历史成功状态」：failed/rejected/cancelled 记录从未成功上线
	// （failed 多为审批后执行失败），以其为回滚目标等于把未验证镜像走回滚通道重发；
	// 需要 该镜像 应走正常发布流程（含审批与互斥）
	if target.Status != model.DeploymentStatusSuccess {
		return nil, errx.Conflict("只能回滚到已成功上线的历史发布（该记录状态为 " + target.Status + "）")
	}
	env, err := s.envs.FindByID(ctx, target.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.ServiceUnavailable("环境已删除，无法回滚")
		}
		return nil, err
	}
	if err := s.authorizeRollback(ctx, env, user); err != nil {
		return nil, err
	}
	// 回滚前同样检查并发互斥：已有在途部署时禁止回滚，避免状态互相覆盖
	if active, err := s.deploys.FindActiveByAppAndEnv(ctx, target.ApplicationID, target.EnvironmentID); err != nil {
		return nil, err
	} else if active != nil {
		return nil, errx.Conflict("该应用在此环境已有进行中的部署（" + active.Status + "），不能回滚")
	}
	if target.ArgoCDApplicationName == "" {
		return nil, errx.Validation("该部署记录缺少 ArgoCD 应用信息，无法回滚")
	}
	app, err := s.apps.FindByID(ctx, target.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在，无法回滚")
		}
		return nil, err
	}
	binding, err := s.envBinding(ctx, app, env.ID)
	if err != nil {
		return nil, err
	}
	current, err := resolveDeploymentTarget(app, env, "", "", binding)
	if err != nil {
		return nil, err
	}
	if target.Target == nil || target.Target.ArgoUID == "" {
		return nil, errx.Conflict("历史发布没有可核验的 ArgoCD 应用标识，不能回滚；请通过正常发布流程部署所需镜像")
	}
	if target.ArgoCDApplicationName != current.Name || !sameDeploymentDestination(*target.Target, current) {
		return nil, errx.Conflict("回滚记录不属于当前发布位置")
	}
	current.ArgoUID = target.Target.ArgoUID
	live, err := s.argo(env).GetApplicationInProject(ctx, current.Name, current.Project)
	if err != nil {
		return nil, deploymentArgoWriteError(err)
	}
	if err := checkDeploymentArgoUID(live, current.ArgoUID); err != nil {
		return nil, errx.Conflict("历史发布所属的 ArgoCD 应用与当前对象不同，未回滚")
	}
	source, err := rollbackDeploymentSource(live, deploymentSpec(current, app, target.ImageTag), current.ValuesPath != "", app.Takeover != nil)
	if err != nil {
		return nil, err
	}
	if current.ValuesPath == "" {
		current.Path, _ = source["path"].(string)
		current.Revision, _ = source["targetRevision"].(string)
		if current.Path == "" || current.Revision == "" {
			return nil, errx.Conflict("无法确认当前部署的 Git 来源")
		}
	}

	// 回滚审批独立开关（rollback_require_approval，默认 false）：
	// 回滚是故障恢复动作而非变更动作，默认免审批以保证 MTTR；
	// reason 记录在 description 与操作日志中（审计），rollback_from 关联原始记录。
	// 独立于部署审批开关（require_approval）判定（3.6）：只开回滚审批的
	// 环境回滚同样走审批流（含审批链，R22）
	if env.RollbackRequireApproval {
		chainSteps := expandApprovalChain(env)
		if len(chainSteps) == 0 && len(env.DefaultApprovers) == 0 {
			return nil, errx.Validation("该环境已开启审批，但未配置审批人（default_approvers 或审批链）")
		}
		now := time.Now()
		intent := &model.DeploymentRecord{
			ApplicationID:         target.ApplicationID,
			EnvironmentID:         target.EnvironmentID,
			ImageTag:              target.ImageTag,
			Status:                model.DeploymentStatusPendingApproval,
			Description:           fmt.Sprintf("[回滚] %s", reason),
			Operator:              user.Username,
			ArgoCDApplicationName: current.Name,
			Namespace:             current.Namespace,
			RollbackFrom:          &target.ID,
			TargetRevision:        &current.Revision,
			Path:                  &current.Path,
			Target:                &current,
		}
		approvers := chainApproverUnion(env, chainSteps)
		if len(approvers) == 0 {
			approvers = env.DefaultApprovers
		}
		// 回滚意图与审批单原子创建（语义同部署路径，防止孤儿 pending_approval）；
		// deployment.created / approval.requested / 首步 step_requested 事件随同一事务发布
		if err := s.approvals.CreateWithDeploymentTx(ctx, intent, func(rec *model.DeploymentRecord) *model.DeploymentApproval {
			return &model.DeploymentApproval{
				DeploymentID: rec.ID,
				Approvers:    approvers,
				Status:       model.ApprovalStatusPending,
				ExpiresAt:    now.Add(s.approvalExpireWindow()),
			}
		}, app, env, chainSteps...); err != nil {
			if repository.IsDuplicateActiveDeployment(err) {
				return nil, errx.Conflict("该应用在此环境已有进行中的部署，不能回滚")
			}
			return nil, err
		}
		logger.L.Info("回滚已提交审批",
			zap.String("deployment", intent.ID),
			zap.String("rollback_from", target.ID),
			zap.Strings("approvers", approvers),
			zap.String("operator", user.Username),
		)
		return intent, nil
	}

	now := time.Now()
	record := &model.DeploymentRecord{
		ApplicationID:         target.ApplicationID,
		EnvironmentID:         target.EnvironmentID,
		ImageTag:              target.ImageTag,
		Status:                model.DeploymentStatusPending,
		Description:           reason,
		Operator:              user.Username,
		StartedAt:             &now,
		ArgoCDApplicationName: current.Name,
		Namespace:             current.Namespace,
		RollbackFrom:          &target.ID,
		TargetRevision:        &current.Revision,
		Path:                  &current.Path,
		Target:                &current,
	}
	if err := s.deploys.CreateRollbackTx(ctx, record); err != nil {
		if repository.IsDuplicateActiveDeployment(err) {
			return nil, errx.Conflict("该应用在此环境已有进行中的部署，不能回滚")
		}
		return nil, err
	}
	// 执行链脱离请求生命周期（审批执行同规则）：ArgoCD 写入生效后浏览器断开
	// 不应把已生效的回滚标失败；失败由 finish(failed) 统一收敛。
	// 预算 pollTimeout+30s 与 goExecuteDeployment 对齐
	rollbackCtx, cancel := context.WithTimeout(context.Background(), s.pollTimeout+30*time.Second)
	s.executing.Store(record.ID, struct{}{})
	safego.Go("deployment.rollback", func() {
		defer cancel()
		defer s.executing.Delete(record.ID)
		chainCtx := logger.WithDeploymentID(rollbackCtx, record.ID)
		if err := s.applyAndTrack(chainCtx, record.ID, false); err != nil {
			s.finish(record.ID, model.DeploymentStatusFailed, err.Error())
		}
	})
	logger.L.Info("发起回滚",
		zap.String("deployment", record.ID),
		zap.String("rollback_from", target.ID),
		zap.String("image_tag", record.ImageTag),
		zap.String("operator", user.Username),
	)
	return record, nil
}

func (s *DeploymentService) ListDeployments(ctx context.Context, filter repository.DeploymentListFilter) (*repository.DeploymentListResult, error) {
	return s.deploys.List(ctx, filter)
}

// 同名 Webhook 只触发回读；有歧义时各记录按自己的绑定轮询。
func (s *DeploymentService) HandleArgoCDStatusChange(ctx context.Context, appName string) (*model.DeploymentRecord, bool, error) {
	record, err := s.deploys.FindUnambiguousActiveByArgoName(ctx, appName)
	if err != nil || record == nil || !deploymentCanTrack(record) {
		return record, false, err
	}
	terminal, err := s.observeDeployment(ctx, record)
	if err != nil {
		return record, false, err
	}
	updated, err := s.recordDeploymentObservation(ctx, record, terminal, observedDeploymentFailureReason(record, terminal))
	return record, updated, err
}

// FindDeploymentRecord 按 ID 只读加载部署记录（含应用/环境关联），
// 供 DAG 部署节点轮询部署状态；记录不存在返回 model.ErrDeploymentNotFound
func (s *DeploymentService) FindDeploymentRecord(ctx context.Context, id string) (*model.DeploymentRecord, error) {
	return s.deploys.FindByID(ctx, id)
}

func (s *DeploymentService) ConfirmDeploymentWrite(ctx context.Context, id string, user middleware.CurrentUser, reason, ip string) (*model.DeploymentRecord, error) {
	audit, err := newLifecycleAudit(ctx, user, model.AuditDeploymentConfirmWrite, "deployment", id, reason, ip)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	record, err := s.deploys.FindByID(ctx, id)
	if errors.Is(err, model.ErrDeploymentNotFound) {
		return nil, errx.NotFound("部署记录不存在")
	}
	if err != nil {
		return nil, err
	}
	uid, err := s.confirmArgoWrite(ctx, record, audit)
	if err != nil {
		return nil, err
	}
	if uid == "" {
		return nil, errx.Conflict("该发布已无可确认回执，请刷新状态")
	}
	current, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.EnsurePolling(ctx, id); err != nil {
		logger.WithCtx(ctx).Warn("回执已确认，等待后台重新建立观察", zap.String("deployment", id), zap.Error(err))
	}
	return current, nil
}

func newLifecycleAudit(ctx context.Context, user middleware.CurrentUser, action, resource, id, reason, ip string) (*model.AuditLog, error) {
	if user.ID == "" || !user.IsAdmin() {
		return nil, errx.Forbidden("仅管理员可核对外部操作回执")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 1000 {
		return nil, errx.Validation("请填写核验依据或工单编号（不超过 1000 字节，请勿填写凭据）")
	}
	statusCode := 200
	return &model.AuditLog{
		ActorID: &user.ID, Action: action, ResourceType: resource, ResourceID: id,
		Detail: model.JSONValue{"reason": reason}, IP: ip, RequestID: logger.RequestIDFrom(ctx), StatusCode: &statusCode,
	}, nil
}

func (s *DeploymentService) GetDeploymentStatus(ctx context.Context, id string) (*DeploymentStatusResult, error) {
	record, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	s.attachQueuePosition(ctx, record)
	result := &DeploymentStatusResult{Record: record, AppliedAt: record.AppliedAt, UnconfirmedWrite: record.UnconfirmedArgoWrite()}
	switch result.UnconfirmedWrite {
	case model.DeploymentWriteRollbackSync:
		result.Error = "回滚同步结果待确认；平台会回查 ArgoCD，不会自动重发"
		return result, nil
	case model.DeploymentWriteCreate:
		result.Error = "应用创建结果待确认；平台会回查 ArgoCD，不会自动重发，持续 10 分钟确认不到应用将自动置为失败"
		return result, nil
	}
	if record.ArgoCDApplicationName == "" {
		return result, nil
	}
	binding, err := s.envBinding(ctx, record.Application, record.EnvironmentID)
	if err != nil {
		result.Error = err.Error()
		return result, nil
	}
	target, err := deploymentObservationTarget(record, binding)
	if err != nil {
		result.Error = err.Error()
		return result, nil
	}
	key := fmt.Sprintf("%q|%q|%#v", record.ApplicationID, record.EnvironmentID, target)
	snap, err := s.statusCache.get(key, func() (*argoStatusSnapshot, error) {
		client := s.argo(record.Environment)
		application, _, err := readDeploymentApplication(ctx, client, record, target)
		if err != nil {
			return nil, err
		}
		live := argocd.StatusFromApplication(application)
		metadata, _ := application["metadata"].(map[string]any)
		appNamespace, _ := metadata["namespace"].(string)
		resources, _ := client.GetResourceTreeInProject(ctx, target.Name, target.Project, appNamespace)
		return &argoStatusSnapshot{live: &ArgoCDLiveStatus{Health: live.Health, Sync: live.Sync}, resources: resources}, nil
	})
	if err != nil {
		result.Error = "无法获取 ArgoCD 状态，请核对应用绑定或稍后重试"
		if errors.Is(err, errDeploymentTargetDrift) {
			result.Error = err.Error()
		}
		return result, nil
	}
	result.Argocd = snap.live
	result.Resources = snap.resources
	return result, nil
}

func ArgoCDApplicationName(appName string, envName string) string {
	return fmt.Sprintf("%s-%s", appName, envName)
}

// recreatedEnvHistoryExists 同集群同名环境软删重建后，新旧记录 argoName/path 相同，
// 仅告警不阻断（ArgoCD 同名应用本就是同一对象，阻断会破坏合法重建流程）
func (s *DeploymentService) recreatedEnvHistoryExists(ctx context.Context, env *model.Environment, argoName string) (bool, error) {
	count, err := s.deploys.CountRecreatedEnvHistory(ctx, env.Name, env.K8sClusterURL, argoName, env.ID)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// LoadWorkloadTree 加载部署应用的 K8s 工作负载树（Deployment → Pod → Container）。
// 只返回本应用的工作负载：同 namespace 可能共存多个应用，整 namespace 返回会越权串显
func (s *DeploymentService) LoadWorkloadTree(ctx context.Context, deploymentID string) (any, error) {
	return s.withEnvKubeconfig(ctx, deploymentID, func(kubeconfig []byte, namespace string, app *model.Application) (any, error) {
		tree, err := k8s.WorkloadTree(ctx, kubeconfig, namespace)
		if err != nil {
			return nil, err
		}
		out := make([]k8s.WorkloadDeployment, 0, 1)
		for _, node := range tree {
			if node.Name == app.Name {
				out = append(out, node)
			}
		}
		return out, nil
	})
}

// LoadPodEvents 加载部署应用的 Pod 事件（可按 Pod 过滤），只保留本应用工作负载的事件
func (s *DeploymentService) LoadPodEvents(ctx context.Context, deploymentID string, podName string) (any, error) {
	return s.withEnvKubeconfig(ctx, deploymentID, func(kubeconfig []byte, namespace string, app *model.Application) (any, error) {
		owned, err := deploymentPodNames(ctx, kubeconfig, namespace, app.Name)
		if err != nil {
			return nil, err
		}
		if podName != "" {
			if _, ok := owned[podName]; !ok {
				return nil, errx.NotFound("Pod 不属于该应用的 Deployment")
			}
		}
		events, err := k8s.ListPodEvents(ctx, kubeconfig, namespace, podName)
		if err != nil {
			return nil, err
		}
		out := make([]k8s.PodEvent, 0, len(events))
		for _, e := range events {
			// Deployment 自身事件（如扩缩容）与本应用 Pod 事件保留，其余对象不返回
			if _, ok := owned[e.ObjectName]; ok || e.ObjectName == app.Name {
				out = append(out, e)
			}
		}
		return out, nil
	})
}

// LoadPodLog 读取指定 Pod 容器日志（tailLines 行），Pod 须归属本应用工作负载；
// previous=true 读崩溃前的上一次容器实例日志
func (s *DeploymentService) LoadPodLog(ctx context.Context, deploymentID string, podName string, container string, tailLines int64, previous bool) (string, error) {
	result, err := s.withEnvKubeconfig(ctx, deploymentID, func(kubeconfig []byte, namespace string, app *model.Application) (any, error) {
		owned, err := deploymentPodNames(ctx, kubeconfig, namespace, app.Name)
		if err != nil {
			return nil, err
		}
		if _, ok := owned[podName]; !ok {
			return nil, errx.NotFound("Pod 不属于该应用的 Deployment")
		}
		log, err := k8s.GetPodLog(ctx, kubeconfig, namespace, podName, container, tailLines, previous)
		if err != nil {
			if k8s.IsPodLogInvalid(err) {
				return nil, errx.Validation("Pod 日志读取失败：容器不存在或请求无效，请确认容器名（" + strings.TrimSpace(strings.TrimPrefix(err.Error(), "读取 Pod 日志失败: ")) + "）")
			}
			return nil, err
		}
		return log, nil
	})
	if err != nil {
		return "", err
	}
	text, _ := result.(string)
	return text, nil
}

// deploymentPodNames 应用 Deployment 名下的 Pod 名集合（归属校验用）
func deploymentPodNames(ctx context.Context, kubeconfig []byte, namespace, appName string) (map[string]struct{}, error) {
	pods, err := k8s.ListDeploymentPods(ctx, kubeconfig, namespace, appName)
	if err != nil {
		return nil, err
	}
	owned := make(map[string]struct{}, len(pods))
	for _, p := range pods {
		owned[p.Name] = struct{}{}
	}
	return owned, nil
}

// withEnvKubeconfig 加载部署记录与其环境的解密 kubeconfig，namespace 读记录落库值（旧记录回退应用名）
func (s *DeploymentService) withEnvKubeconfig(ctx context.Context, deploymentID string, fn func(kubeconfig []byte, namespace string, app *model.Application) (any, error)) (any, error) {
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.ServiceUnavailable("环境已删除，无法查询运行时状态")
		}
		return nil, err
	}
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.ServiceUnavailable("应用已删除，无法查询运行时状态")
		}
		return nil, err
	}
	if app.Takeover != nil && app.Takeover.EnvironmentID != env.ID {
		return nil, errx.Conflict("部署环境与当前应用绑定不一致")
	}
	return fn([]byte(env.K8sKubeconfig), deploymentNamespace(record, app), app)
}

// commitPureGitOpsImageTag S5 纯 GitOps 强一致写入：在触碰 ArgoCD 之前将目标
// image.tag 提交到 Git values.yaml，失败直接阻断部署，不再静默降级为双写。
func (s *DeploymentService) commitPureGitOpsImageTag(ctx context.Context, app *model.Application, target model.DeploymentTarget, record *model.DeploymentRecord) (bool, error) {
	if target.ValuesPath == "" || record.ImageTag == "" {
		return false, nil
	}
	if s.applicationSvc == nil {
		return false, errx.ServiceUnavailable("GitOps 配置服务未装配，无法写入 values.yaml")
	}
	committed, err := s.applicationSvc.CommitImageTag(ctx, app.ID, target, record.ImageTag, record.Operator, record.ID, nil)
	if err != nil {
		logger.WithCtx(ctx).Warn("纯 GitOps 写入 values.yaml 失败，已中止部署",
			zap.String("deployment", record.ID), zap.String("app", app.Name),
			zap.String("image_tag", record.ImageTag), zap.Error(err))
		return false, err
	}
	if committed {
		logger.WithCtx(ctx).Info("纯 GitOps 已提交镜像版本至 Git values.yaml",
			zap.String("deployment", record.ID), zap.String("app", app.Name),
			zap.String("image_tag", record.ImageTag))
	}
	return committed, nil
}

// commitImageTagGit 镜像变更 Git 双写（仅保留给旧版在途回执确认兼容）
func (s *DeploymentService) commitImageTagGit(ctx context.Context, app *model.Application, target model.DeploymentTarget, record *model.DeploymentRecord, beforeCommit func(context.Context) error) {
	if s.applicationSvc == nil || target.ValuesPath == "" || record.ImageTag == "" {
		return
	}
	recordID, imageTag := record.ID, record.ImageTag
	committed, err := s.applicationSvc.CommitImageTag(ctx, app.ID, target, imageTag, record.Operator, recordID, beforeCommit)
	switch {
	case err != nil:
		logger.L.Warn("镜像变更 Git 双写失败（ArgoCD 参数已生效，values 文件仍为旧 tag）",
			zap.String("deployment", recordID), zap.String("app", app.Name),
			zap.String("image_tag", imageTag), zap.Error(err))
	case committed:
		logger.L.Info("镜像变更已双写 Git values",
			zap.String("deployment", recordID), zap.String("app", app.Name),
			zap.String("image_tag", imageTag))
	}
}

// authorize 生产部署发起授权（B9）：
//   - 非生产环境不额外限制（行为不变）；
//   - admin/ops 放行（现状不变）；
//   - developer 保持审批开关语义（RequireApproval 开 → 允许发起，由审批人把关）；
//   - 其他角色（自定义角色）默认拒绝（fail-closed）：仅当显式持有 deployments:create
//     且环境开启 RequireApproval 时允许发起——有权限只意味着「可发起申请」，
//     生产执行仍走审批链。PermissionService 未装配或权限查询失败一律拒绝并告警，
//     避免漏装配静默放行
func (s *DeploymentService) authorize(ctx context.Context, env *model.Environment, user middleware.CurrentUser) error {
	if !env.IsProduction {
		return nil
	}
	switch {
	case user.HasRole(model.RoleAdmin), user.HasRole(model.RoleOps):
		return nil
	case user.HasRole(model.RoleDeveloper):
		// 环境开启审批流时允许 developer 发起（由审批人把关），否则维持角色限制
		if env.RequireApproval {
			return nil
		}
		return errx.Forbidden("生产环境部署需要运维或管理员权限（或由管理员为环境开启审批流后发起）")
	}
	// 自定义角色（含未知角色值）：显式权限 + 审批开关双重条件
	if !s.hasPermFailClosed(ctx, user, model.PermDeploymentsCreate) {
		return errx.Forbidden("生产环境部署需要运维或管理员权限（或由管理员为环境开启审批流后发起）")
	}
	if !env.RequireApproval {
		return errx.Forbidden("生产环境部署需为环境开启审批流后，方可由自定义角色发起申请")
	}
	return nil
}

// hasPermFailClosed 生产环境自定义角色的显式权限判定：PermissionService 未装配
// 或查询失败均视为无权限（fail-closed）并记录 warn，杜绝静默放行
func (s *DeploymentService) hasPermFailClosed(ctx context.Context, user middleware.CurrentUser, perm string) bool {
	if s.perms == nil {
		logger.L.Warn("生产环境自定义角色鉴权：PermissionService 未装配，fail-closed 拒绝",
			zap.String("user", user.Username), zap.String("role", user.Role), zap.String("perm", perm))
		return false
	}
	allowed, err := s.perms.HasPermission(ctx, user.ID, perm)
	if err != nil {
		logger.L.Warn("生产环境自定义角色权限查询失败，fail-closed 拒绝",
			zap.String("user", user.Username), zap.String("role", user.Role),
			zap.String("perm", perm), zap.Error(err))
		return false
	}
	return allowed
}

// authorizeRollback 回滚授权（与部署授权独立，B9 同构收紧自定义角色）：
//   - 非生产环境与 ops/admin 不受额外限制（ops/admin 即免审批快速通道的使用者）；
//   - developer 对生产环境：仅在环境开启回滚审批（rollback_require_approval=true）时
//     可发起回滚申请（由审批人把关）；回滚免审批的默认路径不对 developer 开放；
//   - 自定义角色默认拒绝：显式持有 deployments:rollback 且回滚审批开启时允许发起；
//     PermissionService 未装配或查询失败 fail-closed
func (s *DeploymentService) authorizeRollback(ctx context.Context, env *model.Environment, user middleware.CurrentUser) error {
	if !env.IsProduction || user.HasRole(model.RoleAdmin) || user.HasRole(model.RoleOps) {
		return nil
	}
	if user.HasRole(model.RoleDeveloper) {
		// 3.6: 回滚审批开关独立判定，不再叠加 require_approval
		if env.RollbackRequireApproval {
			return nil
		}
		return errx.Forbidden("生产环境回滚需要运维或管理员权限（或由管理员为环境开启回滚审批后发起申请）")
	}
	if !s.hasPermFailClosed(ctx, user, model.PermDeploymentsRollback) {
		return errx.Forbidden("生产环境回滚需要运维或管理员权限（或由管理员为环境开启回滚审批后发起申请）")
	}
	if !env.RollbackRequireApproval {
		return errx.Forbidden("生产环境回滚需为环境开启回滚审批后，方可由自定义角色发起申请")
	}
	return nil
}

// ExecuteApprovedDeployment 执行已批准的部署（审批通过后由 ApprovalService 调用）：
// 用审批时保存的参数组装 ArgoCD Application 并启动轮询；ArgoCD 调用失败则记录置为 failed。
// 有意不经全局信号量（批次 3.5）：审批执行低频且经用户显式确认，排队等待反而
// 让「已批准」状态产生不可预期的额外延迟；与受理路径的排队语义刻意区分，
// 后续维护者勿误补 acquireInflight
func (s *DeploymentService) ExecuteApprovedDeployment(ctx context.Context, deploymentID string) (*model.DeploymentRecord, error) {
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	if record.Status != model.DeploymentStatusApproved {
		return nil, errx.Conflict("部署记录当前状态为 " + record.Status + "，无法执行")
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			s.failApprovalExecution(ctx, record.ID, model.DeploymentStatusApproved, "环境已删除，无法执行部署")
			return nil, errx.ServiceUnavailable("环境已删除，无法执行部署")
		}
		return nil, err
	}
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			s.failApprovalExecution(ctx, record.ID, model.DeploymentStatusApproved, "应用已删除，无法执行部署")
			return nil, errx.ServiceUnavailable("应用已删除，无法执行部署")
		}
		return nil, err
	}
	binding, err := s.envBinding(ctx, app, env.ID)
	if err != nil {
		s.failApprovalExecution(ctx, record.ID, model.DeploymentStatusApproved, err.Error())
		return nil, err
	}
	if _, err := deploymentTargetForRecord(record, app, env, binding); err != nil {
		s.failApprovalExecution(ctx, record.ID, model.DeploymentStatusApproved, err.Error())
		return nil, err
	}

	// 只有领取成功的一方可以改动集群，包括镜像拉取 Secret。
	accepted, err := s.deploys.TransitionApprovedToPending(ctx, record.ID, time.Now())
	if errors.Is(err, model.ErrObsoleteDAGDeployment) {
		s.failApprovalExecution(ctx, record.ID, model.DeploymentStatusApproved, "流水线已结束、取消或已重试")
		return nil, errx.Conflict("此部署所属的流水线执行已失效")
	}
	if err != nil {
		return nil, err
	}
	if !accepted {
		return nil, errx.Conflict("部署记录已不在审批通过状态（可能已取消或已执行），放弃本次执行")
	}

	if err := s.applyAndTrack(ctx, record.ID, true); err != nil {
		s.finish(record.ID, model.DeploymentStatusFailed, err.Error())
		return nil, err
	}
	return s.deploys.FindByID(ctx, record.ID)
}

func (s *DeploymentService) failApprovalExecution(ctx context.Context, recordID, fromStatus, message string) bool {
	updated, err := s.deploys.TransitionToFailedWithMessage(ctx, recordID, fromStatus, time.Now(), message)
	if err != nil {
		logger.L.Error("标记审批部署失败时出错", zap.String("deployment", recordID), zap.Error(err))
		return false
	}
	if updated {
		logger.L.Warn("审批通过的部署执行失败", zap.String("deployment", recordID), zap.String("message", message))
		s.publishTerminalEvent(recordID, model.DeploymentStatusFailed)
	}
	return updated
}

// publishTerminalEvent 发布部署终态事件（R27）：通知/Webhook/SSE 订阅者消费，
// 部署记录信息从库中加载；事件写失败仅记日志（分发订阅者的可靠性由事件总线重试保证）
func (s *DeploymentService) publishTerminalEvent(recordID string, status string) {
	if s.events == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	record, err := s.deploys.FindByID(ctx, recordID)
	if err != nil {
		logger.L.Warn("加载部署记录失败，跳过终态事件发布", zap.String("deployment", recordID), zap.Error(err))
		return
	}
	s.publishDeploymentEvent(ctx, terminalTopicOf(status), record, nil, nil)
}

// terminalTopicOf 部署终态 → 事件主题
func terminalTopicOf(status string) string {
	if status == model.DeploymentStatusSuccess {
		return model.TopicDeploymentSucceeded
	}
	return model.TopicDeploymentFailed
}

func (s *DeploymentService) startPolling(record *model.DeploymentRecord) {
	if !deploymentCanTrack(record) || (s.pollingGate != nil && !s.pollingGate()) {
		return
	}
	observationStart := record.StartedAt
	if record.AppliedAt != nil {
		observationStart = record.AppliedAt
	}
	remaining := time.Until(observationStart.Add(s.pollTimeout))
	if remaining <= 0 {
		return
	}
	recordID := record.ID
	s.pollers.Start(recordID, remaining, func(ctx context.Context) error {
		ctx = logger.WithDeploymentID(ctx, recordID)
		ticker := time.NewTicker(s.pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				// 超时只停止高频轮询；对账保留宽限期，不能抢先写 failed。
				return nil
			case <-ticker.C:
				current, err := s.deploys.FindByID(ctx, recordID)
				if errors.Is(err, model.ErrDeploymentNotFound) || (err == nil && !deploymentCanTrack(current)) {
					return nil
				}
				if err != nil {
					logger.WithCtx(ctx).Warn("轮询加载部署记录失败", zap.Error(err))
					continue
				}
				terminal, err := s.observeDeployment(ctx, current)
				if err == nil {
					_, err = s.recordDeploymentObservation(ctx, current, terminal, observedDeploymentFailureReason(current, terminal))
				}
				if err != nil && !errors.Is(err, errTrackedRollbackPending) {
					logger.WithCtx(ctx).Warn("轮询确认部署状态失败", zap.Error(err))
				} else if terminal != "" {
					return nil
				}
			}
		}
	})
}

// stopPolling 取消指定部署记录的异步轮询（Webhook 到达终态时调用）
func (s *DeploymentService) stopPolling(recordID string) {
	s.pollers.Stop(recordID)
}

// DrainPollers 优雅关停：取消全部在途部署轮询并等待 goroutine 退出（受 ctx 超时约束）。
// 语义见 poller.Manager.Drain；等待超时时放弃并告警（由重启恢复逻辑兜底）
func (s *DeploymentService) DrainPollers(ctx context.Context) {
	s.pollers.Drain(ctx)
}

// RecoverActiveDeployments restores execution and tracking without preempting overdue observations.
func (s *DeploymentService) RecoverActiveDeployments(ctx context.Context) (recovered int, expired int, err error) {
	return s.recoverActiveDeployments(ctx, false)
}

// SweepOrphanedDeployments 周期孤儿恢复（发现 42）：leader 存活期间由
// deployment.recoveryScanner 周期调用。启动恢复只覆盖「本进程重启」——follower
// 执行中断等无重启的孤儿记录此前无人恢复，只能等 stale 清理（7 天）且期间
// 占用 app+env 在途互斥索引（新部署全部 409）。与启动恢复的差异：
//   - 跳过本实例正在执行（executing）/跟踪（pollers）的记录，防周期扫描与
//     本地执行链重复；
//   - started_at 为空的 pending 不重执行——受理 ms 内即写 started_at，无
//     started_at 超过 pollTimeout 只剩两种形态：执行者已死的孤儿（收敛 failed
//     释放互斥）或本实例排队中的记录（保持排队，队列语义不受扫描干扰）。
//     两类都由超时收敛路径处理，不区分（无跨副本归属信息，收敛 failed 是安全侧）。
//   - 其余形态与启动恢复同口径：apply-and-track 链幂等可重入，其他副本在途的
//     记录被重放亦无副作用（终态经 UpdateStatusIfActive 单赢家收敛）
func (s *DeploymentService) SweepOrphanedDeployments(ctx context.Context) (recovered int, expired int, err error) {
	return s.recoverActiveDeployments(ctx, true)
}

func (s *DeploymentService) CloseUnclaimedDAGDeployments(ctx context.Context) (int64, error) {
	return s.deploys.CloseUnclaimedDAGDeployments(ctx, time.Now())
}

func (s *DeploymentService) recoverActiveDeployments(ctx context.Context, sweepMode bool) (recovered int, expired int, err error) {
	records, err := s.deploys.ListByStatuses(ctx, []string{
		model.DeploymentStatusPending,
		model.DeploymentStatusRunning,
		model.DeploymentStatusApproved,
	})
	if err != nil {
		return 0, 0, err
	}
	for i := range records {
		record := &records[i]
		if sweepMode {
			if _, busy := s.executing.Load(record.ID); busy {
				continue
			}
			if s.pollers.Running(record.ID) {
				continue
			}
		}
		// 审批已通过但执行丢失：updated_at 为审批通过时刻（ApproveTx 写入）
		if record.Status == model.DeploymentStatusApproved {
			if time.Since(record.UpdatedAt) > ApprovedExecuteTimeout {
				if s.failApprovalExecution(ctx, record.ID, model.DeploymentStatusApproved, "审批通过后长时间未执行（超过 "+
					ApprovedExecuteTimeout.String()+"），已自动收敛为 failed") {
					expired++
				}
				continue
			}
			if _, execErr := s.ExecuteApprovedDeployment(ctx, record.ID); execErr != nil {
				// 目标漂移也是 409；只按落库状态判定是否已收敛。
				current, readErr := s.deploys.FindByID(ctx, record.ID)
				if readErr == nil && current.Status == model.DeploymentStatusFailed {
					expired++
				}
				logger.L.Warn("恢复审批部署未完成", zap.String("deployment", record.ID), zap.Error(execErr))
				continue
			}
			recovered++
			logger.L.Info("恢复审批通过的部署执行",
				zap.String("deployment", record.ID),
				zap.String("argocd_app", record.ArgoCDApplicationName),
			)
			continue
		}
		// 批次 3.1：started_at 为空的 pending 是尚未开始执行的受理记录（ArgoCD 未写入），
		// startPolling 会拿 ArgoCD 旧状态误收敛——重建 spec 重新走后台执行链；
		// created_at 超过轮询超时的排队残留直接收敛 failed（防永久占用在途互斥索引）
		if record.Status == model.DeploymentStatusPending && record.StartedAt == nil {
			if time.Since(record.CreatedAt) > s.pollTimeout {
				updated, err := s.expireUnappliedDeployment(ctx, record, false)
				if err != nil {
					return recovered, expired, err
				}
				if updated {
					expired++
				}
				continue
			}
			if sweepMode {
				// 周期扫描不重执行未启动的受理记录：排队中（并发满）与孤儿
				// （执行者已死）形态相同且无跨副本归属信息，保持排队语义，
				// 孤儿由上方超时路径在 pollTimeout 后收敛释放互斥
				continue
			}
			s.goExecuteDeployment(record.ID)
			recovered++
			logger.L.Info("恢复待执行的受理部署",
				zap.String("deployment", record.ID),
				zap.String("argocd_app", record.ArgoCDApplicationName),
			)
			continue
		}
		if record.RollbackSyncUnconfirmed() || record.ArgoApplicationCreateUnconfirmed() {
			checkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			checkErr := s.resumeDeployment(checkCtx, record)
			cancel()
			if checkErr != nil {
				logger.WithCtx(ctx).Warn("回查 ArgoCD 写入结果未完成", zap.String("deployment", record.ID), zap.Error(checkErr))
			}
			continue
		}
		// 回执可能在执行超时后才确认，观察窗口从确认时刻重新起算。
		basis := record.CreatedAt
		if record.AppliedAt != nil {
			basis = *record.AppliedAt
		} else if record.StartedAt != nil {
			basis = *record.StartedAt
		}
		deadline := basis.Add(s.pollTimeout)
		if time.Now().After(deadline) {
			if !deploymentCanTrack(record) && record.StartedAt != nil {
				updated, err := s.expireUnappliedDeployment(ctx, record, true)
				if err != nil {
					return recovered, expired, err
				}
				if updated {
					expired++
				}
			}
			continue
		}
		if trackErr := s.resumeDeployment(ctx, record); trackErr != nil {
			if ctx.Err() != nil {
				return recovered, expired, ctx.Err()
			}
			var appErr *errx.AppError
			if !errors.As(trackErr, &appErr) {
				return recovered, expired, trackErr
			}
			if s.finish(record.ID, model.DeploymentStatusFailed, "恢复部署执行链失败: "+trackErr.Error()) {
				expired++
			}
			continue
		}
		recovered++
		logger.L.Info("恢复在途部署执行链",
			zap.String("deployment", record.ID),
			zap.String("argocd_app", record.ArgoCDApplicationName),
		)
	}
	return recovered, expired, nil
}

func (s *DeploymentService) expireUnappliedDeployment(ctx context.Context, record *model.DeploymentRecord, started bool) (bool, error) {
	now := time.Now()
	reason := "部署长时间未启动，已自动收敛为 failed"
	if started {
		reason = "部署长时间未完成 ArgoCD 写入，已自动收敛为 failed"
	}
	updated, err := s.deploys.ExpireUnappliedWithMessage(ctx, record.ID, started, now.Add(-s.pollTimeout), now, reason)
	if updated {
		record.Status, record.FinishedAt = model.DeploymentStatusFailed, &now
		s.onDeploymentTerminal(record, now)
	}
	return updated, err
}

func (s *DeploymentService) resumeDeployment(ctx context.Context, record *model.DeploymentRecord) error {
	if record.AppliedAt == nil && record.Target == nil && (record.RollbackFrom != nil || record.GitOpsImage != "") {
		// 旧回滚没有发送记录，不能推断尚未同步；仅恢复跟踪。
		return s.EnsurePolling(ctx, record.ID)
	}
	approved := false
	if s.approvals != nil {
		approval, err := s.approvals.FindByDeploymentID(ctx, record.ID)
		if err != nil && !errors.Is(err, model.ErrApprovalNotFound) {
			return err
		}
		if approval != nil {
			if approval.Status != model.ApprovalStatusApproved {
				return errx.Conflict("部署审批未通过，不能恢复执行")
			}
			approved = true
		}
	}
	return s.applyAndTrack(ctx, record.ID, approved)
}

func (s *DeploymentService) observeDeployment(ctx context.Context, record *model.DeploymentRecord) (string, error) {
	binding, err := s.envBinding(ctx, record.Application, record.EnvironmentID)
	if err != nil {
		return "", err
	}
	target, err := deploymentObservationTarget(record, binding)
	if err != nil {
		return "", err
	}
	live, source, err := readDeploymentApplication(ctx, s.argo(record.Environment), record, target)
	if err != nil {
		return "", err
	}
	return observedDeploymentStatus(ctx, record, live, source)
}

var errTrackedRollbackPending = errors.New("未读到本次回滚同步的终态")

func observedDeploymentStatus(ctx context.Context, record *model.DeploymentRecord, live, source map[string]any) (string, error) {
	if record.RollbackSyncSentAt != nil {
		phase, matched := argocd.ApplicationSyncRequestPhase(live, "rollback:"+record.ID)
		if !matched {
			return "", errTrackedRollbackPending
		}
		switch phase {
		case "Failed", "Error":
			return model.DeploymentStatusFailed, nil
		case "Succeeded":
			if takeoverArgoOperationActive(live) {
				return "", errTrackedRollbackPending
			}
		default:
			return "", errTrackedRollbackPending
		}
	}
	status := argocd.StatusFromApplication(live)
	terminal := argocd.IsTerminalArgoStatus(status.Health, status.Sync)
	if terminal == "" {
		return "", nil
	}
	if record.GitOpsImage != "" {
		matched, err := matchesDeploymentImage(ctx, record, status, record.Environment)
		if !matched || err != nil {
			return "", err
		}
		return terminal, nil
	}
	// ArgoCD may still report the previous workload's health after accepting the new spec.
	if record.ImageTag == "" {
		return "", nil
	}
	paramTag := helmSourceParameter(source, "image.tag")
	pureGitOps := record.Target != nil && record.Target.ValuesPath != ""
	if pureGitOps {
		// S5 纯 GitOps：标准态无 image.tag 参数（兼容滚动升级前在途记录保留同 tag 参数）；
		// 若存在指向其他版本的残留覆盖参数则不得误判收敛
		if paramTag != "" && paramTag != record.ImageTag {
			return "", nil
		}
	} else if paramTag != record.ImageTag {
		return "", nil
	}
	repo := helmSourceParameter(source, "image.repository")
	for _, image := range status.Images {
		tagged, _, _ := strings.Cut(image, "@")
		if strings.HasSuffix(tagged, ":"+record.ImageTag) && (repo == "" || imageRepository(tagged) == repo) {
			return terminal, nil
		}
	}
	// S9：部分 ArgoCD 实例/版本在 status.summary.images 中不填充镜像列表（空 slice）；
	// 仅在 summary.images 为空时直查目标集群 Deployment 的实时容器镜像与 rollout 就绪态，
	// 非空且指向旧镜像的 summary 依然权威，绝不掩盖旧版本。
	if len(status.Images) == 0 && record.Environment != nil && record.Environment.K8sKubeconfig != "" && record.Application != nil {
		if ns := deploymentNamespace(record, record.Application); ns != "" {
			matched, err := k8s.DeploymentHasImageTag(
				ctx,
				[]byte(record.Environment.K8sKubeconfig),
				ns,
				record.Application.Name,
				repo,
				record.ImageTag,
				status.Health == model.ArgoHealthHealthy && status.Sync == model.ArgoSyncSynced,
			)
			if err != nil {
				return "", err
			}
			if matched {
				return terminal, nil
			}
		}
	}
	return "", nil
}

// observedDeploymentFailureReason 按观测到的终态失败派生失败原因（成功不写原因）
func observedDeploymentFailureReason(record *model.DeploymentRecord, terminal string) string {
	if terminal != model.DeploymentStatusFailed {
		return ""
	}
	if record.RollbackSyncSentAt != nil {
		return "回滚同步失败（ArgoCD 同步阶段报告 Failed/Error）"
	}
	return "ArgoCD 报告应用健康状态为 Degraded"
}

func (s *DeploymentService) recordDeploymentObservation(ctx context.Context, record *model.DeploymentRecord, terminal string, errorMessage string) (bool, error) {
	if terminal == "" {
		if record.Status != model.DeploymentStatusPending {
			return false, nil
		}
		updated, err := s.deploys.UpdateObservedStatus(ctx, record.ID, model.DeploymentStatusRunning, nil)
		if updated {
			record.Status = model.DeploymentStatusRunning
		}
		return updated, err
	}
	if terminal != model.DeploymentStatusFailed {
		errorMessage = ""
	}
	now := time.Now()
	updated, err := s.deploys.UpdateObservedStatusWithMessage(ctx, record.ID, terminal, &now, errorMessage)
	if updated {
		s.stopPolling(record.ID)
		record.Status, record.FinishedAt = terminal, &now
		record.ErrorMessage = errorMessage
		s.onDeploymentTerminal(record, now)
	}
	return updated, err
}

// ReconcileTimedOutDeployments gives slow rollouts a final observation after the polling window.
func (s *DeploymentService) ReconcileTimedOutDeployments(ctx context.Context) (int64, error) {
	cutoff := time.Now().Add(-s.pollTimeout - 5*time.Minute)
	records, err := s.deploys.ListTrackableOverdue(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	var converged int64
	for i := range records {
		if err := ctx.Err(); err != nil {
			return converged, err
		}
		record := &records[i]
		checked, err := s.deploys.MarkReconcileChecked(ctx, record.ID, record.ReconcileCheckedAt)
		if err != nil {
			return converged, err
		}
		if !checked {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		terminal, readErr := s.observeDeployment(readCtx, record)
		cancel()
		reason := ""
		// 回滚同步终态读不出（ArgoCD 丢 operation / 并发写覆盖）时有限宽限：
		// 超过 pollTimeout+30min 仍无终态即强制收敛 failed，释放 app+env 在途
		// 互斥——否则本循环永久跳过，只剩 FailStaleActiveDeployments 7 天兜底，
		// 期间该应用环境无法发起任何部署
		if errors.Is(readErr, errTrackedRollbackPending) || (record.RollbackSyncSentAt != nil && readErr != nil) {
			if record.StartedAt == nil || time.Since(*record.StartedAt) < s.pollTimeout+30*time.Minute {
				continue
			}
			logger.WithCtx(ctx).Warn("回滚同步终态超宽限窗未读出，强制收敛 failed",
				zap.String("deployment", record.ID))
			readErr = nil
			terminal = model.DeploymentStatusFailed
			reason = "回滚同步终态超宽限窗未读出，已自动收敛为 failed"
		}
		if readErr != nil && !errors.Is(readErr, errDeploymentTargetDrift) && !errors.Is(readErr, argocd.ErrApplicationAbsent) {
			logger.WithCtx(ctx).Warn("超时部署回查暂不可用", zap.String("deployment", record.ID), zap.Error(readErr))
			continue
		}
		if terminal == "" {
			terminal = model.DeploymentStatusFailed
			reason = "部署超时未收敛，对账自动收敛为 failed"
		}
		if reason == "" {
			if errors.Is(readErr, errDeploymentTargetDrift) {
				reason = "部署目标已偏离，超时对账收敛为 failed"
			} else if errors.Is(readErr, argocd.ErrApplicationAbsent) {
				reason = "目标 ArgoCD 应用不存在，超时对账收敛为 failed"
			} else {
				reason = observedDeploymentFailureReason(record, terminal)
			}
		}
		updated, err := s.recordDeploymentObservation(ctx, record, terminal, reason)
		if err != nil {
			return converged, err
		}
		if updated {
			converged++
			logger.WithCtx(ctx).Info("超时部署对账完成", zap.String("deployment", record.ID), zap.String("status", terminal), zap.Error(readErr))
		}
	}
	return converged, nil
}

// FailStaleApprovedDeployments 扫描器兜底：将超过 olderThan 仍停留在 approved 的部署记录
// 收敛为 failed。覆盖无需重启的丢失场景（执行 goroutine panic 漏网、外部误改状态等）；
// 建议由审批超时扫描器随周期调用
func (s *DeploymentService) FailStaleApprovedDeployments(ctx context.Context, olderThan time.Duration) (int64, error) {
	ids, err := s.deploys.ExpireStaleApprovedWithMessage(ctx, time.Now().Add(-olderThan),
		"审批通过后长时间未执行，已自动收敛为 failed")
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		s.publishTerminalEvent(id, model.DeploymentStatusFailed)
	}
	return int64(len(ids)), nil
}

// FailStaleActiveDeployments 在途部署清理（第二步 C）：将超过 olderThan 仍停留在
// pending/running/approved 的部署记录强制收敛为 failed，并经平台事件发送终态通知。
// 释放存量在途记录对 GitOpsImage 轮询匹配字段的依赖——超期未收敛即轮询链路已失效
// （进程多次重启、ArgoCD 应用已删除等），继续悬挂只会永久占用 app+env 在途互斥索引。
// 收敛时重新检查状态、回执和超期基准，不覆盖刚确认的发布；
// 建议由 leader 扫描器随周期调用（阈值经 DEPLOYMENT_STALE_THRESHOLD_DAYS 配置）
func (s *DeploymentService) FailStaleActiveDeployments(ctx context.Context, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		return 0, nil
	}
	now := time.Now()
	cutoff := now.Add(-olderThan)
	records, err := s.deploys.ListStaleActive(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	var converged int64
	for i := range records {
		record := &records[i]
		updated, err := s.deploys.TransitionStaleToFailedWithMessage(ctx, record.ID, record.Status, cutoff, now,
			"部署长时间未收敛，已自动收敛为 failed")
		if err != nil {
			logger.L.Error("在途部署收敛失败",
				zap.String("deployment", record.ID), zap.Error(err))
			continue
		}
		if !updated {
			continue
		}
		converged++
		metrics.ObserveDeploymentDuration(record.StartedAt, now)
		// 终态事件（deployment.failed）：通知转写 → outbox → 钉钉/飞书，与正常终态同链路
		s.publishTerminalEvent(record.ID, model.DeploymentStatusFailed)
		logger.L.Warn("超期在途部署已收敛为 failed",
			zap.String("deployment", record.ID),
			zap.String("status", record.Status),
			zap.String("argocd_app", record.ArgoCDApplicationName),
			zap.Duration("threshold", olderThan),
		)
	}
	return converged, nil
}

// settleRollbackHistory 回滚历史改写（3.1 补偿重构）：仅当回滚记录（RollbackFrom 非空）
// 真实收敛 success 后，才把同应用同环境下晚于回滚目标的成功部署标记为 rollback。
// 回滚失败时历史保持原样——旧版本实际仍在运行，杜绝「失败的历史显示已回滚」。
// 历史改写失败仅告警不回滚部署结果：真实回滚已生效，台账可通过人工修正或
// 重新回滚对齐（幂等 patch）
func (s *DeploymentService) settleRollbackHistory(ctx context.Context, record *model.DeploymentRecord) {
	if record.RollbackFrom == nil || record.Status != model.DeploymentStatusSuccess {
		return
	}
	target, err := s.deploys.FindByID(ctx, *record.RollbackFrom)
	if err != nil {
		logger.L.Warn("回滚历史改写跳过：回滚目标记录不存在",
			zap.String("deployment", record.ID), zap.String("rollback_from", *record.RollbackFrom), zap.Error(err))
		return
	}
	if err := s.deploys.MarkLaterSuccessAsRolledBack(ctx, record.ApplicationID, record.EnvironmentID, target, record.ID); err != nil {
		logger.L.Error("回滚历史改写失败",
			zap.String("deployment", record.ID), zap.String("rollback_from", *record.RollbackFrom), zap.Error(err))
	}
}

func (s *DeploymentService) finish(recordID string, status string, message string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now()
	errorMessage := ""
	if status == model.DeploymentStatusFailed {
		errorMessage = message
	}
	updated, err := s.deploys.UpdateStatusIfActiveWithMessage(ctx, recordID, status, &now, errorMessage)
	if err != nil {
		logger.L.Error("更新部署终态失败", zap.String("deployment", recordID), zap.Error(err))
		return false
	}
	if !updated {
		return false
	}
	// 耗时观测：低频兜底路径多一次主键查询，换取统一覆盖轮询/超时/恢复收敛的耗时分布
	if record, err := s.deploys.FindByID(ctx, recordID); err == nil {
		s.onDeploymentTerminal(record, now)
	} else {
		logger.L.Warn("加载部署终态失败", zap.String("deployment", recordID), zap.Error(err))
	}
	if message != "" {
		logger.L.Warn("部署结束", zap.String("deployment", recordID), zap.String("status", status), zap.String("message", message))
	} else {
		logger.L.Info("部署结束", zap.String("deployment", recordID), zap.String("status", status))
	}
	return true
}

func (s *DeploymentService) onDeploymentTerminal(record *model.DeploymentRecord, finishedAt time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	metrics.ObserveDeploymentDuration(record.StartedAt, finishedAt)
	s.settleRollbackHistory(ctx, record)
	s.publishTerminalEvent(record.ID, record.Status)
	if s.graduator != nil && record.Application != nil && record.Application.Takeover != nil {
		s.tryDeploymentGraduation(ctx, record)
	}
}

func (s *DeploymentService) tryDeploymentGraduation(ctx context.Context, record *model.DeploymentRecord) bool {
	attempt, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	graduated, err := s.graduator.GraduateDeployment(attempt, record)
	if err != nil {
		logger.WithCtx(ctx).Warn("接管应用自动毕业尚未完成", zap.String("deployment", record.ID),
			zap.String("application", record.ApplicationID), zap.Error(err))
		s.publishGraduationBlockedEvent(ctx, record, err)
	}
	return graduated
}

// publishGraduationBlockedEvent 自动毕业失败可见性：按部署记录幂等落一条受阻事件
// （后台补偿重试不重复发），通知/Webhook/SSE 订阅者可见失败原因
func (s *DeploymentService) publishGraduationBlockedEvent(ctx context.Context, record *model.DeploymentRecord, cause error) {
	if s.events == nil {
		return
	}
	payload := model.JSONValue{
		"deployment_id":  record.ID,
		"application_id": record.ApplicationID,
		"environment_id": record.EnvironmentID,
		"image_tag":      record.ImageTag,
		"reason":         cause.Error(),
	}
	if record.Application != nil {
		payload["application_name"] = record.Application.Name
	}
	if err := s.events.PublishDeploymentOnce(ctx, model.TopicTakeoverGraduationBlocked, record.ID, payload); err != nil {
		logger.WithCtx(ctx).Warn("毕业受阻事件发布失败", zap.String("deployment", record.ID), zap.Error(err))
	}
}

func (s *DeploymentService) ReconcilePendingGraduations(ctx context.Context) (int, error) {
	if s.graduator == nil {
		return 0, nil
	}
	records, err := s.deploys.ListPendingGraduations(ctx)
	if err != nil {
		return 0, err
	}
	graduated := 0
	for i := range records {
		if ctx.Err() != nil {
			return graduated, ctx.Err()
		}
		if s.tryDeploymentGraduation(ctx, &records[i]) {
			graduated++
		}
	}
	return graduated, nil
}

// 接管记录使用当前匹配的绑定命名空间，兼容早期误存应用名的记录；
// 普通应用优先读落库值，旧记录（namespace 为空）回退应用名。
func deploymentNamespace(record *model.DeploymentRecord, app *model.Application) string {
	if record != nil && app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered &&
		app.Takeover.EnvironmentID == record.EnvironmentID && app.Takeover.ArgoCDApplication == record.ArgoCDApplicationName && app.Takeover.Namespace != "" {
		return app.Takeover.Namespace
	}
	if record != nil && record.Namespace != "" {
		// 误存应用名的旧记录：毕业把工作负载迁到绑定命名空间后，按毕业绑定解析
		if record.Target == nil && record.Namespace == app.Name && app.GitOps != nil &&
			app.GitOps.EnvironmentID == record.EnvironmentID && app.GitOps.Namespace != "" {
			return app.GitOps.Namespace
		}
		return record.Namespace
	}
	return app.DeploymentNamespace()
}
