package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/pkg/logger"
)

// RequestID 中间件须把追踪 ID 注入请求级 context.Context：
// Handler 派生的异步任务透传该 ctx 后，日志才可按 request_id 全链路检索
func TestRequestIDInjectedIntoContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RequestID())
	var fromCtx, fromGin string
	router.GET("/ping", func(c *gin.Context) {
		fromCtx = logger.RequestIDFrom(c.Request.Context())
		fromGin = c.GetString("request_id")
		c.Status(200)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/ping", nil)
	req.Header.Set(RequestIDHeader, "req-fixed-1")
	router.ServeHTTP(w, req)

	if fromCtx != "req-fixed-1" {
		t.Fatalf("context.Context 中应可取回 request_id=req-fixed-1，实际 %q", fromCtx)
	}
	if fromGin != "req-fixed-1" {
		t.Fatalf("Gin keys 中应存在 request_id=req-fixed-1，实际 %q", fromGin)
	}
	if w.Header().Get(RequestIDHeader) != "req-fixed-1" {
		t.Fatalf("响应头应回显 request_id，实际 %q", w.Header().Get(RequestIDHeader))
	}
}

func TestRequestIDGeneratedWhenAbsent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RequestID())
	var fromCtx string
	router.GET("/ping", func(c *gin.Context) {
		fromCtx = logger.RequestIDFrom(c.Request.Context())
		c.Status(200)
	})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/ping", nil))

	if fromCtx == "" {
		t.Fatal("未携带请求头时应生成并注入非空 request_id")
	}
	if w.Header().Get(RequestIDHeader) != fromCtx {
		t.Fatalf("响应头应与注入值一致：%q vs %q", w.Header().Get(RequestIDHeader), fromCtx)
	}
}
