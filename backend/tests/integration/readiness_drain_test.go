package integration

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/router"
	"github.com/unideploy/unideploy/internal/service"
)

// readiness 探针语义：
//   - 数据库可达（DBPing 成功）→ 200，Pod 继续接收流量
//   - 数据库不可达（DBPing 失败）→ 503，让负载均衡摘除流量，
//     避免 Pod 被视为健康而继续接收必然失败的请求
//   - 检查函数未注入 → 退化为轻量 200（无数据库依赖的运行形态）
func TestReadinessProbe(t *testing.T) {
	t.Run("数据库可达返回 200", func(t *testing.T) {
		server := newTestServer(t, withDBPing(func(ctx context.Context) error { return nil }))
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/readyz", "", nil), http.StatusOK, 0)
	})

	t.Run("数据库不可达返回 503", func(t *testing.T) {
		server := newTestServer(t, withDBPing(func(ctx context.Context) error {
			return errors.New("dial tcp 10.0.0.1:5432: connect refused")
		}))
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/readyz", "", nil), http.StatusServiceUnavailable, 50301)
	})

	t.Run("未注入检查函数退化为轻量 200", func(t *testing.T) {
		server := newTestServer(t)
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/readyz", "", nil), http.StatusOK, 0)
	})

	t.Run("真实测试库连通返回 200", func(t *testing.T) {
		sqlDB, err := testDB.DB()
		if err != nil {
			t.Fatalf("获取测试库连接池失败: %v", err)
		}
		server := newTestServer(t, withDBPing(sqlDB.PingContext))
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/readyz", "", nil), http.StatusOK, 0)
	})

	t.Run("liveness 不查依赖始终 200", func(t *testing.T) {
		server := newTestServer(t, withDBPing(func(ctx context.Context) error {
			return errors.New("数据库挂了")
		}))
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/healthz", "", nil), http.StatusOK, 0)
	})

	t.Run("排空标志置位后 readiness 立即 503（SIGTERM 摘流）", func(t *testing.T) {
		// 评测 P1-8：DB 健康 + 排空标志 → 503 摘流，避免滚动更新瞬窗 502
		var draining atomic.Bool
		server := newTestServer(t, withDBPing(router.DrainAwarePing(func(ctx context.Context) error {
			return nil // DB 健康
		}, &draining)))
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/readyz", "", nil), http.StatusOK, 0)

		draining.Store(true)
		w := doRequest(t, server, http.MethodGet, "/readyz", "", nil)
		requireEnvelope(t, w, http.StatusServiceUnavailable, 50301)
	})

	t.Run("排空标志置位但 DB 故障仍 503（语义叠加）", func(t *testing.T) {
		var draining atomic.Bool
		draining.Store(true)
		server := newTestServer(t, withDBPing(router.DrainAwarePing(func(ctx context.Context) error {
			return errors.New("dial tcp: connect refused")
		}, &draining)))
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/readyz", "", nil), http.StatusServiceUnavailable, 50301)
	})

	t.Run("排空标志 nil 兼容原 DB 语义", func(t *testing.T) {
		server := newTestServer(t, withDBPing(router.DrainAwarePing(func(ctx context.Context) error {
			return nil
		}, nil)))
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/readyz", "", nil), http.StatusOK, 0)
	})
}

// 优雅关停（轮询器排空）：在途轮询存在时 DrainPollers 必须取消并等待 goroutine 退出，
// 而不是留下悬挂的轮询被进程退出硬杀（终态收敛与通知时机丢失）
func TestDrainPollersWaitsInFlight(t *testing.T) {
	server := newTestServer(t)
	argoSrv := startFakeArgoCDForDeploy(t)
	appID, _ := createAppAndEnv(t, server, "drain-svc", "staging-drain", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-drain", argoSrv.URL)

	deploySvc, _ := newRecoveryServices()
	deploySvc.DrainPollers(context.Background())

	sweepInFlightRecords(t)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v9.9.10")
	// 世界状态：部署刚开跑（running），轮询进行中（fake ArgoCD 前两次返回 Progressing，保持非终态）
	if err := testDB.Model(&model.DeploymentRecord{}).
		Where("id = ?", recordID).
		Updates(map[string]any{
			"status":     model.DeploymentStatusRunning,
			"created_at": time.Now(),
			"started_at": time.Now(),
		}).Error; err != nil {
		t.Fatalf("构造在途部署状态失败: %v", err)
	}
	if _, _, err := deploySvc.RecoverActiveDeployments(context.Background()); err != nil {
		t.Fatalf("恢复在途部署失败: %v", err)
	}

	if n := testutil.ToFloat64(metrics.ActivePollers.WithLabelValues("deployment")); n != 1 {
		t.Fatalf("恢复后应有 1 个在途部署轮询，实际 %v", n)
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	deploySvc.DrainPollers(ctx)
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("DrainPollers 应快速排空在途轮询，实际耗时 %v", elapsed)
	}
	if n := testutil.ToFloat64(metrics.ActivePollers.WithLabelValues("deployment")); n != 0 {
		t.Fatalf("排空后在途轮询应归零，实际 %v", n)
	}
}

// 优雅关停（通知派发器）：GracefulStop 停止循环并等待排空，必须快速返回且幂等
func TestOutboxDispatcherGracefulStop(t *testing.T) {
	outboxRepo := repository.NewOutboxRepository(testDB)
	deployRepo := repository.NewDeploymentRepository(testDB)
	dispatcher := service.NewOutboxDispatcher(outboxRepo, deployRepo, nil)
	go dispatcher.Start(context.Background())
	// 等待 Start 注册内部取消函数（GracefulStop 对未启动实例是幂等空操作）
	time.Sleep(200 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		dispatcher.GracefulStop(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("GracefulStop 未在超时内返回（派发循环或批次等待悬挂）")
	}

	// 重复调用应安全返回（幂等）
	dispatcher.GracefulStop(ctx)
	// 未启动过的实例直接返回，不应悬挂或 panic
	service.NewOutboxDispatcher(outboxRepo, deployRepo, nil).GracefulStop(ctx)
}
