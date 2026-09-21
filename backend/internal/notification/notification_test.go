package notification

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

func testDeployment() *model.DeploymentRecord {
	return &model.DeploymentRecord{
		ID:       "d0000000-0000-0000-0000-000000000001",
		ImageTag: "v1.2.3",
		Status:   model.DeploymentStatusPendingApproval,
		Operator: "zhangsan",
		Application: &model.Application{
			Name: "user-service",
		},
		Environment: &model.Environment{
			Name: "prod",
		},
	}
}

func approvalRequestPayload() NotificationPayload {
	return NotificationPayload{
		Topic:      model.OutboxTopicApprovalRequest,
		Approvers:  []string{"lisi", "wangwu"},
		Deployment: testDeployment(),
	}
}

func TestDingTalkSendApprovalRequest(t *testing.T) {
	var gotPath string
	var gotQuery = map[string]string{}
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery["timestamp"] = r.URL.Query().Get("timestamp")
		gotQuery["sign"] = r.URL.Query().Get("sign")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer server.Close()

	notifier := NewDingTalkNotifier(server.URL+"/robot/send?access_token=abc", "secret")
	if err := notifier.Send(context.Background(), approvalRequestPayload()); err != nil {
		t.Fatalf("发送应成功: %v", err)
	}

	if gotPath != "/robot/send" {
		t.Fatalf("webhook 路径不正确: %s", gotPath)
	}
	if gotQuery["timestamp"] == "" || gotQuery["sign"] == "" {
		t.Fatal("应携带加签参数")
	}
	if payload["msgtype"] != "markdown" {
		t.Fatalf("msgtype 应为 markdown: %v", payload["msgtype"])
	}
	markdown := payload["markdown"].(map[string]any)
	title, _ := markdown["title"].(string)
	text, _ := markdown["text"].(string)
	if !strings.Contains(title, "审批待处理") || !strings.Contains(title, "user-service") {
		t.Fatalf("标题不正确: %s", title)
	}
	if !strings.Contains(text, "v1.2.3") || !strings.Contains(text, "zhangsan") || !strings.Contains(text, "prod") {
		t.Fatalf("内容缺少关键字段: %s", text)
	}
	for _, approver := range []string{"lisi", "wangwu"} {
		if !strings.Contains(text, "@"+approver) {
			t.Fatalf("应 @ 审批人 %s: %s", approver, text)
		}
	}
}

func TestDingTalkSendApprovalResult(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer server.Close()

	notifier := NewDingTalkNotifier(server.URL, "")
	deployment := testDeployment()
	if err := notifier.Send(context.Background(), NotificationPayload{
		Topic:      model.OutboxTopicApprovalResult,
		Deployment: deployment,
		Status:     "approved",
		Comment:    "LGTM",
	}); err != nil {
		t.Fatalf("发送应成功: %v", err)
	}

	markdown := payload["markdown"].(map[string]any)
	title, _ := markdown["title"].(string)
	text, _ := markdown["text"].(string)
	if !strings.Contains(title, "已通过") {
		t.Fatalf("通过标题不正确: %s", title)
	}
	if !strings.Contains(text, "LGTM") {
		t.Fatalf("应包含审批意见: %s", text)
	}

	if err := notifier.Send(context.Background(), NotificationPayload{
		Topic:      model.OutboxTopicApprovalResult,
		Deployment: deployment,
		Status:     "rejected",
		Comment:    "镜像版本不正确",
	}); err != nil {
		t.Fatalf("发送应成功: %v", err)
	}
	markdown = payload["markdown"].(map[string]any)
	title = markdown["title"].(string)
	if !strings.Contains(title, "被拒绝") {
		t.Fatalf("拒绝标题不正确: %s", title)
	}
}

// TestDingTalkServerErrorReturned HTTP 4xx 语义错误必须返回 error（不可静默吞掉）
func TestDingTalkServerErrorReturned(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	notifier := NewDingTalkNotifier(server.URL, "")
	err := notifier.Send(context.Background(), approvalRequestPayload())
	if err == nil {
		t.Fatal("下游 400 时 Send 应返回 error")
	}
	if !strings.Contains(err.Error(), "400") {
		t.Fatalf("错误信息应包含 HTTP 状态码: %v", err)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("4xx 为语义错误不应重试，实际请求 %d 次", calls)
	}
}

// TestDingTalkServerError500ImmediateFail HTTP 500 不在可重试状态白名单
// （rt.RetryableStatus 仅 429/502/503/504），应立即返回 error 不重试
func TestDingTalkServerError500ImmediateFail(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	notifier := NewDingTalkNotifier(server.URL, "")
	err := notifier.Send(context.Background(), approvalRequestPayload())
	if err == nil {
		t.Fatal("下游 500 时 Send 应返回 error")
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("500 不应重试，实际请求 %d 次", calls)
	}
}

// TestDingTalkServerError503RetriedThenError HTTP 503 临时性错误应带退避重试，
// 重试穷尽后仍必须返回 error
func TestDingTalkServerError503RetriedThenError(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	notifier := NewDingTalkNotifier(server.URL, "")
	err := notifier.Send(context.Background(), approvalRequestPayload())
	if err == nil {
		t.Fatal("下游 503 重试穷尽后 Send 应返回 error")
	}
	if atomic.LoadInt32(&calls) != 3 {
		t.Fatalf("503 应重试共 3 次尝试，实际请求 %d 次", calls)
	}
}

// TestDingTalkBusinessReject 业务 errcode 非 0 必须返回 error
func TestDingTalkBusinessReject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":310000,"errmsg":"sign not match"}`))
	}))
	defer server.Close()

	notifier := NewDingTalkNotifier(server.URL, "")
	err := notifier.Send(context.Background(), approvalRequestPayload())
	if err == nil {
		t.Fatal("业务 errcode 非 0 时 Send 应返回 error")
	}
	if !strings.Contains(err.Error(), "310000") {
		t.Fatalf("错误信息应包含业务错误码: %v", err)
	}
}

// TestDingTalkUnknownTopic 未知主题必须返回 error
func TestDingTalkUnknownTopic(t *testing.T) {
	notifier := NewDingTalkNotifier("http://unused.example.com", "")
	err := notifier.Send(context.Background(), NotificationPayload{
		Topic:      "bogus-topic",
		Deployment: testDeployment(),
	})
	if err == nil {
		t.Fatal("未知主题 Send 应返回 error")
	}
}

// TestDingTalkNetworkError 网络不可达必须返回 error（而非静默成功）
func TestDingTalkNetworkError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	server.Close() // 立即关闭，制造连接拒绝

	notifier := NewDingTalkNotifier(server.URL, "")
	if err := notifier.Send(context.Background(), approvalRequestPayload()); err == nil {
		t.Fatal("网络错误 Send 应返回 error")
	}
}

func TestFeishuSendApprovalRequest(t *testing.T) {
	var payload map[string]any
	var gotSign string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSign = r.URL.Query().Get("sign")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer server.Close()

	notifier := NewFeishuNotifier(server.URL, "secret")
	if err := notifier.Send(context.Background(), NotificationPayload{
		Topic:      model.OutboxTopicApprovalRequest,
		Approvers:  []string{"lisi"},
		Deployment: testDeployment(),
	}); err != nil {
		t.Fatalf("发送应成功: %v", err)
	}

	if payload["msg_type"] != "interactive" {
		t.Fatalf("msg_type 应为 interactive: %v", payload["msg_type"])
	}
	if gotSign != "" {
		t.Fatal("飞书加签在请求体内而非 URL 参数")
	}
	if payload["sign"] == "" || payload["timestamp"] == "" {
		t.Fatal("应携带飞书加签字段")
	}
	card := payload["card"].(map[string]any)
	header := card["header"].(map[string]any)
	title := header["title"].(map[string]any)["content"].(string)
	if !strings.Contains(title, "审批待处理") {
		t.Fatalf("卡片标题不正确: %s", title)
	}
	elements := card["elements"].([]any)
	first := elements[0].(map[string]any)
	text := first["text"].(map[string]any)["content"].(string)
	if !strings.Contains(text, "v1.2.3") || !strings.Contains(text, "lisi") {
		t.Fatalf("卡片内容缺少关键字段: %s", text)
	}
}

func TestFeishuSendDeploymentStatus(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer server.Close()

	notifier := NewFeishuNotifier(server.URL, "")
	deployment := testDeployment()
	deployment.Status = model.DeploymentStatusSuccess
	if err := notifier.Send(context.Background(), NotificationPayload{
		Topic:      model.OutboxTopicDeploymentStatus,
		Deployment: deployment,
	}); err != nil {
		t.Fatalf("发送应成功: %v", err)
	}

	card := payload["card"].(map[string]any)
	header := card["header"].(map[string]any)
	title := header["title"].(map[string]any)["content"].(string)
	if !strings.Contains(title, "部署成功") {
		t.Fatalf("标题应包含部署成功: %s", title)
	}
}

// TestFeishuServerErrorReturned 飞书 HTTP 非 200 必须返回 error
func TestFeishuServerErrorReturned(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	notifier := NewFeishuNotifier(server.URL, "")
	if err := notifier.Send(context.Background(), approvalRequestPayload()); err == nil {
		t.Fatal("下游 500 时 Send 应返回 error")
	}
}

// TestFeishuBusinessReject 飞书业务 code 非 0 必须返回 error
func TestFeishuBusinessReject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":19021,"msg":"Sign match fail"}`))
	}))
	defer server.Close()

	notifier := NewFeishuNotifier(server.URL, "")
	err := notifier.Send(context.Background(), approvalRequestPayload())
	if err == nil {
		t.Fatal("业务 code 非 0 时 Send 应返回 error")
	}
	if !strings.Contains(err.Error(), "19021") {
		t.Fatalf("错误信息应包含业务错误码: %v", err)
	}
}

func TestNewNotifierDefaults(t *testing.T) {
	if _, ok := NewNotifier(Config{Provider: "none"}).(*NoopNotifier); !ok {
		t.Fatal("none 应返回 no-op")
	}
	if _, ok := NewNotifier(Config{Provider: "unknown"}).(*NoopNotifier); !ok {
		t.Fatal("未知 provider 应返回 no-op")
	}
	if _, ok := NewNotifier(Config{Provider: "dingtalk"}).(*NoopNotifier); !ok {
		t.Fatal("dingtalk 未配 webhook 应降级为 no-op")
	}
	if n, ok := NewNotifier(Config{Provider: "dingtalk", DingTalkWebhookURL: "http://x"}).(*DingTalkNotifier); !ok {
		t.Fatal("dingtalk 应返回 DingTalkNotifier")
	} else if n.WebhookURL != "http://x" {
		t.Fatalf("webhook 不正确: %s", n.WebhookURL)
	}
	if _, ok := NewNotifier(Config{Provider: "feishu", FeishuWebhookURL: "http://y"}).(*FeishuNotifier); !ok {
		t.Fatal("feishu 应返回 FeishuNotifier")
	}
}

// TestNoopNotifierSend 未配置渠道时 no-op 不报错
func TestNoopNotifierSend(t *testing.T) {
	if err := (&NoopNotifier{}).Send(context.Background(), approvalRequestPayload()); err != nil {
		t.Fatalf("no-op Send 应返回 nil: %v", err)
	}
}

// TestDingTalkSendTimeout 上游 ctx 取消后发送应快速失败并返回 error
func TestDingTalkSendTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer func() { close(release); server.Close() }()

	notifier := NewDingTalkNotifier(server.URL, "")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := notifier.Send(ctx, approvalRequestPayload()); err == nil {
		t.Fatal("ctx 超时后 Send 应返回 error")
	}
}
