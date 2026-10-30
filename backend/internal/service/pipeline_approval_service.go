package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// PipelineApprovalService DAG approval 节点的人工审批：
// 审批人判定与部署审批一致（approvers 命中用户名或角色，无 admin 例外），
// 幂等护栏靠 repository 条件更新（仅 pending 可操作）
type PipelineApprovalService struct {
	approvals *repository.PipelineApprovalRepository
	pipelines *repository.PipelineRepository
}

func NewPipelineApprovalService(
	approvals *repository.PipelineApprovalRepository,
	pipelines *repository.PipelineRepository,
) *PipelineApprovalService {
	return &PipelineApprovalService{approvals: approvals, pipelines: pipelines}
}

// loadNodeApproval 归属与状态校验：节点运行行存在且属于该 run（否则 404），
// 审批单存在（否则 404「该节点未关联审批单」）
func (s *PipelineApprovalService) loadNodeApproval(ctx context.Context, runID, nodeRunID string) (*model.PipelineApproval, error) {
	node, err := s.pipelines.FindRunNodeByID(ctx, nodeRunID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNodeNotFound) {
			return nil, errx.NotFound("运行节点不存在")
		}
		return nil, err
	}
	if node.RunID != runID {
		return nil, errx.NotFound("运行节点不存在")
	}
	approval, err := s.approvals.FindByNodeRunID(ctx, nodeRunID)
	if err != nil {
		if errors.Is(err, model.ErrApprovalNotFound) {
			return nil, errx.NotFound("该节点未关联审批单")
		}
		return nil, err
	}
	return approval, nil
}

// GetNodeApproval 审批单详情（运行详情页审批面板数据源）
func (s *PipelineApprovalService) GetNodeApproval(ctx context.Context, runID, nodeRunID string) (*model.PipelineApproval, error) {
	return s.loadNodeApproval(ctx, runID, nodeRunID)
}

// ApproveNode 审批通过：校验审批人 → pending 条件更新；已处理报 409
func (s *PipelineApprovalService) ApproveNode(ctx context.Context, runID, nodeRunID string, user middleware.CurrentUser, comment string) (*model.PipelineApproval, error) {
	approval, err := s.loadNodeApproval(ctx, runID, nodeRunID)
	if err != nil {
		return nil, err
	}
	if !approval.Approvers.Contains(user.Username) && !approval.Approvers.Contains(user.Role) {
		return nil, errx.Forbidden("当前用户不在审批人列表中，无法执行审批")
	}
	if approval.Status != model.ApprovalStatusPending {
		return nil, errx.Conflict("审批已处理，请勿重复操作")
	}
	ok, err := s.approvals.Decide(ctx, approval.ID, model.ApprovalStatusApproved, user.Username, comment)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errx.Conflict("审批已处理，请勿重复操作")
	}
	return s.approvals.FindByNodeRunID(ctx, nodeRunID)
}

// RejectNode 审批拒绝：意见必填（对齐部署审批），其余同 ApproveNode
func (s *PipelineApprovalService) RejectNode(ctx context.Context, runID, nodeRunID string, user middleware.CurrentUser, comment string) (*model.PipelineApproval, error) {
	if strings.TrimSpace(comment) == "" {
		return nil, errx.Validation("拒绝时必须填写原因")
	}
	approval, err := s.loadNodeApproval(ctx, runID, nodeRunID)
	if err != nil {
		return nil, err
	}
	if !approval.Approvers.Contains(user.Username) && !approval.Approvers.Contains(user.Role) {
		return nil, errx.Forbidden("当前用户不在审批人列表中，无法执行审批")
	}
	if approval.Status != model.ApprovalStatusPending {
		return nil, errx.Conflict("审批已处理，请勿重复操作")
	}
	ok, err := s.approvals.Decide(ctx, approval.ID, model.ApprovalStatusRejected, user.Username, comment)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errx.Conflict("审批已处理，请勿重复操作")
	}
	return s.approvals.FindByNodeRunID(ctx, nodeRunID)
}

// TestNotifyRequest 编辑器「测试发送」请求体
type TestNotifyRequest struct {
	WebhookURL string `json:"webhook_url"`
	Format     string `json:"format"`
	Message    string `json:"message"`
}

// TestNotify 编辑器节点测试发送：进程内直发一次文本消息并返回结果
func (s *PipelineApprovalService) TestNotify(ctx context.Context, req TestNotifyRequest) error {
	format := strings.TrimSpace(req.Format)
	if format == "" {
		format = notification.WebhookFormatWecom
	}
	if !notification.IsValidWebhookFormat(format) {
		return errx.Validation(fmt.Sprintf("不支持的通知格式 %q（wecom/dingtalk/feishu）", format))
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		return errx.Validation("消息内容为空")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	return notification.SendWebhookText(ctx, format, req.WebhookURL, msg)
}
