package service

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

func (s *DeploymentService) authorize(ctx context.Context, env *model.Environment, user middleware.CurrentUser) error {
	if !env.IsProduction || user.IsSystemActor() {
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
	if !env.IsProduction || user.IsSystemActor() || user.HasRole(model.RoleAdmin) || user.HasRole(model.RoleOps) {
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
	// 登记到本实例在途执行集：防止周期孤儿扫描 SweepOrphanedDeployments 或并发手动 Sync
	// 与正在执行的审批部署竞态重复触发
	if _, already := s.executing.LoadOrStore(deploymentID, struct{}{}); already {
		return nil, errx.Conflict("部署记录正在执行中，请勿重复触发")
	}
	defer s.executing.Delete(deploymentID)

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
		if rec, rerr := s.deploys.FindByID(ctx, recordID); rerr == nil && rec != nil {
			s.computeAndPersistFailureDiagnosis(ctx, rec)
		}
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
	if !deploymentCanTrack(record) || !s.pollingAllowed() {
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
				terminal, liveApp, err := s.observeDeployment(ctx, current)
				if err == nil {
					_, err = s.recordDeploymentObservation(ctx, current, terminal, observedDeploymentFailureReason(current, terminal), liveApp)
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
