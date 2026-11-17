// Package metrics 集中定义业务层 Prometheus 指标（HTTP 层指标在 middleware/metrics.go）。
// 依赖：github.com/prometheus/client_golang（已在 go.mod）
package metrics

import (
	"sync"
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
	// OutboxFailed 终态 failed 通知条数（重试耗尽放弃）：
	// 积压/滞留类告警只覆盖 pending，failed 行无人重试，超限即通知已永久丢失
	OutboxFailed = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_outbox_failed",
		Help: "通知发件箱中终态 failed（重试耗尽放弃）的消息数量",
	})
	// AuditOutboxPending 审计发件箱积压深度（pending 状态条数，生产就绪第 15 项）
	AuditOutboxPending = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_audit_outbox_pending",
		Help: "审计发件箱中待投递的事件数量",
	})
	// AuditOutboxOldestPendingAgeSeconds 最老 pending 审计事件滞留时长（秒）
	AuditOutboxOldestPendingAgeSeconds = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_audit_outbox_oldest_pending_age_seconds",
		Help: "审计发件箱中最老待投递事件的滞留时长（秒），无积压时为 0",
	})
	// AuditOutboxDispatchFailuresTotal 审计投递失败计数（含将重试与最终放弃）
	AuditOutboxDispatchFailuresTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "unideploy_audit_outbox_dispatch_failures_total",
		Help: "审计发件箱投递失败次数",
	})
	// AuditOutboxFailed 终态 failed 审计事件条数：审计已永久丢失，超限即告警
	AuditOutboxFailed = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_audit_outbox_failed",
		Help: "审计发件箱中终态 failed（重试耗尽放弃）的事件数量",
	})
	// PlatformEventsPending 平台事件分发积压深度（pending 状态条数，R27）
	PlatformEventsPending = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_platform_events_pending",
		Help: "平台事件总线待分发的事件数量",
	})
	// PlatformEventsOldestPendingAgeSeconds 最老 pending 事件的滞留时长（秒）：
	// 分发器停摆/订阅者持续故障时该值持续增长，配合积压深度告警
	PlatformEventsOldestPendingAgeSeconds = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_platform_events_oldest_pending_age_seconds",
		Help: "事件总线中最老待分发事件的滞留时长（秒），无积压时为 0",
	})
	// PlatformEventsDispatchFailuresTotal 事件分发失败计数（含将重试与最终放弃）
	PlatformEventsDispatchFailuresTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "unideploy_platform_events_dispatch_failures_total",
		Help: "平台事件分发失败次数",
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
	// PipelineRunResultTotal 构建终态计数（按状态：success/failed）
	PipelineRunResultTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "unideploy_pipeline_run_result_total",
		Help: "流水线构建终态计数（按状态）",
	}, []string{"status"})
	// PipelineRunDurationSeconds 构建耗时分布（pending/running → 终态）
	PipelineRunDurationSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "unideploy_pipeline_run_duration_seconds",
		Help:    "流水线构建从开始到终态的耗时分布",
		Buckets: []float64{10, 30, 60, 120, 300, 600, 1200, 1800, 3600},
	})
	// ApprovalWaitSeconds 审批单从创建到被处理的等待时长（approve/reject/expire 全路径）
	ApprovalWaitSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "unideploy_approval_wait_seconds",
		Help:    "审批单等待处理时长（创建 → 通过/拒绝/超时收敛）",
		Buckets: []float64{60, 300, 900, 1800, 3600, 6 * 3600, 12 * 3600, 24 * 3600, 48 * 3600},
	})
	// DBPoolInUse 当前使用中的数据库连接数
	DBPoolInUse = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_db_pool_in_use",
		Help: "数据库连接池使用中连接数",
	})
	// DBPoolWaitCountTotal 等待空闲数据库连接的累计次数（持续增长=池过小或慢查询）
	DBPoolWaitCountTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "unideploy_db_pool_wait_count_total",
		Help: "等待空闲数据库连接的总次数",
	})
	// DBPoolMaxOpen 连接池最大打开连接数
	DBPoolMaxOpen = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_db_pool_max_open",
		Help: "数据库连接池 MaxOpenConns 上限",
	})
	// SSEClients 当前活跃 SSE 推送连接数（R31）
	SSEClients = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_sse_clients",
		Help: "当前活跃的 SSE 事件推送连接数量",
	})
	// SSEEventsDroppedTotal SSE 事件丢弃计数（三种来源聚合，无 label 区分）：
	// 实时 fanout 慢客户端、断线重放队满、Redis bridge 发布队满，
	// 依赖前端兜底轮询补偿
	SSEEventsDroppedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "unideploy_sse_events_dropped_total",
		Help: "SSE dropped events total (slow client fanout, replay queue full, redis bridge publish queue full)",
	})
	// ArtifactDownloadCorruptionTotal 下载流内容与登记 SHA-256 不一致的制品次数。
	// 只能在流结束发现（已发送字节无法撤回），用于隔离损坏制品与排查存储介质
	ArtifactDownloadCorruptionTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "unideploy_artifact_download_corruption_total",
		Help: "下载流 SHA-256 与登记值不一致的次数（流结束时发现）",
	})
	// ArtifactStorageBytes 制品存储占用磁盘字节数（周期扫描根目录累计）
	ArtifactStorageBytes = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_artifact_storage_bytes",
		Help: "制品本地存储根目录占用字节数",
	})
	// ArgoCDDriftApps ArgoCD OutOfSync 应用数（GetDriftSummary 周期刷新）
	ArgoCDDriftApps = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_argocd_drift_apps",
		Help: "ArgoCD 处于 OutOfSync 状态的应用数量",
	})
	// RedisUp Redis 连通性（1=正常，0=异常）：StartRedisProbe 周期探测刷新；
	// REDIS_ADDR 未配置（单副本模式不需要）时恒为 1，不参与告警
	RedisUp = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "unideploy_redis_up",
		Help: "Redis 连通性（1=正常，0=异常；未配置 Redis 时恒为 1）",
	})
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

// SetOutboxFailed 更新终态 failed 通知条数
func SetOutboxFailed(count int64) {
	OutboxFailed.Set(float64(count))
}

// SetAuditOutboxPending 更新审计发件箱积压深度
func SetAuditOutboxPending(count int64) {
	AuditOutboxPending.Set(float64(count))
}

// SetAuditOutboxOldestPendingAge 更新最老 pending 审计事件滞留时长（秒）
func SetAuditOutboxOldestPendingAge(seconds float64) {
	AuditOutboxOldestPendingAgeSeconds.Set(seconds)
}

// IncAuditOutboxDispatchFailures 审计投递失败计数（含仍将重试与最终放弃）
func IncAuditOutboxDispatchFailures() {
	AuditOutboxDispatchFailuresTotal.Inc()
}

// SetAuditOutboxFailed 更新终态 failed 审计事件条数
func SetAuditOutboxFailed(count int64) {
	AuditOutboxFailed.Set(float64(count))
}

// SetPlatformEventsPending 更新平台事件分发积压深度
func SetPlatformEventsPending(count int64) {
	PlatformEventsPending.Set(float64(count))
}

// SetPlatformEventsOldestPendingAge 更新最老 pending 事件滞留时长（秒）
func SetPlatformEventsOldestPendingAge(seconds float64) {
	PlatformEventsOldestPendingAgeSeconds.Set(seconds)
}

// IncPlatformEventsDispatchFailures 事件分发失败计数（含仍将重试与最终放弃）
func IncPlatformEventsDispatchFailures() {
	PlatformEventsDispatchFailuresTotal.Inc()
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

// ObservePipelineRunResult 构建终态打点：结果计数 + 耗时（startedAt 为空时跳过耗时）
func ObservePipelineRunResult(status string, startedAt *time.Time, finishedAt time.Time) {
	PipelineRunResultTotal.WithLabelValues(status).Inc()
	if startedAt != nil {
		PipelineRunDurationSeconds.Observe(finishedAt.Sub(*startedAt).Seconds())
	}
}

// ObserveApprovalWait 审批等待时长观测（创建 → 处理完成）
func ObserveApprovalWait(seconds float64) {
	ApprovalWaitSeconds.Observe(seconds)
}

// IncArtifactDownloadCorruption 下载内容校验失败计数
func IncArtifactDownloadCorruption() {
	ArtifactDownloadCorruptionTotal.Inc()
}

// SetArtifactStorageBytes 更新制品存储占用字节数
func SetArtifactStorageBytes(bytes int64) {
	ArtifactStorageBytes.Set(float64(bytes))
}

// SetArgoCDDriftApps 更新 ArgoCD OutOfSync 应用数
func SetArgoCDDriftApps(n int) {
	ArgoCDDriftApps.Set(float64(n))
}

// SetRedisUp 写入 Redis 连通性指标（1=正常，0=异常）
func SetRedisUp(up bool) {
	if up {
		RedisUp.Set(1)
		return
	}
	RedisUp.Set(0)
}

// SetDBPoolStats 连接池指标快照：InUse/MaxOpen 直接 Set；
// WaitCount 为数据库驱动侧的自启动累计值，此处换算为增量后累加（保持 Counter 语义）
func SetDBPoolStats(inUse int, waitCountTotal int64, maxOpen int) {
	DBPoolInUse.Set(float64(inUse))
	dbPoolWaitMu.Lock()
	if waitCountTotal > dbPoolLastWaitCount {
		DBPoolWaitCountTotal.Add(float64(waitCountTotal - dbPoolLastWaitCount))
	}
	dbPoolLastWaitCount = waitCountTotal
	dbPoolWaitMu.Unlock()
	DBPoolMaxOpen.Set(float64(maxOpen))
}

var (
	dbPoolWaitMu        sync.Mutex
	dbPoolLastWaitCount int64
)
