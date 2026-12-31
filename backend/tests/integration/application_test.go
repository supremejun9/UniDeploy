package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/dashboard"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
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
	testDB       *gorm.DB
	testJWT      *jwtx.Manager
	developerTok string
	adminTok     string
)

// publicDNSResolver 集成测试 DNS：任意域名解析到公网地址
type publicDNSResolver struct{}

func (publicDNSResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
}

func TestMain(m *testing.M) {
	logger.Init("test", "error")
	defer logger.Sync()
	db, err := testdb.Open("ut_integration", database.AutoMigrate)
	if err != nil {
		if testdb.IsMigrateError(err) {
			fmt.Println("集成测试建表失败:", err)
			os.Exit(1)
		}
		fmt.Println("集成测试：无法连接测试数据库（", err, "）")
		fmt.Println("提示：docker run -d -e POSTGRES_USER=unideploy -e POSTGRES_PASSWORD=unideploy -e POSTGRES_DB=test_db -p 5432:5432 postgres:15")
		// 防“假绿”：默认连不上数据库视为失败（CI 中必须真实执行）；
		// 仅在显式声明 UNIDEPLOY_SKIP_INTEGRATION=1（本地无库快速单测）时才跳过
		if os.Getenv("UNIDEPLOY_SKIP_INTEGRATION") == "1" {
			fmt.Println("已设置 UNIDEPLOY_SKIP_INTEGRATION=1，跳过集成测试")
			os.Exit(0)
		}
		fmt.Println("集成测试失败退出（本地想跳过请设 UNIDEPLOY_SKIP_INTEGRATION=1）")
		os.Exit(1)
	}
	if err := crypto.Init("01234567890123456789012345678901"); err != nil {
		fmt.Println("初始化加密组件失败:", err)
		os.Exit(1)
	}
	// 出站 Webhook SSRF 防护会拦截环回地址：集成测试的假通知/事件 Webhook 均为
	// httptest（127.0.0.1），按生产同一机制经 allowlist 显式放行；
	// 设置入口对真实机器人域名做 DNS 复查，这里固定解析到公网地址，不依赖外部 DNS
	if err := netguard.SetAllowlist([]string{"127.0.0.1/32"}); err != nil {
		fmt.Println("设置出站 Webhook allowlist 失败:", err)
		os.Exit(1)
	}
	netguard.SetResolverForTest(publicDNSResolver{})
	if err := database.SeedSystemRoles(db); err != nil {
		fmt.Println("内置角色 seed 失败:", err)
		os.Exit(1)
	}
	testDB = db
	testJWT = jwtx.NewManager("integration-test-secret", "unideploy", time.Hour)
	// 鉴权中间件会回查用户存在性与 Token 版本：为合成 Token 创建真实用户（ID 须为合法 UUID）
	for _, u := range []model.User{
		{ID: "00000000-0000-0000-0000-00000000a001", Username: "admin-user", Role: model.RoleAdmin, AuthSource: model.AuthSourceLocal},
		{ID: "00000000-0000-0000-0000-00000000a002", Username: "dev-user", Role: model.RoleDeveloper, AuthSource: model.AuthSourceLocal},
		{ID: "00000000-0000-0000-0000-00000000a003", Username: "ops-user", Role: model.RoleOps, AuthSource: model.AuthSourceLocal},
		{ID: "00000000-0000-0000-0000-00000000a004", Username: "ops2-user", Role: model.RoleOps, AuthSource: model.AuthSourceLocal},
		{ID: "00000000-0000-0000-0000-00000000a005", Username: "ops3-user", Role: model.RoleOps, AuthSource: model.AuthSourceLocal},
	} {
		if err := db.Create(&u).Error; err != nil {
			fmt.Println("创建测试用户失败:", err)
			os.Exit(1)
		}
	}
	developerTok, _ = testJWT.Generate("00000000-0000-0000-0000-00000000a002", "dev-user", model.RoleDeveloper, 0)
	adminTok, _ = testJWT.Generate("00000000-0000-0000-0000-00000000a001", "admin-user", model.RoleAdmin, 0)
	os.Exit(m.Run())
}

type testServerConfig struct {
	registryMgr  *registry.Manager
	webhookToken string
	jenkinsURL   string
	gitSecret    string
	jenkinsToken string
	// openCallbackToken 通用 CI 回调令牌（/open/pipelines/callback 路由开关）
	openCallbackToken string
	// dbPing readiness 探针的数据库检查函数；nil 时用测试库真实连接池
	dbPing func(ctx context.Context) error
	// deployGitOpsServices 装配部署链路的 GitOps 服务依赖（接管干跑校验用）
	deployGitOpsServices bool
	// deploySvcHook 部署服务装配钩子（并发上限等非路由配置的测试注入点）
	deploySvcHook func(*service.DeploymentService)
	// oauth2 OAuth2 配置（SSO 身份绑定接口测试）；nil 时 OAuth2 未启用
	oauth2 *config.OAuth2Config
}

type testServerOption func(*testServerConfig)

func withDeployGitOpsServices() testServerOption {
	return func(c *testServerConfig) { c.deployGitOpsServices = true }
}

func withDeploySvcHook(hook func(*service.DeploymentService)) testServerOption {
	return func(c *testServerConfig) { c.deploySvcHook = hook }
}

func withRegistryManager(m *registry.Manager) testServerOption {
	return func(c *testServerConfig) { c.registryMgr = m }
}

func withWebhookToken(token string) testServerOption {
	return func(c *testServerConfig) { c.webhookToken = token }
}

func withJenkins(url string) testServerOption {
	return func(c *testServerConfig) { c.jenkinsURL = url }
}

func withGitSecret(secret string) testServerOption {
	return func(c *testServerConfig) { c.gitSecret = secret }
}

func withJenkinsToken(token string) testServerOption {
	return func(c *testServerConfig) { c.jenkinsToken = token }
}

func withOpenCallbackToken(token string) testServerOption {
	return func(c *testServerConfig) { c.openCallbackToken = token }
}

func withDBPing(ping func(ctx context.Context) error) testServerOption {
	return func(c *testServerConfig) { c.dbPing = ping }
}

func newTestServer(t *testing.T, opts ...testServerOption) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Server.Mode = gin.TestMode
	testCfg := &testServerConfig{registryMgr: registry.NewManager("", "", "", "")}
	for _, opt := range opts {
		opt(testCfg)
	}
	cfg.ArgoCD.WebhookToken = testCfg.webhookToken
	cfg.Jenkins.URL = testCfg.jenkinsURL
	cfg.GitHook.Secret = testCfg.gitSecret
	cfg.OpenCallback.Token = testCfg.openCallbackToken
	if testCfg.oauth2 != nil {
		cfg.OAuth2 = *testCfg.oauth2
	}
	userRepo := repository.NewUserRepository(testDB)
	appRepo := repository.NewApplicationRepository(testDB)
	envRepo := repository.NewEnvironmentRepository(testDB)
	deployRepo := repository.NewDeploymentRepository(testDB)
	pipelineRepo := repository.NewPipelineRepository(testDB)
	approvalRepo := repository.NewApprovalRepository(testDB)
	// 审批/部署事件与业务同事务落库（R27 事件总线）
	approvalRepo.SetEventSink(repository.NewPlatformEventRepository(testDB))
	settingRepo := repository.NewSystemSettingRepository(testDB)
	roleRepo := repository.NewRoleRepository(testDB)
	artifactRepo := repository.NewArtifactRepository(testDB)
	credentialRepo := repository.NewRegistryCredentialRepository(testDB)
	artifactStorage, storageErr := artifact.NewStorage("local", t.TempDir())
	if storageErr != nil {
		t.Fatalf("初始化测试制品存储失败: %v", storageErr)
	}
	jenkinsTestClient := jenkins.NewClient(testCfg.jenkinsURL, "user", "token")
	authSvc := service.NewAuthService(cfg, userRepo, testJWT)
	registryManager := testCfg.registryMgr
	memberRepo := repository.NewApplicationMemberRepository(testDB)
	memberSvc := service.NewApplicationMemberService(memberRepo, appRepo, deployRepo, pipelineRepo, userRepo)
	appSvc := service.NewApplicationService(appRepo, registryManager, credentialRepo, envRepo, deployRepo, memberRepo, service.DefaultArgoCDClientFactory)
	buildConfigRepo := repository.NewApplicationBuildConfigRepository(testDB)
	gitopsBindingRepo := repository.NewApplicationGitOpsBindingRepository(testDB)
	takeoverRepo := repository.NewTakeoverRepository(testDB)
	takeoverRepo.SetGitOpsBindingRepository(gitopsBindingRepo)
	auditRepo := repository.NewAuditRepository(testDB)
	appSvc.SetBuildConfigRepo(buildConfigRepo)
	appSvc.SetGitOpsBindingRepo(gitopsBindingRepo)
	appSvc.SetAudits(auditRepo)
	envSvc := service.NewEnvironmentService(envRepo, deployRepo, appRepo, userRepo)
	userSvc := service.NewUserService(userRepo, roleRepo)
	permSvc := service.NewPermissionService(roleRepo)
	roleSvc := service.NewRoleService(roleRepo)
	settingSvc := service.NewSettingService(settingRepo, notification.NewDynamicNotifier(nil), jenkinsTestClient)
	ldapSvc := service.NewLDAPService(settingRepo, userRepo)
	artifactSvc := service.NewArtifactService(artifactRepo, appRepo, artifactStorage)
	artifactSvc.SetMemberGate(memberSvc)
	authSvc.SetLDAP(ldapSvc)
	deploySvc := service.NewDeploymentService(appRepo, envRepo, deployRepo, service.DefaultArgoCDClientFactory, approvalRepo, repository.NewPlatformEventRepository(testDB), 48*time.Hour)
	deploySvc.SetPermissionService(permSvc)
	appSvc.SetConfigChangeSubmitter(deploySvc)
	if testCfg.deploySvcHook != nil {
		testCfg.deploySvcHook(deploySvc)
	}
	if testCfg.deployGitOpsServices {
		// GitOps 应用部署链路专用装配（对齐 wire.go 生产装配）：
		// 干跑校验与配置变更单执行依赖 GitOps 发布服务与仓库配置；普通测试场景不装配，
		// 避免应用创建路径引入 GitOps 初始化副作用
		appSvc.SetGitLabRepositories(repository.NewGitLabRepoRepository(testDB))
		appSvc.SetTakeoverRepository(takeoverRepo)
		appSvc.SetPlatformEvents(repository.NewPlatformEventRepository(testDB))
		deploySvc.SetApplicationService(appSvc)
	}
	// 对齐 main.go 生产装配：Jenkins 触发快返回后由后台回调回填构建号（批次 3.3）
	jenkinsProvider := service.NewJenkinsProvider(jenkinsTestClient)
	pipelineSvc := service.NewPipelineService(appRepo, pipelineRepo, jenkinsProvider)
	jenkinsProvider.SetBuildResolver(pipelineSvc.BackfillBuildID)
	pipelineSvc.SetEvents(repository.NewPlatformEventRepository(testDB))
	// GitLab 仓库接入：ListGitRefs（分支/Tag 下拉）测试数据源；未配置记录时接口按未配置拒绝
	pipelineSvc.SetGitLabRepos(repository.NewGitLabRepoRepository(testDB))
	pipelineApprovalSvc := service.NewPipelineApprovalService(repository.NewPipelineApprovalRepository(testDB), pipelineRepo)
	podSvc := service.NewPodService(appRepo, envRepo, false)
	podSvc.SetApplicationService(appSvc)
	credentialSvc := service.NewCredentialService(credentialRepo, appRepo)
	credentialSvc.SetBuildConfigRepo(buildConfigRepo)
	dashboardSvc := dashboard.NewService(testDB, envRepo)
	approvalSvc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, cfg.Notify.ApprovalExpire)
	auditOutboxRepo := repository.NewAuditOutboxRepository(testDB)
	tokenSvc := service.NewTokenService(repository.NewAPITokenRepository(testDB), userRepo)
	tokenSvc.SetAudit(auditOutboxRepo)
	gitlabRepoSvc := service.NewGitLabRepoService(repository.NewGitLabRepoRepository(testDB), appRepo, gitopsBindingRepo)
	takeoverSvc := service.NewTakeoverService(envRepo, repository.NewGitLabRepoRepository(testDB), takeoverRepo)
	takeoverSvc.SetApplicationRepository(appRepo)
	takeoverSvc.SetGitOpsBindingRepository(gitopsBindingRepo)
	// 对齐 main.go 生产装配：registered 两段式删除第二段的接管资源清理
	// 测试结束前排空后台轮询与重放 goroutine，防止前序测试残留 goroutine 干扰后续测试（如切换加密密钥或清理共享测试库）
	t.Cleanup(func() {
		drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		deploySvc.DrainPollers(drainCtx)
		pipelineSvc.DrainPollers(drainCtx)
		pipelineSvc.DrainReplays(drainCtx)
	})
	userHandler := handler.NewUserHandler(userSvc, roleSvc)
	userHandler.SetPermissionService(permSvc)
	return router.New(cfg, router.Handlers{
		Auth:             handler.NewAuthHandler(cfg, authSvc),
		Application:      handler.NewApplicationHandler(appSvc, memberSvc),
		User:             userHandler,
		Environment:      handler.NewEnvironmentHandler(envSvc),
		Deployment:       handler.NewDeploymentHandler(deploySvc, memberSvc),
		Webhook:          handler.NewWebhookHandler(deploySvc, testCfg.webhookToken),
		Pipeline:         handler.NewPipelineHandler(pipelineSvc, memberSvc, testCfg.gitSecret, testCfg.jenkinsToken, testCfg.openCallbackToken),
		PipelineApproval: handler.NewPipelineApprovalHandler(pipelineApprovalSvc, memberSvc),
		Dashboard:        dashboard.NewHandler(dashboardSvc),
		Approval:         handler.NewApprovalHandler(approvalSvc, memberSvc),
		Setting:          handler.NewSettingHandler(settingSvc, ldapSvc),
		Role:             handler.NewRoleHandler(roleSvc, permSvc),
		LDAP:             handler.NewLDAPHandler(ldapSvc),
		Artifact:         handler.NewArtifactHandler(artifactSvc),
		Credential:       handler.NewCredentialHandler(credentialSvc),
		Pod:              handler.NewPodHandler(podSvc, middleware.NewPermissionGuard(permSvc), memberSvc, cfg.Server.CORSOrigins, false),
		Audit:            handler.NewAuditHandler(auditRepo),
		Token:            handler.NewTokenHandler(tokenSvc),
		GitLabRepo:       handler.NewGitLabRepoHandler(gitlabRepoSvc),
		Takeover:         handler.NewTakeoverHandler(takeoverSvc),
		AuditRecorder:    auditOutboxRepo,
		Permission:       permSvc,
		TokenUser:        service.NewTokenValidator(userRepo),
		TokenAuth:        tokenSvc,
		DBPing:           testCfg.dbPing,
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

// sessionTokenOf 从响应 Set-Cookie 提取会话凭证（登录/改密后 token 经 HttpOnly Cookie 下发）
func sessionTokenOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	for _, ck := range w.Result().Cookies() {
		if ck.Name == middleware.SessionCookieName && ck.Value != "" {
			return ck.Value
		}
	}
	return ""
}

// httptestRequest 构造带 X-ArgoCD-Webhook-Token 的请求（用于 Webhook 接口测试）
func httptestRequest(t *testing.T, method, path string, body any, webhookToken string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("编码请求体失败: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if webhookToken != "" {
		req.Header.Set("X-ArgoCD-Webhook-Token", webhookToken)
	}
	return req
}

func doRawRequest(t *testing.T, server *gin.Engine, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	server.ServeHTTP(w, req)
	return w
}

func newHarborTestServer(t *testing.T, mux *http.ServeMux) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestUnauthorizedWithoutToken(t *testing.T) {
	server := newTestServer(t)
	w := doRequest(t, server, http.MethodGet, "/api/v1/applications", "", nil)
	requireEnvelope(t, w, http.StatusUnauthorized, 40101)
}

func TestApplicationLifecycle(t *testing.T) {
	server := newTestServer(t)
	appName := "user-service"

	createBody := map[string]any{
		"name":         appName,
		"git_repo":     "https://git.example.com/team/user-service.git",
		"cpu_limit":    "250m",
		"memory_limit": "512Mi",
	}

	t.Run("创建应用并应用默认值", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, createBody), http.StatusCreated, 0)
		var created model.Application
		if err := json.Unmarshal(env.Data, &created); err != nil {
			t.Fatalf("解析应用失败: %v", err)
		}
		if created.ID == "" {
			t.Fatal("应返回应用 ID")
		}
		if created.DockerfilePath != "/Dockerfile" || created.DefaultReplicas != 1 {
			t.Fatalf("默认值未生效: %+v", created)
		}
		if created.CreatedBy != "dev-user" {
			t.Fatalf("创建人应为 JWT 中的用户，实际 %s", created.CreatedBy)
		}
		if created.CPULimit != "250m" || created.MemoryLimit != "512Mi" {
			t.Fatalf("自定义资源限制未生效: %+v", created)
		}
	})

	t.Run("重复创建返回冲突", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, createBody), http.StatusConflict, 40901)
	})

	t.Run("列表搜索包含新应用", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications?q=user-service&page=1&page_size=10", developerTok, nil), http.StatusOK, 0)
		var result repository.ApplicationListResult
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if result.Total != 1 || len(result.Items) != 1 {
			t.Fatalf("期望 1 个应用，实际 total=%d items=%d", result.Total, len(result.Items))
		}
		if result.Items[0].Name != appName {
			t.Fatalf("应用名不匹配: %s", result.Items[0].Name)
		}
		if result.Items[0].DeletedAt.Valid {
			t.Fatal("列表不应返回已删除标记")
		}
	})

	var appID string
	t.Run("获取应用 ID", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications?q=user-service", developerTok, nil), http.StatusOK, 0)
		var result repository.ApplicationListResult
		_ = json.Unmarshal(env.Data, &result)
		appID = result.Items[0].ID
	})

	t.Run("部署配置不能仅写入数据库", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/applications/"+appID, developerTok, map[string]any{
			"default_replicas": 3,
			"cpu_limit":        "1000m",
		}), http.StatusBadRequest, 40001)
	})

	t.Run("更新应用信息", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/applications/"+appID, developerTok, map[string]any{
			"git_repo": "https://git.example.com/team/user-service-v2.git",
		}), http.StatusOK, 0)
		var updated model.Application
		if err := json.Unmarshal(env.Data, &updated); err != nil {
			t.Fatalf("解析更新结果失败: %v", err)
		}
		if updated.DefaultReplicas != 1 || updated.CPULimit != "250m" || updated.MemoryLimit != "512Mi" || updated.DockerfilePath != "/Dockerfile" {
			t.Fatalf("更新未生效: %+v", updated)
		}
		if updated.Name != appName || updated.GitRepo != "https://git.example.com/team/user-service-v2.git" {
			t.Fatalf("未提交的字段不应被修改: %+v", updated)
		}
	})

	t.Run("非法名称被拒绝", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/applications/"+appID, developerTok, map[string]any{
			"name": "   ",
		}), http.StatusBadRequest, 40001)
	})

	t.Run("开发人员无权删除", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+appID, developerTok, nil), http.StatusForbidden, 40301)
	})

	t.Run("管理员软删除应用", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+appID, adminTok, nil), http.StatusOK, 0)
	})

	t.Run("删除后详情返回不存在", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID, developerTok, nil), http.StatusNotFound, 40401)
	})

	t.Run("删除后列表不再展示", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications?q=user-service", developerTok, nil), http.StatusOK, 0)
		var result repository.ApplicationListResult
		_ = json.Unmarshal(env.Data, &result)
		if result.Total != 0 {
			t.Fatalf("软删除后列表应为空，实际 total=%d", result.Total)
		}
	})

	t.Run("软删除后同名应用可复用", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, createBody), http.StatusCreated, 0)
	})

	t.Run("软删除记录保留用于审计", func(t *testing.T) {
		var n int64
		if err := testDB.Unscoped().Model(&model.Application{}).Where("name = ?", appName).Count(&n).Error; err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if n != 2 {
			t.Fatalf("底层应保留 2 条记录（1 软删除 + 1 新建），实际 %d", n)
		}
	})
}

// 批次 3.8：options 轻量接口仅返回 id+name 字段、按权限过滤（非成员应用不可见）、软删应用不出现
func TestDeleteApplicationRequestValidation(t *testing.T) {
	server := newTestServer(t)
	app := model.Application{Name: "delete-request-validation"}
	if err := testDB.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/applications/" + app.ID
	for _, tc := range []struct{ name, body string }{
		{"invalid JSON", `{"cleanup_argo":`},
		{"null body", `null`},
		{"missing flag", `{}`},
		{"null flag", `{"cleanup_argo":null}`},
		{"non-boolean flag", `{"cleanup_argo":"true"}`},
		{"unknown field", `{"cleanup_argo":false,"typo":true}`},
		{"trailing JSON", `{"cleanup_argo":false} {}`},
		{"confirmation without cleanup", `{"cleanup_argo":false,"confirmation":"preview"}`},
		{"cleanup without confirmation", `{"cleanup_argo":true}`},
		{"oversize body", `{"cleanup_argo":false}` + strings.Repeat(" ", 4096)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+adminTok)
			requireEnvelope(t, doRawRequest(t, server, req), http.StatusBadRequest, 40001)
			var current model.Application
			if err := testDB.First(&current, "id = ?", app.ID).Error; err != nil || current.DeletionPlan != nil {
				t.Fatalf("无效请求不应删除应用或领取清理: plan=%v err=%v", current.DeletionPlan, err)
			}
		})
	}
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, path, adminTok, nil), http.StatusOK, 0)
	var deleted model.Application
	if err := testDB.Unscoped().First(&deleted, "id = ?", app.ID).Error; err != nil || !deleted.DeletedAt.Valid {
		t.Fatalf("无请求体应只软删应用: deleted=%v err=%v", deleted.DeletedAt.Valid, err)
	}
}

// 非法 UUID 路径参数（伪造 URL）统一 404：不能把 PG 类型错误暴露成 500
func TestApplicationInvalidUUIDPath(t *testing.T) {
	server := newTestServer(t)
	cases := []struct {
		name, method, path string
		body               any
	}{
		{"详情", http.MethodGet, "/api/v1/applications/not-a-uuid", nil},
		{"更新", http.MethodPut, "/api/v1/applications/not-a-uuid", map[string]any{}},
		{"删除", http.MethodDelete, "/api/v1/applications/not-a-uuid", nil},
		{"成员列表", http.MethodGet, "/api/v1/applications/not-a-uuid/members", nil},
		{"添加成员", http.MethodPost, "/api/v1/applications/not-a-uuid/members",
			map[string]any{"user_id": "00000000-0000-0000-0000-00000000a002", "role": "member"}},
		{"移除成员", http.MethodDelete, "/api/v1/applications/not-a-uuid/members/00000000-0000-0000-0000-00000000a002", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// admin 具备全部权限点，避免在权限中间件处提前 403，确保命中处理器/服务层
			requireEnvelope(t, doRequest(t, server, tc.method, tc.path, adminTok, tc.body), http.StatusNotFound, 40401)
		})
	}
}

func TestApplicationOptions(t *testing.T) {
	server := newTestServer(t)
	prefix := "opts-"

	createApp := func(t *testing.T, token, name string) string {
		t.Helper()
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", token, map[string]any{
			"name":     name,
			"git_repo": "https://git.example.com/team/" + name + ".git",
		}), http.StatusCreated, 0)
		var created model.Application
		if err := json.Unmarshal(env.Data, &created); err != nil {
			t.Fatalf("解析创建结果失败: %v", err)
		}
		return created.ID
	}

	alphaID := createApp(t, developerTok, prefix+"alpha")
	betaID := createApp(t, developerTok, prefix+"beta")
	// admin 创建的应用 owner 是 admin，developer 非成员
	gammaID := createApp(t, adminTok, prefix+"gamma")
	deltaID := createApp(t, developerTok, prefix+"delta")

	// collect 拉取 options 并按名字前缀过滤出本测试应用：同时断言每个元素字段集恰为 {id,name}
	collect := func(t *testing.T, token string) map[string]string {
		t.Helper()
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/options", token, nil), http.StatusOK, 0)
		var rows []map[string]any
		if err := json.Unmarshal(env.Data, &rows); err != nil {
			t.Fatalf("解析 options 失败: %v", err)
		}
		out := map[string]string{}
		for _, row := range rows {
			if len(row) != 2 {
				t.Fatalf("options 每项应仅含 id/name 字段，实际: %v", row)
			}
			if _, hasID := row["id"]; !hasID {
				t.Fatalf("options 缺少 id 字段: %v", row)
			}
			if _, hasName := row["name"]; !hasName {
				t.Fatalf("options 缺少 name 字段: %v", row)
			}
			id, _ := row["id"].(string)
			name, _ := row["name"].(string)
			if strings.HasPrefix(name, prefix) {
				out[id] = name
			}
		}
		return out
	}

	t.Run("admin全量应用且字段仅id加name", func(t *testing.T) {
		opts := collect(t, adminTok)
		if len(opts) != 4 {
			t.Fatalf("admin 应见 4 个 opts-* 应用，实际 %d: %v", len(opts), opts)
		}
		if opts[alphaID] != prefix+"alpha" || opts[betaID] != prefix+"beta" || opts[gammaID] != prefix+"gamma" || opts[deltaID] != prefix+"delta" {
			t.Fatalf("id→name 映射不符: %v", opts)
		}
	})

	t.Run("member仅参与应用", func(t *testing.T) {
		opts := collect(t, developerTok)
		// developer 是 alpha/beta/delta 的 owner 成员；gamma 非成员不可见
		if len(opts) != 3 {
			t.Fatalf("dev 应见 3 个参与应用，实际 %d: %v", len(opts), opts)
		}
		if _, ok := opts[gammaID]; ok {
			t.Fatal("非成员应用不应出现在 options")
		}
	})

	t.Run("软删应用不出现", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+deltaID, adminTok, nil), http.StatusOK, 0)
		for _, tok := range []string{adminTok, developerTok} {
			opts := collect(t, tok)
			if _, ok := opts[deltaID]; ok {
				t.Fatalf("软删应用不应出现在 options: %v", opts)
			}
		}
	})
}
