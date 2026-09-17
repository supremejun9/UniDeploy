package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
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
	apps           *repository.ApplicationRepository
	envs           *repository.EnvironmentRepository
	deploys        *repository.DeploymentRepository
	approvals      *repository.ApprovalRepository
	argo           ArgoCDClientFactory
	notifier       notification.Notifier
	outbox         *repository.OutboxRepository
	pollInterval   time.Duration
	pollTimeout    time.Duration
	approvalExpire time.Duration

	pollMu      sync.Mutex
	pollCancels map[string]*pollHandle
	// pollWG 在途轮询 goroutine 计数：优雅关停时等待全部退出，避免终态收敛被硬杀截断
	pollWG sync.WaitGroup
	// pollLifecycle 序列化「轮询启动（pollWG.Add）」与「DrainPollers（pollWG.Wait）」：
	// Add 正增量必须 happen-before Wait，二者由不同 goroutine 并发触发时违反
	// WaitGroup 契约（-race 必报）；写锁在 drain 期间阻塞新轮询启动，保证
	// Wait 执行时不会再有新的 Add 进入
	pollLifecycle sync.RWMutex
}

// pollHandle 标识一次进行中的轮询，用于 Webhook 到达终态时取消轮询
type pollHandle struct {
	cancel context.CancelFunc
}

func NewDeploymentService(
	apps *repository.ApplicationRepository,
	envs *repository.EnvironmentRepository,
	deploys *repository.DeploymentRepository,
	argo ArgoCDClientFactory,
	approvals *repository.ApprovalRepository,
	notifier notification.Notifier,
	approvalExpire time.Duration,
) *DeploymentService {
	if approvalExpire <= 0 {
		approvalExpire = 48 * time.Hour
	}
	if notifier == nil {
		notifier = &notification.NoopNotifier{}
	}
	return &DeploymentService{
		apps:           apps,
		envs:           envs,
		deploys:        deploys,
		approvals:      approvals,
		argo:           argo,
		notifier:       notifier,
		pollInterval:   5 * time.Second,
		pollTimeout:    10 * time.Minute,
		approvalExpire: approvalExpire,
		pollCancels:    make(map[string]*pollHandle),
	}
}

// SetOutbox 注入通知 outbox（可选）：注入后审批类通知先落库再异步派发，
// 进程重启不丢通知；未注入时退化为进程内异步直发（尽力而为）
func (s *DeploymentService) SetOutbox(o *repository.OutboxRepository) {
	s.outbox = o
}

// enqueueApprovalRequest 审批申请通知：优先走 outbox（可靠），否则进程内直发
func (s *DeploymentService) enqueueApprovalRequest(approvers []string, record *model.DeploymentRecord) {
	if s.outbox != nil {
		if err := s.outbox.EnqueueApprovalRequest(context.Background(), record.ID, approvers); err != nil {
			logger.L.Warn("审批申请通知写入 outbox 失败，退化为直发",
				zap.String("deployment", record.ID), zap.Error(err))
		} else {
			return
		}
	}
	notifyRecord := *record
	goSafe("deployment.notifyApprovalRequest", func() {
		if err := s.notifier.Send(context.Background(), notification.NotificationPayload{
			Topic:      model.OutboxTopicApprovalRequest,
			Approvers:  approvers,
			Deployment: &notifyRecord,
		}); err != nil {
			logger.L.Warn("审批申请通知直发失败",
				zap.String("deployment", record.ID), zap.Error(err))
		}
	})
}

type CreateDeploymentInput struct {
	ApplicationID  string
	EnvironmentID  string
	ImageTag       string
	TargetRevision string
	Path           string
	Description    string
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
	if err := s.authorize(env, user); err != nil {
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
	argoName := ArgoCDApplicationName(app.Name, env.Name)

	// 需要审批的环境：developer 发起后进入审批流，由审批人放行
	if env.RequireApproval {
		if len(env.DefaultApprovers) == 0 {
			return nil, errx.Validation("该环境已开启审批，但未配置审批人（default_approvers）")
		}
		record := &model.DeploymentRecord{
			ApplicationID:         app.ID,
			EnvironmentID:         env.ID,
			ImageTag:              imageTag,
			Status:                model.DeploymentStatusPendingApproval,
			Description:           in.Description,
			Operator:              user.Username,
			ArgoCDApplicationName: argoName,
			TargetRevision:        &targetRevision,
			Path:                  &path,
		}
		// 部署记录与审批单原子创建：审批单写入失败时整体回滚，
		// 避免孤儿 pending_approval 卡死 app+env 并发互斥索引
		if err := s.approvals.CreateWithDeploymentTx(ctx, record, func(rec *model.DeploymentRecord) *model.DeploymentApproval {
			return &model.DeploymentApproval{
				DeploymentID: rec.ID,
				Approvers:    env.DefaultApprovers,
				Status:       model.ApprovalStatusPending,
				ExpiresAt:    time.Now().Add(s.approvalExpire),
			}
		}); err != nil {
			if repository.IsDuplicateActiveDeployment(err) {
				return nil, errx.Conflict("该应用在此环境已有进行中的部署，请等待其结束后再发起")
			}
			return nil, err
		}
		// 通知审批人（走 outbox 可靠投递，失败不影响主流程）
		notifyRecord := *record
		notifyRecord.Application = app
		notifyRecord.Environment = env
		s.enqueueApprovalRequest(env.DefaultApprovers, &notifyRecord)
		logger.L.Info("部署已提交审批",
			zap.String("deployment", record.ID),
			zap.Strings("approvers", env.DefaultApprovers),
			zap.String("operator", user.Username),
		)
		return record, nil
	}

	spec := argocd.ApplicationSpec{
		Name:                 argoName,
		RepoURL:              app.GitRepo,
		TargetRevision:       targetRevision,
		Path:                 path,
		DestinationNamespace: app.Name,
		DestinationServer:    env.K8sClusterURL,
		ImageTag:             imageTag,
		Replicas:             app.DefaultReplicas,
	}

	// 先落库（pending）再调外部系统：本地创建失败时 ArgoCD 侧尚未变更，
	// 不会产生「ArgoCD 已改镜像但平台无记录、无人跟踪」的孤儿；
	// 外部调用失败时记录已存在，走下方补偿路径收敛为 failed
	now := time.Now()
	record := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ImageTag:              imageTag,
		Status:                model.DeploymentStatusPending,
		Description:           in.Description,
		Operator:              user.Username,
		StartedAt:             &now,
		ArgoCDApplicationName: argoName,
		TargetRevision:        &targetRevision,
		Path:                  &path,
	}
	if err := s.deploys.Create(ctx, record); err != nil {
		if repository.IsDuplicateActiveDeployment(err) {
			return nil, errx.Conflict("该应用在此环境已有进行中的部署，请等待其结束后再发起")
		}
		return nil, err
	}
	client := s.argo(env)
	if err := client.EnsureApplication(ctx, spec); err != nil {
		// ArgoCD 调用失败：记录立即收敛 failed（终态时间 + 通知 + 指标），
		// 不悬挂占用 app+env 在途部署互斥索引
		s.finish(record.ID, model.DeploymentStatusFailed, "ArgoCD 调用失败: "+err.Error())
		return nil, errx.ServiceUnavailableDetail("ArgoCD 调用失败: ", err)
	}
	s.startPolling(record.ID, argoName, env)
	return record, nil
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
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.ServiceUnavailable("环境已删除，无法同步")
		}
		return nil, err
	}
	if err := s.authorize(env, user); err != nil {
		return nil, err
	}
	client := s.argo(env)
	if err := client.SyncApplication(ctx, record.ArgoCDApplicationName); err != nil {
		return nil, errx.ServiceUnavailableDetail("ArgoCD 同步失败: ", err)
	}
	if err := s.deploys.UpdateStatus(ctx, record.ID, model.DeploymentStatusRunning, nil); err != nil {
		return nil, err
	}
	record.Status = model.DeploymentStatusRunning
	s.startPolling(record.ID, record.ArgoCDApplicationName, env)
	return record, nil
}

type RollbackInput struct {
	Reason string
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
	if err := s.authorizeRollback(env, user); err != nil {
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

	path := fmt.Sprintf("k8s/%s", env.Name)
	if target.Path != nil && strings.TrimSpace(*target.Path) != "" {
		path = strings.TrimSpace(*target.Path)
	}
	targetRevision := "main"
	if target.TargetRevision != nil && strings.TrimSpace(*target.TargetRevision) != "" {
		targetRevision = strings.TrimSpace(*target.TargetRevision)
	}

	// 回滚审批独立开关（rollback_require_approval，默认 false）：
	// 回滚是故障恢复动作而非变更动作，默认免审批以保证 MTTR；
	// reason 记录在 description 与操作日志中（审计），rollback_from 关联原始记录。
	// 强管控环境可显式开启，此时回滚与部署同样走审批流
	if env.RequireApproval && env.RollbackRequireApproval {
		if len(env.DefaultApprovers) == 0 {
			return nil, errx.Validation("该环境已开启审批，但未配置审批人（default_approvers）")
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
			RollbackFrom:          &target.ID,
			TargetRevision:        &targetRevision,
			Path:                  &path,
		}
		// 回滚意图与审批单原子创建（语义同部署路径，防止孤儿 pending_approval）
		if err := s.approvals.CreateWithDeploymentTx(ctx, intent, func(rec *model.DeploymentRecord) *model.DeploymentApproval {
			return &model.DeploymentApproval{
				DeploymentID: rec.ID,
				Approvers:    env.DefaultApprovers,
				Status:       model.ApprovalStatusPending,
				ExpiresAt:    now.Add(s.approvalExpire),
			}
		}); err != nil {
			if repository.IsDuplicateActiveDeployment(err) {
				return nil, errx.Conflict("该应用在此环境已有进行中的部署，不能回滚")
			}
			return nil, err
		}
		notifyRecord := *intent
		notifyRecord.Application = app
		notifyRecord.Environment = env
		s.enqueueApprovalRequest(env.DefaultApprovers, &notifyRecord)
		logger.L.Info("回滚已提交审批",
			zap.String("deployment", intent.ID),
			zap.String("rollback_from", target.ID),
			zap.Strings("approvers", env.DefaultApprovers),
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
		RollbackFrom:          &target.ID,
	}
	if err := s.deploys.CreateRollbackTx(ctx, record, target.ApplicationID, target.EnvironmentID, target); err != nil {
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
		RepoURL:              app.GitRepo,
		TargetRevision:       targetRevision,
		Path:                 path,
		DestinationNamespace: app.Name,
		DestinationServer:    env.K8sClusterURL,
		ImageTag:             target.ImageTag,
		Replicas:             app.DefaultReplicas,
	}
	if err := s.patchOrEnsureApplication(ctx, client, spec, "ArgoCD 回滚失败: "); err != nil {
		// 补偿收敛：记录置 failed（终态时间 + outbox 通知），不悬挂占用互斥索引
		s.finish(record.ID, model.DeploymentStatusFailed, err.Error())
		return nil, err
	}
	if err := client.SyncApplication(ctx, target.ArgoCDApplicationName); err != nil {
		s.finish(record.ID, model.DeploymentStatusFailed, "ArgoCD 同步失败: "+err.Error())
		return nil, errx.ServiceUnavailableDetail("ArgoCD 同步失败: ", err)
	}

	// 第三步：回滚指令已送达 ArgoCD，进入现有异步轮询收敛终态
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
	if status := argocd.IsTerminalArgoStatus(health, sync); status != "" {
		now := time.Now()
		updated, err := s.deploys.UpdateStatusIfActive(ctx, record.ID, status, &now)
		if err != nil {
			return nil, false, err
		}
		if updated {
			metrics.ObserveDeploymentDuration(record.StartedAt, now)
			s.stopPolling(record.ID)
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

func (s *DeploymentService) GetDeploymentStatus(ctx context.Context, id string) (*DeploymentStatusResult, error) {
	record, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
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
	live, err := client.GetApplicationStatus(ctx, record.ArgoCDApplicationName)
	if err != nil {
		result.Error = "获取 ArgoCD 状态失败: " + err.Error()
		return result, nil
	}
	result.Argocd = &ArgoCDLiveStatus{Health: live.Health, Sync: live.Sync}
	resources, err := client.GetResourceTree(ctx, record.ArgoCDApplicationName)
	if err == nil {
		result.Resources = resources
	}
	return result, nil
}

func ArgoCDApplicationName(appName string, envName string) string {
	return fmt.Sprintf("%s-%s", appName, envName)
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

// withEnvKubeconfig 加载部署记录与其环境的解密 kubeconfig，namespace 取应用名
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
	return fn([]byte(env.K8sKubeconfig), app.Name)
}

// patchOrEnsureApplication 回滚/审批执行的目标应用写入策略：
// 应用已存在时仅 patch image.tag 单个 Helm 参数，其余参数（replicaCount、资源限制等）
// 保持 ArgoCD live spec——副本可能已被实时扩容，全量重建 spec（EnsureApplication）
// 会把它们拉回 app.DefaultReplicas，容量敏感场景等于二次故障；
// 应用不存在（首次部署/被外部删除）或缺少 Helm source（非本平台创建的应用）时
// 回退完整创建，保持旧全量行为。errMsg 为 503 响应前缀（回滚/执行文案不同）
func (s *DeploymentService) patchOrEnsureApplication(ctx context.Context, client *argocd.Client, spec argocd.ApplicationSpec, errMsg string) error {
	exists, err := client.HasApplication(ctx, spec.Name)
	if err != nil {
		return errx.ServiceUnavailableDetail(errMsg, err)
	}
	if exists {
		if perr := client.UpdateHelmParameter(ctx, spec.Name, "image.tag", spec.ImageTag); perr == nil {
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

func (s *DeploymentService) authorize(env *model.Environment, user middleware.CurrentUser) error {
	if env.IsProduction && user.Role == model.RoleDeveloper {
		// 环境开启审批流时允许 developer 发起（由审批人把关），否则维持角色限制
		if env.RequireApproval {
			return nil
		}
		return errx.Forbidden("生产环境部署需要运维或管理员权限（或由管理员为环境开启审批流后发起）")
	}
	return nil
}

// authorizeRollback 回滚授权（与部署授权独立）：
//   - 非生产环境与 ops/admin 不受额外限制（ops/admin 即免审批快速通道的使用者）；
//   - developer 对生产环境：仅在环境开启回滚审批（rollback_require_approval=true）时
//     可发起回滚申请（由审批人把关）；回滚免审批的默认路径不对 developer 开放
func (s *DeploymentService) authorizeRollback(env *model.Environment, user middleware.CurrentUser) error {
	if !env.IsProduction || user.Role != model.RoleDeveloper {
		return nil
	}
	if env.RequireApproval && env.RollbackRequireApproval {
		return nil
	}
	return errx.Forbidden("生产环境回滚需要运维或管理员权限（或由管理员为环境开启回滚审批后发起申请）")
}

// ExecuteApprovedDeployment 执行已批准的部署（审批通过后由 ApprovalService 调用）：
// 用审批时保存的参数组装 ArgoCD Application 并启动轮询；ArgoCD 调用失败则记录置为 failed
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

	targetRevision := "main"
	if record.TargetRevision != nil && strings.TrimSpace(*record.TargetRevision) != "" {
		targetRevision = strings.TrimSpace(*record.TargetRevision)
	}
	path := fmt.Sprintf("k8s/%s", env.Name)
	if record.Path != nil && strings.TrimSpace(*record.Path) != "" {
		path = strings.TrimSpace(*record.Path)
	}

	client := s.argo(env)
	spec := argocd.ApplicationSpec{
		Name:                 record.ArgoCDApplicationName,
		RepoURL:              app.GitRepo,
		TargetRevision:       targetRevision,
		Path:                 path,
		DestinationNamespace: app.Name,
		DestinationServer:    env.K8sClusterURL,
		ImageTag:             record.ImageTag,
		Replicas:             app.DefaultReplicas,
	}
	// 仅 patch 镜像参数：保留 live spec 的副本数等参数（详见 patchOrEnsureApplication），
	// 应用不存在或缺少 Helm source 时方法内部回退完整创建
	if err := s.patchOrEnsureApplication(ctx, client, spec, "ArgoCD 调用失败: "); err != nil {
		s.failApprovalExecution(ctx, record.ID, err.Error())
		return nil, err
	}

	// approved → pending，写入开始时间并启动轮询
	now := time.Now()
	if err := s.deploys.TransitionStatus(ctx, record.ID, []string{model.DeploymentStatusApproved}, model.DeploymentStatusPending); err != nil {
		return nil, err
	}
	if err := s.deploys.UpdateStartedAt(ctx, record.ID, now); err != nil {
		return nil, err
	}
	s.startPolling(record.ID, record.ArgoCDApplicationName, env)
	logger.L.Info("审批通过的部署已执行",
		zap.String("deployment", record.ID),
		zap.String("image_tag", record.ImageTag),
	)
	return s.deploys.FindByID(ctx, record.ID)
}

func (s *DeploymentService) failApprovalExecution(ctx context.Context, recordID string, message string) {
	now := time.Now()
	if err := s.deploys.TransitionToFailed(ctx, recordID, []string{model.DeploymentStatusApproved}, now); err != nil {
		logger.L.Error("标记审批部署失败时出错", zap.String("deployment", recordID), zap.Error(err))
		return
	}
	logger.L.Warn("审批通过的部署执行失败", zap.String("deployment", recordID), zap.String("message", message))
	s.notifyTerminal(recordID)
}

// notifyTerminal 异步发送部署终态通知（应用/环境信息从库中加载；
// 注入 outbox 时先落库再由派发器可靠投递）
func (s *DeploymentService) notifyTerminal(recordID string) {
	if s.outbox != nil {
		if err := s.outbox.EnqueueDeploymentStatus(context.Background(), recordID); err != nil {
			logger.L.Warn("部署终态通知写入 outbox 失败，退化为直发",
				zap.String("deployment", recordID), zap.Error(err))
		} else {
			return
		}
	}
	goSafe("deployment.notifyTerminal", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		record, err := s.deploys.FindByID(ctx, recordID)
		if err != nil {
			return
		}
		if err := s.notifier.Send(ctx, notification.NotificationPayload{
			Topic:      model.OutboxTopicDeploymentStatus,
			Deployment: record,
		}); err != nil {
			logger.L.Warn("部署终态通知直发失败",
				zap.String("deployment", recordID), zap.Error(err))
		}
	})
}

// startPolling 启动异步轮询；同一记录重复启动时会先取消旧轮询。
// Webhook 先行收到终态时通过 stopPolling 取消轮询；若 60s 内 Webhook 未回调，轮询照常兜底。
func (s *DeploymentService) startPolling(recordID string, argoName string, env *model.Environment) {
	client := s.argo(env)
	ctx, cancel := context.WithTimeout(context.Background(), s.pollTimeout)
	// deployment_id 透传至异步轮询：轮询内全部日志可按部署记录维度检索
	ctx = logger.WithDeploymentID(ctx, recordID)
	handle := &pollHandle{cancel: cancel}

	// 读锁仅阻塞 DrainPollers，不阻塞并发多路轮询启动
	s.pollLifecycle.RLock()
	s.pollMu.Lock()
	if prev, ok := s.pollCancels[recordID]; ok && prev != nil && prev.cancel != nil {
		prev.cancel()
	}
	s.pollCancels[recordID] = handle
	metrics.SetActivePollers("deployment", len(s.pollCancels))
	s.pollMu.Unlock()

	// Add 必须先于 goSafe 启动 goroutine：若在新 goroutine 内 Add，
	// 与 DrainPollers 的 Wait 并发时可能违反 WaitGroup 契约（Add 为正增量
	// 时必须 happen-before Wait），竞态检测下即 data race
	s.pollWG.Add(1)
	goSafe("deployment.poll", func() {
		defer s.pollWG.Done()
		defer func() {
			s.pollMu.Lock()
			// 仅当映射仍指向本次轮询时才清理，避免误删后续新轮询的句柄
			if cur, ok := s.pollCancels[recordID]; ok && cur == handle {
				delete(s.pollCancels, recordID)
			}
			metrics.SetActivePollers("deployment", len(s.pollCancels))
			s.pollMu.Unlock()
			cancel()
		}()
		ticker := time.NewTicker(s.pollInterval)
		defer ticker.Stop()
		current := model.DeploymentStatusPending
		for {
			select {
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					s.finish(recordID, model.DeploymentStatusFailed, "部署超时（10 分钟内未达到 Healthy/Synced）")
				}
				return
			case <-ticker.C:
				status, err := client.GetApplicationStatus(ctx, argoName)
				if err != nil {
					logger.WithCtx(ctx).Warn("轮询 ArgoCD 状态失败", zap.Error(err))
					continue
				}
				// 终态判定唯一权威：model.IsTerminal（与 Webhook 共用）
				switch {
				case status.Health == model.ArgoHealthDegraded:
					s.finish(recordID, model.DeploymentStatusFailed, "应用处于 Degraded 状态")
					return
				case model.IsTerminal(status.Health, status.Sync):
					s.finish(recordID, model.DeploymentStatusSuccess, "")
					return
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
	// Add 已在持有读锁期间同步完成，goroutine 启动即与 Wait 有了 happens-before 保障
	s.pollLifecycle.RUnlock()
}

// stopPolling 取消指定部署记录的异步轮询（Webhook 到达终态时调用）
func (s *DeploymentService) stopPolling(recordID string) {
	s.pollMu.Lock()
	handle, ok := s.pollCancels[recordID]
	if ok {
		delete(s.pollCancels, recordID)
		metrics.SetActivePollers("deployment", len(s.pollCancels))
	}
	s.pollMu.Unlock()
	if ok && handle != nil && handle.cancel != nil {
		handle.cancel()
	}
}

// DrainPollers 优雅关停：取消全部在途部署轮询并等待 goroutine 退出（受 ctx 超时约束）。
// 写锁阻塞 startPolling 的新 Add，使 Wait 与 Add 不再并发（WaitGroup 契约）。
// 进程退出时轮询 goroutine 被硬杀会丢失终态收敛与通知时机，取消（Canceled，不触发超时收敛）
// 后等待其清理完毕再退出；等待超时时放弃并告警（由重启恢复逻辑兜底）
func (s *DeploymentService) DrainPollers(ctx context.Context) {
	s.pollLifecycle.Lock()
	defer s.pollLifecycle.Unlock()
	s.pollMu.Lock()
	handles := make([]*pollHandle, 0, len(s.pollCancels))
	for id, handle := range s.pollCancels {
		handles = append(handles, handle)
		delete(s.pollCancels, id)
	}
	metrics.SetActivePollers("deployment", 0)
	s.pollMu.Unlock()
	for _, handle := range handles {
		if handle != nil && handle.cancel != nil {
			handle.cancel()
		}
	}
	done := make(chan struct{})
	go func() {
		s.pollWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		logger.L.Warn("等待部署轮询退出超时", zap.Error(ctx.Err()))
	}
}

// RecoverActiveDeployments 进程重启后的在途部署恢复（reconciler）：
// 轮询 goroutine 存活于进程内存，重启即丢失；不恢复则 pending/running 记录永久悬挂。
//   - created_at 距今超过轮询超时：按超时收敛为 failed（收敛写入经 UpdateStatusIfActive/
//     TransitionToFailed 的状态机校验，防并发覆盖与非法转移）
//   - 其余：重新拉起 ArgoCD 状态轮询（pending_approval 属审批流，不在本方法范围）
//   - approved（审批已通过、执行 goroutine 尚未运行/运行中被 kill）：重新执行
//     （EnsureApplication 幂等，重复调用安全）；超过 ApprovedExecuteTimeout 则收敛 failed，
//     防止该记录永久占用 app+env 在途部署互斥索引
func (s *DeploymentService) RecoverActiveDeployments(ctx context.Context) (recovered int, expired int, err error) {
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
			// 重新执行：与审批通过路径共用同一幂等入口
			if _, execErr := s.ExecuteApprovedDeployment(ctx, record.ID); execErr != nil {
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
		s.startPolling(record.ID, record.ArgoCDApplicationName, env)
		recovered++
		logger.L.Info("恢复在途部署轮询",
			zap.String("deployment", record.ID),
			zap.String("argocd_app", record.ArgoCDApplicationName),
		)
	}
	return recovered, expired, nil
}

// FailStaleApprovedDeployments 扫描器兜底：将超过 olderThan 仍停留在 approved 的部署记录
// 收敛为 failed。覆盖无需重启的丢失场景（执行 goroutine panic 漏网、外部误改状态等）；
// 建议由审批超时扫描器随周期调用
func (s *DeploymentService) FailStaleApprovedDeployments(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.deploys.ExpireStaleApproved(ctx, time.Now().Add(-olderThan))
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
	}
	s.notifyTerminal(recordID)
	if message != "" {
		logger.L.Warn("部署结束", zap.String("deployment", recordID), zap.String("status", status), zap.String("message", message))
	} else {
		logger.L.Info("部署结束", zap.String("deployment", recordID), zap.String("status", status))
	}
}
