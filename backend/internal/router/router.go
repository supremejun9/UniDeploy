package router

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
	"go.uber.org/zap"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/dashboard"
	_ "github.com/unideploy/unideploy/internal/docs"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/jwtx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
)

type Handlers struct {
	Auth        *handler.AuthHandler
	Application *handler.ApplicationHandler
	User        *handler.UserHandler
	Environment *handler.EnvironmentHandler
	Deployment  *handler.DeploymentHandler
	Webhook     *handler.WebhookHandler
	Pipeline    *handler.PipelineHandler
	// PipelineApproval DAG approval/notify 节点运行期接口（审批单详情/通过/拒绝、通知测试发送）
	PipelineApproval *handler.PipelineApprovalHandler
	// PipelineSSH ssh_deploy 节点连通性测试（集群内探测 Job）
	PipelineSSH *handler.PipelineSSHHandler
	Dashboard   *dashboard.Handler
	Approval    *handler.ApprovalHandler
	Setting     *handler.SettingHandler
	Role        *handler.RoleHandler
	LDAP        *handler.LDAPHandler
	Artifact    *handler.ArtifactHandler
	Credential  *handler.CredentialHandler
	Pod         *handler.PodHandler
	Audit       *handler.AuditHandler
	Token       *handler.TokenHandler
	SSE         *handler.SSEHandler
	// AuditRecorder 审计事件接收器（审计发件箱；nil 时跳过审计中间件，
	// 如部分集成测试场景）。生产就绪第 15 项
	AuditRecorder middleware.AuditRecorder
	Takeover      *handler.TakeoverHandler
	// GitLabRepo GitLab 仓库接入配置（模板仓等，settings:*）
	GitLabRepo *handler.GitLabRepoHandler
	// BuildCredential Native 构建凭证（Maven/NPM/Git 私仓，settings:*）
	BuildCredential *handler.BuildCredentialHandler
	// BaseImage Native 基础镜像库（settings:*）
	BaseImage *handler.BaseImageHandler
	// BuildTemplate 平台托管 Dockerfile 模板（settings:*；nil 时路由不注册，如部分测试场景）
	BuildTemplate *handler.BuildTemplateHandler
	// DeployHost 全局部署主机池（settings:manage + 脱敏选项，nil 时跳过注册）
	DeployHost *handler.DeployHostHandler
	// PipelineTemplate DAG 流水线编排模板（settings:manage + 消费侧套用，nil 时跳过注册）
	PipelineTemplate *handler.PipelineTemplateHandler
	// HostDocker 非 K8s 主机环境的 Docker 容器查询/日志/重启（nil 时跳过注册）
	HostDocker *handler.HostDockerHandler
	// ProjectGroup 项目/业务组与按组批量成员继承授权（nil 时跳过注册）
	ProjectGroup *handler.ProjectGroupHandler
	// AppConfigSecret 应用受管配置文件（configMapGenerator）、加密业务 Secret 与 CronJob 手动触发（nil 时跳过注册）
	AppConfigSecret *handler.ApplicationConfigSecretHandler
	// ReleaseTrain 多服务组合发版单（nil 时跳过注册）
	ReleaseTrain *handler.ReleaseTrainHandler
	Permission   *service.PermissionService
	// WSTickets WebSocket 一次性票据存储（/ws-ticket 签发与 AuthWS 消费共享同一实例）
	WSTickets middleware.TicketStore
	// TokenUser 鉴权中间件的用户回查器（存在性 + Token 版本），必填
	TokenUser middleware.UserValidator
	// TokenAuth API Token 认证器（R21，nil 时 API Token 路径禁用，如部分测试场景）
	TokenAuth middleware.TokenAuthenticator
	// Sessions JWT 会话吊销名单（生产就绪第 16 项）：启用后登出即时 401；
	// nil 时仅 token_version 全局吊销生效（部分测试场景）
	Sessions middleware.SessionStore
	// DBPing readiness 探针的数据库连通性检查（nil 时 /readyz 退化为轻量响应，如部分测试场景）
	DBPing func(ctx context.Context) error
}

// readinessPingTimeout readiness 检查限时：短于 K8s 探针 timeoutSeconds（见部署清单），
// 保证探针在检查自身超时前能拿到明确的 503/200
const readinessPingTimeout = 2 * time.Second

// readinessHandler readiness 探针：Ping 数据库；ping 未注入时退化为轻量 200
// （无数据库依赖的运行形态与部分测试场景）
func readinessHandler(ping func(ctx context.Context) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		if ping == nil {
			c.JSON(http.StatusOK, gin.H{"status": "ok"})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), readinessPingTimeout)
		defer cancel()
		if err := ping(ctx); err != nil {
			// 错误细节不透传客户端（含连接串等内部信息），仅标记不可用
			logger.L.Warn("readiness 探针数据库检查失败", zap.Error(err))
			response.Fail(c, errx.ServiceUnavailable("数据库不可达"))
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	}
}

// DrainAwarePing 包装 DB 探针并叠加排空标志（评测 P1-8）：SIGTERM 置位后
// /readyz 立即 503 让 LB/Service 摘流，未排空时保持原 DB 连通性语义。
// 摘流必须先于 srv.Shutdown——Shutdown 只等在途请求，期间新请求仍会被路由进来
func DrainAwarePing(ping func(ctx context.Context) error, draining *atomic.Bool) func(ctx context.Context) error {
	if ping == nil {
		return nil
	}
	return func(ctx context.Context) error {
		if draining != nil && draining.Load() {
			return errors.New("server is shutting down")
		}
		return ping(ctx)
	}
}

func New(cfg *config.Config, h Handlers, jwtMgr *jwtx.Manager) *gin.Engine {
	gin.SetMode(cfg.Server.Mode)
	r := gin.New()
	// 反向代理头信任列表由 TRUSTED_PROXIES（IP/CIDR CSV）显式配置，默认空 =
	// 不信任任何代理头，ClientIP 取 TCP 对端地址，防伪造 XFF 绕过登录限流或污染审计来源 IP。
	// 仅当平台部署在 LB/Nginx 之后时配置真实入口地址；配置非法时回退为不信任并告警，
	// 避免错误配置静默放宽来源校验
	if len(cfg.Server.TrustedProxies) > 0 {
		if err := r.SetTrustedProxies(cfg.Server.TrustedProxies); err != nil {
			logger.L.Error("TRUSTED_PROXIES 配置非法，已回退为不信任任何代理头",
				zap.Strings("trusted_proxies", cfg.Server.TrustedProxies), zap.Error(err))
			_ = r.SetTrustedProxies(nil)
		}
	} else {
		_ = r.SetTrustedProxies(nil)
	}
	r.Use(
		middleware.RequestID(),
		middleware.RequestLogger(),
		// Metrics 在 Recovery 外层（R13）：handler panic 先被内层 Recovery 捕获写 500，
		// 再回到 Metrics 记录，保证 panic 路径 inflight 归零且 5xx 计入 http_requests_total
		middleware.Metrics(),
		middleware.Recovery(),
		middleware.CORS(cfg.Server.CORSOrigins),
	)
	// 审计中间件须注册在鉴权组之内层可见位置：写操作完成后读取 Auth 注入的操作人上下文
	if h.AuditRecorder != nil {
		r.Use(middleware.Audit(h.AuditRecorder))
	}

	perm := middleware.NewPermissionGuard(h.Permission)

	// liveness 探针：仅证明进程存活，不查任何依赖（DB 抖动不应触发重启）
	r.GET("/healthz", func(c *gin.Context) {
		c.Header("X-Request-ID", c.GetString("request_id"))
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	// readiness 探针：检查数据库连通性，DB 不可用返回 503 让负载均衡摘除流量，
	// 避免 Pod 被视为健康而继续接收必然失败的请求
	r.GET("/readyz", readinessHandler(h.DBPing))
	// Prometheus 抓取端点：不做 JWT 鉴权（抓取器无法携带）。
	// 配置 METRICS_TOKEN 后要求 Authorization: Bearer <token>（Prometheus
	// bearer_token / ServiceMonitor bearerTokenSecret 原生支持）；未配置时
	// 依赖网络层隔离。集群 CNI 支持 NetworkPolicy 时可叠加 Ingress-only
	// 网络策略做纵深防御（见 docs/DEPLOYMENT.md「/metrics 鉴权与网络隔离」）
	r.GET("/metrics", middleware.MetricsToken(cfg.Security.MetricsToken), gin.WrapH(promhttp.Handler()))

	if cfg.Server.DocsEnabled {
		r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))
	}

	v1 := r.Group("/api/v1")
	{
		v1.GET("/config", h.Auth.PublicConfig)
		v1.POST("/login", h.Auth.Login)
		v1.POST("/logout", h.Auth.Logout)
		v1.GET("/auth/oauth2/login", h.Auth.OAuth2Login)
		v1.GET("/auth/oauth2/callback", h.Auth.OAuth2Callback)
	}

	authed := v1.Group("", middleware.Auth(jwtMgr, h.TokenUser, h.TokenAuth, h.Sessions), middleware.TokenScopeGate())
	{
		authed.POST("/auth/refresh", h.Auth.Refresh)
		authed.GET("/profile", h.Auth.Profile)
		authed.PUT("/profile/password", h.Auth.ChangePassword)
		authed.GET("/ws-ticket", h.Auth.WSTicket)

		// ---- 个人 API Token（R21，登录用户管理自己的 token，无需新权限点）----
		authed.GET("/tokens", h.Token.List)
		authed.POST("/tokens", h.Token.Create)
		authed.DELETE("/tokens/:id", h.Token.Delete)

		// ---- 轻量用户目录搜索（应用成员邀请下拉，任意已登录用户可读，仅返回 id/username/email）----
		authed.GET("/users/options", h.User.ListOptions)

		// ---- 用户管理（users:*）----
		authed.GET("/users", perm.Require(model.PermUsersView), h.User.List)
		authed.POST("/users", perm.Require(model.PermUsersManage), h.User.Invite)
		authed.PUT("/users/:id/roles", perm.Require(model.PermUsersManage), h.User.SetRoles)
		authed.DELETE("/users/:id", perm.Require(model.PermUsersManage), h.User.Delete)
		// SSO 身份绑定（B11）：存量账号不按同名自动合并，由管理员受审计绑定
		authed.POST("/users/:id/oauth-identity", perm.Require(model.PermUsersManage), h.Auth.BindOAuthIdentity)
		authed.DELETE("/users/:id/oauth-identity", perm.Require(model.PermUsersManage), h.Auth.UnbindOAuthIdentity)

		// ---- 角色管理（settings:*）----
		authed.GET("/roles", perm.Require(model.PermSettingsView), h.Role.List)
		authed.POST("/roles", perm.Require(model.PermSettingsManage), h.Role.Create)
		authed.PUT("/roles/:id", perm.Require(model.PermSettingsManage), h.Role.Update)
		authed.DELETE("/roles/:id", perm.Require(model.PermSettingsManage), h.Role.Delete)

		// ---- 平台特性开关（S8：前后端同源消费实验性功能开关）----
		authed.GET("/features", func(c *gin.Context) {
			response.OK(c, gin.H{
				"ssh_deploy_enabled": cfg.Features.SSHDeployEnabled,
				"artifacts_enabled":  cfg.Features.ArtifactsEnabled,
			})
		})

		// ---- 系统设置（settings:*）----
		settings := authed.Group("/settings")
		{
			settings.GET("/notifications", perm.Require(model.PermSettingsView), h.Setting.GetNotifications)
			settings.PUT("/notifications", perm.Require(model.PermSettingsManage), h.Setting.UpdateNotifications)
			settings.POST("/notifications/test", perm.Require(model.PermSettingsManage), h.Setting.TestNotifications)
			settings.GET("/expiring-credentials", perm.Require(model.PermSettingsView), h.Setting.ListExpiringCredentials)
			settings.GET("/ldap", perm.Require(model.PermSettingsView), h.LDAP.GetConfig)
			settings.PUT("/ldap", perm.Require(model.PermSettingsManage), h.LDAP.UpdateConfig)
			settings.POST("/ldap/test", perm.Require(model.PermSettingsManage), h.LDAP.Test)
			settings.POST("/ldap/sync", perm.Require(model.PermSettingsManage), h.LDAP.Sync)
			settings.GET("/ldap/users", perm.Require(model.PermSettingsView), h.LDAP.ListLDAPUsers)

			// ---- 出站 Webhook（R27 事件总线，settings:*）----
			settings.GET("/webhooks", perm.Require(model.PermSettingsView), h.Setting.GetWebhookSettings)
			settings.PUT("/webhooks", perm.Require(model.PermSettingsManage), h.Setting.UpdateWebhookSettings)

			// ---- 平台运行参数（发布并发上限/审批窗口/构建超时/清理阈值）----
			settings.GET("/platform", perm.Require(model.PermSettingsView), h.Setting.GetPlatformSettings)
			settings.PUT("/platform", perm.Require(model.PermSettingsManage), h.Setting.UpdatePlatformSettings)

			// ---- Jenkins 全局配置（settings:manage 仅管理员）----
			settings.GET("/jenkins", perm.Require(model.PermSettingsManage), h.Setting.GetJenkinsConfig)
			settings.PUT("/jenkins", perm.Require(model.PermSettingsManage), h.Setting.UpdateJenkinsConfig)
			settings.POST("/jenkins/test", perm.Require(model.PermSettingsManage), h.Setting.TestJenkinsConfig)

			// ---- DevSecOps 安全扫描集成（墨菲安全 / SonarQube / CodeQL / MonkeyCode，settings:manage）----
			settings.GET("/security-scanners", perm.Require(model.PermSettingsManage), h.Setting.GetSecurityScanners)
			settings.PUT("/security-scanners", perm.Require(model.PermSettingsManage), h.Setting.UpdateSecurityScanners)
			settings.POST("/security-scanners/test", perm.Require(model.PermSettingsManage), h.Setting.TestSecurityScanner)

			// ---- GitLab 仓库接入配置（配置仓等，settings:*）----
			settings.GET("/gitlab/repos", perm.Require(model.PermSettingsView), h.GitLabRepo.List)
			settings.POST("/gitlab/repos", perm.Require(model.PermSettingsManage), h.GitLabRepo.Create)
			settings.PUT("/gitlab/repos/:id", perm.Require(model.PermSettingsManage), h.GitLabRepo.Update)
			settings.DELETE("/gitlab/repos/:id", perm.Require(model.PermSettingsManage), h.GitLabRepo.Delete)
			settings.POST("/gitlab/repos/:id/test", perm.Require(model.PermSettingsManage), h.GitLabRepo.Test)
			settings.GET("/gitlab/repos/:id/references", perm.Require(model.PermSettingsView), h.GitLabRepo.References)

			// ---- Native 构建凭证（settings:*，仅 admin / settings:manage）----
			settings.GET("/build-credentials", perm.Require(model.PermSettingsManage), h.BuildCredential.List)
			settings.POST("/build-credentials", perm.Require(model.PermSettingsManage), h.BuildCredential.Create)
			settings.PUT("/build-credentials/:id", perm.Require(model.PermSettingsManage), h.BuildCredential.Update)
			settings.DELETE("/build-credentials/:id", perm.Require(model.PermSettingsManage), h.BuildCredential.Delete)
			settings.GET("/build-credentials/:id/references", perm.Require(model.PermSettingsManage), h.BuildCredential.References)

			// ---- Native 基础镜像库（settings:*，仅 admin / settings:manage）----
			settings.GET("/base-images", perm.Require(model.PermSettingsManage), h.BaseImage.List)
			settings.POST("/base-images", perm.Require(model.PermSettingsManage), h.BaseImage.Create)
			settings.PUT("/base-images/:id", perm.Require(model.PermSettingsManage), h.BaseImage.Update)
			settings.DELETE("/base-images/:id", perm.Require(model.PermSettingsManage), h.BaseImage.Delete)

			// ---- 平台托管 Dockerfile 模板（settings:manage）----
			if h.BuildTemplate != nil {
				settings.GET("/build-templates", perm.Require(model.PermSettingsManage), h.BuildTemplate.List)
				settings.POST("/build-templates", perm.Require(model.PermSettingsManage), h.BuildTemplate.Create)
				settings.PUT("/build-templates/:id", perm.Require(model.PermSettingsManage), h.BuildTemplate.Update)
				settings.DELETE("/build-templates/:id", perm.Require(model.PermSettingsManage), h.BuildTemplate.Delete)
				settings.POST("/build-templates/:id/preview", perm.Require(model.PermSettingsManage), h.BuildTemplate.Preview)
				settings.GET("/build-templates/:id/versions", perm.Require(model.PermSettingsManage), h.BuildTemplate.ListVersions)
			}

			// ---- 全局部署主机池（settings:manage）----
			if h.DeployHost != nil {
				settings.GET("/deploy-hosts", perm.Require(model.PermSettingsManage), h.DeployHost.List)
				settings.POST("/deploy-hosts", perm.Require(model.PermSettingsManage), h.DeployHost.Create)
				settings.PUT("/deploy-hosts/:id", perm.Require(model.PermSettingsManage), h.DeployHost.Update)
				settings.DELETE("/deploy-hosts/:id", perm.Require(model.PermSettingsManage), h.DeployHost.Delete)
				settings.POST("/deploy-hosts/:id/test", perm.Require(model.PermSettingsManage), h.DeployHost.TestConnection)
			}

			// ---- DAG 流水线编排模板（settings:manage）----
			if h.PipelineTemplate != nil {
				settings.GET("/pipeline-templates", perm.Require(model.PermSettingsManage), h.PipelineTemplate.List)
				settings.POST("/pipeline-templates", perm.Require(model.PermSettingsManage), h.PipelineTemplate.Create)
				settings.PUT("/pipeline-templates/:id", perm.Require(model.PermSettingsManage), h.PipelineTemplate.Update)
				settings.DELETE("/pipeline-templates/:id", perm.Require(model.PermSettingsManage), h.PipelineTemplate.Delete)
				settings.POST("/pipeline-templates/:id/clone", perm.Require(model.PermSettingsManage), h.PipelineTemplate.Clone)
				settings.GET("/pipeline-templates/:id/batch-targets", perm.Require(model.PermSettingsManage), h.PipelineTemplate.BatchTargets)
				settings.POST("/pipeline-templates/:id/batch-apply", perm.Require(model.PermSettingsManage), h.PipelineTemplate.BatchApply)
			}
		}

		// ---- 流水线配置构建凭证下拉（轻量选项不含 Secret，登录即可读取）----
		authed.GET("/settings/build-credential-options", h.BuildCredential.ListOptions)

		// ---- 流水线配置基础镜像下拉（轻量选项，登录即可读取）----
		authed.GET("/settings/base-image-options", h.BaseImage.ListOptions)

		// ---- 流水线画布与触发弹窗安全扫描摘要（轻量脱敏状态，不含内网 URL 与密钥，需 pipelines:view）----
		authed.GET("/settings/security-scanners-summary", perm.Require(model.PermPipelinesView), h.Setting.GetSecurityScannersSummary)

		// ---- 应用表单构建模板下拉（轻量选项含参数 schema，登录即可读取）----
		if h.BuildTemplate != nil {
			authed.GET("/settings/build-template-options", h.BuildTemplate.ListOptions)
		}

		// ---- 部署主机下拉（脱敏轻量选项不含 SSH 凭证，支持 ?env_id= 过滤，需 applications:view）----
		if h.DeployHost != nil {
			authed.GET("/settings/deploy-host-options", perm.Require(model.PermApplicationsView), h.DeployHost.ListOptions)
		}

		// ---- 流水线模板下拉（仅启用模板，支持 ?env_type= 推荐排序，登录即可读取）----
		if h.PipelineTemplate != nil {
			authed.GET("/settings/pipeline-template-options", h.PipelineTemplate.ListOptions)
		}

		// ---- 镜像仓库凭证（settings:manage 仅管理员）----
		credentials := authed.Group("/credentials", perm.Require(model.PermSettingsManage))
		{
			credentials.GET("", h.Credential.List)
			credentials.POST("", h.Credential.Create)
			credentials.PUT("/:id", h.Credential.Update)
			credentials.DELETE("/:id", h.Credential.Delete)
			credentials.POST("/:id/test", h.Credential.Test)
			credentials.GET("/:id/references", h.Credential.References)
			credentials.POST("/:id/repush-pull-secrets", h.Credential.RepushPullSecrets)
		}

		// ---- 项目/业务组（分组筛选与按组批量成员继承授权）----
		if h.ProjectGroup != nil {
			pg := authed.Group("/project-groups")
			{
				pg.GET("", perm.Require(model.PermApplicationsView), h.ProjectGroup.List)
				pg.POST("", h.ProjectGroup.Create)
				pg.PUT("/:id", h.ProjectGroup.Update)
				pg.DELETE("/:id", h.ProjectGroup.Delete)
				pg.GET("/:id/members", perm.Require(model.PermApplicationsView), h.ProjectGroup.ListMembers)
				pg.POST("/:id/members", h.ProjectGroup.AddMember)
				pg.DELETE("/:id/members/:userId", h.ProjectGroup.RemoveMember)
			}
		}

		// ---- 应用表单镜像仓库选项（新建/编辑应用时选择凭证与项目，列举远端项目需 applications:view）----
		registryForm := authed.Group("/registry")
		{
			registryForm.GET("/credential-options", h.Credential.ListOptions)
			registryForm.GET("/credentials/:id/projects", perm.Require(model.PermApplicationsView), h.Credential.ListProjects)
		}

		// ---- 应用（applications:*）----
		apps := authed.Group("/applications")
		{
			apps.GET("", perm.Require(model.PermApplicationsView), h.Application.List)
			apps.GET("/deployment-locations", perm.Require(model.PermApplicationsView), h.Application.ListDeploymentLocations)
			apps.GET("/options", perm.Require(model.PermApplicationsView), h.Application.Options)
			apps.POST("", perm.Require(model.PermApplicationsCreate), h.Application.Create)
			apps.GET("/:id", perm.Require(model.PermApplicationsView), h.Application.Get)
			apps.PUT("/:id", perm.Require(model.PermApplicationsEdit), h.Application.Update)
			apps.DELETE("/:id", perm.Require(model.PermApplicationsDelete), h.Application.Delete)
			apps.GET("/:id/template-values", perm.Require(model.PermApplicationsView), h.Application.GetValues)
			apps.GET("/:id/template-values/discover-network", perm.Require(model.PermApplicationsView), h.Application.DiscoverNetworkCompanions)
			apps.PUT("/:id/template-values", perm.Require(model.PermApplicationsEdit), perm.Require(model.PermDeploymentsCreate), h.Application.SaveValues)
			apps.PUT("/:id/deployment-config", perm.Require(model.PermApplicationsEdit), perm.Require(model.PermDeploymentsCreate), h.Application.SaveDeploymentConfig)
			// 构建配置按环境读写（镜像仓库/Dockerfile 按 应用×环境 隔离，回退应用级初始值）
			apps.GET("/:id/build-config", perm.Require(model.PermApplicationsView), h.Application.GetBuildConfig)
			apps.PUT("/:id/build-config", perm.Require(model.PermApplicationsEdit), h.Application.SaveBuildConfig)
			// 接入新环境：前置探测（接管锁 + 目标集群同名存量负载检测）、显式 GitOps 初始化绑定与单环境解绑
			apps.GET("/:id/environments/:envId/preflight", perm.Require(model.PermApplicationsView), h.Application.PreflightEnvironmentOnboard)
			apps.POST("/:id/environments", perm.Require(model.PermApplicationsEdit), h.Application.BindEnvironment)
			apps.DELETE("/:id/environments/:envId", perm.Require(model.PermApplicationsEdit), h.Application.UnbindEnvironment)
			apps.GET("/:id/permissions", perm.Require(model.PermApplicationsView), h.Application.GetPermissions)
			apps.GET("/:id/images", perm.Require(model.PermApplicationsView), h.Application.ListImages)
			// 一键滚动重启（更新 kubectl.kubernetes.io/restartedAt；生产/审批环境生成滚动重启审批单）
			apps.POST("/:id/restart", perm.Require(model.PermApplicationsEdit), perm.Require(model.PermDeploymentsCreate), h.Application.Restart)
			// 非生产一键停机休眠（Scale to 0）与原副本恢复
			apps.POST("/:id/scale", perm.Require(model.PermApplicationsEdit), perm.Require(model.PermDeploymentsCreate), h.Application.Scale)
			// 接管/GitOps 免管字段与环境级同步策略（auto_sync / self_heal）
			apps.PUT("/:id/takeover/ignore-fields", perm.Require(model.PermApplicationsEdit), h.Application.PutTakeoverIgnoreFields)
			apps.GET("/:id/gitops/ignore-fields", perm.Require(model.PermApplicationsView), h.Application.GetGitOpsIgnoreFields)
			apps.PUT("/:id/gitops/ignore-fields", perm.Require(model.PermApplicationsEdit), h.Application.PutGitOpsIgnoreFields)
			apps.PUT("/:id/gitops/sync-policy", perm.Require(model.PermApplicationsEdit), h.Application.UpdateGitOpsSyncPolicy)
			apps.GET("/:id/managed-argo-apps", perm.Require(model.PermApplicationsView), h.Application.ManagedArgoApps)
			apps.GET("/:id/live-cleanup-targets", perm.Require(model.PermApplicationsView), h.Application.LiveCleanupTargets)
			apps.GET("/:id/runtime-config", perm.Require(model.PermApplicationsView), h.Application.RuntimeConfigs)
			apps.GET("/:id/pipeline", perm.Require(model.PermPipelinesView), h.Pipeline.GetForApplication)
			apps.POST("/:id/pipeline", perm.Require(model.PermPipelinesConfigure), h.Pipeline.UpsertForApplication)
			// 源码仓分支/Tag 列表：触发构建的 TAG 下拉数据源
			apps.GET("/:id/git-refs", perm.Require(model.PermPipelinesView), h.Pipeline.GetGitRefs)
			apps.GET("/:id/pods", perm.Require(model.PermApplicationsView), h.Pod.ListForApplication)
			if h.HostDocker != nil {
				apps.GET("/:id/docker/containers", perm.Require(model.PermApplicationsView), h.HostDocker.ListContainers)
				apps.GET("/:id/docker/logs", perm.Require(model.PermApplicationsView), h.HostDocker.ContainerLogs)
				apps.POST("/:id/docker/restart", perm.Require(model.PermApplicationsEdit), h.HostDocker.RestartContainer)
			}
			// 应用维度单 Pod 安全驱逐重建：严格校验 Pod 归属应用工作负载后删除以由 Deployment 重拉
			apps.DELETE("/:id/pods/:namespace/:name", perm.Require(model.PermApplicationsEdit), h.Pod.DeleteAppPod)
			// 应用维度 Pod 日志：校验运行位置与归属，developer 可查自己应用；prod 要求 pods:logs（已解绑 prodOpsEnabled）
			apps.GET("/:id/pods/:namespace/:name/logs", perm.Require(model.PermApplicationsView), h.Pod.AppLogs)
			// 应用维度 Pod 事件：日志弹窗诊断框的 Kubelet 错误详情数据源，授权语义与 logs 一致
			apps.GET("/:id/pods/:namespace/:name/events", perm.Require(model.PermApplicationsView), h.Pod.AppPodEvents)
			// 应用维度 Pod 网络测试：非生产与 AppExec 同口径放行应用成员，生产额外要求开关与 pods:exec
			apps.POST("/:id/pods/:namespace/:name/network-test", perm.Require(model.PermApplicationsView), h.Pod.AppNetworkTest)
			// 应用成员（R01 归属模型）：读需 applications:view + 归属；增删由 handler 内 owner/admin 判定
			apps.GET("/:id/members", perm.Require(model.PermApplicationsView), h.Application.ListMembers)
			apps.POST("/:id/members", perm.Require(model.PermApplicationsView), h.Application.AddMember)
			apps.DELETE("/:id/members/:userId", perm.Require(model.PermApplicationsView), h.Application.RemoveMember)
			// Batch 3：受管配置文件（configMapGenerator）、加密业务 Secret（零入仓）与 CronJob 手动触发
			if h.AppConfigSecret != nil {
				apps.GET("/:id/config-files", perm.Require(model.PermApplicationsView), h.AppConfigSecret.ListConfigFiles)
				apps.PUT("/:id/config-files", perm.Require(model.PermApplicationsEdit), perm.Require(model.PermDeploymentsCreate), h.AppConfigSecret.UpsertConfigFile)
				apps.DELETE("/:id/config-files/:name", perm.Require(model.PermApplicationsEdit), perm.Require(model.PermDeploymentsCreate), h.AppConfigSecret.DeleteConfigFile)
				apps.GET("/:id/secrets", perm.Require(model.PermApplicationsView), h.AppConfigSecret.ListSecrets)
				apps.POST("/:id/secrets", perm.Require(model.PermApplicationsEdit), h.AppConfigSecret.CreateSecret)
				apps.PUT("/:id/secrets/:secretId", perm.Require(model.PermApplicationsEdit), h.AppConfigSecret.UpdateSecret)
				apps.DELETE("/:id/secrets/:secretId", perm.Require(model.PermApplicationsEdit), h.AppConfigSecret.DeleteSecret)
				apps.POST("/:id/secrets/:secretId/sync", perm.Require(model.PermApplicationsEdit), h.AppConfigSecret.SyncSecret)
				apps.POST("/:id/cronjobs/trigger", perm.Require(model.PermDeploymentsCreate), h.AppConfigSecret.TriggerCronJob)
			}
		}

		// ---- 环境（environments:*）----
		envs := authed.Group("/environments")
		{
			envs.GET("", perm.Require(model.PermEnvironmentsView), h.Environment.List)
			envs.GET("/:id/namespaces", perm.Require(model.PermEnvironmentsView), h.Environment.ListNamespaces)
			envs.POST("", perm.Require(model.PermEnvironmentsManage), h.Environment.Create)
			envs.PUT("/:id", perm.Require(model.PermEnvironmentsManage), h.Environment.Update)
			envs.DELETE("/:id", perm.Require(model.PermEnvironmentsManage), h.Environment.Delete)
			envs.POST("/:id/test-connection", perm.Require(model.PermEnvironmentsManage), h.Environment.TestConnection)
		}

		// ---- 部署（deployments:*）与审批（approvals:*）----
		deployments := authed.Group("/deployments")
		{
			deployments.POST("", perm.Require(model.PermDeploymentsCreate), h.Deployment.Create)
			deployments.GET("", perm.Require(model.PermDeploymentsView), h.Deployment.List)
			deployments.GET("/:id/status", perm.Require(model.PermDeploymentsView), h.Deployment.GetStatus)
			deployments.POST("/:id/confirm-argo-write", perm.Require(model.PermDeploymentsView), h.Deployment.ConfirmWrite)
			deployments.GET("/:id/resources", perm.Require(model.PermDeploymentsView), h.Deployment.Resources)
			deployments.GET("/:id/events", perm.Require(model.PermDeploymentsView), h.Deployment.Events)
			deployments.GET("/:id/pod-logs", perm.Require(model.PermDeploymentsView), h.Deployment.PodLogs)
			deployments.POST("/:id/sync", perm.Require(model.PermDeploymentsCreate), h.Deployment.Sync)
			deployments.GET("/:id/rollback-preview", perm.Require(model.PermDeploymentsView), h.Deployment.PreviewRollback)
			deployments.POST("/:id/rollback", perm.Require(model.PermDeploymentsRollback), h.Deployment.Rollback)
			deployments.GET("/:id/promote-preview", perm.Require(model.PermDeploymentsView), h.Deployment.PreviewPromote)
			deployments.POST("/:id/promote", perm.Require(model.PermDeploymentsCreate), h.Deployment.Promote)
			deployments.POST("/:id/cancel", perm.Require(model.PermDeploymentsCreate), h.Deployment.Cancel)
			deployments.GET("/:id/diagnosis", perm.Require(model.PermDeploymentsView), h.Deployment.GetDiagnosis)
			deployments.POST("/:id/canary/promote", perm.Require(model.PermDeploymentsCreate), h.Deployment.PromoteCanary)
			deployments.POST("/:id/canary/abort", perm.Require(model.PermDeploymentsCreate), h.Deployment.AbortCanary)
			deployments.GET("/:id/approval", perm.Require(model.PermApprovalsView), h.Approval.GetApproval)
			deployments.POST("/:id/approval/approve", perm.Require(model.PermApprovalsApprove), h.Approval.Approve)
			deployments.POST("/:id/approval/reject", perm.Require(model.PermApprovalsReject), h.Approval.Reject)
		}

		// ---- 多服务组合发版单（Batch 3，复用 deployments:* 权限）----
		if h.ReleaseTrain != nil {
			trains := authed.Group("/release-trains")
			{
				trains.GET("", perm.Require(model.PermDeploymentsView), h.ReleaseTrain.List)
				trains.POST("", perm.Require(model.PermDeploymentsCreate), h.ReleaseTrain.Create)
				trains.GET("/:id", perm.Require(model.PermDeploymentsView), h.ReleaseTrain.Get)
				trains.DELETE("/:id", perm.Require(model.PermDeploymentsCreate), h.ReleaseTrain.Delete)
				trains.POST("/:id/start", perm.Require(model.PermDeploymentsCreate), h.ReleaseTrain.Start)
				trains.POST("/:id/pause", perm.Require(model.PermDeploymentsCreate), h.ReleaseTrain.Pause)
				trains.POST("/:id/advance", perm.Require(model.PermDeploymentsCreate), h.ReleaseTrain.Advance)
				trains.POST("/:id/rollback", perm.Require(model.PermDeploymentsRollback), h.ReleaseTrain.Rollback)
			}
		}

		// ---- 存量接管（全局集群级工作台：仅限 ops/admin 或 environments:manage，再叠加各动作细粒度权限）----
		takeover := authed.Group("/takeover", perm.RequireOpsOrPerm(model.PermEnvironmentsManage))
		{
			takeover.POST("/items/:itemID/register", perm.Require(model.PermApplicationsCreate), h.Takeover.RegisterApplication)
			takeover.POST("/items/:itemID/sync", perm.Require(model.PermDeploymentsCreate), h.Takeover.SyncItem)
			takeover.POST("/items/:itemID/confirm-cleanup", perm.Require(model.PermDeploymentsCreate), h.Takeover.ConfirmCleanup)
			takeover.GET("/scan", perm.Require(model.PermEnvironmentsView), h.Takeover.Scan)
			takeover.POST("/preview", perm.Require(model.PermDeploymentsCreate), h.Takeover.Preview)
			takeover.POST("/execute", perm.Require(model.PermDeploymentsCreate), h.Takeover.Execute)
			takeover.GET("/tasks", perm.Require(model.PermDeploymentsView), h.Takeover.ListTasks)
			takeover.GET("/tasks/:id", perm.Require(model.PermDeploymentsView), h.Takeover.GetTask)
			takeover.POST("/tasks/:id/retry", perm.Require(model.PermDeploymentsCreate), h.Takeover.RetryTask)
			takeover.POST("/tasks/:id/sync", perm.Require(model.PermDeploymentsCreate), h.Takeover.SyncTaskItems)
			takeover.POST("/tasks/:id/register-failed", perm.Require(model.PermApplicationsCreate), h.Takeover.RegisterTaskFailed)
		}

		// ---- 流水线（pipelines:*）----
		pipelines := authed.Group("/pipelines")
		{
			pipelines.POST("/:id/build", perm.Require(model.PermPipelinesTrigger), h.Pipeline.TriggerBuild)
			pipelines.GET("/:id/nodes", perm.Require(model.PermPipelinesView), h.Pipeline.ListNodes)
			pipelines.GET("/:id/git-refs", perm.Require(model.PermPipelinesView), h.Pipeline.GetGitRefsForPipeline)
			pipelines.PUT("/:id/nodes", perm.Require(model.PermPipelinesConfigure), h.Pipeline.SaveNodes)
			if h.PipelineTemplate != nil {
				pipelines.POST("/:id/apply-template", perm.Require(model.PermPipelinesConfigure), h.PipelineTemplate.ApplyTemplate)
				pipelines.POST("/:id/save-as-template", perm.Require(model.PermSettingsManage), h.PipelineTemplate.SaveAsTemplate)
			}
			pipelines.POST("/notify/test", perm.Require(model.PermPipelinesConfigure), h.PipelineApproval.TestNotify)
			if h.PipelineSSH != nil {
				pipelines.POST("/ssh/test", perm.Require(model.PermPipelinesConfigure), h.PipelineSSH.TestConnection)
			}
		}

		pipelineRuns := authed.Group("/pipeline-runs")
		{
			pipelineRuns.POST("/:id/cancel", perm.Require(model.PermPipelinesTrigger), h.Pipeline.CancelRun)
			pipelineRuns.POST("/:id/retry", perm.Require(model.PermPipelinesTrigger), h.Pipeline.RetryRun)
			pipelineRuns.GET("", perm.Require(model.PermPipelinesView), h.Pipeline.ListRuns)
			pipelineRuns.GET("/:id/status", perm.Require(model.PermPipelinesView), h.Pipeline.GetRunStatus)
			pipelineRuns.GET("/:id/logs", perm.Require(model.PermPipelinesView), h.Pipeline.GetRunLogs)
			pipelineRuns.GET("/:id/nodes", perm.Require(model.PermPipelinesView), h.Pipeline.GetRunNodes)
			pipelineRuns.GET("/:id/stages", perm.Require(model.PermPipelinesView), h.Pipeline.GetRunStages)
			pipelineRuns.GET("/:id/stages/:stageID/log", perm.Require(model.PermPipelinesView), h.Pipeline.GetRunStageLog)
			// ---- DAG 节点审批（复用 approvals:* 权限）----
			pipelineRuns.GET("/:id/nodes/:nodeRunId/approval", perm.Require(model.PermApprovalsView), h.PipelineApproval.GetNodeApproval)
			pipelineRuns.POST("/:id/nodes/:nodeRunId/approval/approve", perm.Require(model.PermApprovalsApprove), h.PipelineApproval.ApproveNode)
			pipelineRuns.POST("/:id/nodes/:nodeRunId/approval/reject", perm.Require(model.PermApprovalsReject), h.PipelineApproval.RejectNode)
		}
		// 统一待审批中心：分页列举 DAG 节点审批单（复用 approvals:view）
		authed.GET("/pipeline-approvals", perm.Require(model.PermApprovalsView), h.PipelineApproval.List)
		// DAG 节点 SARIF 2.1.0 静态扫描报告鉴权流式下载（持久化于制品对象存储，应用成员可见）
		authed.GET("/pipeline-run-nodes/:id/sarif", perm.Require(model.PermPipelinesView), h.Pipeline.DownloadNodeSarif)

		// ---- 制品库（artifacts:*）----
		repos := authed.Group("/artifact-repositories")
		{
			repos.GET("", perm.Require(model.PermArtifactsView), h.Artifact.ListRepositories)
			repos.POST("", perm.Require(model.PermArtifactsUpload), h.Artifact.CreateRepository)
			repos.DELETE("/:id", perm.Require(model.PermArtifactsDelete), h.Artifact.DeleteRepository)
			repos.GET("/:id/artifacts", perm.Require(model.PermArtifactsView), h.Artifact.ListArtifacts)
			repos.POST("/:id/artifacts", perm.Require(model.PermArtifactsUpload), h.Artifact.Upload)
		}
		artifacts := authed.Group("/artifacts")
		{
			artifacts.GET("/:id/download", perm.Require(model.PermArtifactsView), h.Artifact.Download)
			artifacts.DELETE("/:id", perm.Require(model.PermArtifactsDelete), h.Artifact.Delete)
		}

		// ---- 仪表盘（查看类：部署/构建聚合需 deployments:view，环境面需 environments:view）----
		dash := authed.Group("/dashboard")
		{
			dash.GET("/overview", perm.Require(model.PermDeploymentsView), h.Dashboard.Overview)
			dash.GET("/activity", perm.Require(model.PermDeploymentsView), h.Dashboard.Activity)
			dash.GET("/resources", perm.Require(model.PermDeploymentsView), h.Dashboard.Resources)
			dash.GET("/environments", perm.Require(model.PermEnvironmentsView), h.Dashboard.Environments)
			dash.GET("/trends", perm.Require(model.PermDeploymentsView), h.Dashboard.Trends)
			dash.GET("/dora", perm.Require(model.PermDeploymentsView), h.Dashboard.DORA)
			dash.GET("/drift", perm.Require(model.PermEnvironmentsView), h.Dashboard.Drift)
			// 漂移归因（治理层 1）：只读分析写入来源，权限与漂移列表一致
			dash.GET("/drift/attribution", perm.Require(model.PermEnvironmentsView), h.Application.GetDriftAttribution)
			// 漂移回填（以集群为准回填 Git）与一键免管：写路径权限与 values 在线编辑一致
			dash.POST("/drift/backfill/preview", perm.Require(model.PermApplicationsEdit), perm.Require(model.PermDeploymentsCreate), h.Application.PreviewDriftBackfill)
			dash.POST("/drift/backfill", perm.Require(model.PermApplicationsEdit), perm.Require(model.PermDeploymentsCreate), h.Application.CommitDriftBackfill)
			dash.POST("/drift/ignore-fields", perm.Require(model.PermApplicationsEdit), h.Application.AppendDriftIgnoreFields)
			dash.GET("/health", perm.Require(model.PermDeploymentsView), h.Dashboard.Health)
			dash.GET("/failure-reasons", perm.Require(model.PermDeploymentsView), h.Dashboard.FailureReasons)
			dash.GET("/heatmap", perm.Require(model.PermDeploymentsView), h.Dashboard.Heatmap)
		}

		// ---- 审计日志（settings:view 及以上可查/可导出）----
		if h.Audit != nil {
			audit := authed.Group("/audit-logs", perm.Require(model.PermSettingsView))
			{
				audit.GET("", h.Audit.List)
				audit.GET("/export", h.Audit.Export)
			}
		}
	}

	// WebSocket 终端：浏览器 WebSocket 无法携带 Authorization 头，走 AuthWS
	// （Authorization 头，或先调 /ws-ticket 换取的 60 秒一次性 ticket 查询参数）
	// 全局维度 exec 需 pods:exec；应用维度 exec 锁定应用 namespace，prod 额外要求 pods:exec（handler 内校验）
	wsAuthed := v1.Group("", middleware.AuthWS(jwtMgr, h.TokenUser, h.WSTickets, h.Sessions))
	{
		// 构建日志实时流（native 直连集群；jenkins 推 ws_unsupported 由前端降级轮询）
		wsAuthed.GET("/pipeline-runs/:id/logs/ws", perm.Require(model.PermPipelinesView), h.Pipeline.StreamRunLogsWS)
		// DAG 节点日志实时流（按 run_node.external_ref 直连集群；无 Job 类型推 ws_unsupported）
		wsAuthed.GET("/pipeline-run-nodes/:id/logs/ws", perm.Require(model.PermPipelinesView), h.Pipeline.StreamNodeLogsWS)
		wsAuthed.GET("/applications/:id/pods/:namespace/:name/exec", perm.Require(model.PermApplicationsView), h.Pod.AppExec)
		// SSE 事件推送（R31）：登录态 + 按用户可见应用过滤（不挂权限点）；
		// 浏览器 EventSource 无法自定义请求头，鉴权与 WS 同款（Bearer 头或一次性 ticket）
		if h.SSE != nil {
			wsAuthed.GET("/events/stream", h.SSE.Stream)
		}
	}

	// ArgoCD Webhook：无法携带 JWT，走独立令牌校验；仅配置 ARGOCD_WEBHOOK_TOKEN 时启用
	if h.Webhook != nil && cfg.ArgoCD.WebhookToken != "" {
		v1.POST("/webhooks/argocd", h.Webhook.ArgoCD)
	}

	// Jenkins 构建回调：仅配置 JENKINS_URL 时启用
	if h.Pipeline != nil && cfg.Jenkins.URL != "" {
		v1.POST("/webhooks/jenkins", h.Pipeline.JenkinsCallback)
	}

	// 通用 CI 回调（GitLab CI / GitHub Actions / Tekton 等）：路由常驻注册，
	// 未配置 OPEN_CI_CALLBACK_TOKEN 时 fail-closed 一律 401（与 Jenkins 回调语义一致）
	if h.Pipeline != nil {
		v1.POST("/open/pipelines/callback", h.Pipeline.OpenCallback)
	}

	// Git Webhook（GitHub / GitLab push 与 tag_push 自动触发构建 + GitOps 配置仓即时同步）：仅配置 GIT_WEBHOOK_SECRET 时启用
	if cfg.GitHook.Secret != "" {
		if h.Pipeline != nil {
			v1.POST("/webhooks/git", h.Pipeline.GitWebhook)
		}
		if h.Webhook != nil {
			v1.POST("/webhooks/gitops", h.Webhook.GitOps)
		} else if h.Pipeline != nil {
			v1.POST("/webhooks/gitops", h.Pipeline.GitWebhook)
		}
	}

	r.NoRoute(func(c *gin.Context) {
		response.Fail(c, errx.NotFound("接口不存在"))
	})

	// 审计覆盖自检（评测 P1-2）：写路由未同步审计表且未显式豁免时启动即告警，
	// 消除 auditRoutes 与路由注册靠注释人工同步的漂移风险
	if missing := middleware.ValidateAuditCoverage(r.Routes()); len(missing) > 0 {
		logger.L.Warn("以下写路由未纳入审计且未显式豁免，请同步 middleware/audit.go 的 auditRoutes 或豁免表",
			zap.Strings("routes", missing))
	}
	return r
}
