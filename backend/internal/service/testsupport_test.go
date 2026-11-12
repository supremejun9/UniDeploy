package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/database"
	"github.com/unideploy/unideploy/pkg/logger"
)

var (
	testDBOnce         sync.Once
	testDBConn         *gorm.DB
	testDBErr          error
	testDBMigrationErr error
)

// testServiceDB 返回服务层单元测试共用的 Postgres 连接。
// 数据库不可达时跳过（集成目录的 TestMain 已覆盖完整集成场景，
// 此处仅保证有库环境下单元测试真实执行、无库环境下 go test ./... 全绿）
func testServiceDB(t *testing.T) *gorm.DB {
	t.Helper()
	testDBOnce.Do(func() {
		logger.Init("test", "error")
		dsn := os.Getenv("TEST_DB_URL")
		if dsn == "" {
			dsn = "host=localhost port=5432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC"
		}
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
			Logger: gormlogger.Default.LogMode(gormlogger.Silent),
		})
		if err != nil {
			testDBErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			testDBErr = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := sqlDB.PingContext(ctx); err != nil {
			testDBErr = err
			return
		}
		// Environment 钩子依赖加密组件（同集成测试初始化）
		if err := crypto.Init("01234567890123456789012345678901"); err != nil {
			testDBErr = err
			return
		}
		if err := database.AutoMigrate(db); err != nil {
			testDBMigrationErr = err
			return
		}
		testDBConn = db
	})
	// 已连接测试库时迁移失败必须使测试失败，不能当作无库跳过。
	if testDBMigrationErr != nil {
		t.Fatalf("初始化服务层测试表结构失败: %v", testDBMigrationErr)
	}
	if testDBErr != nil {
		t.Skipf("Postgres 测试库不可用，跳过（TEST_DB_URL）: %v", testDBErr)
	}
	return testDBConn
}

var fixtureSeq int

// seedDeploymentFixture 创建满足外键约束的应用+环境+部署记录（审批流中段或指定状态），
// 并注册 t.Cleanup 硬删清理。argoURL 为空表示该用例不触达 ArgoCD。
// approvers 非 nil 时同时创建 pending 审批单（复现审批人列表配置场景）
func seedDeploymentFixture(
	t *testing.T,
	db *gorm.DB,
	status string,
	operator string,
	argoURL string,
	approvers model.StringList,
) *model.DeploymentRecord {
	t.Helper()
	// 名称冲突重试：fixture 名随进程内计数器生成，跨进程残留/并发跑测会撞
	// 唯一名（idx_applications_name）；撞号时递增计数器整体重试，其余错误直接失败
	for attempt := 0; attempt < 5; attempt++ {
		fixtureSeq++
		record, err := trySeedDeploymentFixture(t, db, status, operator, argoURL, approvers)
		if err == nil {
			return record
		}
		if !strings.Contains(err.Error(), "23505") {
			t.Fatalf("seed fixture failed: %v", err)
		}
	}
	t.Fatal("seed fixture: unique-name retries exhausted")
	return nil
}

func trySeedDeploymentFixture(
	t *testing.T,
	db *gorm.DB,
	status string,
	operator string,
	argoURL string,
	approvers model.StringList,
) (*model.DeploymentRecord, error) {
	app := &model.Application{
		Name:      fmt.Sprintf("ut-app-%d", fixtureSeq),
		GitRepo:   "https://git.example.com/team/ut-app.git",
		CreatedBy: operator,
	}
	if err := db.Create(app).Error; err != nil {
		return nil, err
	}
	// 逐对象立即注册清理：后续 create 失败进入重试时不泄漏已落库对象
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	env := &model.Environment{
		Name:          fmt.Sprintf("ut-env-%d", fixtureSeq),
		K8sClusterURL: "https://k8s-ut.example.com:6443",
		K8sKubeconfig: "fake-kubeconfig",
		ArgoCDURL:     argoURL,
		ArgoCDToken:   "fake-token",
		RegistryURL:   "registry.example.com/team",
		IsActive:      true,
	}
	if err := db.Create(env).Error; err != nil {
		return nil, err
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
	})
	record := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ImageTag:              "v0.0.1",
		Status:                status,
		Operator:              operator,
		ArgoCDApplicationName: fmt.Sprintf("%s-%s", app.Name, env.Name),
	}
	if err := db.Create(record).Error; err != nil {
		return nil, err
	}
	t.Cleanup(func() {
		db.Unscoped().Where("deployment_id = ?", record.ID).Delete(&model.DeploymentApproval{})
		db.Unscoped().Where("id = ?", record.ID).Delete(&model.DeploymentRecord{})
	})
	if approvers != nil {
		approval := &model.DeploymentApproval{
			DeploymentID: record.ID,
			Approvers:    approvers,
			Status:       model.ApprovalStatusPending,
			ExpiresAt:    time.Now().Add(time.Hour),
		}
		if err := db.Create(approval).Error; err != nil {
			return nil, err
		}
	}
	return record, nil
}

// startFakeArgoCDInstantSuccess 返回「同步立即成功」的假 ArgoCD：
// POST .../sync 返回 200，GET 应用详情返回 Healthy/Synced 终态
func startFakeArgoCDInstantSuccess(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sync") && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"metadata":{"name":"fake"},"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"}}}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}
