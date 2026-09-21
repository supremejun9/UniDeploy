package middleware

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Prometheus 指标（路径标签用路由模板，避免 /:id 类高基数标签打爆时序库）
var (
	httpRequestsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "unideploy_http_requests_total",
			Help: "HTTP 请求总数（route 为 gin 路由模板）",
		},
		[]string{"method", "route", "status"},
	)
	httpRequestDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "unideploy_http_request_duration_seconds",
			Help:    "HTTP 请求耗时分布",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
		},
		[]string{"method", "route"},
	)
	httpRequestsInflight = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "unideploy_http_requests_inflight",
			Help: "当前处理中的 HTTP 请求数",
		},
	)
)

// Metrics HTTP 指标采集（须注册在路由解析之后以拿到 FullPath 模板）
// R13 修复 inflight 泄漏：chosen 方案为「Recovery 移到 Metrics 内层 + defer 打点」——
// 原先 Recovery 注册在 Metrics 外层，handler panic 直接冒泡穿过本中间件，
// 后续 Dec 与计数全部跳过：inflight 永久偏高、5xx 不计入 http_requests_total。
// 调整注册顺序后 panic 先被内层 Recovery 捕获并写 500，再正常返回到本中间件，
// defer 兜底保证 panic 路径下 Dec 必达、状态码如实计入
func Metrics() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.URL.Path == "/metrics" {
			c.Next()
			return
		}
		start := time.Now()
		httpRequestsInflight.Inc()
		defer httpRequestsInflight.Dec()
		defer func() {
			route := c.FullPath()
			if route == "" {
				route = "unmatched"
			}
			status := strconv.Itoa(c.Writer.Status())
			httpRequestsTotal.WithLabelValues(c.Request.Method, route, status).Inc()
			httpRequestDuration.WithLabelValues(c.Request.Method, route).Observe(time.Since(start).Seconds())
		}()
		c.Next()
	}
}
