package handler

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
)

// SSE 排空语义（E5 发现 27）：http.Server.Shutdown 不取消在途请求 context，
// SSE 长连接必须监听排空广播才能在关闭序列中立即退出，否则 Shutdown 等满超时。
func TestSSEStreamExitsOnDrainContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	hub := eventbus.NewSSEHub()
	h := NewSSEHandler(hub, nil, nil)
	sseCtx, sseCancel := context.WithCancel(context.Background())
	h.SetDrainContext(sseCtx)
	defer sseCancel()

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxUserID, "u1")
		c.Set(middleware.CtxUsername, "admin")
		c.Set(middleware.CtxUserRole, model.RoleAdmin) // admin 不走 members 查询
		c.Next()
	})
	r.GET("/events", h.Stream)

	srv := httptest.NewServer(r)
	defer srv.Close()

	// EventSource 等价：收到响应头后保持读，服务端 handler 退出时连接关闭
	resp, err := http.Get(srv.URL + "/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q, want text/event-stream", ct)
	}

	done := make(chan struct{})
	go func() {
		_, _ = bufio.NewReader(resp.Body).ReadString('\n') // retry 行
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("did not receive initial SSE bytes")
	}

	start := time.Now()
	sseCancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not exit after drain cancel")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("SSE exit took %v, want < 1s", elapsed)
	}
}
