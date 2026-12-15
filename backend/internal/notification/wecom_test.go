package notification

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestWecomSendApprovalRequest(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer server.Close()

	notifier := NewWecomNotifier(server.URL)
	if err := notifier.Send(context.Background(), approvalRequestPayload()); err != nil {
		t.Fatalf("发送应成功: %v", err)
	}

	if payload["msgtype"] != "markdown" {
		t.Fatalf("msgtype 应为 markdown: %v", payload["msgtype"])
	}
	markdown := payload["markdown"].(map[string]any)
	content, _ := markdown["content"].(string)
	for _, keyword := range []string{"审批待处理", "user-service", "v1.2.3", "prod", "zhangsan", "<@lisi>", "<@wangwu>"} {
		if !strings.Contains(content, keyword) {
			t.Fatalf("内容缺少 %q: %s", keyword, content)
		}
	}
}

func TestWecomSendApprovalResult(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer server.Close()

	notifier := NewWecomNotifier(server.URL)
	if err := notifier.Send(context.Background(), NotificationPayload{
		Topic:      model.OutboxTopicApprovalResult,
		Deployment: testDeployment(),
		Status:     "rejected",
		Comment:    "镜像版本不正确",
	}); err != nil {
		t.Fatalf("发送应成功: %v", err)
	}

	markdown := payload["markdown"].(map[string]any)
	content, _ := markdown["content"].(string)
	if !strings.Contains(content, "被拒绝") || !strings.Contains(content, "镜像版本不正确") {
		t.Fatalf("拒绝通知内容不正确: %s", content)
	}
}

// TestWecomServerErrorReturned 企业微信 HTTP 500 必须返回 error
func TestWecomServerErrorReturned(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`internal error`))
	}))
	defer server.Close()

	notifier := NewWecomNotifier(server.URL)
	err := notifier.Send(context.Background(), approvalRequestPayload())
	if err == nil {
		t.Fatal("下游 500 时 Send 应返回 error")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Fatalf("错误信息应包含 HTTP 状态码: %v", err)
	}
}

// TestWecomBusinessReject 企业微信业务 errcode 非 0 必须返回 error
func TestWecomBusinessReject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":93000,"errmsg":"invalid webhook url"}`))
	}))
	defer server.Close()

	notifier := NewWecomNotifier(server.URL)
	if err := notifier.Send(context.Background(), approvalRequestPayload()); err == nil {
		t.Fatal("业务 errcode 非 0 时 Send 应返回 error")
	}
}

// TestWecomNetworkError 网络不可达必须返回 error
func TestWecomNetworkError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	server.Close() // 立即关闭，制造连接拒绝

	notifier := NewWecomNotifier(server.URL)
	if err := notifier.Send(context.Background(), approvalRequestPayload()); err == nil {
		t.Fatal("网络错误 Send 应返回 error")
	}
}

// TestWecomUnknownTopic 未知主题必须返回 error
func TestWecomUnknownTopic(t *testing.T) {
	notifier := NewWecomNotifier("http://unused.example.com")
	if err := notifier.Send(context.Background(), NotificationPayload{
		Topic:      "bogus-topic",
		Deployment: testDeployment(),
	}); err == nil {
		t.Fatal("未知主题 Send 应返回 error")
	}
}

func TestWecomSendDriftBypass(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer server.Close()

	notifier := NewWecomNotifier(server.URL)
	if err := notifier.Send(context.Background(), NotificationPayload{
		Topic:     model.OutboxTopicDriftBypass,
		Approvers: []string{"zhangsan"},
		Drift: &DriftBypassNotice{
			Application: "vgateway-dev",
			Environment: "dev",
			Namespace:   "quotation",
			PlatformApp: "",
			Manager:     "kubectl-edit",
			Operation:   "更新",
			WriteTime:   "2026-12-15T09:30:00Z",
			Fields:      []string{"spec.replicas", "spec.template.spec.containers.[main].image"},
		},
	}); err != nil {
		t.Fatalf("发送应成功: %v", err)
	}

	markdown := payload["markdown"].(map[string]any)
	content, _ := markdown["content"].(string)
	for _, keyword := range []string{"漂移归因", "旁路写入", "vgateway-dev", "kubectl-edit", "spec.replicas", "<@zhangsan>", "未登记"} {
		if !strings.Contains(content, keyword) {
			t.Fatalf("内容缺少 %q: %s", keyword, content)
		}
	}
}
