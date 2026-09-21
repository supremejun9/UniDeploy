package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/unideploy/unideploy/pkg/logger"
)

const RequestIDHeader = "X-Request-ID"

// RequestID 请求追踪 ID：优先沿用调用方携带的 X-Request-ID（网关/上游生成），
// 否则生成 UUID；写入响应头并同时注入 Gin 与 context.Context（后续经
// logger.WithCtx 输出到每条日志，跨服务排障时可串联）。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader(RequestIDHeader)
		if id == "" {
			id = uuid.NewString()
		}
		c.Set("request_id", id)
		// 注入请求级 context：Handler 内派生的异步任务（轮询/通知）透传该 ctx
		// 即可在日志中携带同一 request_id
		c.Request = c.Request.WithContext(logger.WithRequestID(c.Request.Context(), id))
		c.Writer.Header().Set(RequestIDHeader, id)
		c.Next()
	}
}
