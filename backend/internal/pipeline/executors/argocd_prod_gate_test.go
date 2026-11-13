package executors

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/database"
	"github.com/unideploy/unideploy/pkg/logger"
)

// B9b 流水线部署节点生产门禁：执行器以系统 admin 身份调用 CreateDeployment，
// 服务层对 admin 直接放行，因此生产环境必须由执行器自身强制走审批流

var (
	prodGateDBOnce sync.Once
	prodGateDB     *gorm.DB
	prodGateDBErr  error
	prodGateMigErr error
)

// prodGateTestDB 部署节点 Execute 级测试共用 Postgres（全量迁移，含部署/审批/事件表）；
// 库不可达时跳过，迁移失败直接判失败（与 service 层测试同策略）
func prodGateTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	prodGateDBOnce.Do(func() {
		logger.Init("test", "error")
		dsn := os.Getenv("TEST_DB_URL")
		if dsn == "" {
			dsn = "host=localhost port=5432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC"
		}
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
		if err != nil {
			prodGateDBErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			prodGateDBErr = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := sqlDB.PingContext(ctx); err != nil {
			prodGateDBErr = err
			return
		}
		// Environment 钩子依赖加密组件（与 service 层测试同密钥）
		if err := crypto.Init("01234567890123456789012345678901"); err != nil {
			prodGateDBErr = err
			return
		}
		if err := database.AutoMigrate(db); err != nil {
			prodGateMigErr = err
			return
		}
		prodGateDB = db
	})
	if prodGateMigErr != nil {
		t.Fatalf("初始化测试表结构失败: %v", prodGateMigErr)
	}
	if prodGateDBErr != nil {
		t.Skipf("Postgres 测试库不可达，跳过: %v", prodGateDBErr)
	}
	return prodGateDB
}

// seedProdGateAppEnv 创建应用 + 环境（ArgoCD 指向不可达地址，任何真实下发都会失败），
// 清理时先删审批单与部署记录再删环境/应用
func seedProdGateAppEnv(t *testing.T, db *gorm.DB, isProduction, requireApproval bool) (*model.Application, *model.Environment) {
	t.Helper()
	suffix := time.Now().UnixNano()
	app := &model.Application{
		Name:      fmt.Sprintf("ut-pl-prodgate-app-%d", suffix),
		GitRepo:   "https://git.example.com/ut/prodgate.git",
		CreatedBy: "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	env := &model.Environment{
		Name:             fmt.Sprintf("ut-pl-prodgate-env-%d", suffix),
		K8sClusterURL:    "https://k8s-ut.example.com:6443",
		K8sKubeconfig:    "fake-kubeconfig",
		ArgoCDURL:        "http://127.0.0.1:1",
		ArgoCDToken:      "fake-token",
		RegistryURL:      "registry.example.com/ut",
		IsActive:         true,
		RequireApproval:  requireApproval,
		DefaultApprovers: model.StringList{"prodgate-approver"},
		IsProduction:     isProduction,
	}
	if err := db.Create(env).Error; err != nil {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		t.Fatalf("创建环境失败: %v", err)
	}
	t.Cleanup(func() {
		db.Exec(`DELETE FROM deployment_approvals WHERE deployment_id IN (SELECT id FROM deployment_records WHERE environment_id = ?)`, env.ID)
		db.Unscoped().Where("environment_id = ?", env.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	return app, env
}

// newProdGateExecutor 与装配处同源的部署节点（真实 DeploymentService + 仓库）
func newProdGateExecutor(db *gorm.DB) *ArgoCDDeployExecutor {
	apps := repository.NewApplicationRepository(db)
	envs := repository.NewEnvironmentRepository(db)
	deploys := service.NewDeploymentService(apps, envs,
		repository.NewDeploymentRepository(db),
		service.DefaultArgoCDClientFactory,
		repository.NewApprovalRepository(db),
		repository.NewPlatformEventRepository(db), time.Hour)
	e := NewArgoCDDeployExecutor(deploys, apps, envs)
	e.PollInterval = 10 * time.Millisecond
	return e
}

// prodGateTaskContext 部署节点上下文：wait_timeout_hours=0 提交即返回，不进入等待
func prodGateTaskContext(appName, envName string) (*pipeline.TaskContext, *[]string) {
	logs := &[]string{}
	tc := &pipeline.TaskContext{
		RunID:     uuid.New(),
		NodeRunID: uuid.New(),
		Node: &model.PipelineNode{NodeName: "deploy-prod", NodeType: "argocd_deploy", Config: model.JSONMap{
			"app_name":           appName,
			"env_name":           envName,
			"wait_timeout_hours": "0",
		}},
		Variables:      map[string]string{"IMAGE_REF": "registry.example.com/ut/prodgate:v1.2.3"},
		ReportStatus:   func(string) {},
		SetExternalRef: func(string) {},
		WriteLog:       func(line string) { *logs = append(*logs, line) },
		ReportOutput:   func(string, string) {},
	}
	return tc, logs
}

func countDeployments(t *testing.T, db *gorm.DB, envID string) []model.DeploymentRecord {
	t.Helper()
	var records []model.DeploymentRecord
	if err := db.Where("environment_id = ?", envID).Find(&records).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	return records
}

// TestProductionDeployGate 门禁判定矩阵：仅「生产 + 未开审批」拒绝
func TestProductionDeployGate(t *testing.T) {
	cases := []struct {
		name            string
		isProduction    bool
		requireApproval bool
		wantErr         bool
	}{
		{"生产未开审批拒绝", true, false, true},
		{"生产开审批放行", true, true, false},
		{"非生产开审批放行", false, true, false},
		{"非生产未开审批放行", false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := productionDeployGate(&model.Environment{Name: "env-x", IsProduction: c.isProduction, RequireApproval: c.requireApproval})
			if (err != nil) != c.wantErr {
				t.Fatalf("wantErr=%v, got %v", c.wantErr, err)
			}
			if err != nil && (!strings.Contains(err.Error(), "审批") || !strings.Contains(err.Error(), "env-x")) {
				t.Fatalf("错误文案应含环境名并说明需开启部署审批，实际: %v", err)
			}
		})
	}
}

// TestArgoCDDeployProdWithoutApprovalRejected 生产 + 未开审批：节点失败，且不落任何部署记录
func TestArgoCDDeployProdWithoutApprovalRejected(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, true, false)
	e := newProdGateExecutor(db)
	tc, _ := prodGateTaskContext(app.Name, env.Name)

	err := e.Execute(context.Background(), tc)
	if err == nil {
		t.Fatalf("生产环境未开启审批时流水线部署应失败，实际放行")
	}
	if !strings.Contains(err.Error(), "审批") {
		t.Fatalf("错误文案应说明需开启部署审批，实际: %v", err)
	}
	if records := countDeployments(t, db, env.ID); len(records) != 0 {
		t.Fatalf("门禁拒绝时不应创建部署记录，实际 %d 条（首条状态 %s）", len(records), records[0].Status)
	}
}

// TestArgoCDDeployProdWithApprovalPending 生产 + 开审批：保持现状，落 pending_approval 等待审批人放行
func TestArgoCDDeployProdWithApprovalPending(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, true, true)
	e := newProdGateExecutor(db)
	tc, _ := prodGateTaskContext(app.Name, env.Name)

	if err := e.Execute(context.Background(), tc); err != nil {
		t.Fatalf("生产环境已开启审批时应提交审批，实际报错: %v", err)
	}
	records := countDeployments(t, db, env.ID)
	if len(records) != 1 {
		t.Fatalf("应落 1 条部署记录，实际 %d 条", len(records))
	}
	if records[0].Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("部署记录应为 pending_approval，实际 %s", records[0].Status)
	}
	if records[0].Operator != pipelineOperator.Username {
		t.Fatalf("部署记录发起人应为流水线系统身份，实际 %s", records[0].Operator)
	}
}

// TestArgoCDDeployNonProdApprovalPending 非生产 + 开审批：行为不变（落 pending_approval）
func TestArgoCDDeployNonProdApprovalPending(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, false, true)
	e := newProdGateExecutor(db)
	tc, _ := prodGateTaskContext(app.Name, env.Name)

	if err := e.Execute(context.Background(), tc); err != nil {
		t.Fatalf("非生产环境门禁不应介入，实际报错: %v", err)
	}
	records := countDeployments(t, db, env.ID)
	if len(records) != 1 || records[0].Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("非生产开审批应落 1 条 pending_approval，实际 %+v", records)
	}
}
