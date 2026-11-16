//go:build e2e

// Package e2e 冒烟端到端测试：完整走通
// 创建应用 → 配置流水线 → 触发构建 → 通用 CI 回调收敛 → 创建部署（审批流）
// → 审批通过执行 → ArgoCD 状态收敛 success → 触发回滚 → 回滚收敛。
//
// 运行方式（需 Postgres 测试库）：
//
//	go test -tags=e2e ./tests/e2e -v -timeout 600s
//
// CI（GitHub Actions）在 backend job 中以同一 Postgres service 执行该入口；
// 默认 go test ./... 不编译本包（build tag 隔离），不影响常规单测。
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/dashboard"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/router"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/testdb"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/database"
	"github.com/unideploy/unideploy/pkg/jwtx"
	"github.com/unideploy/unideploy/pkg/logger"
)

var (
	testDB   *gorm.DB
	testJWT  *jwtx.Manager
	adminTok string
	opsTok   string
	devTok   string
)

func TestMain(m *testing.M) {
	logger.Init("test", "error")
	defer logger.Sync()
	db, err := testdb.Open("ut_e2e", database.AutoMigrate)
	if err != nil {
		if testdb.IsMigrateError(err) {
			fmt.Println("E2E 测试建表失败:", err)
			os.Exit(1)
		}
		fmt.Println("E2E 测试：无法连接测试数据库（", err, "）")
		fmt.Println("提示：docker run -d -e POSTGRES_USER=unideploy -e POSTGRES_PASSWORD=unideploy -e POSTGRES_DB=test_db -p 5432:5432 postgres:15")
		os.Exit(1)
	}
	if err := crypto.Init("01234567890123456789012345678901"); err != nil {
		fmt.Println("初始化加密组件失败:", err)
		os.Exit(1)
	}
	if err := database.SeedSystemRoles(db); err != nil {
		fmt.Println("内置角色 seed 失败:", err)
		os.Exit(1)
	}
	testDB = db
	testJWT = jwtx.NewManager("e2e-test-secret", "unideploy", time.Hour)
	for _, u := range []model.User{
		{ID: "00000000-0000-0000-0000-00000000e001", Username: "admin-user", Role: model.RoleAdmin, AuthSource: model.AuthSourceLocal},
		{ID: "00000000-0000-0000-0000-00000000e002", Username: "dev-user", Role: model.RoleDeveloper, AuthSource: model.AuthSourceLocal},
		{ID: "00000000-0000-0000-0000-00000000e003", Username: "ops-user", Role: model.RoleOps, AuthSource: model.AuthSourceLocal},
	} {
		if err := db.Create(&u).Error; err != nil {
			fmt.Println("创建测试用户失败:", err)
			os.Exit(1)
		}
	}
	adminTok, _ = testJWT.Generate("00000000-0000-0000-0000-00000000e001", "admin-user", model.RoleAdmin, 0)
	devTok, _ = testJWT.Generate("00000000-0000-0000-0000-00000000e002", "dev-user", model.RoleDeveloper, 0)
	opsTok, _ = testJWT.Generate("00000000-0000-0000-0000-00000000e003", "ops-user", model.RoleOps, 0)
	os.Exit(m.Run())
}

// startFakeJenkins 假 Jenkins：参数化构建 201+队列，队列解析返回构建号 42，
// 构建状态 building=true（RUNNING），consoleText 返回固定日志
func startFakeJenkins(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/queue/item/1/api/json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"executable":{"number":42}}`))
	})
	mux.HandleFunc("/job/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/buildWithParameters") || strings.HasSuffix(r.URL.Path, "/build"):
			w.Header().Set("Location", "/queue/item/1/")
			w.WriteHeader(http.StatusCreated)
		case strings.HasSuffix(r.URL.Path, "/consoleText"):
			_, _ = w.Write([]byte("Started by user e2e\nbuild step ok\nFinished: SUCCESS\n"))
		default: // .../api/json 构建详情
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"number":42,"building":true,"result":null}`))
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// startFakeArgoCD 假 ArgoCD：应用查询/创建/更新/同步一律成功，状态恒为 Healthy/Synced。
// 保存平台 POST/PUT 的 Application manifest，GET 时按其中的 image.tag 回填
// status.summary.images——与真实 ArgoCD 一致，收敛校验要求 live 镜像命中目标 tag
// （E5-4 发现 41），固定空 spec 会让部署永远停在 running。
func startFakeArgoCD(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	var stored map[string]any
	writeApp := func(w http.ResponseWriter, app map[string]any, withStatus bool) {
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{"metadata": map[string]any{"name": "fake"}}
		if app != nil {
			if meta, ok := app["metadata"]; ok {
				resp["metadata"] = meta
			}
			if spec, ok := app["spec"]; ok {
				resp["spec"] = spec
			}
		}
		if withStatus {
			status := map[string]any{
				"health": map[string]string{"status": "Healthy"},
				"sync":   map[string]string{"status": "Synced"},
			}
			if tag := argocd.HelmParameterValue(resp, "image.tag"); tag != "" {
				status["summary"] = map[string]any{
					"images": []string{"registry.example.com/team/smoke-app:" + tag},
				}
			}
			resp["status"] = status
		}
		_ = json.NewEncoder(w).Encode(resp)
	}
	mux := http.NewServeMux()
	// 仅保存 Application 本体的写入：/sync 等动作端点同样走 POST，
	// 其空 body 不能覆盖已保存的 spec（否则后续 GET 丢失 image.tag）
	isAppWrite := func(r *http.Request) bool {
		if r.Method != http.MethodPost && r.Method != http.MethodPut {
			return false
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/applications")
		return rest == "" || strings.HasPrefix(rest, "/") && !strings.Contains(strings.TrimPrefix(rest, "/"), "/")
	}
	handle := func(w http.ResponseWriter, r *http.Request) {
		if isAppWrite(r) {
			var app map[string]any
			if err := json.NewDecoder(r.Body).Decode(&app); err == nil {
				if _, hasSpec := app["spec"]; hasSpec {
					mu.Lock()
					stored = app
					mu.Unlock()
				}
			}
		}
		mu.Lock()
		app := stored
		mu.Unlock()
		writeApp(w, app, true)
	}
	mux.HandleFunc("/api/v1/applications", handle)
	mux.HandleFunc("/api/v1/applications/", handle)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func newE2EServer(t *testing.T, jenkinsURL string, openCallbackToken string, argoWebhookToken string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Server.Mode = gin.TestMode
	cfg.ArgoCD.WebhookToken = argoWebhookToken
	cfg.Jenkins.URL = jenkinsURL
	cfg.OpenCallback.Token = openCallbackToken

	userRepo := repository.NewUserRepository(testDB)
	appRepo := repository.NewApplicationRepository(testDB)
	envRepo := repository.NewEnvironmentRepository(testDB)
	deployRepo := repository.NewDeploymentRepository(testDB)
	pipelineRepo := repository.NewPipelineRepository(testDB)
	approvalRepo := repository.NewApprovalRepository(testDB)
	settingRepo := repository.NewSystemSettingRepository(testDB)
	roleRepo := repository.NewRoleRepository(testDB)
	artifactRepo := repository.NewArtifactRepository(testDB)
	credentialRepo := repository.NewRegistryCredentialRepository(testDB)
	auditRepo := repository.NewAuditRepository(testDB)
	auditOutboxRepo := repository.NewAuditOutboxRepository(testDB)
	artifactStorage, storageErr := artifact.NewStorage("local", t.TempDir())
	if storageErr != nil {
		t.Fatalf("初始化测试制品存储失败: %v", storageErr)
	}
	jenkinsClient := jenkins.NewClient(jenkinsURL, "e2e", "e2e-token")
	registryManager := registry.NewManager("", "", "", "")
	authSvc := service.NewAuthService(cfg, userRepo, testJWT)
	memberRepo := repository.NewApplicationMemberRepository(testDB)
	memberSvc := service.NewApplicationMemberService(memberRepo, appRepo, deployRepo, pipelineRepo, userRepo)
	appSvc := service.NewApplicationService(appRepo, registryManager, credentialRepo, envRepo, deployRepo, memberRepo, service.DefaultArgoCDClientFactory)
	envSvc := service.NewEnvironmentService(envRepo, deployRepo, appRepo)
	userSvc := service.NewUserService(userRepo)
	permSvc := service.NewPermissionService(roleRepo, userRepo)
	roleSvc := service.NewRoleService(roleRepo, userRepo, permSvc)
	settingSvc := service.NewSettingService(settingRepo, notification.NewDynamicNotifier(nil), jenkinsClient)
	ldapSvc := service.NewLDAPService(settingRepo, userRepo)
	artifactSvc := service.NewArtifactService(artifactRepo, appRepo, artifactStorage)
	authSvc.SetLDAP(ldapSvc)
	deploySvc := service.NewDeploymentService(appRepo, envRepo, deployRepo, service.DefaultArgoCDClientFactory, approvalRepo, nil, 48*time.Hour)
	pipelineSvc := service.NewPipelineService(appRepo, pipelineRepo, service.NewJenkinsProvider(jenkinsClient))
	podSvc := service.NewPodService(appRepo, envRepo, false)
	credentialSvc := service.NewCredentialService(credentialRepo, appRepo)
	dashboardSvc := dashboard.NewService(testDB, envRepo)
	approvalSvc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, cfg.Notify.ApprovalExpire)

	authHandler := handler.NewAuthHandler(cfg, authSvc)
	authHandler.SetPermissionService(permSvc)
	return router.New(cfg, router.Handlers{
		Auth:          authHandler,
		Application:   handler.NewApplicationHandler(appSvc, memberSvc),
		User:          handler.NewUserHandler(userSvc, roleSvc),
		Environment:   handler.NewEnvironmentHandler(envSvc),
		Deployment:    handler.NewDeploymentHandler(deploySvc, memberSvc),
		Webhook:       handler.NewWebhookHandler(deploySvc, argoWebhookToken),
		Pipeline:      handler.NewPipelineHandler(pipelineSvc, memberSvc, "", "", openCallbackToken),
		Dashboard:     dashboard.NewHandler(dashboardSvc),
		Approval:      handler.NewApprovalHandler(approvalSvc, memberSvc),
		Setting:       handler.NewSettingHandler(settingSvc, ldapSvc),
		Role:          handler.NewRoleHandler(roleSvc),
		LDAP:          handler.NewLDAPHandler(ldapSvc),
		Artifact:      handler.NewArtifactHandler(artifactSvc),
		Credential:    handler.NewCredentialHandler(credentialSvc),
		Pod:           handler.NewPodHandler(podSvc, middleware.NewPermissionGuard(permSvc), memberSvc, cfg.Server.CORSOrigins, false),
		Audit:         handler.NewAuditHandler(auditRepo),
		AuditRecorder: auditOutboxRepo,
		Permission:    permSvc,
		TokenUser:     service.NewTokenValidator(userRepo),
	}, testJWT)
}

type apiEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func doRequest(t *testing.T, server *gin.Engine, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("编码请求体失败: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	server.ServeHTTP(w, req)
	return w
}

func requireEnvelope(t *testing.T, w *httptest.ResponseRecorder, httpStatus, bizCode int) apiEnvelope {
	t.Helper()
	if w.Code != httpStatus {
		t.Fatalf("期望 HTTP %d，实际 %d，响应: %s", httpStatus, w.Code, w.Body.String())
	}
	var env apiEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("解析响应失败: %v，响应: %s", err, w.Body.String())
	}
	if env.Code != bizCode {
		t.Fatalf("期望业务码 %d，实际 %d（%s）", bizCode, env.Code, env.Message)
	}
	return env
}

// waitForDeploymentStatus 轮询部署状态直至达到期望终态（审批异步执行/ArgoCD 收敛均为异步）
func waitForDeploymentStatus(t *testing.T, server *gin.Engine, token, deploymentID, want string, timeout time.Duration) model.DeploymentRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last model.DeploymentRecord
	for time.Now().Before(deadline) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/status", token, nil), http.StatusOK, 0)
		// /status 返回 {record, argocd, resources} 包装结构
		var payload struct {
			Record model.DeploymentRecord `json:"record"`
		}
		if err := json.Unmarshal(env.Data, &payload); err != nil {
			t.Fatalf("解析部署状态失败: %v", err)
		}
		last = payload.Record
		if last.Status == want {
			return last
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("等待部署状态 %s 超时，最后状态 %s", want, last.Status)
	return last
}

var e2eMutex sync.Mutex

// TestSmokeE2E 冒烟主链路：
// 创建应用 → 触发构建 → 通用 CI 回调收敛 success → 创建部署（审批流）
// → 审批通过 → ArgoCD 状态收敛 success → 回滚 → 回滚收敛
func TestSmokeE2E(t *testing.T) {
	e2eMutex.Lock()
	defer e2eMutex.Unlock()

	jenkinsSrv := startFakeJenkins(t)
	argoSrv := startFakeArgoCD(t)
	const openToken = "e2e-open-callback-token"
	const argoToken = "e2e-argocd-webhook-token"
	server := newE2EServer(t, jenkinsSrv.URL, openToken, argoToken)

	// 1. 创建应用（名称符合 RFC1123，作为 K8s Namespace / ArgoCD 应用名）
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", adminTok, map[string]any{
		"name":     "smoke-app",
		"git_repo": "https://git.example.com/team/smoke-app.git",
	}), http.StatusCreated, 0)
	var app model.Application
	if err := json.Unmarshal(env.Data, &app); err != nil {
		t.Fatalf("解析应用失败: %v", err)
	}
	if app.ID == "" {
		t.Fatal("应返回应用 ID")
	}

	// R01 归属模型：应用仅成员可见，developer 发起部署与环境配置的审批人
	// （ops-user）均需先加入应用成员，否则部署/审批接口统一 404
	for _, memberID := range []string{
		"00000000-0000-0000-0000-00000000e002", // dev-user：发起人
		"00000000-0000-0000-0000-00000000e003", // ops-user：default_approvers 审批人
	} {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+app.ID+"/members", adminTok, map[string]any{
			"user_id": memberID,
			"role":    "member",
		}), http.StatusOK, 0)
	}

	// 2. 创建环境（开启审批流，审批人 ops-user）
	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":              "smoke-dev",
		"k8s_cluster_url":   "https://k8s-e2e.example.com:6443",
		"kubeconfig":        "apiVersion: v1\nkind: Config\nclusters: []\n",
		"argocd_url":        argoSrv.URL,
		"argocd_token":      "fake-argo-token",
		"registry_url":      "registry.example.com/team",
		"is_active":         true,
		"require_approval":  true,
		"default_approvers": []string{"ops-user"},
	}), http.StatusCreated, 0)
	var environment model.Environment
	if err := json.Unmarshal(envResp.Data, &environment); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}

	// 3. 配置流水线
	envResp = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+app.ID+"/pipeline", adminTok, map[string]any{
		"jenkins_job_name": "team/smoke-job",
		"jenkins_params":   map[string]string{"BRANCH": "main"},
		"auto_trigger":     false,
	}), http.StatusCreated, 0)
	var pipeline model.Pipeline
	if err := json.Unmarshal(envResp.Data, &pipeline); err != nil {
		t.Fatalf("解析流水线失败: %v", err)
	}

	// 4. 触发构建（假 Jenkins 返回构建号 42）
	envResp = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipeline.ID+"/build", adminTok, map[string]any{
		"parameters": map[string]string{"BRANCH": "release/1.0"},
	}), http.StatusCreated, 0)
	var run model.PipelineRun
	if err := json.Unmarshal(envResp.Data, &run); err != nil {
		t.Fatalf("解析构建记录失败: %v", err)
	}
	if run.ID == "" {
		t.Fatal("应返回构建运行记录 ID")
	}
	if run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning {
		t.Fatalf("触发后应为 pending/running，实际 %s", run.Status)
	}

	// 5. 通用 CI 回调（GitLab CI / GitHub Actions / Tekton 形态）推进构建终态
	cbReq := httptest.NewRequest(http.MethodPost, "/api/v1/open/pipelines/callback", mustJSON(t, map[string]any{
		"pipeline_id": pipeline.ID,
		"status":      "success",
		"image_tag":   "v1.0.0",
		"build_log":   "step 1 ok\nstep 2 ok\n",
	}))
	cbReq.Header.Set("Content-Type", "application/json")
	cbReq.Header.Set("X-UniDeploy-Token", openToken)
	cbW := httptest.NewRecorder()
	server.ServeHTTP(cbW, cbReq)
	envResp = requireEnvelope(t, cbW, http.StatusOK, 0)
	if !strings.Contains(string(envResp.Data), `"updated":true`) {
		t.Fatalf("回调应成功更新运行记录，响应: %s", envResp.Data)
	}
	envResp = requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+run.ID+"/status", adminTok, nil), http.StatusOK, 0)
	var finalRun model.PipelineRun
	if err := json.Unmarshal(envResp.Data, &finalRun); err != nil {
		t.Fatalf("解析构建终态失败: %v", err)
	}
	if finalRun.Status != model.PipelineRunStatusSuccess {
		t.Fatalf("回调后构建应为 success，实际 %s", finalRun.Status)
	}

	// 6. 创建部署：developer 发起 → 进入审批流（pending_approval）
	envResp = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", devTok, map[string]any{
		"application_id": app.ID,
		"environment_id": environment.ID,
		"image_tag":      "v1.0.0",
		"description":    "e2e 冒烟部署",
	}), http.StatusCreated, 0)
	var deployment model.DeploymentRecord
	if err := json.Unmarshal(envResp.Data, &deployment); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	if deployment.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("开启审批的环境应进入 pending_approval，实际 %s", deployment.Status)
	}

	// 6a. 非审批人无法审批（403）
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deployment.ID+"/approval/approve", devTok, map[string]string{
		"comment": "发起人不能审批",
	}), http.StatusForbidden, 40301)

	// 7. 审批人（ops-user）通过 → 异步执行（假 ArgoCD ensure/patch + sync）
	envResp = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deployment.ID+"/approval/approve", opsTok, map[string]string{
		"comment": "e2e approve",
	}), http.StatusOK, 0)
	var approved model.DeploymentRecord
	if err := json.Unmarshal(envResp.Data, &approved); err != nil {
		t.Fatalf("解析审批结果失败: %v", err)
	}
	if approved.Status != model.DeploymentStatusApproved {
		t.Fatalf("审批通过后应立即返回 approved，实际 %s", approved.Status)
	}

	// 8. ArgoCD Webhook 推送 Healthy/Synced → 部署收敛 success
	argocdPayload := map[string]any{
		"application": map[string]any{
			"metadata": map[string]string{"name": "smoke-app-smoke-dev"},
			"status": map[string]any{
				"health":  map[string]string{"status": "Healthy"},
				"sync":    map[string]string{"status": "Synced"},
				"summary": map[string]any{"images": []string{"registry.example.com/team/smoke-app:v1.0.0"}},
			},
		},
	}
	webhookReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/argocd", mustJSON(t, argocdPayload))
	webhookReq.Header.Set("Content-Type", "application/json")
	webhookReq.Header.Set("X-ArgoCD-Webhook-Token", argoToken)
	webhookW := httptest.NewRecorder()
	server.ServeHTTP(webhookW, webhookReq)
	if webhookW.Code != http.StatusOK {
		t.Fatalf("ArgoCD Webhook 应被接受，实际 %d（%s）", webhookW.Code, webhookW.Body.String())
	}
	final := waitForDeploymentStatus(t, server, adminTok, deployment.ID, model.DeploymentStatusSuccess, 30*time.Second)

	// 9. 触发回滚到当前版本（回滚免审批默认路径）→ 新 pending 记录
	envResp = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+final.ID+"/rollback", adminTok, map[string]string{
		"reason": "e2e 冒烟回滚",
	}), http.StatusCreated, 0)
	var rollback model.DeploymentRecord
	if err := json.Unmarshal(envResp.Data, &rollback); err != nil {
		t.Fatalf("解析回滚记录失败: %v", err)
	}
	if rollback.RollbackFrom == nil || *rollback.RollbackFrom != final.ID {
		t.Fatalf("回滚记录应关联原部署，实际 %+v", rollback.RollbackFrom)
	}

	// 10. 回滚部署收敛 success
	rolledBack := waitForDeploymentStatus(t, server, adminTok, rollback.ID, model.DeploymentStatusSuccess, 30*time.Second)
	if rolledBack.ImageTag != "v1.0.0" {
		t.Fatalf("回滚应回到 v1.0.0，实际 %s", rolledBack.ImageTag)
	}
}

func mustJSON(t *testing.T, v any) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		t.Fatalf("编码 JSON 失败: %v", err)
	}
	return &buf
}
