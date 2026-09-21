package logger

import (
	"context"

	"go.uber.org/zap"
)

// context key 私有类型：避免与任意 string 键冲突
type ctxKey string

const (
	ctxKeyRequestID    ctxKey = "request_id"
	ctxKeyDeploymentID ctxKey = "deployment_id"
	ctxKeyTraceID      ctxKey = "trace_id"
)

// WithRequestID 将请求追踪 ID 注入 context（中间件入口调用一次，下游全链路继承）
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKeyRequestID, id)
}

// RequestIDFrom 从 context 读取请求追踪 ID
func RequestIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeyRequestID).(string); ok {
		return v
	}
	return ""
}

// WithDeploymentID 将部署记录 ID 注入 context（异步轮询/通知任务入口调用）
func WithDeploymentID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKeyDeploymentID, id)
}

// DeploymentIDFrom 从 context 读取部署记录 ID
func DeploymentIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeyDeploymentID).(string); ok {
		return v
	}
	return ""
}

// WithTraceID 将业务链路 ID（审批扫描/outbox 派发/构建轮询等后台任务标识）注入 context
func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKeyTraceID, id)
}

// TraceIDFrom 从 context 读取业务链路 ID
func TraceIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeyTraceID).(string); ok {
		return v
	}
	return ""
}

// WithCtx 返回携带 context 内追踪字段的 logger：
// 输出统一附带 request_id / deployment_id / trace_id（存在哪个带哪个），
// 异步任务日志与请求日志即可按同一 ID 全链路检索。
// 无任何追踪字段时返回全局 logger 本身，零额外开销。
func WithCtx(ctx context.Context) *zap.Logger {
	if ctx == nil {
		return L
	}
	requestID := RequestIDFrom(ctx)
	deploymentID := DeploymentIDFrom(ctx)
	traceID := TraceIDFrom(ctx)
	if requestID == "" && deploymentID == "" && traceID == "" {
		return L
	}
	fields := make([]zap.Field, 0, 3)
	if requestID != "" {
		fields = append(fields, zap.String("request_id", requestID))
	}
	if deploymentID != "" {
		fields = append(fields, zap.String("deployment_id", deploymentID))
	}
	if traceID != "" {
		fields = append(fields, zap.String("trace_id", traceID))
	}
	return L.With(fields...)
}
