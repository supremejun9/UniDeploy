package middleware

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/pkg/jwtx"
)

// 生产就绪第 16 项：鉴权链路按 jti 回查吊销名单——登出旧 Token 立即 401，
// WS 票据与 JWT 头一致校验，吊销存储故障 503 fail-closed（不留隐式授权窗口）

func mustGenerateAndParse(t *testing.T, m *jwtx.Manager) (string, string) {
	t.Helper()
	token, err := m.Generate("u1", "alice", "admin", 3)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	claims, err := m.Parse(token)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if claims.ID == "" {
		t.Fatal("JWT 必须携带 jti（登出吊销的键）")
	}
	return token, claims.ID
}

func TestAuthRejectsRevokedSession(t *testing.T) {
	m := newTestJWTManager()
	token, jti := mustGenerateAndParse(t, m)
	store := NewMemorySessionStore()
	r := probeRouter(http.MethodGet, "/probe", Auth(m, okValidator(3), nil, store))

	w, _ := doProbe(t, r, http.MethodGet, "/probe", token, false)
	assertStatus(t, w, http.StatusOK, "未吊销")

	if err := store.Revoke(context.Background(), jti, time.Minute); err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	w, _ = doProbe(t, r, http.MethodGet, "/probe", token, false)
	assertStatus(t, w, http.StatusUnauthorized, "登出后旧 Token")
	assertErrCode(t, w, 40101)

	// 其他会话（不同 jti）不受影响
	otherToken, _ := m.Generate("u1", "alice", "admin", 3)
	w, _ = doProbe(t, r, http.MethodGet, "/probe", otherToken, false)
	assertStatus(t, w, http.StatusOK, "其他会话")
}

// 吊销名单存储故障：503 fail-closed，不得把故障当「未吊销」放行
func TestAuthFailsClosedOnSessionStoreError(t *testing.T) {
	m := newTestJWTManager()
	token, _ := mustGenerateAndParse(t, m)
	r := probeRouter(http.MethodGet, "/probe", Auth(m, okValidator(3), nil, errSessionStore{}))
	w, _ := doProbe(t, r, http.MethodGet, "/probe", token, false)
	assertStatus(t, w, http.StatusServiceUnavailable, "吊销名单不可用")
}

// WS 票据路径与 JWT 头一致回查：票据签发后登出，旧票据即拒
func TestAuthWSRejectsRevokedTicketSession(t *testing.T) {
	m := newTestJWTManager()
	store := NewMemorySessionStore()
	tickets := &fakeTicketStore{m: map[string]wsFakeTicket{
		"tk-live":  {userID: "u1", username: "alice", role: "admin", version: 3, jti: "jti-ws-live"},
		"tk-stale": {userID: "u1", username: "alice", role: "admin", version: 3, jti: "jti-ws-stale"},
	}}
	if err := store.Revoke(context.Background(), "jti-ws-stale", time.Minute); err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	r := probeRouter(http.MethodGet, "/probe", AuthWS(m, okValidator(3), tickets, store))

	w, _ := doProbe(t, r, http.MethodGet, "/probe?ticket=tk-stale", "", false)
	assertStatus(t, w, http.StatusUnauthorized, "登出后的票据")
	assertErrCode(t, w, 40101)

	w, _ = doProbe(t, r, http.MethodGet, "/probe?ticket=tk-live", "", false)
	assertStatus(t, w, http.StatusOK, "未吊销的票据")
}

// B8：Auth 中间件须把 JWT 真实过期时刻注入 CtxTokenExpiresAt，供 Refresh 按实际剩余有效期吊销旧 jti
func TestAuthSetsTokenExpiresAt(t *testing.T) {
	m := jwtx.NewManager("test-secret-0123456789abcdef0123456789", "test", 72*time.Hour)
	token, _ := mustGenerateAndParse(t, m)
	var gotExp time.Time
	r := gin.New()
	r.GET("/probe", Auth(m, okValidator(3), nil), func(c *gin.Context) {
		if raw, ok := c.Get(CtxTokenExpiresAt); ok {
			gotExp, _ = raw.(time.Time)
		}
		c.Status(http.StatusOK)
	})
	w, _ := doProbe(t, r, http.MethodGet, "/probe", token, false)
	assertStatus(t, w, http.StatusOK, "长 TTL Token 鉴权")
	if time.Until(gotExp) < 71*time.Hour {
		t.Fatalf("CtxTokenExpiresAt 应反映真实 72h 过期时间，实际剩余 %v", time.Until(gotExp))
	}
}
