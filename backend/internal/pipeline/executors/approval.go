package executors

import (
	"context"
	"errors"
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
	approvers := parseApproversConfig(tc.Node.Config["approvers"])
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
		return fmt.Errorf("审批超时未处理（截止 %s）", formatApprovalDeadline(approval.ExpiresAt))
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
			if a.Attempt != tc.Attempt {
				return model.ErrApprovalNotCurrent
			}
			switch a.Status {
			case model.ApprovalStatusApproved:
				e.reportApproved(tc, a)
				return nil
			case model.ApprovalStatusRejected:
				return fmt.Errorf("审批被拒绝（%s）", approvalRejectSummary(a))
			case model.ApprovalStatusExpired:
				return fmt.Errorf("审批超时未处理（截止 %s）", formatApprovalDeadline(a.ExpiresAt))
			case model.ApprovalStatusPending:
				if !a.ExpiresAt.After(time.Now()) {
					expired, err := e.approvals.ExpireForAttempt(ctx, a, tc.Lease)
					if errors.Is(err, pipeline.ErrLeaseLost) || errors.Is(err, model.ErrApprovalNotCurrent) {
						return err
					}
					if expired {
						return fmt.Errorf("审批超时未处理（截止 %s）", formatApprovalDeadline(a.ExpiresAt))
					}
				}
			}
		}
	}
}

func (e *ApprovalExecutor) ensureApproval(ctx context.Context, tc *pipeline.TaskContext, approvers []string, timeoutHours int) (*model.PipelineApproval, error) {
	approval, opened, err := e.approvals.OpenForAttempt(ctx, &model.PipelineApproval{
		RunID: tc.RunID.String(), NodeRunID: tc.NodeRunID.String(), Attempt: tc.Attempt,
		Approvers: model.StringList(approvers), ExpiresAt: time.Now().Add(time.Duration(timeoutHours) * time.Hour),
	}, tc.Lease)
	if err != nil {
		return nil, fmt.Errorf("打开当前轮次审批单失败: %w", err)
	}
	tc.SetExternalRef(approval.ID)
	if !opened {
		tc.WriteLog("复用当前轮次审批单（重启恢复）")
		return approval, nil
	}
	tc.WriteLog(fmt.Sprintf("第 %d 轮审批已开放，审批人: %s，截止: %s",
		tc.Attempt+1, strings.Join(approvers, ", "), formatApprovalDeadline(approval.ExpiresAt)))
	e.notifyApprovers(ctx, tc, approvers, approval)
	return approval, nil
}

// formatApprovalDeadline 统一按东八区（Asia/Shanghai）格式化审批截止时间并附带显式时区标注，
// 防止容器默认 UTC 导致 IM 通知群与日志出现“少 8 小时”的误判
func formatApprovalDeadline(t time.Time) string {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("UTC+8", 8*3600)
	}
	return t.In(loc).Format("2006-01-02 15:04:05") + " (UTC+8)"
}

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
		"expires_at":    formatApprovalDeadline(approval.ExpiresAt),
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
func parseApproversConfig(raw any) []string {
	switch v := raw.(type) {
	case string:
		return parseApprovers(v)
	case []string:
		return parseApprovers(strings.Join(v, ","))
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		return parseApprovers(strings.Join(parts, ","))
	default:
		return nil
	}
}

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
