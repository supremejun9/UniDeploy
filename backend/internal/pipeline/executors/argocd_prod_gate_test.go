package executors

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/testdb"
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
		// Environment 钩子依赖加密组件（与 service 层测试同密钥）
		if err := crypto.Init("01234567890123456789012345678901"); err != nil {
			prodGateDBErr = err
			return
		}
		db, err := testdb.Open("ut_executors", database.AutoMigrate)
		if err != nil {
			if testdb.IsMigrateError(err) {
				prodGateMigErr = err
			} else {
				prodGateDBErr = err
			}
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

func startDeployArgoStub(t *testing.T, project, name string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	var live map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/applications/"+name && r.URL.Query().Get("project") == project:
			if live == nil {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":5}`))
				return
			}
			_ = json.NewEncoder(w).Encode(live)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/applications" && r.URL.Query().Get("upsert") != "true":
			var app map[string]any
			if live != nil {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if err := json.NewDecoder(r.Body).Decode(&app); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			meta, _ := app["metadata"].(map[string]any)
			spec, _ := app["spec"].(map[string]any)
			if meta["name"] != name || spec["project"] != project {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			meta["uid"], meta["resourceVersion"] = "dag-test-uid", "1"
			app["status"] = map[string]any{
				"health":  map[string]string{"status": "Healthy"},
				"sync":    map[string]string{"status": "Synced"},
				"summary": map[string]any{"images": []string{"registry.example.com/ut/prodgate:" + argocd.HelmParameterValue(app, "image.tag")}},
			}
			live = app
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected Argo CD request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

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
	envName := fmt.Sprintf("ut-pl-prodgate-env-%d", suffix)
	argo := startDeployArgoStub(t, envName, service.ArgoCDApplicationName(app.Name, envName))
	// 首次建 ArgoCD 应用前有集群存量 Deployment 探测护栏（fail-closed）：
	// 假 kubeconfig 会被拦死，指到 404 空集群（探测=无同名存量，放行）
	emptyCluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(emptyCluster.Close)
	env := &model.Environment{
		Name:             envName,
		K8sClusterURL:    "https://k8s-ut.example.com:6443",
		K8sKubeconfig:    "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + emptyCluster.URL + "\ncontexts:\n- name: local\n  context: {cluster: local, user: fixture}\ncurrent-context: local\nusers:\n- name: fixture\n  user: {}\n",
		ArgoCDURL:        argo.URL,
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

func seedRunningDeployNode(t *testing.T, db *gorm.DB, appID string, tc *pipeline.TaskContext) {
	t.Helper()
	pl := model.Pipeline{ApplicationID: appID, JenkinsJob: "ut/argocd"}
	if err := db.Create(&pl).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&pl) })
	def := model.PipelineNode{PipelineID: pl.ID, NodeName: tc.Node.NodeName, NodeType: tc.Node.NodeType}
	if err := db.Create(&def).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&def) })
	run := model.PipelineRun{ID: tc.RunID.String(), PipelineID: pl.ID, Provider: model.PipelineProviderDAG, Status: model.PipelineRunStatusRunning, Parameters: model.ParamMap{}}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&run) })
	node := model.PipelineRunNode{ID: tc.NodeRunID.String(), NodeID: def.ID, RunID: run.ID, NodeName: def.NodeName, NodeType: def.NodeType, Status: model.NodeStatusRunning, ConfigSnapshot: tc.Node.Config, Attempt: tc.Attempt}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&node) })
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
func prodGateTaskContext(appID, appName, envName string) (*pipeline.TaskContext, *[]string) {
	logs := &[]string{}
	tc := &pipeline.TaskContext{
		RunID:         uuid.New(),
		NodeRunID:     uuid.New(),
		ApplicationID: appID,
		Node: &model.PipelineNode{NodeName: "deploy-prod", NodeType: "argocd_deploy", Config: model.JSONMap{
			"app_name":           appName,
			"env_name":           envName,
			"wait_timeout_hours": "0",
		}},
		Variables:      map[string]string{"IMAGE_REF": "registry.example.com/ut/prodgate:v1.2.3"},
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
	tc, _ := prodGateTaskContext(app.ID, app.Name, env.Name)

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

// TestArgoCDDeployRejectsForeignApplicationTarget 节点 app_name 可被编排成员改写：
// 部署必须限定在流水线所属应用内，跨应用目标在创建部署前拒绝
func TestArgoCDDeployRejectsForeignApplicationTarget(t *testing.T) {
	db := prodGateTestDB(t)
	app, env := seedProdGateAppEnv(t, db, false, false)
	e := newProdGateExecutor(db)

	t.Run("目标应用不属于流水线", func(t *testing.T) {
		tc, _ := prodGateTaskContext(uuid.NewString(), app.Name, env.Name)
		err := e.Execute(context.Background(), tc)
		if err == nil || !strings.Contains(err.Error(), "不属于当前流水线") {
			t.Fatalf("跨应用目标应被拒绝: %v", err)
		}
		if records := countDeployments(t, db, env.ID); len(records) != 0 {
			t.Fatalf("拒绝后不应创建部署记录，实际 %d 条", len(records))
		}
	})

	t.Run("缺少流水线应用上下文", func(t *testing.T) {
		tc, _ := prodGateTaskContext("", app.Name, env.Name)
		err := e.Execute(context.Background(), tc)
		if err == nil || !strings.Contains(err.Error(), "缺少流水线应用上下文") {
			t.Fatalf("缺少应用上下文应拒绝执行: %v", err)
		}
		if records := countDeployments(t, db, env.ID); len(records) != 0 {
			t.Fatalf("拒绝后不应创建部署记录，实际 %d 条", len(records))
		}
	})
}

func TestArgoCDDeployRequiresWaitingForApproval(t *testing.T) {
	for _, prod := range []bool{true, false} {
		t.Run(fmt.Sprintf("production=%t", prod), func(t *testing.T) {
			db := prodGateTestDB(t)
			app, env := seedProdGateAppEnv(t, db, prod, true)
			e := newProdGateExecutor(db)
			tc, _ := prodGateTaskContext(app.ID, app.Name, env.Name)
			if err := e.Execute(context.Background(), tc); err == nil || !strings.Contains(err.Error(), "wait_timeout_hours") {
				t.Fatalf("零等待模式必须拒绝需要审批的环境: %v", err)
			}
			if records := countDeployments(t, db, env.ID); len(records) != 0 {
				t.Fatalf("拒绝后不应创建部署或审批: %+v", records)
			}

			seedRunningDeployNode(t, db, app.ID, tc)
			tc.Node.Config["wait_timeout_hours"] = "1"
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			tc.WriteLog = func(line string) {
				if strings.Contains(line, "部署等待审批中") {
					cancel()
				}
			}
			if err := e.Execute(ctx, tc); err != context.Canceled {
				t.Fatalf("节点应等到观察到待审批状态: %v", err)
			}
			records := countDeployments(t, db, env.ID)
			if len(records) != 1 || records[0].Status != model.DeploymentStatusPendingApproval || records[0].Operator != pipelineOperator.Username {
				t.Fatalf("等待模式应提交一条待审部署: %+v", records)
			}
			var approval model.DeploymentApproval
			if err := db.First(&approval, "deployment_id = ?", records[0].ID).Error; err != nil || approval.Status != model.ApprovalStatusPending {
				t.Fatalf("待审部署必须关联待审批头: %+v, %v", approval, err)
			}
		})
	}
}
