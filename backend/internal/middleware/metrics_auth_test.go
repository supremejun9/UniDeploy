package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func newMetricsRouter(token string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/metrics", MetricsToken(token), func(c *gin.Context) {
		c.String(http.StatusOK, "metrics")
	})
	return r
}

// MetricsToken 保护 /metrics：配置后要求 Authorization: Bearer <token>，
// 未配置时放行（无监控部署不被阻断）
func TestMetricsToken(t *testing.T) {
	t.Run("未配置 token 放行", func(t *testing.T) {
		r := newMetricsRouter("")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("未配置 token 应放行，实际 %d", w.Code)
		}
	})
	t.Run("正确 Bearer 通过", func(t *testing.T) {
		r := newMetricsRouter("secret-token")
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer secret-token")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("正确 Bearer 应通过，实际 %d", w.Code)
		}
	})
	t.Run("错误 token 拒绝", func(t *testing.T) {
		r := newMetricsRouter("secret-token")
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer wrong-token")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("错误 token 应 401，实际 %d", w.Code)
		}
	})
	t.Run("无 Authorization 头拒绝", func(t *testing.T) {
		r := newMetricsRouter("secret-token")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("无凭证应 401，实际 %d", w.Code)
		}
	})
	t.Run("非 Bearer 前缀拒绝", func(t *testing.T) {
		r := newMetricsRouter("secret-token")
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "secret-token")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("非 Bearer 前缀应 401，实际 %d", w.Code)
		}
	})
}
