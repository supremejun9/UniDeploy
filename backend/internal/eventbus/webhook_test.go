package eventbus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/unideploy/unideploy/internal/netguard"
)

// TestWebhookPostRejectsInternalURL 出站 Webhook 投递前做 SSRF 校验：
// 指向本机/内网的 URL 返回 error（走分发循环退避重试），且不发起连接
func TestWebhookPostRejectsInternalURL(t *testing.T) {
	var hit atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	s := NewWebhookSubscriber(nil)
	for _, raw := range []string{server.URL + "/hook", "http://169.254.169.254/latest/meta-data", "http://10.0.0.1/hook"} {
		err := s.post(context.Background(), raw, "secret", []byte(`{}`))
		if !errors.Is(err, netguard.ErrNotAllowed) {
			t.Fatalf("内网地址 %s 投递应被 SSRF 防护拒绝，实际 %v", raw, err)
		}
	}
	if hit.Load() {
		t.Fatal("被拒绝的目标不得收到请求")
	}
}

// TestWebhookPostAllowlistedTarget allowlist 显式放行的内网目标仍可正常投递（签名头随请求发送）
func TestWebhookPostAllowlistedTarget(t *testing.T) {
	t.Cleanup(netguard.SetAllowlistForTest([]string{"127.0.0.1/32"}))
	var sig atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sig.Store(r.Header.Get(signatureHeader))
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	s := NewWebhookSubscriber(nil)
	if err := s.post(context.Background(), server.URL+"/hook", "secret", []byte(`{}`)); err != nil {
		t.Fatalf("allowlist 目标投递应成功: %v", err)
	}
	if got, _ := sig.Load().(string); got != signPayload("secret", []byte(`{}`)) {
		t.Fatalf("签名头应随请求发送，实际 %q", got)
	}
}
