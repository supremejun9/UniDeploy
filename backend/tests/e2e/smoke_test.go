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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	jsonpatch "gopkg.in/evanphx/json-patch.v4"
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

// startEmptyFakeK8s 假 K8s API（TLS 空集群）：首次创建 ArgoCD 应用前的存量 Deployment 探测
// 返回 404 NotFound，表示目标集群无同名存量负载，放行首部署。
func startEmptyFakeK8s(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func fakeKubeconfig(serverURL string) string {
	return fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: e2e
  cluster:
    server: %s
    insecure-skip-tls-verify: true
contexts:
- name: e2e
  context:
    cluster: e2e
    user: e2e
current-context: e2e
users:
- name: e2e
  user:
    token: e2e-fake-token
`, serverURL)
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

func startFakeArgoCD(t *testing.T, project, name string) (*httptest.Server, func(string)) {
	t.Helper()
	const collection = "/api/v1/applications"
	var mu sync.Mutex
	var stored map[string]any
	var liveTag string
	var revision int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == collection:
			if stored != nil {
				w.WriteHeader(http.StatusConflict)
				return
			}
			var app map[string]any
			if r.URL.Query().Get("upsert") == "true" || json.NewDecoder(r.Body).Decode(&app) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			meta, _ := app["metadata"].(map[string]any)
			spec, _ := app["spec"].(map[string]any)
			if meta["name"] != name || spec["project"] != project {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			revision++
			meta["uid"], meta["resourceVersion"] = "smoke-argo-uid", strconv.Itoa(revision)
			stored = app
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && r.URL.Path == collection+"/"+name:
			if stored == nil || r.URL.Query().Get("project") != project {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":5}`))
				return
			}
			stored["status"] = map[string]any{
				"health":  map[string]string{"status": "Healthy"},
				"sync":    map[string]string{"status": "Synced"},
				"summary": map[string]any{"images": []string{"registry.example.com/team/smoke-app:" + liveTag}},
			}
			_ = json.NewEncoder(w).Encode(stored)
		case r.Method == http.MethodPatch && r.URL.Path == collection+"/"+name:
			var body struct{ Patch, PatchType, Project, AppNamespace string }
			if stored == nil || json.NewDecoder(r.Body).Decode(&body) != nil || body.PatchType != "json" ||
				body.Project != project || r.URL.Query().Get("project") != project || body.AppNamespace != "argocd" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			patch, err := jsonpatch.DecodePatch([]byte(body.Patch))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			raw, _ := json.Marshal(stored)
			updated, err := patch.Apply(raw)
			if err != nil {
				w.WriteHeader(http.StatusConflict)
				return
			}
			var app map[string]any
			if err := json.Unmarshal(updated, &app); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			revision++
			app["metadata"].(map[string]any)["resourceVersion"] = strconv.Itoa(revision)
			stored = app
			_ = json.NewEncoder(w).Encode(stored)
		case r.Method == http.MethodGet && r.URL.Path == collection+"/"+name+"/resource-tree" && r.URL.Query().Get("project") == project:
			_, _ = w.Write([]byte(`{"nodes":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, func(tag string) {
		mu.Lock()
		defer mu.Unlock()
		liveTag = tag
	}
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
	buildConfigRepo := repository.NewApplicationBuildConfigRepository(testDB)
	gitopsBindingRepo := repository.NewApplicationGitOpsBindingRepository(testDB)
	appSvc := service.NewApplicationService(appRepo, registryManager, credentialRepo, envRepo, deployRepo, memberRepo, service.DefaultArgoCDClientFactory)
	appSvc.SetBuildConfigRepo(buildConfigRepo)
	appSvc.SetGitOpsBindingRepo(gitopsBindingRepo)
	appSvc.SetAudits(auditRepo)
	envSvc := service.NewEnvironmentService(envRepo, deployRepo, appRepo, userRepo)
	userSvc := service.NewUserService(userRepo, roleRepo)
	permSvc := service.NewPermissionService(roleRepo)
	roleSvc := service.NewRoleService(roleRepo)
	settingSvc := service.NewSettingService(settingRepo, notification.NewDynamicNotifier(nil), jenkinsClient)
	ldapSvc := service.NewLDAPService(settingRepo, userRepo)
	artifactSvc := service.NewArtifactService(artifactRepo, appRepo, artifactStorage)
	artifactSvc.SetMemberGate(memberSvc)
	authSvc.SetLDAP(ldapSvc)
	deploySvc := service.NewDeploymentService(appRepo, envRepo, deployRepo, service.DefaultArgoCDClientFactory, approvalRepo, nil, 48*time.Hour)
	deploySvc.SetPermissionService(permSvc)
	deploySvc.SetApplicationService(appSvc)
	appSvc.SetConfigChangeSubmitter(deploySvc)
	pipelineSvc := service.NewPipelineService(appRepo, pipelineRepo, service.NewJenkinsProvider(jenkinsClient))
	podSvc := service.NewPodService(appRepo, envRepo, false)
	podSvc.SetApplicationService(appSvc)
	credentialSvc := service.NewCredentialService(credentialRepo, appRepo)
	credentialSvc.SetBuildConfigRepo(buildConfigRepo)
	dashboardSvc := dashboard.NewService(testDB, envRepo)
	approvalSvc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, cfg.Notify.ApprovalExpire)

	authHandler := handler.NewAuthHandler(cfg, authSvc)
	authHandler.SetPermissionService(permSvc)
	userHandler := handler.NewUserHandler(userSvc, roleSvc)
	userHandler.SetPermissionService(permSvc)
	return router.New(cfg, router.Handlers{
		Auth:          authHandler,
		Application:   handler.NewApplicationHandler(appSvc, memberSvc),
		User:          userHandler,
		Environment:   handler.NewEnvironmentHandler(envSvc),
		Deployment:    handler.NewDeploymentHandler(deploySvc, memberSvc),
		Webhook:       handler.NewWebhookHandler(deploySvc, argoWebhookToken),
		Pipeline:      handler.NewPipelineHandler(pipelineSvc, memberSvc, "", "", openCallbackToken),
		Dashboard:     dashboard.NewHandler(dashboardSvc),
		Approval:      handler.NewApprovalHandler(approvalSvc, memberSvc),
		Setting:       handler.NewSettingHandler(settingSvc, ldapSvc),
		Role:          handler.NewRoleHandler(roleSvc, permSvc),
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
	const project, argoName = "smoke-dev", "smoke-app-smoke-dev"
	argoSrv, setLiveTag := startFakeArgoCD(t, project, argoName)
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
	// v2.0 架构契约：旧毕业与模板同步端点已彻底移除（404）
	if w := doRequest(t, server, http.MethodPost, "/api/v1/applications/"+app.ID+"/graduate", adminTok, nil); w.Code != http.StatusNotFound {
		t.Fatalf("v2.0 已移除 /graduate 端点，期望 404，实际 %d", w.Code)
	}
	if w := doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos/00000000-0000-0000-0000-00000000e001/sync-templates", adminTok, nil); w.Code != http.StatusNotFound {
		t.Fatalf("v2.0 已移除 /sync-templates 端点，期望 404，实际 %d", w.Code)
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
	k8sSrv := startEmptyFakeK8s(t)
	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":              "smoke-dev",
		"k8s_cluster_url":   k8sSrv.URL,
		"kubeconfig":        fakeKubeconfig(k8sSrv.URL),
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

	readRecord := func(id string) model.DeploymentRecord {
		t.Helper()
		var rec model.DeploymentRecord
		if err := testDB.Take(&rec, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		return rec
	}
	waitApplied := func(id string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			rec := readRecord(id)
			if model.IsTerminalDeploymentStatus(rec.Status) {
				t.Fatalf("实际运行镜像未切换，部署不应先到终态: %s", rec.Status)
			}
			if rec.AppliedAt != nil {
				if rec.Target == nil || rec.Target.ArgoUID != "smoke-argo-uid" {
					t.Fatalf("部署未固定 Argo CD UID: %+v", rec.Target)
				}
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("部署 %s 未确认写入", id)
	}
	webhook := func(tag string) {
		t.Helper()
		payload := map[string]any{
			"application": map[string]any{
				"metadata": map[string]string{"name": argoName},
				"status": map[string]any{
					"health":  map[string]string{"status": "Healthy"},
					"sync":    map[string]string{"status": "Synced"},
					"summary": map[string]any{"images": []string{"registry.example.com/team/smoke-app:" + tag}},
				},
			},
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/argocd", mustJSON(t, payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-ArgoCD-Webhook-Token", argoToken)
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		requireEnvelope(t, w, http.StatusOK, 0)
	}

	waitApplied(deployment.ID)
	setLiveTag("v1.0.0")
	webhook("v1.0.0")
	waitForDeploymentStatus(t, server, adminTok, deployment.ID, model.DeploymentStatusSuccess, 30*time.Second)

	envResp = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", devTok, map[string]string{
		"application_id": app.ID, "environment_id": environment.ID, "image_tag": "v1.0.1",
	}), http.StatusCreated, 0)
	var newer model.DeploymentRecord
	if err := json.Unmarshal(envResp.Data, &newer); err != nil || newer.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("第二次部署应进入审批: status=%s err=%v", newer.Status, err)
	}
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+newer.ID+"/approval/approve", opsTok,
		map[string]string{"comment": "approve v1.0.1"}), http.StatusOK, 0)
	waitApplied(newer.ID)
	webhook("v1.0.1")
	if got := readRecord(newer.ID).Status; model.IsTerminalDeploymentStatus(got) {
		t.Fatalf("仅 Webhook 报告新镜像不能结束部署，实际 %s", got)
	}
	setLiveTag("v1.0.1")
	webhook("v1.0.1")
	waitForDeploymentStatus(t, server, adminTok, newer.ID, model.DeploymentStatusSuccess, 30*time.Second)

	envResp = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deployment.ID+"/rollback", adminTok,
		map[string]string{"reason": "e2e 回滚到 v1.0.0"}), http.StatusCreated, 0)
	var rollback model.DeploymentRecord
	if err := json.Unmarshal(envResp.Data, &rollback); err != nil || rollback.RollbackFrom == nil || *rollback.RollbackFrom != deployment.ID {
		t.Fatalf("回滚记录应关联 v1.0.0 部署: %v", err)
	}
	waitApplied(rollback.ID)
	live, err := argocd.NewClient(argoSrv.URL, "fake-argo-token").GetApplicationInProject(t.Context(), argoName, project)
	if err != nil || argocd.HelmParameterValue(live, "image.tag") != "v1.0.0" {
		t.Fatalf("Argo CD 期望镜像未回退到 v1.0.0: %v", err)
	}
	webhook("v1.0.0")
	if got := readRecord(newer.ID).Status; got != model.DeploymentStatusSuccess {
		t.Fatalf("实际回滚尚未完成时不能改写历史: %s", got)
	}
	setLiveTag("v1.0.0")
	webhook("v1.0.0")
	waitForDeploymentStatus(t, server, adminTok, rollback.ID, model.DeploymentStatusSuccess, 30*time.Second)
	waitForDeploymentStatus(t, server, adminTok, newer.ID, model.DeploymentStatusRollback, 5*time.Second)
}

func mustJSON(t *testing.T, v any) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		t.Fatalf("编码 JSON 失败: %v", err)
	}
	return &buf
}
