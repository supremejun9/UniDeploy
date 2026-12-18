package service

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// ApprovalService 生产部署审批：批准后自动执行部署，拒绝/超时则终止。
// 审批事件（requested/approved/rejected/expired）由 repository 在业务事务内发布，
// 通知转写（outbox）与出站 Webhook 由事件总线订阅者消费（R27）
type ApprovalService struct {
	approvals     *repository.ApprovalRepository
	deploys       *repository.DeploymentRepository
	deploymentSvc *DeploymentService
	// approvalExpire 孤儿审批清理窗口（纳秒）：平台设置可运行期热更新
	approvalExpire atomic.Int64
}

func NewApprovalService(
	approvals *repository.ApprovalRepository,
	deploys *repository.DeploymentRepository,
	deploymentSvc *DeploymentService,
	approvalExpire time.Duration,
) *ApprovalService {
	if approvalExpire <= 0 {
		approvalExpire = 24 * time.Hour
	}
	svc := &ApprovalService{
		approvals:     approvals,
		deploys:       deploys,
		deploymentSvc: deploymentSvc,
	}
	svc.approvalExpire.Store(int64(approvalExpire))
	return svc
}

// UpdateApprovalExpire 运行期热更新孤儿审批清理窗口（平台设置保存路径）
func (s *ApprovalService) UpdateApprovalExpire(d time.Duration) {
	if d <= 0 {
		return
	}
	s.approvalExpire.Store(int64(d))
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

// approvalMatchesActor 判断用户（用户名或任一有效角色）是否被指派到该审批单，或曾裁决过该审批单
func approvalMatchesActor(approval *model.DeploymentApproval, username string, roles []string) bool {
	if approval == nil {
		return false
	}
	if username != "" {
		if approval.Approvers.Contains(username) {
			return true
		}
		if approval.ApprovedBy != nil && *approval.ApprovedBy == username {
			return true
		}
		if approval.RejectedBy != nil && *approval.RejectedBy == username {
			return true
		}
	}
	for _, r := range roles {
		if r != "" && approval.Approvers.Contains(r) {
			return true
		}
	}
	return false
}

// IsPendingApprover 用户名或任一有效角色是否在该部署待处理审批单的审批人名单中
// （与审批事务 authorizeDeploymentDecision 同口径；已处理或无审批单返回 false）
func (s *ApprovalService) IsPendingApprover(ctx context.Context, deploymentID, username string, roles ...string) (bool, error) {
	approval, err := s.approvals.FindByDeploymentID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrApprovalNotFound) {
			return false, nil
		}
		return false, err
	}
	if approval.Status != model.ApprovalStatusPending {
		return false, nil
	}
	if username != "" && approval.Approvers.Contains(username) {
		return true, nil
	}
	for _, r := range roles {
		if r != "" && approval.Approvers.Contains(r) {
			return true, nil
		}
	}
	return false, nil
}

// CanViewApproval 判断非应用成员是否可只读查看该部署的审批单（含历史已审批/已拒绝/已过期记录）：
// 曾被指派在审批人名单中（按用户名或有效角色并集）或曾实际批准/拒绝者均可回看
func (s *ApprovalService) CanViewApproval(ctx context.Context, deploymentID, username string, roles []string) (bool, error) {
	approval, err := s.approvals.FindByDeploymentID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrApprovalNotFound) {
			return false, nil
		}
		return false, err
	}
	return approvalMatchesActor(approval, username, roles), nil
}

// Approve 审批通过：
//  1. 在审批事务内校验当前审批权限及审批人名单。
//  2. 审批单 → approved + 部署记录 → approved（单事务，避免半途失败留下死局），
//     approval.approved 事件随同一事务发布
//  3. 异步执行实际部署（不绑定 HTTP ctx：客户端断开/刷新不中断部署）
func (s *ApprovalService) Approve(ctx context.Context, deploymentID string, user middleware.CurrentUser, comment string) (*model.DeploymentRecord, error) {

	updated, err := s.approvals.ApproveTx(ctx, deploymentID, user.ID, comment)
	if err != nil {
		if errors.Is(err, model.ErrCannotApproveOwnDeployment) {
			return nil, errx.Forbidden("不允许审批自己发起的部署")
		}
		return nil, approvalDecisionError(err)
	}
	if !updated {
		return nil, errx.Conflict("审批已处理，请勿重复操作")
	}

	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		return nil, err
	}

	logger.L.Info("审批操作已处理",
		zap.String("deployment", deploymentID),
		zap.String("approver", user.Username),
		zap.String("record_status", record.Status),
	)

	// 单级路径 / 链收尾：部署已进入 approved，异步执行实际部署（不绑定 HTTP ctx：
	// 客户端断开/刷新不中断部署）；链模式中间步骤（推进 / all 记录一票）不触发执行
	if record.Status == model.DeploymentStatusApproved {
		record.Status = model.DeploymentStatusApproved
		// 异步执行部署（ArgoCD 调用 + 轮询）：审批请求立即返回 approved 记录，
		// 执行失败时 ExecuteApprovedDeployment 内部会将记录置为 failed 并通知；
		// 部署终态通知由终态收敛路径（publishTerminalEvent）负责。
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
	}

	return record, nil
}

// Reject 审批拒绝：校验通过后标记 rejected（事务内同步部署记录状态与事件发布）
func (s *ApprovalService) Reject(ctx context.Context, deploymentID string, user middleware.CurrentUser, comment string) (*model.DeploymentRecord, error) {
	if comment == "" {
		return nil, errx.Validation("拒绝时必须填写原因")
	}

	updated, err := s.approvals.RejectTx(ctx, deploymentID, user.ID, comment)
	if err != nil {
		return nil, approvalDecisionError(err)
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
		zap.String("rejecter", user.Username),
		zap.String("comment", comment),
	)
	return record, nil
}

func approvalDecisionError(err error) error {
	switch {
	case errors.Is(err, model.ErrDeploymentNotFound), errors.Is(err, model.ErrApprovalNotFound):
		return errx.NotFound("部署或审批单不存在")
	case errors.Is(err, model.ErrApprovalExpired):
		return errx.Conflict("审批已超时，无法继续操作")
	case errors.Is(err, model.ErrObsoleteDAGDeployment):
		return errx.Conflict("所属流水线已结束、取消或重试，此部署申请不能再审批")
	case errors.Is(err, model.ErrNotAnApprover):
		return errx.Forbidden("当前用户不在审批人列表中，无法执行审批")
	default:
		return err
	}
}

// GetApprovalSteps 审批链步骤（R22）：无链时返回空切片
func (s *ApprovalService) GetApprovalSteps(ctx context.Context, approvalID string) ([]model.ApprovalStep, error) {
	steps, err := s.approvals.FindStepsByApproval(ctx, approvalID)
	if err != nil {
		return nil, err
	}
	if steps == nil {
		steps = []model.ApprovalStep{}
	}
	return steps, nil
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
	orphans, err := s.approvals.ExpireOrphanPendingApprovals(ctx, time.Now(), time.Duration(s.approvalExpire.Load()))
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
