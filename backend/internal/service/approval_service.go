package service

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// ApprovalService 生产部署审批：批准后自动执行部署，拒绝/超时则终止
type ApprovalService struct {
	approvals      *repository.ApprovalRepository
	deploys        *repository.DeploymentRepository
	deploymentSvc  *DeploymentService
	notifier       notification.Notifier
	outbox         *repository.OutboxRepository
	approvalExpire time.Duration
}

func NewApprovalService(
	approvals *repository.ApprovalRepository,
	deploys *repository.DeploymentRepository,
	deploymentSvc *DeploymentService,
	notifier notification.Notifier,
	approvalExpire time.Duration,
) *ApprovalService {
	if notifier == nil {
		notifier = &notification.NoopNotifier{}
	}
	if approvalExpire <= 0 {
		approvalExpire = 24 * time.Hour
	}
	return &ApprovalService{
		approvals:      approvals,
		deploys:        deploys,
		deploymentSvc:  deploymentSvc,
		notifier:       notifier,
		approvalExpire: approvalExpire,
	}
}

// SetOutbox 注入通知 outbox（可选）：注入后审批结果通知先落库再异步派发
func (s *ApprovalService) SetOutbox(o *repository.OutboxRepository) {
	s.outbox = o
}

// GetApproval 获取审批详情
func (s *ApprovalService) GetApproval(ctx context.Context, deploymentID string) (*model.DeploymentApproval, error) {
	if _, err := s.deploys.FindByID(ctx, deploymentID); err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	approval, err := s.approvals.FindByDeploymentID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrApprovalNotFound) {
			return nil, errx.NotFound("该部署未关联审批单")
		}
		return nil, err
	}
	return approval, nil
}

// Approve 审批通过：
// 1. 校验当前用户在审批人列表中（403）
// 2. 审批单 → approved + 部署记录 → approved（单事务，避免半途失败留下死局）
// 3. 异步执行实际部署（不绑定 HTTP ctx：客户端断开/刷新不中断部署）
// 4. 通知发起人审批结果（走 outbox）
func (s *ApprovalService) Approve(ctx context.Context, deploymentID string, currentUser string, comment string) (*model.DeploymentRecord, error) {
	if _, err := s.loadPendingApproval(ctx, deploymentID, currentUser); err != nil {
		return nil, err
	}

	updated, err := s.approvals.ApproveTx(ctx, deploymentID, currentUser)
	if err != nil {
		if errors.Is(err, model.ErrCannotApproveOwnDeployment) {
			return nil, errx.Forbidden("不允许审批自己发起的部署")
		}
		return nil, err
	}
	if !updated {
		return nil, errx.Conflict("审批已处理，请勿重复操作")
	}

	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		return nil, err
	}
	record.Status = model.DeploymentStatusApproved

	logger.L.Info("审批通过，异步执行部署",
		zap.String("deployment", deploymentID),
		zap.String("approver", currentUser),
	)

	// 异步执行部署（ArgoCD 调用 + 轮询）：审批请求立即返回 approved 记录，
	// 执行失败时 ExecuteApprovedDeployment 内部会将记录置为 failed 并通知；
	// 部署终态通知由轮询/Webhook 收敛路径（notifyTerminal）负责。
	// 审批请求 ctx 的 request_id + deployment_id 显式透传至异步 ctx，日志全链路可检索
	goSafe("approval.execute", func() {
		execCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		execCtx = logger.WithDeploymentID(execCtx, deploymentID)
		if requestID := logger.RequestIDFrom(ctx); requestID != "" {
			execCtx = logger.WithRequestID(execCtx, requestID)
		}
		if _, err := s.deploymentSvc.ExecuteApprovedDeployment(execCtx, deploymentID); err != nil {
			logger.WithCtx(execCtx).Error("审批通过的部署执行失败", zap.Error(err))
		}
	})

	s.enqueueResult(record, model.ApprovalStatusApproved, comment)
	return record, nil
}

// Reject 审批拒绝：校验通过后标记 rejected（事务内同步部署记录状态），通知发起人
func (s *ApprovalService) Reject(ctx context.Context, deploymentID string, currentUser string, comment string) (*model.DeploymentRecord, error) {
	if _, err := s.loadPendingApproval(ctx, deploymentID, currentUser); err != nil {
		return nil, err
	}
	if comment == "" {
		return nil, errx.Validation("拒绝时必须填写原因")
	}

	updated, err := s.approvals.RejectTx(ctx, deploymentID, currentUser, comment)
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, errx.Conflict("审批已处理，请勿重复操作")
	}
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		return nil, err
	}

	logger.L.Info("审批拒绝",
		zap.String("deployment", deploymentID),
		zap.String("rejecter", currentUser),
		zap.String("comment", comment),
	)
	s.enqueueResult(record, model.ApprovalStatusRejected, comment)
	return record, nil
}

// loadPendingApproval 校验：部署存在、审批单存在、当前用户在审批人列表中
func (s *ApprovalService) loadPendingApproval(ctx context.Context, deploymentID string, currentUser string) (*model.DeploymentApproval, error) {
	approval, err := s.approvals.FindByDeploymentID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrApprovalNotFound) {
			return nil, errx.NotFound("该部署未关联审批单")
		}
		return nil, err
	}
	if !approval.Approvers.Contains(currentUser) {
		return nil, errx.Forbidden("当前用户不在审批人列表中，无法执行审批")
	}
	return approval, nil
}

// enqueueResult 审批结果通知：优先走 outbox（可靠投递），否则进程内异步直发
func (s *ApprovalService) enqueueResult(record *model.DeploymentRecord, status string, comment string) {
	if s.outbox != nil {
		if err := s.outbox.EnqueueApprovalResult(context.Background(), record.ID, status, comment); err != nil {
			logger.L.Warn("审批结果通知写入 outbox 失败，退化为直发",
				zap.String("deployment", record.ID), zap.Error(err))
		} else {
			return
		}
	}
	goSafe("approval.notifyResult", func() {
		if err := s.notifier.Send(context.Background(), notification.NotificationPayload{
			Topic:      model.OutboxTopicApprovalResult,
			Deployment: record,
			Status:     status,
			Comment:    comment,
		}); err != nil {
			logger.L.Warn("审批结果通知直发失败",
				zap.String("deployment", record.ID), zap.Error(err))
		}
	})
}

// AutoExpire 定时任务：将超时未审批的审批单标记为 expired，
// 关联的部署记录置为 rejected；并清理无审批单的孤儿 pending_approval 记录。
// 建议每 10 分钟执行一次。
func (s *ApprovalService) AutoExpire(ctx context.Context) (int64, error) {
	// 扫描任务自身携带 trace_id，后续派生的执行/收敛日志（含子 goroutine）同链路可检索
	ctx = logger.WithTraceID(ctx, "approval-auto-expire")
	expired, err := s.approvals.ExpireOverdue(ctx, time.Now())
	if err != nil {
		return 0, err
	}
	if expired > 0 {
		logger.WithCtx(ctx).Warn("存在超时未审批的部署申请，已自动拒绝", zap.Int64("count", expired))
	}
	// 孤儿兜底：无审批单的 pending_approval 会永久占用 app+env 互斥索引，
	// 以审批时限为窗口判定（超窗仍未有审批单即孤儿）
	orphans, err := s.approvals.ExpireOrphanPendingApprovals(ctx, time.Now(), s.approvalExpire)
	if err != nil {
		logger.WithCtx(ctx).Error("清理孤儿 pending_approval 失败", zap.Error(err))
	} else if orphans > 0 {
		logger.WithCtx(ctx).Warn("已清理无审批单的孤儿 pending_approval 部署记录", zap.Int64("count", orphans))
	}
	// approved 卡死兜底：审批通过后执行丢失（进程崩溃/执行 goroutine panic 漏网）的记录
	// 会永久停留在 approved 并占用 app+env 在途部署互斥索引，超窗即收敛为 failed
	stale, err := s.deploymentSvc.FailStaleApprovedDeployments(ctx, ApprovedExecuteTimeout)
	if err != nil {
		logger.WithCtx(ctx).Error("清理滞留 approved 的部署记录失败", zap.Error(err))
	} else if stale > 0 {
		logger.WithCtx(ctx).Warn("已收敛长时间未执行的 approved 部署记录",
			zap.Int64("count", stale), zap.Duration("timeout", ApprovedExecuteTimeout))
	}
	return expired, nil
}
