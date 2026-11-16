package executors

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
)

const (
	defaultApprovalTimeoutHours = 48 // 对齐平台部署审批默认时限
	approvalPollEvery           = 5 * time.Second
)

// ApprovalExecutor 人工审批节点：创建（或复用）审批单后阻塞轮询，
// 通过 → 节点 success（产出 APPROVED_BY / APPROVAL_COMMENT 供下游 ${VAR} 引用），
// 拒绝/超时 → 节点 failed。审批单持久化且 node_run_id 唯一：
// 平台重启后引擎重放恢复时按终态快返或续等，不重复建单。
// 建单成功后向通知 outbox 入队审批申请（复用既有可靠派发链路；
// 入队失败仅记节点日志，不阻断审批创建）
type ApprovalExecutor struct {
	approvals *repository.PipelineApprovalRepository
	outbox    *repository.OutboxRepository
	pipelines *repository.PipelineRepository
	apps      *repository.ApplicationRepository
	// PollInterval 审批单轮询节奏（默认 approvalPollEvery；测试注入短间隔）
	PollInterval time.Duration
}

var _ pipeline.TaskExecutor = (*ApprovalExecutor)(nil)

func NewApprovalExecutor(
	approvals *repository.PipelineApprovalRepository,
	outbox *repository.OutboxRepository,
	pipelines *repository.PipelineRepository,
	apps *repository.ApplicationRepository,
) *ApprovalExecutor {
	return &ApprovalExecutor{
		approvals:    approvals,
		outbox:       outbox,
		pipelines:    pipelines,
		apps:         apps,
		PollInterval: approvalPollEvery,
	}
}

func (e *ApprovalExecutor) Type() string { return model.NodeTypeApproval }

func (e *ApprovalExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	approvers := parseApprovers(configStr(tc.Node.Config, "approvers"))
	if len(approvers) == 0 {
		return fmt.Errorf("节点 config 缺少必填字段 %q", "approvers")
	}
	timeoutHours := defaultApprovalTimeoutHours
	if raw := configStr(tc.Node.Config, "timeout_hours"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return fmt.Errorf("timeout_hours 非法（正整数小时）: %q", raw)
		}
		timeoutHours = n
	}

	approval, err := e.ensureApproval(ctx, tc, approvers, timeoutHours)
	if err != nil {
		return err
	}

	// 终态快返：重启重放衔接（approved → success，rejected/expired → failed）
	switch approval.Status {
	case model.ApprovalStatusApproved:
		e.reportApproved(tc, approval)
		return nil
	case model.ApprovalStatusRejected:
		return fmt.Errorf("审批被拒绝（%s）", approvalRejectSummary(approval))
	case model.ApprovalStatusExpired:
		return fmt.Errorf("审批超时未处理（截止 %s）", approval.ExpiresAt.Format("2006-01-02 15:04:05"))
	}

	tc.WriteLog("等待审批中…")
	poll := e.PollInterval
	if poll <= 0 {
		poll = approvalPollEvery
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			a, err := e.approvals.FindByNodeRunID(ctx, tc.NodeRunID.String())
			if err != nil {
				continue // 读失败不判死，下一轮重试
			}
			switch a.Status {
			case model.ApprovalStatusApproved:
				e.reportApproved(tc, a)
				return nil
			case model.ApprovalStatusRejected:
				return fmt.Errorf("审批被拒绝（%s）", approvalRejectSummary(a))
			case model.ApprovalStatusExpired:
				return fmt.Errorf("审批超时未处理（截止 %s）", a.ExpiresAt.Format("2006-01-02 15:04:05"))
			default:
				// pending 且已过截止时间：先落 expired 终态再报错（超时判定看 expires_at）
				if time.Now().After(a.ExpiresAt) {
					_, _ = e.approvals.Expire(ctx, a.ID, time.Now())
					return fmt.Errorf("审批超时未处理（截止 %s）", a.ExpiresAt.Format("2006-01-02 15:04:05"))
				}
			}
		}
	}
}

// ensureApproval 幂等获取审批单（发现 40 修订复用口径）：
//   - 审批单 pending：继续等待（重启重放衔接 / 崩溃窗口 external_ref 未落库）
//   - 审批单已终态且节点行 external_ref 命中单据 ID：同一次执行的恢复重放，
//     按终态快返，不重复建单
//   - 审批单已终态且 ref 不命中（失败重试已清 external_ref、attempt+1）：
//     重试不沿用上一轮审批决策，原单重置为 pending 重新开放并重发审批通知
//     （node_run_id 唯一约束下复用同一行，保留单据连续性）
//
// 复用/重置路径均回写 SetExternalRef，重试清空后的审批单关联不丢失。
// 新建单成功后入队审批申请通知（复用既有单不重发，避免重启重放重复打扰审批人）
func (e *ApprovalExecutor) ensureApproval(ctx context.Context, tc *pipeline.TaskContext, approvers []string, timeoutHours int) (*model.PipelineApproval, error) {
	expiresAt := time.Now().Add(time.Duration(timeoutHours) * time.Hour)
	existing, err := e.approvals.FindByNodeRunID(ctx, tc.NodeRunID.String())
	if err == nil {
		sameExecution := existing.Status == model.ApprovalStatusPending
		if !sameExecution {
			node, nerr := e.pipelines.FindRunNodeByID(ctx, tc.NodeRunID.String())
			if nerr != nil {
				// 归属轮次无法判定时显式失败：盲目重置会把已通过的审批单打回 pending
				return nil, fmt.Errorf("读取节点运行行失败，无法判定审批单归属轮次: %w", nerr)
			}
			sameExecution = node.ExternalRef == existing.ID
		}
		if sameExecution {
			tc.SetExternalRef(existing.ID)
			tc.WriteLog("复用既有审批单（重启恢复）")
			return existing, nil
		}
		if _, rerr := e.approvals.ResetPending(ctx, existing.ID, expiresAt); rerr != nil {
			return nil, fmt.Errorf("重置审批单失败: %w", rerr)
		}
		existing.Status = model.ApprovalStatusPending
		existing.ExpiresAt = expiresAt
		tc.SetExternalRef(existing.ID)
		tc.WriteLog("重试不沿用上一轮审批决策，审批单已重新开放")
		e.notifyApprovers(ctx, tc, approvers, existing)
		return existing, nil
	}
	approval := &model.PipelineApproval{
		RunID:     tc.RunID.String(),
		NodeRunID: tc.NodeRunID.String(),
		Approvers: model.StringList(approvers),
		ExpiresAt: expiresAt,
	}
	if err := e.approvals.Create(ctx, approval); err != nil {
		return nil, fmt.Errorf("创建审批单失败: %w", err)
	}
	tc.SetExternalRef(approval.ID)
	tc.WriteLog(fmt.Sprintf("审批单已创建，审批人: %s，截止: %s",
		strings.Join(approvers, ", "), approval.ExpiresAt.Format("2006-01-02 15:04:05")))
	e.notifyApprovers(ctx, tc, approvers, approval)
	return approval, nil
}

// notifyApprovers 审批申请通知入队：payload 携带流水线名/运行 ID/节点名/审批人/截止时间，
// 派发端按 pipeline 主题渲染「流水线节点审批」文案。入队失败仅记节点日志，
// 不阻断审批创建（审批单已落库，缺失通知只影响提醒时效）
func (e *ApprovalExecutor) notifyApprovers(ctx context.Context, tc *pipeline.TaskContext, approvers []string, approval *model.PipelineApproval) {
	if e.outbox == nil {
		return
	}
	payload := model.JSONValue{
		"pipeline_name": e.pipelineName(ctx, tc.Node.PipelineID),
		"run_id":        tc.RunID.String(),
		"node_name":     tc.Node.NodeName,
		"approvers":     model.StringList(approvers),
		"expires_at":    approval.ExpiresAt.Format("2006-01-02 15:04:05"),
	}
	if err := e.outbox.EnqueuePipelineApprovalRequest(ctx, tc.RunID.String(), payload); err != nil {
		tc.WriteLog("审批申请通知入队失败（不影响审批）: " + err.Error())
	}
}

// pipelineName 流水线展示名：pipeline → 应用名两跳查询；任一失败回退 pipeline ID
// （通知是尽力而为的提醒，查询失败不应影响审批主流程）
func (e *ApprovalExecutor) pipelineName(ctx context.Context, pipelineID string) string {
	name := pipelineID
	if e.pipelines != nil {
		pl, err := e.pipelines.FindByID(ctx, pipelineID)
		if err != nil {
			return name
		}
		if e.apps != nil {
			if app, err := e.apps.FindByID(ctx, pl.ApplicationID); err == nil {
				name = app.Name
			}
		}
	}
	return name
}

func (e *ApprovalExecutor) reportApproved(tc *pipeline.TaskContext, approval *model.PipelineApproval) {
	by := ""
	if approval.ApprovedBy != nil {
		by = *approval.ApprovedBy
	}
	comment := ""
	if approval.Comment != nil {
		comment = *approval.Comment
	}
	tc.ReportOutput("APPROVED_BY", by)
	tc.ReportOutput("APPROVAL_COMMENT", comment)
	tc.WriteLog(fmt.Sprintf("审批已通过（%s）", by))
}

// parseApprovers 逗号分隔审批人列表：trim + 去空
func parseApprovers(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func approvalRejectSummary(a *model.PipelineApproval) string {
	by := ""
	if a.RejectedBy != nil {
		by = *a.RejectedBy
	}
	comment := ""
	if a.Comment != nil {
		comment = *a.Comment
	}
	if comment == "" {
		return by
	}
	return by + "：" + comment
}
