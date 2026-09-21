package logger

import (
	"context"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// withObservedLogger 临时把全局 logger 指向 observer core，测试结束后还原
func withObservedLogger(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zapcore.InfoLevel)
	prev := L
	L = zap.New(core)
	t.Cleanup(func() { L = prev })
	return logs
}

func TestWithCtxCarriesTraceFields(t *testing.T) {
	logs := withObservedLogger(t)

	ctx := context.Background()
	ctx = WithRequestID(ctx, "req-abc")
	ctx = WithDeploymentID(ctx, "dep-123")
	ctx = WithTraceID(ctx, "outbox-dispatcher")
	WithCtx(ctx).Info("派发通知")

	entry := logs.TakeAll()
	if len(entry) != 1 {
		t.Fatalf("应产生 1 条日志，实际 %d", len(entry))
	}
	got := entry[0].ContextMap()
	for key, want := range map[string]string{
		"request_id":    "req-abc",
		"deployment_id": "dep-123",
		"trace_id":      "outbox-dispatcher",
	} {
		if v, ok := got[key]; !ok || v != want {
			t.Fatalf("日志应携带 %s=%s，实际 %v", key, want, got[key])
		}
	}
}

func TestWithCtxPartialFields(t *testing.T) {
	logs := withObservedLogger(t)

	WithCtx(WithDeploymentID(context.Background(), "dep-only")).Info("仅部署维度")
	entry := logs.TakeAll()
	if len(entry) != 1 {
		t.Fatalf("应产生 1 条日志，实际 %d", len(entry))
	}
	got := entry[0].ContextMap()
	if _, ok := got["deployment_id"]; !ok {
		t.Fatal("日志应携带 deployment_id")
	}
	for _, absent := range []string{"request_id", "trace_id"} {
		if _, ok := got[absent]; ok {
			t.Fatalf("未注入的字段 %s 不应出现", absent)
		}
	}
}

func TestWithCtxEmptyReturnsGlobal(t *testing.T) {
	if WithCtx(context.Background()) != L {
		t.Fatal("无追踪字段时应返回全局 logger 本身（零开销）")
	}
	if WithCtx(nil) != L {
		t.Fatal("nil context 应回退全局 logger")
	}
}

func TestAccessorsRoundTrip(t *testing.T) {
	ctx := context.Background()
	ctx = WithRequestID(ctx, "r1")
	ctx = WithDeploymentID(ctx, "d1")
	ctx = WithTraceID(ctx, "t1")
	if RequestIDFrom(ctx) != "r1" || DeploymentIDFrom(ctx) != "d1" || TraceIDFrom(ctx) != "t1" {
		t.Fatal("context 存取往返不一致")
	}
	empty := context.Background()
	if RequestIDFrom(empty) != "" || DeploymentIDFrom(empty) != "" || TraceIDFrom(empty) != "" {
		t.Fatal("空 context 应返回空串")
	}
}

// 异步任务透传场景：goroutine 中使用继承的 ctx 打日志，字段不丢失
func TestWithCtxAcrossGoroutine(t *testing.T) {
	logs := withObservedLogger(t)

	ctx := WithRequestID(context.Background(), "req-async")
	done := make(chan struct{})
	go func() {
		defer close(done)
		WithCtx(ctx).Info("异步日志")
	}()
	<-done

	entry := logs.TakeAll()
	if len(entry) != 1 {
		t.Fatalf("应产生 1 条日志，实际 %d", len(entry))
	}
	if v, ok := entry[0].ContextMap()["request_id"]; !ok || v != "req-async" {
		t.Fatalf("异步 goroutine 日志应携带 request_id=req-async，实际 %v", entry[0].ContextMap()["request_id"])
	}
}
