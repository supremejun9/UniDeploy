package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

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
	// 手动同步前先触发硬刷新，确保 ArgoCD 感知到最新的 Git values 提交；
	// PureGitOps 记录带 GitCommitSHA 时显式传 revision 锚定目标提交。
	if target.ValuesPath != "" {
		refreshCtx, refreshCancel := context.WithTimeout(ctx, 5*time.Second)
		if rerr := client.RefreshApplicationInProject(refreshCtx, target.Name, target.Project); rerr != nil {
			logger.WithCtx(ctx).Warn("手动同步前触发 ArgoCD 刷新失败（继续同步）",
				zap.String("deployment", record.ID), zap.String("argocd_app", target.Name), zap.Error(rerr))
		}
		refreshCancel()
	}
	syncRevision := ""
	if target.ValuesPath != "" && strings.TrimSpace(record.GitCommitSHA) != "" {
		syncRevision = strings.TrimSpace(record.GitCommitSHA)
	}
	if err := client.SyncApplicationInProjectWithRevision(ctx, target.Name, target.Project, syncRevision); err != nil {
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
	// Mode 回滚模式：image_only（仅切回镜像，默认）| full_directory（按历史 Commit 双向完整还原目录）
	Mode string
	// RestoreValues 兼容旧客户端：为 true 且 Mode 为空时等价于 full_directory
	RestoreValues bool
}

type PromoteInput struct {
	TargetEnvironmentID string
	Description         string
	Force               bool
	// AutoSyncImage 跨镜像仓库晋升时是否自动流式同步镜像（默认 true）
	AutoSyncImage *bool
}

// CancelDeployment 取消或手动中止在途部署：
//   - pending_approval → rejected（撤回待审批申请并关闭审批单）
//   - approved → failed（撤销已批准待领取部署）
//   - pending / running → failed（手动中止卡死/异常部署，释放 app×env 互斥锁，不自动回滚集群现状）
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
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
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
	case model.DeploymentStatusPending, model.DeploymentStatusRunning:
		if record.UnconfirmedArgoWrite() != "" {
			return nil, errx.Conflict("本次外部写入结果待确认，请先完成回执核验后再操作")
		}
		reason := fmt.Sprintf("由 %s 手动中止部署（原状态：%s）；平台已释放发布锁，集群当前状态未自动回滚", user.Username, record.Status)
		updated, err := s.deploys.TransitionToFailedWithMessage(ctx, id, record.Status, time.Now(), reason)
		if err != nil {
			return nil, err
		}
		if !updated {
			return nil, errx.Conflict("部署状态已变更，请刷新后重试")
		}
		s.stopPolling(id)
		if latest, lerr := s.deploys.FindByID(ctx, id); lerr == nil {
			s.captureTerminalSnapshot(ctx, latest, time.Now(), nil)
		}
		s.publishTerminalEvent(id, model.DeploymentStatusFailed)
		logger.L.Warn("部署已手动中止",
			zap.String("deployment", id),
			zap.String("prev_status", record.Status),
			zap.String("operator", user.Username),
		)
	default:
		return nil, errx.Conflict("该部署已处于终态，不可取消或中止")
	}
	return s.deploys.FindByID(ctx, id)
}

// authorizeCancel 取消/中止授权：
//   - admin / ops：全部环境全状态放行
//   - pending_approval（撤回待审申请）：发起人本人，或通过环境部署授权
//   - pending / running（手动中止执行中部署）：生产环境仅管理员/运维；非生产环境允许管理员/运维或部署发起人本人
//   - approved（撤销已批准待执行的部署=否决审批）：仅管理员/运维或该部署的审批人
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
	if record.Status == model.DeploymentStatusPending || record.Status == model.DeploymentStatusRunning {
		if env.IsProduction {
			return errx.Forbidden("生产环境进行中的部署仅管理员或运维可中止")
		}
		if record.Operator == user.Username {
			return nil
		}
		return errx.Forbidden("仅管理员、运维或部署发起人可中止进行中的部署")
	}
	approval, err := s.approvals.FindByDeploymentID(ctx, record.ID)
	if err == nil && approval != nil {
		for _, approver := range approval.Approvers {
			if approver == user.Username || user.HasRole(approver) {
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
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode == "" {
		if in.RestoreValues {
			mode = RollbackModeFullDirectory
		} else {
			mode = RollbackModeImageOnly
		}
	}
	if mode != RollbackModeImageOnly && mode != RollbackModeFullDirectory {
		return nil, errx.Validation("回滚模式仅支持 image_only 或 full_directory")
	}
	restoreFullDir := mode == RollbackModeFullDirectory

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
	if err := EnforceAppEnvPermission(ctx, s.members, s.perms, user, app, env, EnvActionRollback); err != nil {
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
	source, err := rollbackDeploymentSource(live, deploymentSpec(current, app, target.ImageTag), current.ValuesPath != "", isTakeoverEnv(app, env.ID))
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

	if restoreFullDir && current.ValuesPath != "" {
		if strings.TrimSpace(target.GitCommitSHA) == "" {
			return nil, errx.Validation("该历史部署记录未保存 Git Commit SHA，不支持整目录还原，请改用仅回滚镜像模式")
		}
		current.RestoreValuesCommitSHA = target.GitCommitSHA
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
			ImageDigest:           target.ImageDigest,
			ChangeType:            model.DeploymentChangeTypeRollback,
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
		ImageDigest:           target.ImageDigest,
		ChangeType:            model.DeploymentChangeTypeRollback,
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
		zap.Bool("restore_values", in.RestoreValues && current.RestoreValuesCommitSHA != ""),
		zap.String("operator", user.Username),
	)
	return record, nil
}

// PromoteDeployment 环境晋升：将已验证成功的部署记录原样携带镜像版本与 Digest 晋升到另一 GitOps 环境。
// 内部委托 CreateDeployment，完整复用目标环境权限门禁、审批链、并发互斥、GitOps 写入与接管差异护栏。
func (s *DeploymentService) PromoteDeployment(ctx context.Context, sourceID string, in PromoteInput, user middleware.CurrentUser) (*model.DeploymentRecord, error) {
	targetEnvID := strings.TrimSpace(in.TargetEnvironmentID)
	if targetEnvID == "" {
		return nil, errx.Validation("请选择要晋升的目标环境")
	}
	source, err := s.deploys.FindByID(ctx, sourceID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("来源部署记录不存在")
		}
		return nil, err
	}
	if source.Status != model.DeploymentStatusSuccess {
		return nil, errx.Conflict("仅已成功上线的部署记录支持环境晋升（当前状态为 " + source.Status + "）")
	}
	if targetEnvID == source.EnvironmentID {
		return nil, errx.Validation("目标环境不能与来源环境相同")
	}
	targetEnv, err := s.envs.FindByID(ctx, targetEnvID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if targetEnv.IsHost() {
		return nil, errx.Validation("环境晋升仅支持 K8s / GitOps 目标环境")
	}
	if !targetEnv.IsActive {
		return nil, errx.Validation("环境已停用: " + targetEnv.Name)
	}
	app, err := s.apps.FindByID(ctx, source.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if err := EnforceAppEnvPermission(ctx, s.members, s.perms, user, app, targetEnv, EnvActionDeploy, EnvPermissionOptions{
		Force:      in.Force,
		IsPromoted: true,
	}); err != nil {
		return nil, err
	}
	if err := s.authorize(ctx, targetEnv, user); err != nil {
		return nil, err
	}
	if targetEnv.IsFrozen && (!in.Force || !user.IsAdmin()) {
		reason := strings.TrimSpace(targetEnv.FreezeReason)
		if reason == "" {
			reason = "环境已进入封网窗口"
		}
		return nil, errx.Conflict("目标环境 " + targetEnv.Name + " 已封网，暂停常规发版（" + reason + "）；紧急修复可由管理员开启强制发版或使用回滚").WithDetail(map[string]any{
			"is_frozen":     true,
			"freeze_reason": targetEnv.FreezeReason,
		})
	}
	syncedDigest, err := s.syncCrossRegistryImageIfNeeded(ctx, source, targetEnv, in.AutoSyncImage)
	if err != nil {
		return nil, err
	}
	if s.applicationSvc != nil {
		check := s.applicationSvc.VerifyImageTagForEnv(ctx, source.ApplicationID, source.EnvironmentID, targetEnvID, source.ImageTag)
		if check.Checked && !check.Exists {
			if check.SourceRepo != "" && check.TargetRepo != "" && !sameImageRepository(check.SourceRepo, check.TargetRepo) {
				return nil, errx.Validation(fmt.Sprintf(
					"目标环境（%s）镜像仓库 %s 中不存在版本 %s（来源环境 %s 使用仓库 %s），请先同步镜像至目标仓库后再晋升",
					targetEnv.Name, check.TargetRepo, source.ImageTag, source.EnvName(), check.SourceRepo,
				))
			}
			return nil, errx.Validation(fmt.Sprintf(
				"目标环境（%s）镜像仓库 %s 中不存在版本 %s，请确认镜像已推送后再晋升",
				targetEnv.Name, check.TargetRepo, source.ImageTag,
			))
		}
	}
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		shortID := source.ID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		desc = fmt.Sprintf("[晋升自 %s #%s] 镜像 %s", source.EnvName(), shortID, source.ImageTag)
	}
	return s.CreateDeployment(ctx, CreateDeploymentInput{
		ApplicationID:  source.ApplicationID,
		EnvironmentID:  targetEnvID,
		ImageTag:       source.ImageTag,
		ImageDigest:    syncedDigest,
		PromotedFromID: source.ID,
		Description:    desc,
		Force:          in.Force,
	}, user)
}

func (s *DeploymentService) ListDeployments(ctx context.Context, filter repository.DeploymentListFilter) (*repository.DeploymentListResult, error) {
	return s.deploys.List(ctx, filter)
}

// 同名 Webhook 只触发回读；有歧义时各记录按自己的绑定轮询。
func (s *DeploymentService) HandleArgoCDStatusChange(ctx context.Context, appName string) (*model.DeploymentRecord, bool, error) {
	record, err := s.deploys.FindUnambiguousActiveByArgoName(ctx, appName)
	if err != nil || record == nil || !deploymentCanTrack(record) {
		// 即使无在途部署记录，ArgoCD 状态变化（如外部同步收敛）也应失效漂移缓存
		s.notifyDriftChanged("")
		return record, false, err
	}
	s.statusCache.invalidateAppEnv(record.ApplicationID, record.EnvironmentID)
	s.notifyDriftChanged(record.EnvironmentID)
	terminal, liveApp, err := s.observeDeployment(ctx, record)
	if err != nil {
		return record, false, err
	}
	updated, err := s.recordDeploymentObservation(ctx, record, terminal, observedDeploymentFailureReason(record, terminal), liveApp)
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

func buildLifecycleAudit(ctx context.Context, user middleware.CurrentUser, action, resource, id, reason, ip string) (*model.AuditLog, error) {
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

func newLifecycleAudit(ctx context.Context, user middleware.CurrentUser, action, resource, id, reason, ip string) (*model.AuditLog, error) {
	if user.ID == "" || !user.IsAdmin() {
		return nil, errx.Forbidden("仅管理员可核对外部操作回执")
	}
	return buildLifecycleAudit(ctx, user, action, resource, id, reason, ip)
}

func newLiveCleanupAudit(ctx context.Context, user middleware.CurrentUser, action, resource, id, reason, ip string) (*model.AuditLog, error) {
	if user.ID == "" || !canLiveCleanupUser(user) {
		return nil, errx.Forbidden("实时清理仅管理员或运维可用；可仅删除平台记录")
	}
	return buildLifecycleAudit(ctx, user, action, resource, id, reason, ip)
}

func (s *DeploymentService) GetDeploymentStatus(ctx context.Context, id string) (*DeploymentStatusResult, error) {
	return s.getDeploymentStatus(ctx, id, nil)
}

// GetDeploymentStatusForUser 带调用方身份的部署状态查询（生产环境按 pods:logs 门禁决定是否返回快照内日志与事件）
func (s *DeploymentService) GetDeploymentStatusForUser(ctx context.Context, id string, user middleware.CurrentUser) (*DeploymentStatusResult, error) {
	return s.getDeploymentStatus(ctx, id, &user)
}

func (s *DeploymentService) getDeploymentStatus(ctx context.Context, id string, user *middleware.CurrentUser) (*DeploymentStatusResult, error) {
	record, err := s.deploys.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	s.attachQueuePosition(ctx, record)
	var approval *model.DeploymentApproval
	if s.approvals != nil {
		if found, aerr := s.approvals.FindByDeploymentID(ctx, record.ID); aerr == nil && found != nil {
			approval = found
		}
	}
	result := &DeploymentStatusResult{
		Record:           record,
		Snapshot:         s.sanitizeSnapshotForUser(ctx, record.Environment, user, record.TerminalSnapshot),
		Approval:         approval,
		AppliedAt:        record.AppliedAt,
		UnconfirmedWrite: record.UnconfirmedArgoWrite(),
	}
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
	if record.Application == nil {
		result.Error = "该部署关联的应用已删除，仅展示历史部署记录（无法查询实时 ArgoCD 状态）"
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
