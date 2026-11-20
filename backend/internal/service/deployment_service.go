package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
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
	approvalExpire time.Duration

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
	// 见 spec 风险对策）。nil = 不限流（未装配/显式置 0）
	inflight chan struct{}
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
	return &DeploymentService{
		apps:           apps,
		envs:           envs,
		deploys:        deploys,
		approvals:      approvals,
		argo:           argo,
		events:         events,
		pollInterval:   5 * time.Second,
		pollTimeout:    10 * time.Minute,
		approvalExpire: approvalExpire,
		pollers:        poller.NewManager[string]("deployment"),
		statusCache:    newArgoStatusCache(4 * time.Second),
	}
}

func (s *DeploymentService) SetApplicationService(apps *ApplicationService) { s.applicationSvc = apps }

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
	Graduate(ctx context.Context, applicationID string) (*model.Application, error)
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

// SetMaxInflight 装配全局并发执行上限（0 或负数 = 不限流）。
// 仅限启动期（main.go）与测试装配调用：运行期重装配会替换 channel，
// 仍阻塞在旧 channel 上的 acquire 将永久挂起（无迁移机制，见 spec 3.5）
func (s *DeploymentService) SetMaxInflight(n int) {
	if n <= 0 {
		s.inflight = nil
		return
	}
	s.inflight = make(chan struct{}, n)
}

// acquireInflight 获取全局执行槽位：未装配信号量（不限流）时零开销直通。
// 等待上限为调用方的后台链 ctx 预算（pollTimeout+30s），超预算返回 ctx 错误，
// 由 executeDeployment 翻译为「排队超时」的 409 语义
func (s *DeploymentService) acquireInflight(ctx context.Context) error {
	if s.inflight == nil {
		return nil
	}
	select {
	case s.inflight <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseInflight 释放执行槽位：仅在 acquire 成功后的 defer 中调用
func (s *DeploymentService) releaseInflight() {
	if s.inflight == nil {
		return
	}
	<-s.inflight
}

// EnsurePolling 在本副本拉起指定部署的状态轮询（幂等），供 leader 的
// 部署事件订阅调用（deployment.created / deployment.rolled_back）：在途
// 守卫命中时不重启（重启会重置轮询超时窗口与节拍）；事件重试与
// RecoverActiveDeployments 并发到达时重复 Start 亦经替换语义收敛为一个
func (s *DeploymentService) EnsurePolling(ctx context.Context, deploymentID string) error {
	if s.pollers.Running(deploymentID) {
		return nil
	}
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		return err
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		return err
	}
	s.startPolling(record.ID, record.ArgoCDApplicationName, env)
	return nil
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
	if err := s.events.Publish(ctx, topic, model.AggregateDeployment, record.ID, payload); err != nil {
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
	// Force 用户确认接管应用迁移首部署的工作负载差异（40901 确认后重提交）
	Force bool
	// IdempotencyKey DAG 部署节点的创建幂等键（dag:<node_run_id>:<attempt>）：
	// 非空时随记录落库，崩溃窗口后凭键查回原部署，不产生第二条记录
	IdempotencyKey string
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
	Record    *model.DeploymentRecord `json:"record"`
	Argocd    *ArgoCDLiveStatus       `json:"argocd,omitempty"`
	Resources []argocd.ResourceNode   `json:"resources,omitempty"`
	Error     string                  `json:"error,omitempty"`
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
	// 部署并发互斥：同应用同环境只允许一条在途部署（审批流/执行中均算在途）
	if active, err := s.deploys.FindActiveByAppAndEnv(ctx, app.ID, env.ID); err != nil {
		return nil, err
	} else if active != nil {
		return nil, errx.Conflict("该应用在此环境已有进行中的部署（" + active.Status + "），请等待其结束后再发起")
	}

	targetRevision := strings.TrimSpace(in.TargetRevision)
	if targetRevision == "" {
		targetRevision = "main"
	}
	path := strings.TrimSpace(in.Path)
	if path == "" {
		path = fmt.Sprintf("k8s/%s", env.Name)
	}
	if app.GitOps != nil {
		if (in.Path != "" && in.Path != app.GitOps.ChartPath) || (in.TargetRevision != "" && in.TargetRevision != app.GitOps.Revision) {
			return nil, errx.Validation("不能修改已初始化的 GitOps 部署来源")
		}
		targetRevision, path = app.GitOps.Revision, app.GitOps.ChartPath
	}
	argoName := ArgoCDApplicationName(app.Name, env.Name)
	// 毕业迁移保留的既有 ArgoCD 应用名：仅毕业绑定环境生效；新增环境始终标准命名
	if app.GitOps != nil && app.GitOps.ArgoCDApplication != "" && app.GitOps.EnvironmentID == env.ID {
		argoName = app.GitOps.ArgoCDApplication
	}
	namespace := app.DeploymentNamespace()
	if app.Takeover != nil {
		if err := validateTakeoverEnvironment(app, env); err != nil {
			return nil, err
		}
		if !imageTagPattern.MatchString(imageTag) {
			return nil, errx.Validation("镜像 Tag 格式无效")
		}
		if in.Path != "" && in.Path != app.Takeover.ChartPath || in.TargetRevision != "" && in.TargetRevision != app.Takeover.Revision {
			return nil, errx.Validation("不能修改已绑定的部署配置来源")
		}
		targetRevision, path, argoName = app.Takeover.Revision, app.Takeover.ChartPath, app.Takeover.ArgoCDApplication
		namespace = app.Takeover.Namespace
	}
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
		chainSteps := expandApprovalChain(env)
		if len(chainSteps) == 0 && len(env.DefaultApprovers) == 0 {
			return nil, errx.Validation("该环境已开启审批，但未配置审批人（default_approvers 或审批链）")
		}
		record := &model.DeploymentRecord{
			ApplicationID:         app.ID,
			EnvironmentID:         env.ID,
			ImageTag:              imageTag,
			Status:                model.DeploymentStatusPendingApproval,
			Description:           in.Description,
			Operator:              user.Username,
			ArgoCDApplicationName: argoName,
			Namespace:             namespace,
			TargetRevision:        &targetRevision,
			Path:                  &path,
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
				ExpiresAt:    time.Now().Add(s.approvalExpire),
			}
		}, app, env, chainSteps...); err != nil {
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

	spec := argocd.ApplicationSpec{
		Name:                 argoName,
		Project:              env.Name,
		RepoURL:              app.GitRepo,
		TargetRevision:       targetRevision,
		Path:                 path,
		DestinationNamespace: namespace,
		DestinationServer:    env.K8sClusterURL,
		ImageTag:             imageTag,
		Replicas:             app.DefaultReplicas,
	}

	applyApplicationGitOpsSpec(app, &spec)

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
		Namespace:             namespace,
		TargetRevision:        &targetRevision,
		Path:                  &path,
		Force:                 in.Force,
		IdempotencyKey:        idempotencyKeyPtr(in.IdempotencyKey),
	}
	if err := s.deploys.Create(ctx, record); err != nil {
		if repository.IsDuplicateActiveDeployment(err) {
			return nil, errx.Conflict("该应用在此环境已有进行中的部署，请等待其结束后再发起")
		}
		return nil, err
	}
	// 受理即返回（spec 3.1）：镜像拉取 Secret 下发与 ArgoCD 写入转后台补偿链，
	// 失败统一收敛 failed 并推送终态事件，不悬挂占用 app+env 在途互斥索引
	s.goExecuteDeployment(record.ID, app, env, spec)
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
func (s *DeploymentService) goExecuteDeployment(recordID string, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec) {
	ctx, cancel := context.WithTimeout(context.Background(), s.pollTimeout+30*time.Second)
	s.executing.Store(recordID, struct{}{})
	safego.Go("deployment.execute", func() {
		defer cancel()
		defer s.executing.Delete(recordID)
		chainCtx := logger.WithDeploymentID(ctx, recordID)
		if err := s.executeDeployment(chainCtx, recordID, app, env, spec); err != nil {
			s.finish(recordID, model.DeploymentStatusFailed, err.Error())
		}
	})
}

// executeDeployment 受理记录的后台执行：首次启动 CAS（复核 + started_at 条件写，
// 非幂等入口）→ 幂等 apply-and-track 链（applyAndTrack）。
// 业务错误（40901 等）原样收敛；ArgoCD 调用类裸错误包装为 503 语义
func (s *DeploymentService) executeDeployment(ctx context.Context, recordID string, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec) error {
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
	if record.Status != model.DeploymentStatusPending {
		logger.L.Info("部署记录已脱离排队态，放弃执行",
			zap.String("deployment", recordID), zap.String("status", record.Status))
		return nil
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
	return s.applyAndTrack(ctx, record, app, env, spec)
}

// applyAndTrack 幂等 apply-and-track 链（受理执行与重启恢复共用）：
// 镜像拉取 Secret 下发 → ArgoCD 统一写入（EnsureApplication 幂等 upsert，
// 接管迁移首部署干跑校验把关）→ created 事件（按既有平台事件判重，重放链路
// 不重复发布）→ 启动状态轮询（pollers.Start 同 key 替换语义幂等）。
// 恢复重放场景整链可重入：已写入的应用重复 Ensure 无副作用，事件与轮询幂等
func (s *DeploymentService) applyAndTrack(ctx context.Context, record *model.DeploymentRecord, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec) error {
	// 应用绑定镜像凭证时先下发 dockerconfigjson Secret，再以 Helm 参数注入
	// imagePullSecrets（与受理路径原同步语义一致）；未绑定返回空串不注入
	pullSecret, pullErr := s.ensureRegistryPullSecret(ctx, app, env, spec.DestinationNamespace)
	if pullErr != nil {
		return pullErr
	}
	spec.ImagePullSecret = pullSecret

	client := s.argo(env)
	deployErr := s.EnsureApplicationSafe(ctx, client, app, env, spec, record.Force)
	if deployErr != nil {
		var appErr *errx.AppError
		if errors.As(deployErr, &appErr) {
			// 接管迁移首部署的工作负载差异（40901）在后台链中不落差异详情：
			// 收敛文案直接给出「勾选强制执行后重新发起」的重发指引
			if appErr.Code == 40901 {
				return errx.Conflict("接管应用迁移首次部署会变更工作负载，请勾选强制执行后重新发起")
			}
			return deployErr
		}
		return errx.ServiceUnavailableDetail("ArgoCD 调用失败: ", deployErr)
	}
	// created 事件保持既有时机：ArgoCD 写入成功后发布（不提前到受理时）；
	// Git 双写 best-effort（失败不回滚部署，ArgoCD 参数仍是事实来源）
	s.commitImageTagGit(ctx, app, record.ID, spec.ImageTag, record.Operator)
	created, err := s.deploys.FindByID(ctx, record.ID)
	if err != nil {
		return err
	}
	if !s.deploymentEventPublished(ctx, record.ID, model.TopicDeploymentCreated) {
		s.publishDeploymentEvent(ctx, model.TopicDeploymentCreated, created, app, env)
	}
	s.startPolling(record.ID, spec.Name, env)
	return nil
}

// deploymentEventPublished created 事件判重（恢复重放链路的事件幂等约束）：
// 查询既有平台事件，已发布过则跳过，杜绝恢复重放重复发 created。
// 事件仓库未装配时视为已发布（publishDeploymentEvent 本身空转）；
// 判重查询失败按未发布处理（重复发布由订阅侧幂等兜底，丢失发布危害更大）
func (s *DeploymentService) deploymentEventPublished(ctx context.Context, recordID string, topic string) bool {
	if s.events == nil {
		return true
	}
	count, err := s.events.CountByAggregate(ctx, topic, model.AggregateDeployment, recordID)
	if err != nil {
		logger.L.Warn("部署事件判重查询失败，按未发布处理",
			zap.String("deployment", recordID), zap.String("topic", topic), zap.Error(err))
		return false
	}
	return count > 0
}

func (s *DeploymentService) SyncDeployment(ctx context.Context, id string, user middleware.CurrentUser) (*model.DeploymentRecord, error) {
	record, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	// 状态机准入：仅可转移到 running 的记录允许手动同步——pending/running 为执行中，
	// approved 为审批已通过待执行。rejected / pending_approval 无执行授权（转移表不可达），
	// 手动同步会绕过审批流直接触发 ArgoCD；success/failed/rollback 为终态，
	// 同步无意义且会覆盖终态语义；未知状态默认拒绝
	if !model.CanTransition(model.DeploymentStatus(record.Status), model.DeploymentStatusRunning) {
		return nil, errx.Conflict("部署记录当前状态为 " + record.Status + "，不允许手动同步")
	}
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在，无法同步")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.ServiceUnavailable("环境已删除，无法同步")
		}
		return nil, err
	}
	if err := s.authorize(ctx, env, user); err != nil {
		return nil, err
	}
	if err := validateTakeoverDeployment(app, env, record); err != nil {
		return nil, err
	}
	// 审批通过的记录经手动同步入口触发执行（状态机准入在 Execute 内）
	if record.Status == model.DeploymentStatusApproved {
		return s.ExecuteApprovedDeployment(ctx, record.ID)
	}
	client := s.argo(env)
	if err := client.SyncApplication(ctx, record.ArgoCDApplicationName); err != nil {
		return nil, errx.ServiceUnavailableDetail("ArgoCD 同步失败: ", err)
	}
	if err := s.deploys.UpdateStatus(ctx, record.ID, model.DeploymentStatusRunning, nil); err != nil {
		return nil, err
	}
	record.Status = model.DeploymentStatusRunning
	// 多副本非 leader 副本 startPolling 被 gate 拦截，轮询由 leader 消费部署
	// 事件拉起（D8）：手动同步成功发起 ArgoCD 写入后与受理路径同构发布 created
	// 事件，记录不悬挂；失败路径不发布（与受理路径语义一致）
	s.publishDeploymentEvent(ctx, model.TopicDeploymentCreated, record, app, env)
	s.startPolling(record.ID, record.ArgoCDApplicationName, env)
	return record, nil
}

type RollbackInput struct {
	Reason string
}

// CancelDeployment 取消在途部署（pending_approval → rejected / approved → failed），
// 立即释放 app+env 在途互斥，不再等 48h 审批超时扫描兜底；
// 审批单本身不删，由既有孤儿清理兜底，取消动作经审计中间件落审计日志。
// approved → failed 走 TransitionToFailed 落 finished_at + metrics（终态耗时统计依据），
// 与 failApprovalExecution 同等处理；rejected 与既有审批拒绝路径一致不落 finished_at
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
		if err := s.deploys.TransitionStatus(ctx, id, []string{model.DeploymentStatusPendingApproval}, model.DeploymentStatusRejected); err != nil {
			return nil, err
		}
	case model.DeploymentStatusApproved:
		if err := s.deploys.TransitionToFailed(ctx, id, []string{model.DeploymentStatusApproved}, time.Now()); err != nil {
			return nil, err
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
	if user.Role == model.RoleAdmin || user.Role == model.RoleOps {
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

// RollbackDeployment 将某个历史部署回滚到其镜像版本（与部署主路径一致的「先落库、失败补偿」顺序）：
// 1. 校验被回滚记录非在途；2. 事务内创建新 pending 回滚记录（占用在途互斥索引）
// 并将其后成功部署标记为 rollback；3. 更新 ArgoCD Application 的 helm 参数回目标镜像版本并触发同步
// （ArgoCD 在 auto-sync 开启时禁止原生 rollback API，因此以 spec 更新方式实现回滚，
//
//	与 selfHeal 兼容，避免同步后又被拉回新版本）；
//
// 4. ArgoCD 调用失败时回滚记录补偿收敛为 failed 并通知；成功则进入异步轮询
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
	if err := validateTakeoverDeployment(app, env, target); err != nil {
		return nil, err
	}

	path := ""
	if target.Path != nil {
		path = strings.TrimSpace(*target.Path)
	}
	if path == "" {
		path = fmt.Sprintf("k8s/%s", env.Name) // 仅极老记录（path 列引入前）兜底
	}
	targetRevision := "main"
	if target.TargetRevision != nil && strings.TrimSpace(*target.TargetRevision) != "" {
		targetRevision = strings.TrimSpace(*target.TargetRevision)
	}

	if app.Takeover != nil {
		if err := validateTakeoverEnvironment(app, env); err != nil {
			return nil, err
		}
		if target.ArgoCDApplicationName != app.Takeover.ArgoCDApplication {
			return nil, errx.Conflict("回滚目标与当前应用绑定不一致")
		}
		targetRevision, path = app.Takeover.Revision, app.Takeover.ChartPath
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
			ArgoCDApplicationName: target.ArgoCDApplicationName,
			Namespace:             deploymentNamespace(target, app),
			RollbackFrom:          &target.ID,
			TargetRevision:        &targetRevision,
			Path:                  &path,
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
				ExpiresAt:    now.Add(s.approvalExpire),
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

	// 第一步：事务内先落库——创建 pending 回滚记录（占用 app+env 在途互斥索引，冲突 409）
	// 并将其后的成功部署标记为 rollback。与部署主路径同为「先落库后调外部系统」：
	// ArgoCD 调用失败时记录已存在，走补偿收敛；旧顺序（先调 ArgoCD 后写库）下
	// 后续 Create 失败会造成「生产已回滚但平台无记录」的台账分裂
	now := time.Now()
	record := &model.DeploymentRecord{
		ApplicationID:         target.ApplicationID,
		EnvironmentID:         target.EnvironmentID,
		ImageTag:              target.ImageTag,
		Status:                model.DeploymentStatusPending,
		Description:           reason,
		Operator:              user.Username,
		StartedAt:             &now,
		ArgoCDApplicationName: target.ArgoCDApplicationName,
		Namespace:             deploymentNamespace(target, app),
		RollbackFrom:          &target.ID,
		TargetRevision:        &targetRevision,
		Path:                  &path,
	}
	if err := s.deploys.CreateRollbackTx(ctx, record); err != nil {
		if repository.IsDuplicateActiveDeployment(err) {
			return nil, errx.Conflict("该应用在此环境已有进行中的部署，不能回滚")
		}
		return nil, err
	}

	// 第二步：调 ArgoCD patch+sync（仅 patch 镜像参数，保留 live spec 其余参数，
	// 详见 patchOrEnsureApplication；应用不存在或缺少 Helm source 时回退完整创建）
	client := s.argo(env)
	spec := argocd.ApplicationSpec{
		Name:                 target.ArgoCDApplicationName,
		Project:              env.Name,
		RepoURL:              app.GitRepo,
		TargetRevision:       targetRevision,
		Path:                 path,
		DestinationNamespace: deploymentNamespace(record, app),
		DestinationServer:    env.K8sClusterURL,
		ImageTag:             target.ImageTag,
		Replicas:             app.DefaultReplicas,
	}
	applyApplicationGitOpsSpec(app, &spec)
	pullSecret, pullErr := s.ensureRegistryPullSecret(ctx, app, env, deploymentNamespace(record, app))
	if pullErr != nil {
		s.finish(record.ID, model.DeploymentStatusFailed, pullErr.Error())
		return nil, pullErr
	}
	spec.ImagePullSecret = pullSecret
	var rollbackErr error
	if app.Takeover != nil {
		rollbackErr = s.EnsureApplicationSafe(ctx, client, app, env, spec, false)
	} else {
		rollbackErr = s.patchOrEnsureApplication(ctx, client, spec, "ArgoCD 回滚失败: ")
	}
	if err := rollbackErr; err != nil {
		// 补偿收敛：记录置 failed（终态时间 + 事件通知），不悬挂占用互斥索引
		s.finish(record.ID, model.DeploymentStatusFailed, err.Error())
		return nil, err
	}
	if app.Takeover == nil {
		if err := client.SyncApplication(ctx, target.ArgoCDApplicationName); err != nil {
			s.finish(record.ID, model.DeploymentStatusFailed, "ArgoCD 同步失败: "+err.Error())
			return nil, errx.ServiceUnavailableDetail("ArgoCD 同步失败: ", err)
		}

	}

	// 第三步：回滚指令已送达 ArgoCD，进入现有异步轮询收敛终态
	s.commitImageTagGit(ctx, app, record.ID, spec.ImageTag, user.Username)
	s.publishDeploymentEvent(ctx, model.TopicDeploymentRolledBack, record, app, env)
	s.startPolling(record.ID, record.ArgoCDApplicationName, env)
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

// HandleArgoCDStatusChange 处理 ArgoCD Webhook 推送的应用状态变化：
// 找到该 ArgoCD 应用最新的 pending/running 部署记录并更新状态；
// 若达到终态则取消对应的异步轮询。返回是否处理了记录。
func (s *DeploymentService) HandleArgoCDStatusChange(ctx context.Context, appName string, health string, sync string) (*model.DeploymentRecord, bool, error) {
	record, err := s.deploys.FindLatestActiveByArgoName(ctx, appName)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	// 排队中的受理记录（pending 且 started_at 为空）不消费 Webhook：等待执行
	// 槽位的窗口内 ArgoCD 侧状态属同应用外部 sync，不代表本次部署——旧终态
	// 会把排队记录误收敛，非终态会把 started_at 仍为空的记录误推 running；
	// 等执行链真正写入 ArgoCD（started_at 落库）后再收敛
	if record.Status == model.DeploymentStatusPending && record.StartedAt == nil {
		return nil, false, nil
	}
	// 仅存量在途接管记录带 GitOpsImage（values patch 时代的部署），
	// 统一后的新部署与普通应用一致：Synced 即到达目标镜像
	if record.GitOpsImage != "" {
		env, e := s.envs.FindByID(ctx, record.EnvironmentID)
		if e != nil {
			return nil, false, e
		}
		liveStatus, e := s.argo(env).GetApplicationStatus(ctx, appName)
		if e != nil {
			return nil, false, e
		}
		matched, e := matchesDeploymentImage(ctx, record, liveStatus, env)
		if e != nil {
			return nil, false, e
		}
		if !matched {
			return record, false, nil
		}
		health, sync = liveStatus.Health, liveStatus.Sync
	}
	if status := argocd.IsTerminalArgoStatus(health, sync); status != "" {
		// 3.4: started_at 已写、ArgoCD 镜像参数未写完成的窗口内，外部 sync 的旧
		// Healthy/Synced 不得直接收敛 success，旧镜像上的 Degraded 也不得归因尚未
		// 落地的目标部署（与轮询/reconciler 同口径：Degraded 仅在目标镜像到达后
		// 判失败）——终态收敛前统一比对目标镜像；未到达（或校验失败）保持 running，
		// 由轮询/pollTimeout reconciler 兜底收敛
		//（带 GitOpsImage 的存量记录已在上方按 live 镜像校验）
		if record.GitOpsImage == "" {
			env, e := s.envs.FindByID(ctx, record.EnvironmentID)
			if e != nil {
				return nil, false, e
			}
			matched, e := s.recordReachedTargetImage(ctx, record, env, appName, nil)
			if e != nil {
				return nil, false, e
			}
			if !matched {
				return record, false, nil
			}
		}
		now := time.Now()
		updated, err := s.deploys.UpdateStatusIfActive(ctx, record.ID, status, &now)
		if err != nil {
			return nil, false, err
		}
		if updated {
			metrics.ObserveDeploymentDuration(record.StartedAt, now)
			s.stopPolling(record.ID)
			// Webhook 收敛终态与轮询同权：回滚记录收敛 success 后同样改写历史（3.1）
			record.Status = status
			s.settleRollbackHistory(ctx, record)
			logger.L.Info("Webhook 推送部署终态",
				zap.String("deployment", record.ID),
				zap.String("argocd_app", appName),
				zap.String("status", status),
			)
		}
		return record, updated, nil
	}
	// 非终态：pending → running
	if record.Status == model.DeploymentStatusPending {
		if _, err := s.deploys.UpdateStatusIfActive(ctx, record.ID, model.DeploymentStatusRunning, nil); err != nil {
			return nil, false, err
		}
	}
	return record, true, nil
}

// FindDeploymentRecord 按 ID 只读加载部署记录（含应用/环境关联），
// 供 DAG 部署节点轮询部署状态；记录不存在返回 model.ErrDeploymentNotFound
func (s *DeploymentService) FindDeploymentRecord(ctx context.Context, id string) (*model.DeploymentRecord, error) {
	return s.deploys.FindByID(ctx, id)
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
	result := &DeploymentStatusResult{Record: record}
	if record.ArgoCDApplicationName == "" {
		return result, nil
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		result.Error = "环境不存在或已删除，无法获取实时状态"
		return result, nil
	}
	client := s.argo(env)
	// 外部双调经短 TTL 缓存（spec 3.2）：key 含 envID，跨环境同名 argoName 不串
	snap, err := s.statusCache.get(env.ID+"|"+record.ArgoCDApplicationName, func() (*argoStatusSnapshot, error) {
		live, err := client.GetApplicationStatus(ctx, record.ArgoCDApplicationName)
		if err != nil {
			return nil, err
		}
		snap := &argoStatusSnapshot{live: &ArgoCDLiveStatus{Health: live.Health, Sync: live.Sync}}
		// 资源树失败与现状一致：忽略不阻断，resources 留零值
		if resources, err := client.GetResourceTree(ctx, record.ArgoCDApplicationName); err == nil {
			snap.resources = resources
		}
		return snap, nil
	})
	if err != nil {
		result.Error = "获取 ArgoCD 状态失败: " + err.Error()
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

// LoadNotificationResources 加载部署当前运行环境的 K8s 工作负载树（Deployment → Pod → Container）
func (s *DeploymentService) LoadWorkloadTree(ctx context.Context, deploymentID string) (any, error) {
	return s.withEnvKubeconfig(ctx, deploymentID, func(kubeconfig []byte, namespace string) (any, error) {
		return k8s.WorkloadTree(ctx, kubeconfig, namespace)
	})
}

// LoadPodEvents 加载部署环境命名空间内的 Pod 事件（可按 Pod 过滤）
func (s *DeploymentService) LoadPodEvents(ctx context.Context, deploymentID string, podName string) (any, error) {
	return s.withEnvKubeconfig(ctx, deploymentID, func(kubeconfig []byte, namespace string) (any, error) {
		return k8s.ListPodEvents(ctx, kubeconfig, namespace, podName)
	})
}

// LoadPodLog 读取指定 Pod 容器日志（tailLines 行）
func (s *DeploymentService) LoadPodLog(ctx context.Context, deploymentID string, podName string, container string, tailLines int64) (string, error) {
	result, err := s.withEnvKubeconfig(ctx, deploymentID, func(kubeconfig []byte, namespace string) (any, error) {
		return k8s.GetPodLog(ctx, kubeconfig, namespace, podName, container, tailLines)
	})
	if err != nil {
		return "", err
	}
	text, _ := result.(string)
	return text, nil
}

// withEnvKubeconfig 加载部署记录与其环境的解密 kubeconfig，namespace 读记录落库值（旧记录回退应用名）
func (s *DeploymentService) withEnvKubeconfig(ctx context.Context, deploymentID string, fn func(kubeconfig []byte, namespace string) (any, error)) (any, error) {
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
	return fn([]byte(env.K8sKubeconfig), deploymentNamespace(record, app))
}

// patchOrEnsureApplication 回滚/审批执行的目标应用写入策略：
// 应用已存在时仅 patch image.tag 单个 Helm 参数，其余参数（replicaCount、资源限制等）
// 保持 ArgoCD live spec——副本可能已被实时扩容，全量重建 spec（EnsureApplication）
// 会把它们拉回 app.DefaultReplicas，容量敏感场景等于二次故障；
// 应用不存在（首次部署/被外部删除）或缺少 Helm source（非本平台创建的应用）时
// 回退完整创建，保持旧全量行为。errMsg 为 503 响应前缀（回滚/执行文案不同）
func (s *DeploymentService) patchOrEnsureApplication(ctx context.Context, client *argocd.Client, spec argocd.ApplicationSpec, errMsg string) error {
	exists, err := client.HasApplication(ctx, spec.Name, spec.Project)
	if err != nil {
		return errx.ServiceUnavailableDetail(errMsg, err)
	}
	if exists {
		// 单次读改写同时收敛 image.tag 与镜像拉取凭证参数：
		// 绑定→注入，解绑→参数删除（value 空串走删除分支）
		if perr := client.SetHelmParameters(ctx, spec.Name, map[string]string{
			"image.tag":                    spec.ImageTag,
			argocd.ImagePullSecretParamKey: spec.ImagePullSecret,
		}); perr == nil {
			return nil
		} else if !errors.Is(perr, argocd.ErrMissingHelmSource) {
			return errx.ServiceUnavailableDetail(errMsg, perr)
		}
	}
	if err := client.EnsureApplication(ctx, spec); err != nil {
		return errx.ServiceUnavailableDetail(errMsg, err)
	}
	return nil
}

// commitImageTagGit 镜像变更 Git 双写（D1 一期）：ArgoCD 镜像参数写入成功后，
// 把新 tag 提交到 values 文件（Git 期望与 live spec 对齐，按 Git 重建即得当前
// 版本）。best-effort：Git 提交失败不回滚部署——ArgoCD 参数仍是事实来源
// （patch 优先，双写为对账），仅告警日志提示 values 落后于 live
func (s *DeploymentService) commitImageTagGit(ctx context.Context, app *model.Application, recordID, imageTag, operator string) {
	if s.applicationSvc == nil || app == nil || imageTag == "" {
		return
	}
	committed, err := s.applicationSvc.CommitImageTag(ctx, app.ID, imageTag, operator, recordID)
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
	switch user.Role {
	case model.RoleAdmin, model.RoleOps:
		return nil
	case model.RoleDeveloper:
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
	allowed, err := s.perms.HasPermission(ctx, user.ID, user.Role, perm)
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
	if !env.IsProduction || user.Role == model.RoleAdmin || user.Role == model.RoleOps {
		return nil
	}
	if user.Role == model.RoleDeveloper {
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
	// 状态机准入：仅 approved 可转移到 pending 进入执行（其余状态经审批执行入口均不合法）
	if !model.CanTransition(model.DeploymentStatus(record.Status), model.DeploymentStatusPending) {
		return nil, errx.Conflict("部署记录当前状态为 " + record.Status + "，无法执行")
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			s.failApprovalExecution(ctx, record.ID, "环境已删除，无法执行部署")
			return nil, errx.ServiceUnavailable("环境已删除，无法执行部署")
		}
		return nil, err
	}
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if err != nil {
		s.failApprovalExecution(ctx, record.ID, "应用已删除，无法执行部署")
		return nil, errx.ServiceUnavailable("应用已删除，无法执行部署")
	}
	if err := validateTakeoverDeployment(app, env, record); err != nil {
		s.failApprovalExecution(ctx, record.ID, err.Error())
		return nil, err
	}

	targetRevision := "main"
	if record.TargetRevision != nil && strings.TrimSpace(*record.TargetRevision) != "" {
		targetRevision = strings.TrimSpace(*record.TargetRevision)
	}
	path := ""
	if record.Path != nil {
		path = strings.TrimSpace(*record.Path)
	}
	if path == "" {
		path = fmt.Sprintf("k8s/%s", env.Name) // 仅极老记录（path 列引入前）兜底
	}

	client := s.argo(env)
	spec := argocd.ApplicationSpec{
		Name:                 record.ArgoCDApplicationName,
		Project:              env.Name,
		RepoURL:              app.GitRepo,
		TargetRevision:       targetRevision,
		Path:                 path,
		DestinationNamespace: deploymentNamespace(record, app),
		DestinationServer:    env.K8sClusterURL,
		ImageTag:             record.ImageTag,
		Replicas:             app.DefaultReplicas,
	}
	applyApplicationGitOpsSpec(app, &spec)
	pullSecret, pullErr := s.ensureRegistryPullSecret(ctx, app, env, deploymentNamespace(record, app))
	if pullErr != nil {
		s.failApprovalExecution(ctx, record.ID, pullErr.Error())
		return nil, pullErr
	}
	spec.ImagePullSecret = pullSecret

	// 3.3：先落库后调外部——approved→pending 单条 CAS（兼执行互斥：并发重复执行
	// 仅一个命中；0 行说明记录已被取消或已执行，绝不能再触碰集群），同时写 started_at
	now := time.Now()
	accepted, err := s.deploys.TransitionApprovedToPending(ctx, record.ID, now)
	if err != nil {
		return nil, err
	}
	if !accepted {
		return nil, errx.Conflict("部署记录已不在审批通过状态（可能已取消或已执行），放弃本次执行")
	}

	// 仅 patch 镜像参数：保留 live spec 的副本数等参数（详见 patchOrEnsureApplication），
	// 应用不存在或缺少 Helm source 时方法内部回退完整创建
	var executeErr error
	if app.Takeover != nil {
		executeErr = s.EnsureApplicationSafe(ctx, client, app, env, spec, record.Force)
	} else {
		executeErr = s.patchOrEnsureApplication(ctx, client, spec, "ArgoCD 调用失败: ")
	}
	if err := executeErr; err != nil {
		// 记录已转 pending：失败收敛 pending→failed（failApprovalExecution 兼容双来源状态）
		s.failApprovalExecution(ctx, record.ID, err.Error())
		return nil, err
	}

	// 外部系统已受理：与受理路径同构发布 created 事件并由 leader 拉起轮询
	// （多副本非 leader 副本 startPolling 被 gate 拦截）
	s.commitImageTagGit(ctx, app, record.ID, spec.ImageTag, record.Operator)
	executed, err := s.deploys.FindByID(ctx, record.ID)
	if err != nil {
		return nil, err
	}
	s.publishDeploymentEvent(ctx, model.TopicDeploymentCreated, executed, app, env)
	s.startPolling(record.ID, record.ArgoCDApplicationName, env)
	logger.L.Info("审批通过的部署已执行",
		zap.String("deployment", record.ID),
		zap.String("image_tag", record.ImageTag),
	)
	return executed, nil
}

func (s *DeploymentService) failApprovalExecution(ctx context.Context, recordID string, message string) {
	now := time.Now()
	// 3.3：执行失败可能发生在 approved（受理前置校验）或 pending（先落库后调外部，
	// ArgoCD 调用失败时记录已转 pending），双来源状态一并接受
	if err := s.deploys.TransitionToFailed(ctx, recordID,
		[]string{model.DeploymentStatusApproved, model.DeploymentStatusPending}, now); err != nil {
		logger.L.Error("标记审批部署失败时出错", zap.String("deployment", recordID), zap.Error(err))
		return
	}
	logger.L.Warn("审批通过的部署执行失败", zap.String("deployment", recordID), zap.String("message", message))
	s.publishTerminalEvent(recordID, model.DeploymentStatusFailed)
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

// startPolling 启动异步轮询；同一记录重复启动时会先取消旧轮询。
// Webhook 先行收到终态时通过 stopPolling 取消轮询；若 60s 内 Webhook 未回调，轮询照常兜底。
// gate（D8）：多副本非 leader 副本不本地拉起（leader 经部署事件 EnsurePolling），
// 拦截先于 ArgoCD client 构造
func (s *DeploymentService) startPolling(recordID string, argoName string, env *model.Environment) {
	if s.pollingGate != nil && !s.pollingGate() {
		return
	}
	client := s.argo(env)
	s.pollers.Start(recordID, s.pollTimeout, func(ctx context.Context) error {
		// deployment_id 透传至异步轮询：轮询内全部日志可按部署记录维度检索
		ctx = logger.WithDeploymentID(ctx, recordID)
		ticker := time.NewTicker(s.pollInterval)
		defer ticker.Stop()
		current := model.DeploymentStatusPending
		for {
			select {
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					s.finish(recordID, model.DeploymentStatusFailed, "部署超时（10 分钟内未达到 Healthy/Synced）")
				}
				return nil
			case <-ticker.C:
				status, err := client.GetApplicationStatus(ctx, argoName)
				if err != nil {
					logger.WithCtx(ctx).Warn("轮询 ArgoCD 状态失败", zap.Error(err))
					continue
				}
				record, recordErr := s.deploys.FindByID(ctx, recordID)
				if recordErr != nil {
					continue
				}
				// 目标镜像校验唯一口径（与 Webhook 3.4 / reconciler 3.5 共用
				// recordReachedTargetImage）：统一链路记录须 image.tag 参数命中
				// 且 live 镜像列表（summary.images）含目标 tag——参数是平台自写的
				// spec，命不中即旧镜像 Healthy/Degraded 均与本次部署无关（旧镜像
				// Healthy 不得收敛 success、Degraded 不得归因本次部署）；保持
				// running 继续等待，仅目标镜像落地后才按健康/同步状态判终态
				matched, matchErr := s.recordReachedTargetImage(ctx, record, env, argoName, status)
				if matchErr != nil {
					logger.WithCtx(ctx).Warn("轮询目标镜像校验失败，暂缓终态判定", zap.Error(matchErr))
				}
				if matchErr != nil || !matched {
					if current != model.DeploymentStatusRunning {
						current = model.DeploymentStatusRunning
						if _, err := s.deploys.UpdateStatusIfActive(ctx, recordID, current, nil); err != nil {
							logger.WithCtx(ctx).Warn("更新部署状态失败", zap.Error(err))
						}
					}
					continue
				}
				// 终态判定唯一权威：model.IsTerminal（与 Webhook 共用）
				switch {
				case status.Health == model.ArgoHealthDegraded:
					s.finish(recordID, model.DeploymentStatusFailed, "应用处于 Degraded 状态")
					return nil
				case model.IsTerminal(status.Health, status.Sync):
					s.finish(recordID, model.DeploymentStatusSuccess, "")
					return nil
				default:
					if current != model.DeploymentStatusRunning {
						current = model.DeploymentStatusRunning
						if _, err := s.deploys.UpdateStatusIfActive(ctx, recordID, current, nil); err != nil {
							logger.WithCtx(ctx).Warn("更新部署状态失败", zap.Error(err))
						}
					}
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

// RecoverActiveDeployments 进程重启后的在途部署恢复（reconciler）：
// 轮询 goroutine 存活于进程内存，重启即丢失；不恢复则 pending/running 记录永久悬挂。
//   - created_at 距今超过轮询超时：按超时收敛为 failed（收敛写入经 UpdateStatusIfActive/
//     TransitionToFailed 的状态机校验，防并发覆盖与非法转移）
//   - 其余：重建 spec 经幂等 apply-and-track 链恢复（pending_approval 属审批流，
//     不在本方法范围）——覆盖 started_at 已写、ArgoCD 未写入的写入前中断窗口
//     （仅重挂轮询拿旧镜像状态永远收敛不到目标），已写入/已跟踪记录重放无副作用
//   - approved（审批已通过、执行 goroutine 尚未运行/运行中被 kill）：重新执行
//     （EnsureApplication 幂等，重复调用安全）；超过 ApprovedExecuteTimeout 则收敛 failed，
//     防止该记录永久占用 app+env 在途部署互斥索引
//
// RecoverActiveDeployments 启动恢复：进程重启后在途部署全量重入（含本实例
// 正在启动执行的记录——启动恢复早于任何受理，无本地跳过的必要）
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

// RejectOrphanDAGDeployments 清理器兜底（发现 44）：DAG 部署节点创建的
// pending_approval 记录所属运行已终态时，审批结果无人消费，记录悬挂占用
// app+env 在途互斥（新部署全部 409，未配审批超时的环境此前永久锁死），
// 批量拒绝释放。返回拒绝的记录数
func (s *DeploymentService) RejectOrphanDAGDeployments(ctx context.Context) (int64, error) {
	return s.deploys.RejectDAGDeploymentsOfTerminalRuns(ctx, time.Now())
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
		env, envErr := s.envs.FindByID(ctx, record.EnvironmentID)
		if envErr != nil {
			s.finish(record.ID, model.DeploymentStatusFailed, "环境已不存在，无法继续跟踪部署")
			expired++
			continue
		}
		// 审批已通过但执行丢失：updated_at 为审批通过时刻（ApproveTx 写入）
		if record.Status == model.DeploymentStatusApproved {
			if time.Since(record.UpdatedAt) > ApprovedExecuteTimeout {
				s.failApprovalExecution(ctx, record.ID, "审批通过后长时间未执行（超过 "+
					ApprovedExecuteTimeout.String()+"），已自动收敛为 failed")
				expired++
				continue
			}
			// 重新执行：与审批通过路径共用同一幂等入口。
			// 3.3 后受理是 CAS：冲突说明另一副本已受理执行（记录转 pending），
			// 属正常并发而非失败，不应记入 expired
			if _, execErr := s.ExecuteApprovedDeployment(ctx, record.ID); execErr != nil {
				if errx.Code(execErr) == 40901 {
					logger.L.Info("审批部署已由其他执行者受理，跳过恢复",
						zap.String("deployment", record.ID))
					continue
				}
				logger.L.Warn("恢复审批部署失败，记录已收敛为 failed",
					zap.String("deployment", record.ID), zap.Error(execErr))
				expired++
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
				s.finish(record.ID, model.DeploymentStatusFailed, "受理后长时间未开始执行（超过 "+
					s.pollTimeout.String()+"），已收敛为 failed")
				expired++
				continue
			}
			if sweepMode {
				// 周期扫描不重执行未启动的受理记录：排队中（并发满）与孤儿
				// （执行者已死）形态相同且无跨副本归属信息，保持排队语义，
				// 孤儿由上方超时路径在 pollTimeout 后收敛释放互斥
				continue
			}
			app, appErr := s.apps.FindByID(ctx, record.ApplicationID)
			if appErr != nil {
				s.finish(record.ID, model.DeploymentStatusFailed, "应用已删除，无法恢复执行")
				expired++
				continue
			}
			// 接管应用在受理与重启之间可能换绑/解绑：恢复执行前校验发布记录
			// 与当前 GitOps 绑定一致（与 ExecuteApprovedDeployment 同口径），防错配写入
			if err := validateTakeoverDeployment(app, env, record); err != nil {
				s.finish(record.ID, model.DeploymentStatusFailed, err.Error())
				expired++
				continue
			}
			spec := s.rebuildSpecForRecord(record, app, env)
			s.goExecuteDeployment(record.ID, app, env, spec)
			recovered++
			logger.L.Info("恢复待执行的受理部署",
				zap.String("deployment", record.ID),
				zap.String("argocd_app", record.ArgoCDApplicationName),
			)
			continue
		}
		// 超时基准：审批部署的 created_at 是提交审批时刻，审批等待可能远超轮询超时窗口；
		// 以 created_at 判定会把「审批耗时长、刚批准开跑」的部署误判为超时收敛 failed。
		// 执行开始后以 started_at（真实部署起点）为准；
		// started_at 为 nil（尚未开始执行的异常残留）时退回 created_at 兜底
		basis := record.CreatedAt
		if record.StartedAt != nil {
			basis = *record.StartedAt
		}
		deadline := basis.Add(s.pollTimeout)
		if time.Now().After(deadline) {
			s.finish(record.ID, model.DeploymentStatusFailed, "服务重启导致部署跟踪丢失，且已超过部署超时窗口")
			expired++
			continue
		}
		// 写入前/写入后/跟踪前的中断窗口统一恢复（A3）：不再仅重挂轮询——旧实现
		// 对 started_at 已写、ArgoCD 目标未写入的记录拿旧镜像状态永远收敛不到
		// 目标（且旧镜像 Healthy 会被误收敛）。改走与受理路径同一幂等
		// apply-and-track 链：EnsureApplication 幂等 upsert、created 事件判重、
		// 轮询同 key 替换，已写入/已跟踪的记录重放无副作用
		app, appErr := s.apps.FindByID(ctx, record.ApplicationID)
		if appErr != nil {
			s.finish(record.ID, model.DeploymentStatusFailed, "应用已删除，无法恢复部署执行链")
			expired++
			continue
		}
		// 接管应用在崩溃与重启之间可能换绑/解绑：恢复执行链前校验发布记录
		// 与当前 GitOps 绑定一致（与重执行分支同口径），防错配写入
		if err := validateTakeoverDeployment(app, env, record); err != nil {
			s.finish(record.ID, model.DeploymentStatusFailed, err.Error())
			expired++
			continue
		}
		spec := s.rebuildSpecForRecord(record, app, env)
		if trackErr := s.applyAndTrack(ctx, record, app, env, spec); trackErr != nil {
			s.finish(record.ID, model.DeploymentStatusFailed, "恢复部署执行链失败: "+trackErr.Error())
			expired++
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

// rebuildSpecForRecord 从落库记录重建 ArgoCD Application spec（重启恢复场景）：
// 受理记录的目标参数在受理时已校验落库，重建规则与 ExecuteApprovedDeployment 一致
// （targetRevision 兜底 main、path 兜底 k8s/{env}、接管应用由绑定模板覆盖源与目标）
func (s *DeploymentService) rebuildSpecForRecord(record *model.DeploymentRecord, app *model.Application, env *model.Environment) argocd.ApplicationSpec {
	targetRevision := "main"
	if record.TargetRevision != nil && strings.TrimSpace(*record.TargetRevision) != "" {
		targetRevision = strings.TrimSpace(*record.TargetRevision)
	}
	path := ""
	if record.Path != nil {
		path = strings.TrimSpace(*record.Path)
	}
	if path == "" {
		path = fmt.Sprintf("k8s/%s", env.Name) // 仅极老记录（path 列引入前）兜底
	}
	spec := argocd.ApplicationSpec{
		Name:                 record.ArgoCDApplicationName,
		Project:              env.Name,
		RepoURL:              app.GitRepo,
		TargetRevision:       targetRevision,
		Path:                 path,
		DestinationNamespace: deploymentNamespace(record, app),
		DestinationServer:    env.K8sClusterURL,
		ImageTag:             record.ImageTag,
		Replicas:             app.DefaultReplicas,
	}
	applyApplicationGitOpsSpec(app, &spec)
	return spec
}

// recordReachedTargetImage 判定记录的目标镜像是否已在 ArgoCD 侧生效
// （3.4 Webhook 收敛 / 轮询 / 3.5 reconciler 共用）：存量 GitOpsImage 记录按 live
// 镜像列表匹配（status 传非空）；统一链路记录除比对外加 live 校验
func (s *DeploymentService) recordReachedTargetImage(ctx context.Context, record *model.DeploymentRecord, env *model.Environment, appName string, status *argocd.ApplicationStatus) (bool, error) {
	if record.GitOpsImage != "" {
		if status == nil {
			return false, errors.New("存量 GitOpsImage 记录需要 live 状态参与匹配")
		}
		return matchesDeploymentImage(ctx, record, status, env)
	}
	manifest, err := s.argo(env).GetApplication(ctx, appName)
	if err != nil {
		return false, err
	}
	// E5-4 发现 41：image.tag 参数是平台自己写入的 spec，命中只说明「提交生效」，
	// 不能证明工作负载已切换——ArgoCD 写入后约 20s 内 status 仍是旧工作负载的
	// 陈旧 Healthy/Synced，旧镜像上收敛即假成功。必须再核对 live 镜像列表
	// （status.summary.images 来自集群实际工作负载）：列表为空视为目标未到达
	if argocd.HelmParameterValue(manifest, "image.tag") != record.ImageTag {
		return false, nil
	}
	if status == nil {
		st, serr := s.argo(env).GetApplicationStatus(ctx, appName)
		if serr != nil {
			return false, serr
		}
		status = st
	}
	for _, img := range status.Images {
		if strings.HasSuffix(img, ":"+record.ImageTag) {
			return true, nil
		}
	}
	return false, nil
}

// ReconcileTimedOutDeployments 终态收敛 reconciler（3.5）：轮询 pollTimeout 超时
// 即判 failed 停止跟踪，其后集群实际收敛无对齐——成功被永久记为 failed。
// 对 started_at 超过 pollTimeout+宽限仍停留 running 的记录查询 ArgoCD 实际状态：
// 达到目标镜像且 Healthy/Synced → CAS 收敛 success（补回滚历史改写与终态事件）；
// 其余（未收敛/镜像不匹配/Degraded）→ CAS 收敛 failed；ArgoCD 不可达跳过留待
// 下轮（超期兜底仍由 FailStaleActiveDeployments 覆盖）。建议由 leader 周期调用
func (s *DeploymentService) ReconcileTimedOutDeployments(ctx context.Context) (int64, error) {
	cutoff := time.Now().Add(-s.pollTimeout - 5*time.Minute)
	records, err := s.deploys.ListRunningStale(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	var converged int64
	now := time.Now()
	for i := range records {
		record := &records[i]
		env, envErr := s.envs.FindByID(ctx, record.EnvironmentID)
		if envErr != nil {
			if err := s.deploys.TransitionToFailed(ctx, record.ID, []string{model.DeploymentStatusRunning}, now); err == nil {
				converged++
				s.publishTerminalEvent(record.ID, model.DeploymentStatusFailed)
			}
			continue
		}
		status, statusErr := s.argo(env).GetApplicationStatus(ctx, record.ArgoCDApplicationName)
		if statusErr != nil {
			logger.L.Warn("终态收敛 reconciler 读取 ArgoCD 状态失败，跳过留待下轮",
				zap.String("deployment", record.ID), zap.Error(statusErr))
			continue
		}
		matched, matchErr := s.recordReachedTargetImage(ctx, record, env, record.ArgoCDApplicationName, status)
		if matchErr != nil {
			logger.L.Warn("终态收敛 reconciler 目标镜像校验失败，按 failed 收敛",
				zap.String("deployment", record.ID), zap.Error(matchErr))
		}
		terminal := model.DeploymentStatusFailed
		if matchErr == nil && matched &&
			argocd.IsTerminalArgoStatus(status.Health, status.Sync) == model.DeploymentStatusSuccess {
			terminal = model.DeploymentStatusSuccess
		}
		updated, updErr := s.deploys.UpdateStatusIfActive(ctx, record.ID, terminal, &now)
		if updErr != nil || !updated {
			continue
		}
		converged++
		metrics.ObserveDeploymentDuration(record.StartedAt, now)
		record.Status = terminal
		if terminal == model.DeploymentStatusSuccess {
			// 与 Webhook 收敛同权：回滚记录补收敛 success 后改写历史（3.1）
			s.settleRollbackHistory(ctx, record)
		}
		s.publishTerminalEvent(record.ID, terminal)
		logger.L.Info("超时部署按集群实际状态收敛",
			zap.String("deployment", record.ID),
			zap.String("status", terminal),
			zap.String("argocd_app", record.ArgoCDApplicationName),
		)
	}
	return converged, nil
}

// FailStaleApprovedDeployments 扫描器兜底：将超过 olderThan 仍停留在 approved 的部署记录
// 收敛为 failed。覆盖无需重启的丢失场景（执行 goroutine panic 漏网、外部误改状态等）；
// 建议由审批超时扫描器随周期调用
func (s *DeploymentService) FailStaleApprovedDeployments(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.deploys.ExpireStaleApproved(ctx, time.Now().Add(-olderThan))
}

// FailStaleActiveDeployments 在途部署清理（第二步 C）：将超过 olderThan 仍停留在
// pending/running/approved 的部署记录强制收敛为 failed，并经平台事件发送终态通知。
// 释放存量在途记录对 GitOpsImage 轮询匹配字段的依赖——超期未收敛即轮询链路已失效
// （进程多次重启、ArgoCD 应用已删除等），继续悬挂只会永久占用 app+env 在途互斥索引。
// 收敛为条件写（TransitionToFailed），与并发轮询/Webhook 写入互斥，先到者生效；
// 建议由 leader 扫描器随周期调用（阈值经 DEPLOYMENT_STALE_THRESHOLD_DAYS 配置）
func (s *DeploymentService) FailStaleActiveDeployments(ctx context.Context, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		return 0, nil
	}
	records, err := s.deploys.ListStaleActive(ctx, time.Now().Add(-olderThan))
	if err != nil {
		return 0, err
	}
	var converged int64
	now := time.Now()
	for i := range records {
		record := &records[i]
		// CAS 收敛：仅当仍处于查询时的在途状态时生效（扫描与轮询/Webhook 并发窗口）
		if err := s.deploys.TransitionToFailed(ctx, record.ID, repository.StaleActiveDeploymentStatuses(), now); err != nil {
			logger.L.Error("在途部署收敛失败",
				zap.String("deployment", record.ID), zap.Error(err))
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

func (s *DeploymentService) finish(recordID string, status string, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now()
	updated, err := s.deploys.UpdateStatusIfActive(ctx, recordID, status, &now)
	if err != nil {
		logger.L.Error("更新部署终态失败", zap.String("deployment", recordID), zap.Error(err))
		return
	}
	if !updated {
		// 记录已由 Webhook 等其他途径写入终态，跳过
		return
	}
	// 耗时观测：低频兜底路径多一次主键查询，换取统一覆盖轮询/超时/恢复收敛的耗时分布
	if record, err := s.deploys.FindByID(ctx, recordID); err == nil {
		metrics.ObserveDeploymentDuration(record.StartedAt, now)
		s.settleRollbackHistory(ctx, record)
	}
	s.publishTerminalEvent(recordID, status)
	if status == model.DeploymentStatusSuccess {
		s.graduateTakeoverOnSuccess(ctx, recordID)
	}
	if message != "" {
		logger.L.Warn("部署结束", zap.String("deployment", recordID), zap.String("status", status), zap.String("message", message))
	} else {
		logger.L.Info("部署结束", zap.String("deployment", recordID), zap.String("status", status))
	}
}

// graduateTakeoverOnSuccess 接管应用部署成功自动毕业（拍板：首次发布成功即归属转移）。
// 毕业失败仅记日志，不改变部署终态——可手动重试或详情页手动毕业；
// 幂等由 Graduate 侧行锁判空保证（Webhook 先行与轮询兜底双路收敛重复触发安全）
func (s *DeploymentService) graduateTakeoverOnSuccess(ctx context.Context, recordID string) {
	if s.graduator == nil {
		return
	}
	record, err := s.deploys.FindByID(ctx, recordID)
	if err != nil {
		logger.L.Warn("自动毕业前置加载部署记录失败", zap.String("deployment", recordID), zap.Error(err))
		return
	}
	if _, err := s.graduator.Graduate(ctx, record.ApplicationID); err != nil {
		logger.L.Warn("接管应用自动毕业失败，可在应用详情手动重试",
			zap.String("deployment", recordID), zap.String("application", record.ApplicationID), zap.Error(err))
		return
	}
	logger.L.Info("接管应用部署成功已自动毕业", zap.String("application", record.ApplicationID))
}

// 接管记录使用当前匹配的绑定命名空间，兼容早期误存应用名的记录；
// 普通应用优先读落库值，旧记录（namespace 为空）回退应用名。
func deploymentNamespace(record *model.DeploymentRecord, app *model.Application) string {
	if record != nil && app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered &&
		app.Takeover.EnvironmentID == record.EnvironmentID && app.Takeover.ArgoCDApplication == record.ArgoCDApplicationName && app.Takeover.Namespace != "" {
		return app.Takeover.Namespace
	}
	if record != nil && record.Namespace != "" {
		return record.Namespace
	}
	return app.DeploymentNamespace()
}

func applyApplicationGitOpsSpec(app *model.Application, spec *argocd.ApplicationSpec) {
	// 接管应用：取绑定模板仓（源码仓可留空），渲染目标与平台 GitOps 应用完全一致
	// （image.tag 参数 + auto-sync 由 Takeover=false 默认开启；首次迁移由
	// EnsureApplicationSafe 校验把关）
	if b := app.Takeover; b != nil {
		// 与接管模板使用相同的 ArgoCD 集群内目标；环境的 K8sClusterURL 是
		// 平台直连 API 的地址，不能用作 destination.server
		spec.DestinationServer = "https://kubernetes.default.svc"
		spec.RepoURL, spec.TargetRevision, spec.Path = b.RepoURL, b.Revision, b.ChartPath
		spec.ValuesFiles = []string{"../../" + b.ValuesPath}
		spec.ReleaseName = app.Name
		spec.UseValuesReplicas = true
		return
	}
	if app.GitOps == nil {
		return
	}
	b := app.GitOps
	// 与接管模板使用相同的 ArgoCD 集群内目标；环境的 K8sClusterURL 是
	// 平台直连 API 的地址，不能用作 zh 项目登记的 destination.server。
	// 创建、审批和回滚重建共用此处；接管应用保持已有绑定与发布流程。
	spec.DestinationServer = "https://kubernetes.default.svc"
	spec.RepoURL, spec.TargetRevision, spec.Path = b.RepoURL, b.Revision, b.ChartPath
	spec.ValuesFiles = []string{"../../" + b.ValuesPath}
	spec.ReleaseName = app.Name
	spec.UseValuesReplicas = true
}
