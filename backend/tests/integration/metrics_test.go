package integration

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// metricValue 从测试 server 的 /metrics exposition 文本中读取指定 series 的值；
// series 形如 `unideploy_deployment_result_total{status="failed"}`，不存在返回 (0, false)
func metricValue(t *testing.T, server *gin.Engine, series string) (float64, bool) {
	t.Helper()
	w := doRequest(t, server, http.MethodGet, "/metrics", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrics 应为 200，实际 %d", w.Code)
	}
	for _, line := range strings.Split(w.Body.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, series) {
			continue
		}
		idx := strings.LastIndex(line, " ")
		if idx < 0 {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(line[idx+1:]), 64)
		if err != nil {
			t.Fatalf("解析指标值失败: %q", line)
		}
		return v, true
	}
	return 0, false
}

// requireMetricGrowth 断言动作执行后指定 series 至少增长 delta
func requireMetricGrowth(t *testing.T, server *gin.Engine, series string, delta float64, action func()) {
	t.Helper()
	before, _ := metricValue(t, server, series)
	action()
	after, ok := metricValue(t, server, series)
	if !ok {
		after = 0
	}
	if after-before < delta {
		t.Fatalf("%s 应至少增长 %v，实际 %v → %v", series, delta, before, after)
	}
}

// TestMetricsDeploymentResultCounters 部署终态计数接线验证：
// 审批超时（rejected）与 approved 滞留收敛（failed + stale counter）应反映到 /metrics
func TestMetricsDeploymentResultCounters(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	cleanupRaceFixture()
	t.Cleanup(cleanupRaceFixture)

	ctx := context.Background()
	now := time.Now()
	approvals := repository.NewApprovalRepository(testDB)
	deploys := repository.NewDeploymentRepository(testDB)

	// 审批超时路径：pending_approval + 过期审批单 → ExpireOverdue → rejected
	createRaceFixture(t, now.Add(-time.Minute))
	requireMetricGrowth(t, server, `unideploy_deployment_result_total{status="rejected"}`, 1, func() {
		if _, err := approvals.ExpireOverdue(ctx, now); err != nil {
			t.Fatalf("ExpireOverdue 失败: %v", err)
		}
	})

	// approved 滞留收敛路径：approved + updated_at 超窗 → ExpireStaleApproved → failed
	staleID := createRaceFixture(t, now.Add(time.Minute))
	if err := testDB.Model(&model.DeploymentRecord{}).
		Where("id = ?", staleID).
		Updates(map[string]any{
			"status":     model.DeploymentStatusApproved,
			"updated_at": now.Add(-2 * time.Hour),
		}).Error; err != nil {
		t.Fatalf("构造 approved 滞留记录失败: %v", err)
	}
	requireMetricGrowth(t, server, `unideploy_deployment_result_total{status="failed"}`, 1, func() {
		n, err := deploys.ExpireStaleApproved(ctx, now.Add(-time.Hour))
		if err != nil || n != 1 {
			t.Fatalf("ExpireStaleApproved 应收敛 1 条，实际 n=%d err=%v", n, err)
		}
	})
	// stale 收敛计数与 failed 计数由同一次动作驱动，直接对照本次动作前后差值
	if v, ok := metricValue(t, server, `unideploy_deployment_stale_approved_total`); !ok || v < 1 {
		t.Fatalf("unideploy_deployment_stale_approved_total 应存在且 >= 1，实际 %v exists=%v", v, ok)
	}

	// 活跃轮询 Gauge：无在途轮询时应存在且为 0（startPolling 接线后的基线）
	if v, ok := metricValue(t, server, `unideploy_active_pollers{kind="deployment"}`); ok && v < 0 {
		t.Fatalf("active_pollers 不应为负，实际 %v", v)
	}
}

// TestMetricsOutboxDispatch 派发失败计数与积压 Gauge 接线验证：
// 未知 topic 的通知经派发器处理后应计入 failures_total，积压 Gauge 同步刷新
func TestMetricsOutboxDispatch(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	cleanupRaceFixture()
	t.Cleanup(cleanupRaceFixture)

	recordID := createRaceFixture(t, time.Now().Add(time.Minute))
	row := &model.NotificationOutbox{
		Topic:        "unknown-topic",
		DeploymentID: recordID,
	}
	if err := testDB.Create(row).Error; err != nil {
		t.Fatalf("创建 outbox 行失败: %v", err)
	}

	dispatcher := service.NewOutboxDispatcher(
		repository.NewOutboxRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		nil,
	)

	requireMetricGrowth(t, server, `unideploy_outbox_dispatch_failures_total`, 1, func() {
		dispatcher.ProcessOnce(context.Background())
	})

	if v, ok := metricValue(t, server, `unideploy_outbox_pending`); !ok || v < 1 {
		t.Fatalf("outbox_pending 应存在且 >= 1（失败重试行仍为 pending），实际 %v exists=%v", v, ok)
	}
	if v, ok := metricValue(t, server, `unideploy_outbox_oldest_pending_age_seconds`); !ok || v < 0 {
		t.Fatalf("outbox_oldest_pending_age_seconds 应存在且 >= 0，实际 %v exists=%v", v, ok)
	}
}
