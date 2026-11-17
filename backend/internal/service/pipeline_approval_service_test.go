package service

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// seedNodeApprovalFixture 迁移所需表并创建 run + node_run + 审批单
func seedNodeApprovalFixture(t *testing.T, status string, approvers model.StringList) *model.PipelineApproval {
	t.Helper()
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineRun{}, &model.PipelineRunNode{}, &model.PipelineApproval{}); err != nil {
		t.Fatalf("迁移表失败: %v", err)
	}
	_, pipeline := seedPipelineFixture(t, db, nil)
	def := &model.PipelineNode{PipelineID: pipeline.ID, NodeName: "approval-1", NodeType: model.NodeTypeApproval}
	if err := db.Create(def).Error; err != nil {
		t.Fatalf("创建节点定义失败: %v", err)
	}
	run := &model.PipelineRun{PipelineID: pipeline.ID, Provider: model.PipelineProviderDAG, Status: model.PipelineRunStatusRunning}
	if err := db.Create(run).Error; err != nil {
		t.Fatalf("创建运行失败: %v", err)
	}
	node := &model.PipelineRunNode{RunID: run.ID, NodeID: def.ID, NodeName: "approval-1", NodeType: model.NodeTypeApproval, Status: model.NodeStatusRunning}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("创建运行节点失败: %v", err)
	}
	approval := &model.PipelineApproval{
		RunID: run.ID, NodeRunID: node.ID, Status: status,
		Approvers: approvers, ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := db.Create(approval).Error; err != nil {
		t.Fatalf("创建审批单失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", approval.ID).Delete(&model.PipelineApproval{})
		db.Unscoped().Where("run_id = ?", run.ID).Delete(&model.PipelineRunNode{})
		db.Unscoped().Where("id = ?", run.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Where("id = ?", def.ID).Delete(&model.PipelineNode{})
	})
	return approval
}

func newNodeApprovalService(t *testing.T) *PipelineApprovalService {
	t.Helper()
	db := testServiceDB(t)
	return NewPipelineApprovalService(repository.NewPipelineApprovalRepository(db), repository.NewPipelineRepository(db))
}

func TestApproveNodeApprovalChecks(t *testing.T) {
	svc := newNodeApprovalService(t)
	approval := seedNodeApprovalFixture(t, model.ApprovalStatusPending, model.StringList{"alice", "ops"})
	ctx := context.Background()

	// 归属 404：nodeRun 与 run 不匹配
	if _, err := svc.ApproveNode(ctx, "not-this-run", approval.NodeRunID, middleware.CurrentUser{Username: "alice"}, ""); errx.Code(err) != 40401 {
		t.Errorf("run 不匹配应 404，got %v", err)
	}
	// 非审批人 403
	if _, err := svc.ApproveNode(ctx, approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "mallory"}, ""); errx.Code(err) != 40301 {
		t.Errorf("非审批人应 403，got %v", err)
	}
	// 角色命中放行
	got, err := svc.ApproveNode(ctx, approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "wang", Role: "ops"}, "ok")
	if err != nil {
		t.Fatalf("角色命中应通过，got %v", err)
	}
	if got.Status != model.ApprovalStatusApproved || *got.ApprovedBy != "wang" {
		t.Errorf("应为 approved/wang，got %s/%v", got.Status, got.ApprovedBy)
	}
	// 已处理 409
	if _, err := svc.ApproveNode(ctx, approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "alice"}, ""); errx.Code(err) != 40901 {
		t.Errorf("重复审批应 409，got %v", err)
	}
}

// 发现 39：审批接口裁决守卫——run 已终态、节点已终态、已过截止时间均拒绝，
// 审批单不得被翻成 approved
func TestApproveNodeDecidableGuards(t *testing.T) {
	svc := newNodeApprovalService(t)
	db := testServiceDB(t)
	ctx := context.Background()

	t.Run("run已aborted拒绝审批", func(t *testing.T) {
		approval := seedNodeApprovalFixture(t, model.ApprovalStatusPending, model.StringList{"alice"})
		if err := db.Model(&model.PipelineRun{}).Where("id = ?", approval.RunID).
			Update("status", model.PipelineRunStatusAborted).Error; err != nil {
			t.Fatalf("置 run aborted 失败: %v", err)
		}
		if _, err := svc.ApproveNode(ctx, approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "alice"}, ""); errx.Code(err) != 40901 {
			t.Errorf("aborted 运行应 409 拒绝审批，got %v", err)
		}
		var fresh model.PipelineApproval
		db.Where("id = ?", approval.ID).First(&fresh)
		if fresh.Status != model.ApprovalStatusPending {
			t.Errorf("被拒审批单不得被改写，实际 %s", fresh.Status)
		}
	})

	t.Run("节点已终态拒绝审批", func(t *testing.T) {
		approval := seedNodeApprovalFixture(t, model.ApprovalStatusPending, model.StringList{"alice"})
		if err := db.Model(&model.PipelineRunNode{}).Where("id = ?", approval.NodeRunID).
			Update("status", model.NodeStatusAborted).Error; err != nil {
			t.Fatalf("置节点 aborted 失败: %v", err)
		}
		if _, err := svc.ApproveNode(ctx, approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "alice"}, ""); errx.Code(err) != 40901 {
			t.Errorf("终态节点应 409 拒绝审批，got %v", err)
		}
	})

	t.Run("已过截止时间先过期再拒绝", func(t *testing.T) {
		approval := seedNodeApprovalFixture(t, model.ApprovalStatusPending, model.StringList{"alice"})
		if err := db.Model(&model.PipelineApproval{}).Where("id = ?", approval.ID).
			Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
			t.Fatalf("置过期时间失败: %v", err)
		}
		if _, err := svc.ApproveNode(ctx, approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "alice"}, ""); errx.Code(err) != 40901 {
			t.Errorf("过期审批应 409 拒绝，got %v", err)
		}
		var fresh model.PipelineApproval
		db.Where("id = ?", approval.ID).First(&fresh)
		if fresh.Status != model.ApprovalStatusExpired {
			t.Errorf("过期审批单应被落 expired，实际 %s", fresh.Status)
		}
	})

	t.Run("reject同样受终态守卫约束", func(t *testing.T) {
		approval := seedNodeApprovalFixture(t, model.ApprovalStatusPending, model.StringList{"alice"})
		if err := db.Model(&model.PipelineRun{}).Where("id = ?", approval.RunID).
			Update("status", model.PipelineRunStatusFailed).Error; err != nil {
			t.Fatalf("置 run failed 失败: %v", err)
		}
		if _, err := svc.RejectNode(ctx, approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "alice"}, "风险高"); errx.Code(err) != 40901 {
			t.Errorf("failed 运行的拒绝操作也应 409，got %v", err)
		}
	})
}

func TestRejectNodeRequiresComment(t *testing.T) {
	svc := newNodeApprovalService(t)
	approval := seedNodeApprovalFixture(t, model.ApprovalStatusPending, model.StringList{"alice"})
	if _, err := svc.RejectNode(context.Background(), approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "alice"}, "  "); errx.Code(err) != 40001 {
		t.Errorf("拒绝无意见应校验失败，got %v", err)
	}
	got, err := svc.RejectNode(context.Background(), approval.RunID, approval.NodeRunID, middleware.CurrentUser{Username: "alice"}, "风险高")
	if err != nil {
		t.Fatalf("合法拒绝应成功，got %v", err)
	}
	if got.Status != model.ApprovalStatusRejected || *got.Comment != "风险高" {
		t.Errorf("应为 rejected/风险高，got %s/%v", got.Status, got.Comment)
	}
}

func TestGetNodeApprovalNotFound(t *testing.T) {
	svc := newNodeApprovalService(t)
	if _, err := svc.GetNodeApproval(context.Background(), "run-x", "node-x"); errx.Code(err) != 40401 {
		t.Errorf("缺失节点应 404，got %v", err)
	}
}

func TestNotifyFormatValidation(t *testing.T) {
	svc := newNodeApprovalService(t)
	if err := svc.TestNotify(context.Background(), TestNotifyRequest{WebhookURL: "http://x", Format: "sms", Message: "hi"}); errx.Code(err) != 40001 {
		t.Errorf("非法 format 应校验失败，got %v", err)
	}
	if err := svc.TestNotify(context.Background(), TestNotifyRequest{WebhookURL: "http://x", Format: "wecom", Message: " "}); errx.Code(err) != 40001 {
		t.Errorf("空消息应校验失败，got %v", err)
	}
	if !notification.IsValidWebhookFormat(notification.WebhookFormatFeishu) {
		t.Error("feishu 应为合法格式")
	}
}

// rebindDNS 首次解析返回公网、之后返回内网（入口校验通过、拨号层拦截）；
// internal.example.com 恒解析到内网
type rebindDNS struct{ calls atomic.Int32 }

func (r *rebindDNS) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if host == "rebind.example.com" && r.calls.Add(1) == 1 {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	return []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}}, nil
}

// TestNotifyBlockedTargetIsValidationError 测试发送命中 SSRF 防护（入口、重定向、
// 拨号三处）返回 400 并指引 allowlist，而非笼统 500；不回显解析出的内网 IP
func TestNotifyBlockedTargetIsValidationError(t *testing.T) {
	t.Cleanup(netguard.SetResolverForTest(&rebindDNS{}))
	t.Cleanup(netguard.SetAllowlistForTest([]string{"127.0.0.1/32"}))
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
	}))
	defer redirector.Close()

	svc := &PipelineApprovalService{}
	for name, target := range map[string]string{
		"入口 IP 字面量":  "http://10.0.0.1/hook",
		"入口域名解析":     "http://internal.example.com/hook",
		"重定向到元数据":    redirector.URL,
		"拨号时 rebind": "http://rebind.example.com/hook",
	} {
		t.Run(name, func(t *testing.T) {
			err := svc.TestNotify(context.Background(), TestNotifyRequest{WebhookURL: target, Format: "wecom", Message: "hi"})
			var appErr *errx.AppError
			if !errx.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
				t.Fatalf("SSRF 拦截应返回 400 参数校验错误，实际 %v", err)
			}
			if !strings.Contains(appErr.Message, "OUTBOUND_WEBHOOK_ALLOWLIST") {
				t.Errorf("提示应指引 allowlist 配置: %s", appErr.Message)
			}
			if strings.Contains(err.Error(), "10.0.0.5") {
				t.Errorf("不得回显解析出的内网 IP: %v", err)
			}
		})
	}
}
