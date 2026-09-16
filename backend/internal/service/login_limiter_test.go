package service

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestLoginLimitKeyUsesUsernameAndIP(t *testing.T) {
	if got := LoginLimitKey("alice", "10.0.0.8"); got != "alice:10.0.0.8" {
		t.Fatalf("限流键应为 Username:ClientIP 组合，实际 %q", got)
	}
	if LoginLimitKey("alice", "10.0.0.8") == LoginLimitKey("alice", "10.0.0.9") {
		t.Fatal("不同来源 IP 的限流键不应相同")
	}
	if LoginLimitKey("alice", "10.0.0.8") == LoginLimitKey("bob", "10.0.0.8") {
		t.Fatal("不同账号的限流键不应相同")
	}
}

// TestForgedXFFCannotBypassLimitKey 伪造 X-Forwarded-For 不能分裂限流键：
// SetTrustedProxies(nil) 后 ClientIP 恒取 TCP 对端地址，同一来源的
// 任意 XFF 变体收敛到同一 key，攻击者无法通过换头重置失败计数
func TestForgedXFFCannotBypassLimitKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	if err := r.SetTrustedProxies(nil); err != nil {
		t.Fatalf("SetTrustedProxies 失败: %v", err)
	}
	seen := map[string]int{}
	r.GET("/probe", func(c *gin.Context) {
		seen[c.ClientIP()]++
	})

	forged := []string{
		"9.9.9.9",
		"8.8.8.8",
		"1.2.3.4, 5.6.7.8",
		"10.0.0.1:8080",
	}
	for _, xff := range forged {
		req := httptest.NewRequest(http.MethodGet, "/probe", nil)
		req.Header.Set("X-Forwarded-For", xff)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
	}
	if len(seen) != 1 {
		t.Fatalf("伪造 XFF 不应影响 ClientIP，实际解析出 %v", seen)
	}
	var clientIP string
	for ip := range seen {
		clientIP = ip
	}
	// httptest.NewRequest 的对端地址固定为 192.0.2.1
	if clientIP != "192.0.2.1" {
		t.Fatalf("ClientIP 应为真实对端地址 192.0.2.1，实际 %q", clientIP)
	}
	if LoginLimitKey("alice", clientIP) != LoginLimitKey("alice", "192.0.2.1") {
		t.Fatal("同一真实来源在任意 XFF 变体下限流键应一致")
	}
}

// TestLoginLimiterLocksPerUsernameAndIP 组合键隔离：
// 锁定只作用于「同账号+同 IP」，攻击者换 IP 无法重置计数，
// 攻击者也无法借同一出口 IP 锁定其他账号（拒绝服务）
func TestLoginLimiterLocksPerUsernameAndIP(t *testing.T) {
	l := NewLoginLimiter(3, time.Minute, time.Minute)
	keyA := LoginLimitKey("alice", "10.0.0.1")
	keySameUserOtherIP := LoginLimitKey("alice", "10.0.0.2")
	keySameIPOtherUser := LoginLimitKey("bob", "10.0.0.1")

	for i := 0; i < 3; i++ {
		l.Fail(keyA)
	}
	if allowed, _ := l.Allowed(keyA); allowed {
		t.Fatal("达到失败阈值后应锁定")
	}
	if allowed, _ := l.Allowed(keySameUserOtherIP); !allowed {
		t.Fatal("同账号换 IP 不应继承锁定（组合键下锁定范围不含该来源）")
	}
	if allowed, _ := l.Allowed(keySameIPOtherUser); !allowed {
		t.Fatal("同 IP 其他账号不应被连带锁定")
	}
	l.Reset(keyA)
	if allowed, _ := l.Allowed(keyA); !allowed {
		t.Fatal("成功登录后应清除计数")
	}
}
