package executors

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// newTaskContext 构造执行器测试用的 TaskContext：日志与产出收集到切片
func newTaskContext(cfg model.JSONMap, vars map[string]string) (*pipeline.TaskContext, *[]string, *map[string]string) {
	logs := &[]string{}
	outputs := &map[string]string{}
	tc := &pipeline.TaskContext{
		RunID:          uuid.New(),
		NodeRunID:      uuid.New(),
		Node:           &model.PipelineNode{NodeName: "ut", NodeType: model.NodeTypeNotify, Config: cfg},
		Variables:      vars,
		ReportStatus:   func(string) {},
		SetExternalRef: func(string) {},
		WriteLog:       func(line string) { *logs = append(*logs, line) },
		ReportOutput:   func(k, v string) { (*outputs)[k] = v },
	}
	return tc, logs, outputs
}

// startFakeWebhook 捕获请求报文的假 Webhook：返回服务器与请求体读取通道。
// httptest 监听环回地址，SSRF 防护（入口校验 + 拨号层复查）会拦截，
// 故测试内临时放行 URL 校验并把 127.0.0.1 加入 netguard allowlist
func startFakeWebhook(t *testing.T, status int, body string) (*httptest.Server, func() map[string]any) {
	t.Helper()
	t.Cleanup(notification.SetWebhookURLGuardForTest(func(string) error { return nil }))
	t.Cleanup(netguard.SetAllowlistForTest([]string{"127.0.0.1/32"}))
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dec := json.NewDecoder(r.Body)
		_ = dec.Decode(&got)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, func() map[string]any { return got }
}

func TestExpandVarsNotify(t *testing.T) {
	got, err := ExpandVars("发布 ${APP} 到 ${ENV}，镜像 ${IMAGE_REF}", map[string]string{
		"APP": "demo", "ENV": "prod", "IMAGE_REF": "harbor/dist/demo:v1",
	})
	if err != nil {
		t.Fatalf("全部变量已定义应成功: %v", err)
	}
	want := "发布 demo 到 prod，镜像 harbor/dist/demo:v1"
	if got != want {
		t.Errorf("ExpandVars = %q, want %q", got, want)
	}
	if _, err := ExpandVars("发布到 ${ENV}", map[string]string{"APP": "demo"}); err == nil {
		t.Fatal("引用未定义变量必须失败（19d）")
	}
}

func TestNotifyExecuteFormats(t *testing.T) {
	cases := []struct {
		format     string
		wantStruct string // 期望报文根键（区分飞书与企微/钉钉）
	}{
		{"", "msgtype"},         // 缺省 wecom
		{"wecom", "msgtype"},    // 企微/钉钉同构
		{"dingtalk", "msgtype"}, // 钉钉
		{"feishu", "msg_type"},  // 飞书
	}
	for _, c := range cases {
		server, bodyOf := startFakeWebhook(t, http.StatusOK, `{"errcode":0}`)
		cfg := model.JSONMap{"webhook_url": server.URL, "message": "hello ${NAME}", "format": c.format}
		tc, _, _ := newTaskContext(cfg, map[string]string{"NAME": "world"})
		if err := (&NotifyExecutor{}).Execute(context.Background(), tc); err != nil {
			t.Fatalf("format=%q Execute: %v", c.format, err)
		}
		body := bodyOf()
		if _, ok := body[c.wantStruct]; !ok {
			t.Errorf("format=%q 报文根键应为 %q，got %v", c.format, c.wantStruct, body)
		}
	}
}

func TestNotifyExecuteTruncationAndErrors(t *testing.T) {
	// httptest 走环回地址，SSRF 校验放行后再断言各错误分支
	t.Cleanup(notification.SetWebhookURLGuardForTest(func(string) error { return nil }))
	// 非法 format
	server, _ := startFakeWebhook(t, http.StatusOK, `{"errcode":0}`)
	tc, _, _ := newTaskContext(model.JSONMap{"webhook_url": server.URL, "message": "x", "format": "sms"}, nil)
	if err := (&NotifyExecutor{}).Execute(context.Background(), tc); err == nil {
		t.Error("非法 format 应报错")
	}
	// 缺 webhook_url
	tc, _, _ = newTaskContext(model.JSONMap{"message": "x"}, nil)
	if err := (&NotifyExecutor{}).Execute(context.Background(), tc); err == nil {
		t.Error("缺 webhook_url 应报错")
	}
	// 截断：超长消息 POST 的是截断后的 4000 字符
	var received string
	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		received = m["msgtype"].(string)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	t.Cleanup(server2.Close)
	long := strings.Repeat("字", notifyMessageMaxLen+100)
	tc2, logs, _ := newTaskContext(model.JSONMap{"webhook_url": server2.URL, "message": long}, nil)
	if err := (&NotifyExecutor{}).Execute(context.Background(), tc2); err != nil {
		t.Fatalf("截断场景 Execute: %v", err)
	}
	if len(received) == 0 {
		t.Fatal("截断场景应发出请求")
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "已截断") {
		t.Error("截断时应写日志提示")
	}
}

func TestSendWebhookTextErrors(t *testing.T) {
	t.Cleanup(notification.SetWebhookURLGuardForTest(func(string) error { return nil }))
	// HTTP 500
	server, _ := startFakeWebhook(t, http.StatusInternalServerError, "boom")
	if err := notification.SendWebhookText(context.Background(), notification.WebhookFormatWecom, server.URL, "hi"); err == nil {
		t.Error("HTTP 500 应报错")
	}
	// errcode 非 0
	server2, _ := startFakeWebhook(t, http.StatusOK, `{"errcode":93000,"errmsg":"invalid url"}`)
	if err := notification.SendWebhookText(context.Background(), notification.WebhookFormatDingTalk, server2.URL, "hi"); err == nil {
		t.Error("errcode 非 0 应报错")
	}
	// 非 JSON 200 响应视为成功（自建网关）
	server3, _ := startFakeWebhook(t, http.StatusOK, "ok")
	if err := notification.SendWebhookText(context.Background(), notification.WebhookFormatFeishu, server3.URL, "hi"); err != nil {
		t.Errorf("非 JSON 200 响应应成功，got %v", err)
	}
	// 空 URL
	if err := notification.SendWebhookText(context.Background(), notification.WebhookFormatWecom, "  ", "hi"); err == nil {
		t.Error("空 URL 应报错")
	}
}
