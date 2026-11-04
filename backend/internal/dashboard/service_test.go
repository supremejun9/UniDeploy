package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/database"
	"github.com/unideploy/unideploy/pkg/logger"
)

var (
	dashTestDBOnce sync.Once
	dashTestDB     *gorm.DB
	dashTestDBErr  error
)

// dashTestDBHandle 返回仪表盘单元测试共用的 Postgres 连接；
// 数据库不可达时跳过（集成目录已覆盖完整集成场景）
func dashTestDBHandle(t *testing.T) *gorm.DB {
	t.Helper()
	dashTestDBOnce.Do(func() {
		logger.Init("test", "error")
		dsn := os.Getenv("TEST_DB_URL")
		if dsn == "" {
			dsn = "host=localhost port=5432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC"
		}
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
			Logger: gormlogger.Default.LogMode(gormlogger.Silent),
		})
		if err != nil {
			dashTestDBErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			dashTestDBErr = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := sqlDB.PingContext(ctx); err != nil {
			dashTestDBErr = err
			return
		}
		if err := crypto.Init("01234567890123456789012345678901"); err != nil {
			dashTestDBErr = err
			return
		}
		if err := database.AutoMigrate(db); err != nil {
			dashTestDBErr = err
			return
		}
		dashTestDB = db
	})
	if dashTestDBErr != nil {
		t.Skipf("测试数据库不可达，跳过: %v", dashTestDBErr)
	}
	return dashTestDB
}

// slowPodList fake K8s API server：/api/v1/pods 延迟 delay 后返回 2 个 Pod 的 PodList
func slowPodList(t *testing.T, delay time.Duration) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/pods", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","metadata":{"resourceVersion":"1"},"items":[{"metadata":{"name":"p1","namespace":"ns1"},"spec":{"containers":[{"name":"c"}]},"status":{"phase":"Running"}},{"metadata":{"name":"p2","namespace":"ns1"},"spec":{"containers":[{"name":"c"}]},"status":{"phase":"Running"}}]}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, &hits
}

// TestEnvironmentsParallelUnderSlowK8s 锁定 spec 3.7：
// 10 环境 × 慢 K8s（每请求 300ms）时 Environments 并行装配（限流 4）总耗时 <2.5s
// （串行为 10×300ms=3s+，race 检测器放大开销故余量放宽）；TTL 内重复请求命中进程缓存，不再穿透到 fake server
func TestEnvironmentsParallelUnderSlowK8s(t *testing.T) {
	db := dashTestDBHandle(t)
	server, podHits := slowPodList(t, 300*time.Millisecond)
	// ArgoCD fake：立即返回空 ApplicationList（degraded 0），不参与慢预算
	argoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metadata":{"resourceVersion":"1"},"items":[]}`))
	}))
	t.Cleanup(argoServer.Close)
	kubeconfig := "apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: " + server.URL + "\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n"

	// 进程级缓存跨测试共享：测试前清空，避免其他用例的缓存条目干扰计数断言
	externalMu.Lock()
	podCache = make(map[string]cachedValue[int])
	argoCache = make(map[string]cachedValue[argoHealth])
	externalMu.Unlock()

	// 隔离遗留环境：集成测试的 fixture（指向死域名/死端口）会被 Environments
	// 一并列出，各自等满外部调用超时，污染计时断言。临时软删、结束时恢复，
	// 不破坏其他测试的数据；本测试环境用后硬删
	const namePrefix = "dash-par-"
	// 先记录将被软删行的主键，Cleanup 仅恢复这些行：
	// 共享 test_db 中测试前本就软删的环境不能被无条件复活
	var isolatedIDs []string
	if err := db.Table("environments").
		Where("name NOT LIKE ?", namePrefix+"%").
		Where("deleted_at IS NULL").
		Pluck("id", &isolatedIDs).Error; err != nil {
		t.Fatalf("记录遗留环境 ID 失败: %v", err)
	}
	if err := db.Table("environments").
		Where("name NOT LIKE ?", namePrefix+"%").
		Where("deleted_at IS NULL").
		Update("deleted_at", time.Now()).Error; err != nil {
		t.Fatalf("隔离遗留环境失败: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Unscoped().Where("name LIKE ?", namePrefix+"%").Delete(&model.Environment{}).Error; err != nil {
			t.Errorf("清理本测试环境失败: %v", err)
		}
		if len(isolatedIDs) > 0 {
			if err := db.Table("environments").Where("id IN ?", isolatedIDs).Update("deleted_at", nil).Error; err != nil {
				t.Errorf("恢复遗留环境失败: %v", err)
			}
		}
	})

	envsRepo := repository.NewEnvironmentRepository(db)
	svc := NewService(db, envsRepo)
	ctx := context.Background()

	// 环境名带时间戳，多次运行不与遗留软删数据冲突；创建顺序即期望输出顺序（List 按 created_at ASC）
	stamp := time.Now().UTC().Format("20060102150405")
	names := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("dash-par-%s-%02d", stamp, i)
		env := model.Environment{
			Name:          name,
			K8sClusterURL: server.URL,
			K8sKubeconfig: kubeconfig,
			// ArgoCD 用立即响应的 fake（空列表 → degraded 0）：
			// 连接拒绝会触发 client 的退避重试，拖累计时断言主干
			ArgoCDURL:   argoServer.URL,
			ArgoCDToken: "unused",
			RegistryURL: "http://registry-unused",
			IsActive:    true,
		}
		if err := envsRepo.Create(ctx, &env); err != nil {
			t.Fatalf("创建环境 %s 失败: %v", name, err)
		}
		names = append(names, name)
	}

	start := time.Now()
	result, err := svc.Environments(ctx)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Environments 失败: %v", err)
	}
	// race 检测器放大 sleep 与调度开销，计时断言仅非 race 模式锁定；
	// race 模式仍锁定顺序/Pod 数/缓存命中等功能语义
	if !raceEnabled && elapsed >= 2500*time.Millisecond {
		t.Fatalf("10 环境慢 K8s 下耗时 %v，应 <2.5s（并行装配）", elapsed)
	}
	if len(result) != 10 {
		t.Fatalf("应返回 10 环境，实际 %d", len(result))
	}
	for i, health := range result {
		if health.Environment != names[i] {
			t.Fatalf("输出顺序应与创建顺序一致: 位置 %d 期望 %s 实际 %s", i, names[i], health.Environment)
		}
		if health.TotalPods != 2 {
			t.Fatalf("环境 %s Pod 数应为 2，实际 %d", health.Environment, health.TotalPods)
		}
	}

	// TTL 内重复请求：命中进程缓存，pod 请求计数不变
	before := podHits.Load()
	if _, err := svc.Environments(ctx); err != nil {
		t.Fatalf("第二次 Environments 失败: %v", err)
	}
	if after := podHits.Load(); after != before {
		t.Fatalf("TTL 内重复请求不应穿透: 计数 %d → %d", before, after)
	}
}
