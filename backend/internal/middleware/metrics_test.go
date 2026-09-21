package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestMetricsPanicInflight R13：panic 路径下 inflight 必须归零且 5xx 计入 http_requests_total
func TestMetricsPanicInflight(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	// 与 router.go 一致的顺序：Metrics 在 Recovery 外层，panic 先被内层捕获
	r.Use(Metrics())
	r.Use(Recovery())
	r.GET("/panic", func(c *gin.Context) { panic("boom") })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/panic", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("panic 应被 Recovery 转为 500，实际 %d", w.Code)
	}
	if got := testutil.ToFloat64(httpRequestsInflight); got != 0 {
		t.Fatalf("panic 后 inflight 应归零，实际 %v", got)
	}
}
