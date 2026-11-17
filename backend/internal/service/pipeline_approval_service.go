package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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

// GetNodeApproval 审批单详情（运行详情页审批面板数据源）
func (s *PipelineApprovalService) GetNodeApproval(ctx context.Context, runID, nodeRunID string) (*model.PipelineApproval, error) {
	approval, _, err := s.loadNodeApproval(ctx, runID, nodeRunID)
	return approval, err
}

// ensureDecidable 裁决前置守卫（发现 39）：审批接口此前只看单据自身状态，
// 不看运行态与截止时间——aborted 运行的 gate 仍可被审批通过翻成 approved。
// 收敛：① run 已终态或节点已终态 → 409 审批不再生效；② pending 单已过
// 截止时间 → 先落 expired 再 409。返回审批单与运行行（Approve 的自审批防护用）
func (s *PipelineApprovalService) ensureDecidable(ctx context.Context, runID, nodeRunID string) (*model.PipelineApproval, *model.PipelineRun, error) {
	approval, node, err := s.loadNodeApproval(ctx, runID, nodeRunID)
	if err != nil {
		return nil, nil, err
	}
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, nil, err
	}
	if model.IsTerminalPipelineStatus(run.Status) {
		return nil, nil, errx.Conflict("流水线运行已结束，审批不再生效")
	}
	switch node.Status {
	case model.NodeStatusSuccess, model.NodeStatusFailed, model.NodeStatusAborted, model.NodeStatusSkipped:
		return nil, nil, errx.Conflict("运行节点已结束，审批不再生效")
	}
	if approval.Status == model.ApprovalStatusPending && time.Now().After(approval.ExpiresAt) {
		_, _ = s.approvals.Expire(ctx, approval.ID, time.Now())
		return nil, nil, errx.Conflict("审批已超过截止时间")
	}
	return approval, run, nil
}

// ensureNotRunTrigger 自审批防护：审批人是运行发起人（pipeline_runs.triggered_by
// 存 username）时拒绝通过操作，文案对齐部署审批先例
func (s *PipelineApprovalService) ensureNotRunTrigger(run *model.PipelineRun, user middleware.CurrentUser) error {
	if run.TriggeredBy == user.Username {
		return errx.Forbidden("不允许审批自己发起的流水线运行")
	}
	return nil
}

// ApproveNode 审批通过：裁决守卫（运行态/节点态/截止时间，发现 39）→
// 自审批防护 → pending 条件更新；已处理报 409。
// 自审批防护对齐部署审批基线（operator != approver）：发起人不可通过自己
// 发起的运行，校验先于 approvers 命中判定，username 与 role 两条命中路径
// 均被拦截。reject 无此限制（部署审批 Reject 语义允许发起人拒绝）
func (s *PipelineApprovalService) ApproveNode(ctx context.Context, runID, nodeRunID string, user middleware.CurrentUser, comment string) (*model.PipelineApproval, error) {
	approval, run, err := s.ensureDecidable(ctx, runID, nodeRunID)
	if err != nil {
		return nil, err
	}
	if err := s.ensureNotRunTrigger(run, user); err != nil {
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

// RejectNode 审批拒绝：意见必填（对齐部署审批），裁决守卫同 ApproveNode
func (s *PipelineApprovalService) RejectNode(ctx context.Context, runID, nodeRunID string, user middleware.CurrentUser, comment string) (*model.PipelineApproval, error) {
	if strings.TrimSpace(comment) == "" {
		return nil, errx.Validation("拒绝时必须填写原因")
	}
	approval, _, err := s.ensureDecidable(ctx, runID, nodeRunID)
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
	err := notification.SendWebhookText(ctx, format, req.WebhookURL, msg)
	if errors.Is(err, netguard.ErrNotAllowed) {
		// 用户可纠正的目标配置问题，返回 400；固定文案不回显解析出的 IP
		return errx.Validation("Webhook 目标地址不允许：不得指向内网/回环/链路本地/云元数据地址（含重定向目标）；如确需访问，请联系运维配置 OUTBOUND_WEBHOOK_ALLOWLIST")
	}
	return err
}
