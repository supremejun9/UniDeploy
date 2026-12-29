package service

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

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
	// ImageDigest 可选：镜像不可变摘要（sha256:...）；晋升时继承来源记录，普通部署尽力自动补查
	ImageDigest string
	// PromotedFromID 可选：环境晋升来源部署记录 ID（UUID）
	PromotedFromID string
	// 零等待节点不能先成功、再让尚可执行的审批脱离该次运行。
	DisallowPendingApproval bool
	// Canary 为 true 时先下发 1 台轻量金丝雀验证 Pod，不立即改写正式 GitOps 清单
	Canary bool
	// skipVerifyingCanaryCleanup 由 PromoteCanary 内部透传，避免转全量前提前将当前 verifying 记录误标为 aborted
	skipVerifyingCanaryCleanup bool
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
	Record           *model.DeploymentRecord           `json:"record"`
	Argocd           *ArgoCDLiveStatus                 `json:"argocd,omitempty"`
	Resources        []argocd.ResourceNode             `json:"resources,omitempty"`
	Snapshot         *model.DeploymentTerminalSnapshot `json:"snapshot,omitempty"`
	Approval         *model.DeploymentApproval         `json:"approval,omitempty"`
	Error            string                            `json:"error,omitempty"`
	AppliedAt        *time.Time                        `json:"applied_at,omitempty"`
	UnconfirmedWrite string                            `json:"unconfirmed_write,omitempty" enums:"application_create,rollback_sync"`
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
	if env.IsHost() {
		return nil, errx.Validation("Docker 主机环境不支持直接发起 ArgoCD 部署，请通过流水线执行 SSH 部署节点")
	}
	if err := EnforceAppEnvPermission(ctx, s.members, s.perms, user, app, env, EnvActionDeploy, EnvPermissionOptions{
		Force:      in.Force,
		IsPromoted: strings.TrimSpace(in.PromotedFromID) != "",
	}); err != nil {
		return nil, err
	}
	if err := s.authorize(ctx, env, user); err != nil {
		return nil, err
	}
	if env.IsFrozen && (!in.Force || !user.IsAdmin()) {
		reason := strings.TrimSpace(env.FreezeReason)
		if reason == "" {
			reason = "环境已进入封网窗口"
		}
		return nil, errx.Conflict("目标环境 " + env.Name + " 已封网，暂停常规发版（" + reason + "）；紧急修复可由管理员开启强制发版或使用回滚").WithDetail(map[string]any{
			"is_frozen":     true,
			"freeze_reason": env.FreezeReason,
		})
	}
	tagOnly, _, _ := strings.Cut(imageTag, "@")
	if env.IsProduction && strings.EqualFold(tagOnly, "latest") {
		return nil, errx.Validation("生产环境禁止部署 latest 标签镜像，请指定不可变的明确版本号 Tag")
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
	// 验证中金丝雀互斥与自动收尾护栏
	verifyingCanary, err := s.deploys.FindVerifyingCanaryByAppAndEnv(ctx, app.ID, env.ID)
	if err != nil {
		return nil, err
	}
	if verifyingCanary != nil && in.Canary {
		return nil, errx.Conflict("该应用在此环境已有验证中的金丝雀发布（" + verifyingCanary.ImageTag + "），请先转全量（Promote）或中止清理（Abort）后再发起新的金丝雀验证")
	}

	binding, err := s.envBinding(ctx, app, env.ID)
	if err != nil {
		return nil, err
	}
	target, err := resolveDeploymentTarget(app, env, in.Path, in.TargetRevision, binding)
	if err != nil {
		return nil, err
	}
	if target.ValuesPath != "" && !imageRefTagPattern(imageTag) {
		return nil, errx.Validation("镜像 Tag 格式无效")
	}
	if in.ImageRepository != "" && target.ValuesPath != "" {
		// 流水线构建产物携带明确镜像仓库（如从存量旧项目 dist 迁移至新项目 uat）时，
		// 透传到 DeploymentTarget，供预检与 Kustomize Strategic Merge Patch 自动更新主容器镜像仓库。
		target.ImageRepository = imageRepository(in.ImageRepository)
	}
	var precheckedDigest string
	if target.ValuesPath != "" && s.applicationSvc != nil {
		var merr error
		precheckedDigest, merr = s.applicationSvc.VerifyDeployImageManifestForRepo(ctx, app, env.ID, target.ImageRepository, imageTag)
		if merr != nil {
			return nil, merr
		}
	}
	var chainSteps []model.ApprovalStep
	if env.RequireApproval {
		if s.approvals == nil {
			return nil, errx.Validation("目标环境已开启部署审批，但审批仓储未配置，不得绕过审批门禁")
		}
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

	imageDigest := strings.TrimSpace(in.ImageDigest)
	if imageDigest == "" {
		imageDigest = precheckedDigest
	}
	if imageDigest == "" && s.applicationSvc != nil {
		imageDigest = s.applicationSvc.ResolveImageDigest(ctx, app.ID, env.ID, imageTag)
	}
	var promotedFromPtr *string
	if pid := strings.TrimSpace(in.PromotedFromID); pid != "" {
		promotedFromPtr = &pid
	}

	if in.Canary {
		if err := s.validateCanaryAdmission(env, binding, target); err != nil {
			return nil, err
		}
		if !env.RequireApproval {
			return s.createCanaryDeployment(ctx, app, env, binding, target, imageTag, imageDigest, in, user)
		}
	} else if verifyingCanary != nil && !in.skipVerifyingCanaryCleanup && !env.RequireApproval {
		// 非审批环境直接发起常规发布时，自动清理残留在 verifying 态的旧 1-Pod 金丝雀并收敛为 aborted
		s.cleanupActiveVerifyingCanary(ctx, app, env, verifyingCanary)
	}

	// 需要审批的环境：developer 发起后进入审批流，由审批人放行。
	// 配置了审批链（approval_steps_config，R22）时按链展开；否则走单级 default_approvers
	if env.RequireApproval {
		desc := strings.TrimSpace(in.Description)
		changeType := ""
		if in.Canary {
			changeType = model.DeploymentChangeTypeCanary
			if desc == "" {
				desc = "轻量 1-Pod 金丝雀验证: " + imageTag
			}
		}
		record := &model.DeploymentRecord{
			ApplicationID:         app.ID,
			EnvironmentID:         env.ID,
			ImageTag:              imageTag,
			ImageDigest:           imageDigest,
			PromotedFromID:        promotedFromPtr,
			ChangeType:            changeType,
			CanaryEnabled:         in.Canary,
			Status:                model.DeploymentStatusPendingApproval,
			Description:           desc,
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
		ImageDigest:           imageDigest,
		PromotedFromID:        promotedFromPtr,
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
