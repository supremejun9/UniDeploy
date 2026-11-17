package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/middleware"
)

// wsTicketSeedAuth 模拟鉴权中间件注入的上下文（scopes 非空 = API Token 路径；
// tokenVersion 仅 JWT 路径由 setAuthContext 写入）
func wsTicketSeedAuth(scopes []string, tokenVersion int) gin.HandlerFunc {
	return func(c *gin.Context) {
		if len(scopes) > 0 {
			c.Set(middleware.CtxTokenScopes, scopes)
		}
		c.Set(middleware.CtxUserID, "u1")
		c.Set(middleware.CtxUsername, "alice")
		c.Set(middleware.CtxUserRole, "admin")
		c.Set(middleware.CtxTokenVersion, tokenVersion)
		c.Next()
	}
}

func newWSTicketRouter(store middleware.TicketStore, scopes []string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := &AuthHandler{wsTickets: store}
	r := gin.New()
	r.GET("/api/v1/ws-ticket", wsTicketSeedAuth(scopes, 3), h.WSTicket)
	return r
}

type wsTicketEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Ticket string `json:"ticket"`
	} `json:"data"`
}

// TestWSTicketRejectsAPIToken A4：WS 票据仅面向 JWT 登录态签发，
// read/deploy API Token 一律 403（防自动化凭证经票据桥接进 WS/SSE 终端）
func TestWSTicketRejectsAPIToken(t *testing.T) {
	store := middleware.NewMemoryTicketStore()
	for _, tc := range []struct {
		name   string
		scopes []string
	}{
		{"read scope 拒绝", []string{"read"}},
		{"deploy scope 拒绝", []string{"deploy"}},
		{"双 scope 拒绝", []string{"read", "deploy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWSTicketRouter(store, tc.scopes)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/ws-ticket", nil))
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s: API Token 签发 ws-ticket 应 403，实际 %d body=%s", tc.name, w.Code, w.Body.String())
			}
			var env wsTicketEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Code == 0 || env.Message == "" {
				t.Fatalf("%s: 应返回标准错误信封: body=%s", tc.name, w.Body.String())
			}
		})
	}
}

// TestWSTicketIssuesForJWTLogin JWT 登录态（无 scope）签发不受影响，防过度拦截；
// 签发的票据须携带上下文中的 token_version（消费端回查依据）
func TestWSTicketIssuesForJWTLogin(t *testing.T) {
	store := middleware.NewMemoryTicketStore()
	r := newWSTicketRouter(store, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/ws-ticket", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("JWT 登录态签发应 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	var env wsTicketEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Data.Ticket == "" {
		t.Fatalf("应返回票据: body=%s", w.Body.String())
	}
	if _, _, _, v, _, ok := store.Consume(env.Data.Ticket); !ok || v != 3 {
		t.Fatalf("票据应携带签发时 token_version=3: v=%d ok=%v", v, ok)
	}
}
