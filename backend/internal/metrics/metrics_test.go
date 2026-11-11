package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// durationSampleCount 读取部署耗时 Histogram 的累计观测次数
func durationSampleCount(t *testing.T) uint64 {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather 指标失败: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "unideploy_deployment_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			return m.GetHistogram().GetSampleCount()
		}
	}
	t.Fatal("未找到 unideploy_deployment_duration_seconds")
	return 0
}

func TestIncDeploymentResult(t *testing.T) {
	before := testutil.ToFloat64(DeploymentResultTotal.WithLabelValues("failed"))
	IncDeploymentResult("failed")
	IncDeploymentResult("failed")
	IncDeploymentResult("failed")
	after := testutil.ToFloat64(DeploymentResultTotal.WithLabelValues("failed"))
	if after-before != 3 {
		t.Fatalf("failed 计数应增加 3，实际 %v → %v", before, after)
	}
}

func TestObserveDeploymentDuration(t *testing.T) {
	before := durationSampleCount(t)
	started := time.Now().Add(-30 * time.Second)
	ObserveDeploymentDuration(&started, time.Now())
	if after := durationSampleCount(t); after != before+1 {
		t.Fatalf("观测后 SampleCount 应 +1，实际 %d → %d", before, after)
	}
	// startedAt 为 nil（无耗时依据）时跳过，不产生新观测
	countBefore := durationSampleCount(t)
	ObserveDeploymentDuration(nil, time.Now())
	if countAfter := durationSampleCount(t); countAfter != countBefore {
		t.Fatalf("startedAt 为 nil 时不应观测，SampleCount %d → %d", countBefore, countAfter)
	}
}

func TestOutboxMetrics(t *testing.T) {
	SetOutboxPending(7)
	if v := testutil.ToFloat64(OutboxPending); v != 7 {
		t.Fatalf("OutboxPending 应为 7，实际 %v", v)
	}
	SetOutboxOldestPendingAge(125.5)
	if v := testutil.ToFloat64(OutboxOldestPendingAgeSeconds); v != 125.5 {
		t.Fatalf("OutboxOldestPendingAgeSeconds 应为 125.5，实际 %v", v)
	}
	before := testutil.ToFloat64(OutboxDispatchFailuresTotal)
	IncOutboxDispatchFailures()
	if after := testutil.ToFloat64(OutboxDispatchFailuresTotal); after-before != 1 {
		t.Fatalf("派发失败计数应增加 1，实际 %v → %v", before, after)
	}
	SetOutboxFailed(3)
	if v := testutil.ToFloat64(OutboxFailed); v != 3 {
		t.Fatalf("OutboxFailed 应为 3，实际 %v", v)
	}
}

func TestActivePollers(t *testing.T) {
	SetActivePollers("deployment", 3)
	if v := testutil.ToFloat64(ActivePollers.WithLabelValues("deployment")); v != 3 {
		t.Fatalf("active_pollers{deployment} 应为 3，实际 %v", v)
	}
	SetActivePollers("deployment", 0)
	if v := testutil.ToFloat64(ActivePollers.WithLabelValues("deployment")); v != 0 {
		t.Fatalf("归零后应为 0，实际 %v", v)
	}
}

func TestIncStaleApprovedConverged(t *testing.T) {
	before := testutil.ToFloat64(StaleApprovedConvergedTotal)
	IncStaleApprovedConverged(2)
	IncStaleApprovedConverged(0) // 0 不应计数
	after := testutil.ToFloat64(StaleApprovedConvergedTotal)
	if after-before != 2 {
		t.Fatalf("滞留收敛计数应增加 2，实际 %v → %v", before, after)
	}
}
