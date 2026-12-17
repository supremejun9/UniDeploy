package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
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
func (s *PipelineApprovalService) loadNodeApproval(ctx context.Context, runID, nodeRunID string) (*model.PipelineApproval, *model.PipelineRunNode, error) {
	node, err := s.pipelines.FindRunNodeByID(ctx, nodeRunID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNodeNotFound) {
			return nil, nil, errx.NotFound("运行节点不存在")
		}
		return nil, nil, err
	}
	if node.RunID != runID {
		return nil, nil, errx.NotFound("运行节点不存在")
	}
	approval, err := s.approvals.FindByNodeRunID(ctx, nodeRunID)
	if err != nil {
		if errors.Is(err, model.ErrApprovalNotFound) {
			return nil, nil, errx.NotFound("该节点未关联审批单")
		}
		return nil, nil, err
	}
	return approval, node, nil
}

// ListApprovals 分页列出 DAG 流水线审批单（统一「待审批」中心与侧栏角标计数）
func (s *PipelineApprovalService) ListApprovals(ctx context.Context, filter repository.PipelineApprovalFilter) (*repository.PipelineApprovalPage, error) {
	status := strings.TrimSpace(filter.Status)
	if status != "" {
		switch status {
		case model.ApprovalStatusPending, model.ApprovalStatusApproved, model.ApprovalStatusRejected, model.ApprovalStatusExpired:
		default:
			return nil, errx.Validation("status 仅支持 pending/approved/rejected/expired")
		}
	}
	filter.Status = status
	return s.approvals.List(ctx, filter)
}

// GetNodeApproval 审批单详情（运行详情页审批面板数据源）
func (s *PipelineApprovalService) GetNodeApproval(ctx context.Context, runID, nodeRunID string) (*model.PipelineApproval, error) {
	approval, node, err := s.loadNodeApproval(ctx, runID, nodeRunID)
	if err == nil && (node.Status == model.NodeStatusPending || node.Status == model.NodeStatusRunning) && approval.Attempt != node.Attempt {
		return nil, errx.NotFound("当前轮次尚未关联审批单")
	}
	return approval, err
}

func (s *PipelineApprovalService) ApproveNode(ctx context.Context, runID, nodeRunID string, user middleware.CurrentUser, attempt int, comment string) (*model.PipelineApproval, error) {
	return s.decideNode(ctx, runID, nodeRunID, user, attempt, model.ApprovalStatusApproved, comment)
}

func (s *PipelineApprovalService) RejectNode(ctx context.Context, runID, nodeRunID string, user middleware.CurrentUser, attempt int, comment string) (*model.PipelineApproval, error) {
	if strings.TrimSpace(comment) == "" {
		return nil, errx.Validation("拒绝时必须填写原因")
	}
	return s.decideNode(ctx, runID, nodeRunID, user, attempt, model.ApprovalStatusRejected, comment)
}

func (s *PipelineApprovalService) decideNode(ctx context.Context, runID, nodeRunID string, user middleware.CurrentUser, attempt int, decision, comment string) (*model.PipelineApproval, error) {
	if _, err := uuid.Parse(runID); err != nil {
		return nil, errx.NotFound("流水线运行记录不存在")
	}
	if _, err := uuid.Parse(nodeRunID); err != nil {
		return nil, errx.NotFound("运行节点不存在")
	}
	approval, err := s.approvals.Decide(ctx, runID, nodeRunID, attempt, decision, user.ID, comment)
	switch {
	case errors.Is(err, model.ErrPipelineRunNotFound):
		return nil, errx.NotFound("流水线运行记录不存在")
	case errors.Is(err, model.ErrPipelineRunNodeNotFound):
		return nil, errx.NotFound("运行节点不存在")
	case errors.Is(err, model.ErrApprovalNotFound):
		return nil, errx.NotFound("该节点未关联审批单")
	case errors.Is(err, model.ErrApprovalNotCurrent):
		return nil, errx.Conflict("审批轮次或运行状态已变化，请刷新后确认")
	case errors.Is(err, model.ErrCannotApproveOwnRun):
		return nil, errx.Forbidden("不允许审批自己发起的流水线运行")
	default:
		return approval, approvalDecisionError(err)
	}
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
	err := notification.SendWebhookText(ctx, format, req.WebhookURL, msg)
	if errors.Is(err, netguard.ErrNotAllowed) {
		// 用户可纠正的目标配置问题，返回 400；固定文案不回显解析出的 IP
		return errx.Validation("Webhook 目标地址不允许：不得指向内网/回环/链路本地/云元数据地址（含重定向目标）；如确需访问，请联系运维配置 OUTBOUND_WEBHOOK_ALLOWLIST")
	}
	if err != nil {
		// webhook 拒绝/HTTP 非 200/网络错误等均为用户可纠正的配置问题，映射 400 并透出真实原因
		return errx.Validation("通知发送失败: " + err.Error())
	}
	return nil
}
