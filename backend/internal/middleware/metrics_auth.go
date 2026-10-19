package middleware

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// MetricsToken 保护 /metrics 抓取端点：配置 token 后要求
// Authorization: Bearer <token>（Prometheus bearer_token / ServiceMonitor
// bearerTokenSecret 原生支持）；未配置时放行，保持既有网络层隔离假设，
// 避免无监控部署被阻断。共享令牌用常量时间比较防时序侧信道
// （与 pipeline_handler 的 Webhook 回调令牌校验同一惯例）
func MetricsToken(token string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if token == "" {
			c.Next()
			return
		}
		header := c.GetHeader("Authorization")
		presented := strings.TrimPrefix(header, "Bearer ")
		if !strings.HasPrefix(header, "Bearer ") ||
			subtle.ConstantTimeCompare([]byte(presented), []byte(token)) != 1 {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Next()
	}
}
