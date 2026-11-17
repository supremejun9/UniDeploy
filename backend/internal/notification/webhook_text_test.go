package notification

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/unideploy/unideploy/internal/netguard"
)

// TestValidateWebhookURL SSRF 防护校验（默认入口钩子 netguard.ValidateURL）：
// scheme 白名单 + 受限网段黑名单（IP 直判与域名解析两条路径），命中即拒绝且错误信息说明原因
func TestValidateWebhookURL(t *testing.T) {
	t.Cleanup(netguard.SetAllowlistForTest(nil))
	cases := []struct {
		name string
		url  string
	}{
		{"IPv4 环回", "http://127.0.0.1:9000/hook"},
		{"IPv4 环回高位", "http://127.9.9.9/hook"},
		{"IPv6 环回", "http://[::1]:9000/hook"},
		{"RFC1918 私网 A", "http://10.1.2.3/hook"},
		{"RFC1918 私网 B", "http://172.16.0.9/hook"},
		{"RFC1918 私网 C", "http://192.168.1.1/hook"},
		{"IPv4 链路本地", "http://169.254.169.254/latest/meta-data"},
		{"IPv6 链路本地", "http://[fe80::1]/hook"},
		{"IPv6 唯一本地", "http://[fd00::1]/hook"},
		{"IPv4-mapped 绕过形式", "http://[::ffff:127.0.0.1]/hook"},
		{"未指定地址", "http://0.0.0.0/hook"},
		{"域名解析到环回", "http://localhost:9000/hook"},
		{"非 http 协议", "ftp://example.com/hook"},
		{"file 协议", "file:///etc/passwd"},
		{"缺主机名", "http:///hook"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := webhookURLGuard(c.url)
			if err == nil {
				t.Fatalf("%s 应被拒绝", c.url)
			}
			if !errors.Is(err, netguard.ErrNotAllowed) {
				t.Errorf("错误信息应说明 URL 原因, got %v", err)
			}
		})
	}
}

// TestSendWebhookTextRejectsPrivateURL 直发路径同样被 SSRF 校验拦截
func TestSendWebhookTextRejectsPrivateURL(t *testing.T) {
	t.Cleanup(netguard.SetAllowlistForTest(nil))
	if err := SendWebhookText(context.Background(), WebhookFormatWecom, "http://127.0.0.1:9999/hook", "hi"); err == nil {
		t.Fatal("环回地址直发应报错")
	}
}

// TestSendWebhookTextRejectsRedirectToInternal 入口目标合法时，302 跳到本机/内网
// 必须在重定向回调中被拒绝，且不得连到跳转目标（防"合法入口 + 重定向"绕过）
func TestSendWebhookTextRejectsRedirectToInternal(t *testing.T) {
	restore := SetWebhookURLGuardForTest(func(string) error { return nil })
	defer restore()
	var internalHit atomic.Bool
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalHit.Store(true)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer internal.Close()
	internalURL := strings.Replace(internal.URL, "127.0.0.1", "localhost", 1)
	entry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internalURL+"/hook", http.StatusFound)
	}))
	defer entry.Close()

	err := SendWebhookText(context.Background(), WebhookFormatWecom, entry.URL, "hi")
	if err == nil {
		t.Fatal("302 跳转到本机地址应报错")
	}
	if !errors.Is(err, netguard.ErrNotAllowed) {
		t.Fatalf("应由重定向复查拦截，实际 %v", err)
	}
	if internalHit.Load() {
		t.Fatal("不得连到重定向目标")
	}
}

// TestChannelNotifiersRejectInternalURL 钉钉/飞书/企微渠道发送器同样经 SSRF 防护：
// 未放行的环回地址拒绝发送且不发起连接
func TestChannelNotifiersRejectInternalURL(t *testing.T) {
	t.Cleanup(netguard.SetAllowlistForTest(nil))
	var hit atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Store(true)
		_, _ = w.Write([]byte(`{"errcode":0,"code":0}`))
	}))
	defer server.Close()
	ctx := context.Background()
	for name, send := range map[string]func() error{
		"dingtalk": func() error { return NewDingTalkNotifier(server.URL, "s").post(ctx, []byte(`{}`)) },
		"feishu":   func() error { return NewFeishuNotifier(server.URL, "").post(ctx, []byte(`{}`)) },
		"wecom":    func() error { return NewWecomNotifier(server.URL).send(ctx, "hi", nil) },
	} {
		if err := send(); !errors.Is(err, netguard.ErrNotAllowed) {
			t.Errorf("%s 发送到环回地址应被 SSRF 防护拒绝，实际 %v", name, err)
		}
	}
	if hit.Load() {
		t.Fatal("被拒绝的目标不得收到请求")
	}
}

// TestChannelNotifiersRedirectRejectionNotRetried 重定向/拨号层的 SSRF 拦截
// 经 url.Error 返回，属配置错误：不得按网络错误退避重试，入口只被请求一次
func TestChannelNotifiersRedirectRejectionNotRetried(t *testing.T) {
	ctx := context.Background()
	for name, send := range map[string]func(url string) error{
		"dingtalk": func(url string) error {
			return NewDingTalkNotifier(url, "s").send(ctx, map[string]any{"msgtype": "text"})
		},
		"feishu": func(url string) error { return NewFeishuNotifier(url, "").send(ctx, map[string]any{}) },
		"wecom":  func(url string) error { return NewWecomNotifier(url).send(ctx, "hi", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			var attempts atomic.Int32
			entry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
			}))
			defer entry.Close()
			err := send(entry.URL)
			if !errors.Is(err, netguard.ErrNotAllowed) {
				t.Fatalf("重定向到云元数据地址应被 SSRF 防护拒绝，实际 %v", err)
			}
			if got := attempts.Load(); got != 1 {
				t.Fatalf("SSRF 拦截不得重试，入口应只被请求 1 次，实际 %d 次", got)
			}
		})
	}
}

// TestSendWebhookTextGuardOverride 环回放行后（测试场景）应正常发出请求
func TestSendWebhookTextGuardOverride(t *testing.T) {
	restore := SetWebhookURLGuardForTest(func(string) error { return nil })
	defer restore()
	var hit bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer server.Close()
	if err := SendWebhookText(context.Background(), WebhookFormatWecom, server.URL, "hi"); err != nil {
		t.Fatalf("放行后直发应成功: %v", err)
	}
	if !hit {
		t.Fatal("请求应到达假 Webhook")
	}
}
