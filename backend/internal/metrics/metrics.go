// Package metrics 集中定义业务层 Prometheus 指标（HTTP 层指标在 middleware/metrics.go）。
// 依赖：github.com/prometheus/client_golang（已在 go.mod）
package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// DeploymentDurationSeconds 部署从 started_at 到终态的耗时分布
	DeploymentDurationSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "unideploy_deployment_duration_seconds",
		Help:    "部署从开始到终态的耗时分布",
		Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800},
	})
	// DeploymentResultTotal 部署终态计数（按状态）
	DeploymentResultTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "unideploy_deployment_result_total",
		Help: "部署终态计数（success/failed/rollback/rejected）",
	}, []string{"status"})
	// ExternalAPIDurationSeconds 外部系统调用耗时（argocd/jenkins）
	ExternalAPIDurationSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "unideploy_external_api_duration_seconds",
		Help:    "外部系统（ArgoCD/Jenkins）API 调用耗时",
		Buckets: prometheus.ExponentialBuckets(0.01, 2, 12),
	}, []string{"target"})
	// ExternalAPIErrorsTotal 外部系统调用错误计数
	ExternalAPIErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "unideploy_external_api_errors_total",
		Help: "外部系统 API 调用失败计数（网络错误与 5xx）",
	}, []string{"target"})
	// OutboxPending 通知发件箱积压深度（pending 状态条数）
	OutboxPending = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_outbox_pending",
		Help: "通知发件箱中待派发的消息数量",
	})
	// OutboxOldestPendingAgeSeconds 最老 pending 消息的滞留时长（秒）：
	// 派发器停摆/下游持续故障时该值持续增长，配合 unideploy_outbox_pending 告警
	OutboxOldestPendingAgeSeconds = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_outbox_oldest_pending_age_seconds",
		Help: "发件箱中最老待派发消息的滞留时长（秒），无积压时为 0",
	})
	// OutboxDispatchFailuresTotal 通知派发失败计数（含将重试与最终放弃）
	OutboxDispatchFailuresTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "unideploy_outbox_dispatch_failures_total",
		Help: "通知派发失败次数",
	})
	// ActivePollers 在途部署/构建轮询 goroutine 数量（异常增长=泄漏信号）
	ActivePollers = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "unideploy_active_pollers",
		Help: "进行中的部署/构建状态轮询数量",
	}, []string{"kind"})
	// StaleApprovedConvergedTotal approved 滞留收敛计数：
	// 审批通过后执行丢失的记录超过执行窗口（ApprovedExecuteTimeout）被收敛为 failed 的次数，
	// 正常应为 0，非零增长说明执行链路存在丢失窗口
	StaleApprovedConvergedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "unideploy_deployment_stale_approved_total",
		Help: "approved 状态滞留超过执行窗口被收敛为 failed 的部署记录数",
	})
	// RetentionDeletedTotal 保留策略清理的过期行数（R07，按表：audit_logs/notification_outbox/artifacts）
	RetentionDeletedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "unideploy_retention_deleted_total",
		Help: "数据保留策略清理的过期记录数（按表）",
	}, []string{"table"})
)

// ObserveExternalCall 记录一次外部系统调用：耗时 + 失败计数
func ObserveExternalCall(target string, durationSeconds float64, failed bool) {
	ExternalAPIDurationSeconds.WithLabelValues(target).Observe(durationSeconds)
	if failed {
		ExternalAPIErrorsTotal.WithLabelValues(target).Inc()
	}
}

// IncDeploymentResult 部署终态计数（repository 各终态收敛路径的唯一计数入口）
func IncDeploymentResult(status string) {
	DeploymentResultTotal.WithLabelValues(status).Inc()
}

// ObserveDeploymentDuration 部署耗时观测：started_at → 终态的耗时写入直方图。
// startedAt 为 nil（无耗时依据）时跳过
func ObserveDeploymentDuration(startedAt *time.Time, finishedAt time.Time) {
	if startedAt == nil {
		return
	}
	DeploymentDurationSeconds.Observe(finishedAt.Sub(*startedAt).Seconds())
}

// SetOutboxPending 更新通知发件箱积压深度
func SetOutboxPending(count int64) {
	OutboxPending.Set(float64(count))
}

// SetOutboxOldestPendingAge 更新最老 pending 消息滞留时长（秒）
func SetOutboxOldestPendingAge(seconds float64) {
	OutboxOldestPendingAgeSeconds.Set(seconds)
}

// IncOutboxDispatchFailures 通知派发失败计数（含仍将重试与最终放弃）
func IncOutboxDispatchFailures() {
	OutboxDispatchFailuresTotal.Inc()
}

// SetActivePollers 更新在途轮询数量（按 kind：deployment/build）
func SetActivePollers(kind string, n int) {
	ActivePollers.WithLabelValues(kind).Set(float64(n))
}

// IncStaleApprovedConverged 记录 approved 滞留收敛数量
func IncStaleApprovedConverged(n int64) {
	if n > 0 {
		StaleApprovedConvergedTotal.Add(float64(n))
	}
}

// AddRetentionDeleted 保留策略清理行数累计（按表）
func AddRetentionDeleted(table string, n int64) {
	if n > 0 {
		RetentionDeletedTotal.WithLabelValues(table).Add(float64(n))
	}
}
