package notification

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestValidateWebhookURL SSRF 防护校验：scheme 白名单 + 受限网段黑名单（IP 直判
// 与域名解析两条路径），命中即拒绝且错误信息说明原因
func TestValidateWebhookURL(t *testing.T) {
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
			err := validateWebhookURL(c.url)
			if err == nil {
				t.Fatalf("%s 应被拒绝", c.url)
			}
			if !strings.Contains(err.Error(), "webhook URL") {
				t.Errorf("错误信息应说明 URL 原因, got %v", err)
			}
		})
	}
}

// TestSendWebhookTextRejectsPrivateURL 直发路径同样被 SSRF 校验拦截
func TestSendWebhookTextRejectsPrivateURL(t *testing.T) {
	if err := SendWebhookText(context.Background(), WebhookFormatWecom, "http://127.0.0.1:9999/hook", "hi"); err == nil {
		t.Fatal("环回地址直发应报错")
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
