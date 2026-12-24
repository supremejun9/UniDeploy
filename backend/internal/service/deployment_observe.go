package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

func (s *DeploymentService) observeDeployment(ctx context.Context, record *model.DeploymentRecord) (string, map[string]any, error) {
	binding, err := s.envBinding(ctx, record.Application, record.EnvironmentID)
	if err != nil {
		return "", nil, err
	}
	target, err := deploymentObservationTarget(record, binding)
	if err != nil {
		return "", nil, err
	}
	live, source, err := readDeploymentApplication(ctx, s.argo(record.Environment), record, target)
	if err != nil {
		return "", nil, err
	}
	terminal, err := observedDeploymentStatus(ctx, record, live, source)
	return terminal, live, err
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
	// 瞬态防误判：ArgoCD 仍有在途 Sync 操作（operation 非空或 Running/Terminating）时，
	// 无论当前残留状态是 Healthy+Synced 还是 Degraded，均不提前落终态，等待在途操作完成。
	if takeoverArgoOperationActive(live) {
		return "", nil
	}
	// Degraded + OutOfSync 且刚应用不久（2 分钟宽限内）说明新清单尚未完成同步，继续等待收敛。
	if terminal == model.DeploymentStatusFailed {
		if status.Sync != model.ArgoSyncSynced && record.AppliedAt != nil && time.Since(*record.AppliedAt) < 2*time.Minute {
			return "", nil
		}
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
		// 纯 GitOps 提交了明确 GitCommitSHA 时，若 ArgoCD 尚未同步到该 commit 且上次调谐时间
		// 早于 AppliedAt+2s（覆盖 Git 提交前已启动但在提交后刚落盘的在途旧 revision 调谐），
		// 说明看到的仍是旧 commit 的 Healthy+Synced，不得提前误判成功
		// （单仓并发提交导致 HEAD 推进到更新 commit 时 reconciledAt > AppliedAt+2s 会正常放行）。
		if terminal == model.DeploymentStatusSuccess && record.GitCommitSHA != "" &&
			status.SyncRevision != "" && status.SyncRevision != record.GitCommitSHA &&
			!status.ReconciledAt.IsZero() && record.AppliedAt != nil &&
			status.ReconciledAt.Before(record.AppliedAt.Add(2*time.Second)) {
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

func (s *DeploymentService) recordDeploymentObservation(ctx context.Context, record *model.DeploymentRecord, terminal string, errorMessage string, liveApp map[string]any) (bool, error) {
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
		s.onDeploymentTerminalWithLive(record, now, liveApp)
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
		terminal, liveApp, readErr := s.observeDeployment(readCtx, record)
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
		updated, err := s.recordDeploymentObservation(ctx, record, terminal, reason, liveApp)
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
	s.onDeploymentTerminalWithLive(record, finishedAt, nil)
}

func (s *DeploymentService) onDeploymentTerminalWithLive(record *model.DeploymentRecord, finishedAt time.Time, liveApp map[string]any) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	s.captureTerminalSnapshot(ctx, record, finishedAt, liveApp)
	metrics.ObserveDeploymentDuration(record.StartedAt, finishedAt)
	s.statusCache.invalidateAppEnv(record.ApplicationID, record.EnvironmentID)
	s.notifyDriftChanged(record.EnvironmentID)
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
