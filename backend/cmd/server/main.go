package main

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"github.com/redis/go-redis/v9"
	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/dashboard"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/graceful"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/leader"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/pipeline/executors"
	"github.com/unideploy/unideploy/internal/pipeline/sshtest"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/router"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/storage"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/database"
	"github.com/unideploy/unideploy/pkg/jwtx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

// @title						UniDeploy API
// @version					1.0
// @description				UniDeploy 统一云原生交付平台后端 API
// @description				统一响应格式: { code, message, data, timestamp }
// @BasePath					/
//
// @securityDefinitions.apikey	BearerAuth
// @in							header
// @name						Authorization
// @description				JWT Bearer 认证，格式: Bearer {token}
// shuttingDown 排空标志：SIGTERM 置位后 /readyz 立即 503 摘流（评测 P1-8）
var shuttingDown atomic.Bool

func main() {
	migrateOnly := flag.Bool("migrate-only", false, "apply embedded SQL migrations and exit before starting services")
	flag.Parse()
	_ = godotenv.Load()
	cfg := config.Load()
	logger.Init(cfg.Server.Mode, cfg.Log.Level)
	defer logger.Sync()

	if *migrateOnly {
		if !cfg.Database.MigrateEnabled || cfg.Database.AutoMigrate {
			logger.L.Fatal("仅迁移模式要求 DB_MIGRATE_ENABLED=true 且禁用 AutoMigrate")
		}
		if err := database.RunMigrations(cfg); err != nil {
			logger.L.Fatal("SQL 迁移执行失败", zap.Error(err))
		}
		return
	}

	if err := crypto.Init(cfg.Security.EncryptKey); err != nil {
		logger.L.Fatal("初始化加密组件失败", zap.Error(err))
	}
	if cfg.Security.EncryptKey == "" {
		logger.L.Warn("SECRET_ENCRYPT_KEY 未配置，环境密钥将以明文存储（生产环境务必配置）")
	}

	db, err := database.Connect(cfg)
	if err != nil {
		logger.L.Fatal("连接数据库失败", zap.Error(err))
	}
	if cfg.Database.MigrateEnabled {
		// 迁移失败必须退出，不能带着未完成的 schema 起服务。
		if err := database.RunMigrations(cfg); err != nil {
			logger.L.Fatal("SQL 迁移执行失败", zap.Error(err))
		}
	}

	userRepo := repository.NewUserRepository(db)
	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	pipelineRepo := repository.NewPipelineRepository(db)
	// 平台事件总线（R27）：业务事务内发布，分发循环投递给订阅者（通知/Webhook/SSE）
	eventRepo := repository.NewPlatformEventRepository(db)
	approvalRepo := repository.NewApprovalRepository(db)
	// 审批事件与业务同事务发布（deployment.created / approval.*，R27）
	approvalRepo.SetEventSink(eventRepo)
	settingRepo := repository.NewSystemSettingRepository(db)
	roleRepo := repository.NewRoleRepository(db)
	artifactRepo := repository.NewArtifactRepository(db)
	credentialRepo := repository.NewRegistryCredentialRepository(db)
	// 按环境构建配置库：镜像仓库/Dockerfile 按 (应用×环境) 隔离
	buildConfigRepo := repository.NewApplicationBuildConfigRepository(db)
	// 按环境 GitOps 绑定库：部署源按 (应用×环境) 多行，根治跨环境毕业「无格子转正」
	gitopsBindingRepo := repository.NewApplicationGitOpsBindingRepository(db)
	outboxRepo := repository.NewOutboxRepository(db)
	auditRepo := repository.NewAuditRepository(db)
	auditOutboxRepo := repository.NewAuditOutboxRepository(db)
	memberRepo := repository.NewApplicationMemberRepository(db)
	jenkinsClient := jenkins.NewClient(cfg.Jenkins.URL, cfg.Jenkins.Username, cfg.Jenkins.APIToken)
	jwtMgr := jwtx.NewManager(cfg.JWT.Secret, cfg.JWT.Issuer, cfg.JWT.TTL)
	// 通知器：环境变量作为初始值，启动后可从「系统设置」在线热更新
	dynamicNotifier := notification.NewDynamicNotifier(notification.NewNotifier(notification.Config{
		Provider:           cfg.Notify.Provider,
		DingTalkWebhookURL: cfg.Notify.DingTalkWebhookURL,
		DingTalkSecret:     cfg.Notify.DingTalkSecret,
		FeishuWebhookURL:   cfg.Notify.FeishuWebhookURL,
		FeishuSecret:       cfg.Notify.FeishuSecret,
	}))
	registryManager := registry.NewManager(
		cfg.Registry.HarborUsername,
		cfg.Registry.HarborPassword,
		cfg.Registry.DockerHubUsername,
		cfg.Registry.DockerHubToken,
	)
	// SSRF 端点白名单开关：release 模式默认拒绝内网/回环仓库端点（防云元数据等 SSRF），
	// 内网自建 Harbor 部署经 REGISTRY_ALLOW_PRIVATE_ENDPOINTS=1 显式放行
	registry.SetAllowPrivateEndpoints(cfg.Registry.AllowPrivateEndpoints)
	// 出站 Webhook SSRF 防护无开发模式放行：确需通知内网目标时经
	// OUTBOUND_WEBHOOK_ALLOWLIST 显式放行（非法条目拒绝启动）
	if err := netguard.SetAllowlist(cfg.Security.OutboundWebhookAllowlist); err != nil {
		logger.L.Fatal("出站 Webhook allowlist 配置非法", zap.Error(err))
	}
	authSvc := service.NewAuthService(cfg, userRepo, jwtMgr)
	authSvc.SetRoleRepository(roleRepo)
	// 个人 API Token（R21）：认证中间件查表路径 + 个人 CRUD；创建/删除/首次使用入审计
	tokenSvc := service.NewTokenService(repository.NewAPITokenRepository(db), userRepo)
	tokenSvc.SetAudit(auditOutboxRepo)
	tokenSvc.SetRoleRepository(roleRepo)
	// 应用成员归属（R01）：创建者自动写 owner；非 admin 用户对应用的可见/可操作按归属过滤
	memberSvc := service.NewApplicationMemberService(memberRepo, appRepo, deployRepo, pipelineRepo, userRepo)
	appSvc := service.NewApplicationService(appRepo, registryManager, credentialRepo, envRepo, deployRepo, memberRepo, service.DefaultArgoCDClientFactory)
	appSvc.SetBuildConfigRepo(buildConfigRepo)
	appSvc.SetGitOpsBindingRepo(gitopsBindingRepo)
	appSvc.SetAudits(auditRepo)
	envSvc := service.NewEnvironmentService(envRepo, deployRepo, appRepo, userRepo)
	userSvc := service.NewUserService(userRepo, roleRepo)
	permSvc := service.NewPermissionService(roleRepo)
	roleSvc := service.NewRoleService(roleRepo)
	settingSvc := service.NewSettingService(settingRepo, dynamicNotifier, jenkinsClient)
	ldapSvc := service.NewLDAPService(settingRepo, userRepo)
	// Jenkins 配置启动回填：系统设置页保存的配置持久于库中，优先级高于环境变量
	// （env 仅作首次部署的引导默认值）；不回填会导致「Web 已配置、重启后失效」的双源不一致。
	// 同步写回 cfg：webhook 路由注册等集成开关均以 cfg.Jenkins.URL 为准
	if dbJenkins, err := settingSvc.GetRuntimeJenkinsSettings(context.Background()); err == nil && dbJenkins.URL != "" {
		jenkinsClient.Update(dbJenkins.URL, dbJenkins.Username, dbJenkins.APIToken)
		if cfg.Jenkins.URL == "" {
			cfg.Jenkins.URL = dbJenkins.URL
			cfg.Jenkins.Username = dbJenkins.Username
			cfg.Jenkins.APIToken = dbJenkins.APIToken
		}
		logger.L.Info("Jenkins 配置已从系统设置回填",
			zap.String("url", dbJenkins.URL), zap.String("username", dbJenkins.Username))
	}
	deploySvc := service.NewDeploymentService(appRepo, envRepo, deployRepo, service.DefaultArgoCDClientFactory, approvalRepo, eventRepo, cfg.Notify.ApprovalExpire)
	// 接管仓储共用：毕业（归属转移）落库与接管服务同仓
	takeoverRepo := repository.NewTakeoverRepository(db)
	takeoverRepo.SetGitOpsBindingRepository(gitopsBindingRepo)
	// 生产环境自定义角色门禁（B9）：注入权限解析，authorize/authorizeRollback
	// 按显式权限 fail-closed 判定；未注入时生产环境对自定义角色一律拒绝
	deploySvc.SetPermissionService(permSvc)
	// 生产环境部署单 Pod 日志/事件读取全局开关（与 PodService 同口径）
	deploySvc.SetProdOpsEnabled(cfg.Pod.ProdOperationsEnabled)
	// 全局并发执行上限（批次 3.5）：超限受理在后台链排队（0=不限流）
	deploySvc.SetMaxInflight(cfg.Deployment.MaxInflight)
	// 拆出 provider 变量：装配构建号后台回填回调（批次 3.3 快返回）
	jenkinsProvider := service.NewJenkinsProvider(jenkinsClient)
	pipelineSvc := service.NewPipelineService(appRepo, pipelineRepo, jenkinsProvider)
	jenkinsProvider.SetBuildResolver(pipelineSvc.BackfillBuildID)
	pipelineSvc.SetEvents(eventRepo)
	podSvc := service.NewPodService(appRepo, envRepo, cfg.Pod.ProdOperationsEnabled)
	podSvc.SetApplicationService(appSvc)
	credentialSvc := service.NewCredentialService(credentialRepo, appRepo)
	credentialSvc.SetBuildConfigRepo(buildConfigRepo)
	dashboardSvc := dashboard.NewService(db, envRepo)
	approvalSvc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, cfg.Notify.ApprovalExpire)
	// 制品存储：后端按 ARTIFACT_STORAGE_BACKEND 选择（local 默认 / s3）；
	// s3 复用 S3_* 连接配置（同一 MinIO 集群），桶独立于 git_clone 工作区桶。
	// 初始化失败仅告警，制品功能不可用（与 local 后端失败路径一致）
	var artifactS3Opts artifact.S3Options
	if strings.EqualFold(strings.TrimSpace(cfg.Artifact.StorageBackend), "s3") {
		artifactS3Opts = artifact.S3Options{
			Endpoint:  cfg.S3.Endpoint,
			AccessKey: cfg.S3.AccessKey,
			SecretKey: cfg.S3.SecretKey,
			Bucket:    cfg.S3.BucketArtifacts,
			Secure:    cfg.S3.Secure,
		}
	}
	artifactStorage, artifactStorageErr := artifact.NewStorage(cfg.Artifact.StorageBackend, os.Getenv("ARTIFACT_STORAGE_DIR"), artifactS3Opts)
	if artifactStorageErr != nil {
		logger.L.Warn("制品存储初始化失败，制品功能将不可用", zap.Error(artifactStorageErr))
	}
	if s3Store, ok := artifactStorage.(*artifact.S3Storage); ok {
		if err := s3Store.EnsureBucket(context.Background()); err != nil {
			logger.L.Warn("制品桶不可用（制品上传/下载将失败）", zap.String("bucket", s3Store.Bucket()), zap.Error(err))
		}
	}
	artifactSvc := service.NewArtifactService(artifactRepo, appRepo, artifactStorage)
	artifactSvc.SetMemberGate(memberSvc)

	// R13 制品用量导出（leader-only，见 leader_tasks.go）的统计入口：
	// 按后端分派（local 目录扫描 / s3 桶聚合）；制品存储不可用时为 nil，导出任务跳过
	var artifactUsage artifact.UsageReporter
	if artifactStorage != nil {
		if reporter, ok := artifactStorage.(artifact.UsageReporter); ok {
			artifactUsage = reporter
		}
	}
	authSvc.SetLDAP(ldapSvc)

	// ---- R08 多副本装配 ----
	// Redis：REDIS_ADDR 非空时 WS 票据与登录限流迁 Redis（多副本共享）；
	// 为空保持进程内存实现并 Warn（单副本模式）。启动 ping 失败视为未配置——
	// 配置了 Redis 却连不上仍退内存会让多副本共享语义静默失效，宁可不配
	var redisClient *redis.Client
	if cfg.Redis.Addr != "" {
		// 短超时+少量重试：Redis 故障时票据/限流操作快速失败
		// （票据 fail-closed、限流降级内存），不拖垮登录与 WS 握手路径
		candidate := redis.NewClient(&redis.Options{
			Addr:         cfg.Redis.Addr,
			Password:     cfg.Redis.Password,
			DB:           cfg.Redis.DB,
			DialTimeout:  2 * time.Second,
			ReadTimeout:  2 * time.Second,
			WriteTimeout: 2 * time.Second,
			MaxRetries:   2,
		})
		pingCtx, pingCancel := context.WithTimeout(context.Background(), 3*time.Second)
		pingErr := candidate.Ping(pingCtx).Err()
		pingCancel()
		if pingErr != nil {
			// 多副本形态（选主启用）GitOps 分布式锁与票据/限流都依赖
			// Redis：静默降级内存会让跨副本互斥静默失效（并发写可互相覆盖），
			// 必须 Fatal 交由 K8s 重启重试；单实例保持 Warn 降级（行为向后兼容）
			if cfg.IsLeaderElectionEnabled() {
				logger.L.Fatal("多副本部署下 Redis 连接失败，拒绝启动（GitOps 锁/票据/限流需 Redis 共享）",
					zap.String("addr", cfg.Redis.Addr), zap.Error(pingErr))
			}
			logger.L.Warn("Redis 连接失败，WS 票据与登录限流使用进程内存实现（各副本独立，多副本语义未启用）",
				zap.String("addr", cfg.Redis.Addr), zap.Error(pingErr))
			_ = candidate.Close()
		} else {
			redisClient = candidate
		}
	} else {
		logger.L.Warn("REDIS_ADDR 未配置，WS 票据与登录限流使用进程内存实现（单副本模式）")
	}

	retentionSvc := service.NewRetentionService(auditRepo, outboxRepo, artifactRepo, eventRepo, pipelineRepo, deployRepo, artifactStorage)
	retentionSvc.SetAuditOutbox(auditOutboxRepo)

	// 通知发件箱派发器（Start 在 leader-only 装配内调用）
	outboxDispatcher := service.NewOutboxDispatcher(outboxRepo, deployRepo, dynamicNotifier)
	// 审计发件箱派发器（生产就绪第 15 项；Start 在 leader-only 装配内调用）
	auditDispatcher := service.NewAuditOutboxDispatcher(auditOutboxRepo)
	// 漂移归因周期任务（治理层 1）：漂移列表 → managedFields 归因 → 旁路写入入通知发件箱
	driftAttributionWatcher := service.NewDriftAttributionWatcher(dashboardSvc.GetDriftSummary, appSvc, outboxRepo)

	// 平台事件分发器（R27，Start 在 leader-only 装配内调用）：
	// 订阅者 = 通知转写（outbox 表保留给通知）+ 出站 Webhook + SSE fanout（R31）。
	// SSE hub 需在每个副本常驻（HTTP 连接在本副本），不能只挂在 leader 任务里
	sseHub := eventbus.NewSSEHub()
	eventDispatcher := eventbus.NewDispatcher(
		eventRepo,
		eventbus.NewNotificationBridge(outboxRepo),
		eventbus.NewWebhookSubscriber(settingRepo),
		sseHub,
		// 部署轮询收敛（D8）：leader 消费在途部署事件幂等拉起轮询；
		// 单实例下与本地 startPolling 经在途守卫互不重复，行为不变
		eventbus.NewDeploymentPollSubscriber(deploySvc),
	)

	// ---- 服务互连（必须先于后台任务/选主启动：启动恢复链
	// RecoverActiveDeployments → deployGitOpsImage 依赖 appSvc/锁已完整接线）----

	// GitOps 并发锁：REDIS_ADDR 非空时用 Redis 分布式锁（多副本共享互斥）；
	// 为空降级进程内 Mutex（仅单副本安全，多副本必须配置 Redis，否则跨副本
	// 并发写同一仓库不受保护）
	lockTTL := cfg.GitOps.LockTTL
	if lockTTL <= 0 {
		logger.L.Warn("GITOPS_LOCK_TIMEOUT 配置非法（<=0），回退默认 30s")
		lockTTL = gitops.DefaultTTL
	}
	budget := lockTTL - gitops.LockBudgetMargin
	if budget <= 0 {
		logger.L.Warn("GITOPS_LOCK_TIMEOUT 过小，锁内操作预算钳制为 TTL 的一半",
			zap.Duration("ttl", lockTTL))
		budget = lockTTL / 2
	}
	gitOpsLocker := gitops.NewLocker(redisClient, lockTTL, gitops.DefaultWaitTimeout)
	if redisClient == nil {
		logger.L.Warn("REDIS_ADDR 未配置，GitOps 并发锁降级为进程内 Mutex（仅单副本部署安全；多副本部署必须启用 Redis）")
	}
	if cfg.GitOps.RetryMax <= 0 {
		logger.L.Warn("GITOPS_RETRY_MAX 配置非法（<=0），回退默认 5 次冲突重试")
	}
	appSvc.SetGitOpsLocker(gitOpsLocker)
	// 漂移回填/归因的归属闸（P0 越权封堵）：按 环境名+ArgoCD 应用名 寻址的接口
	// 必须经应用成员判定
	appSvc.SetMemberGate(memberSvc)
	appSvc.SetGitOpsWriterPolicy(gitops.WriterPolicy{MaxAttempts: cfg.GitOps.RetryMax, LockBudget: budget})

	gitlabRepoRepo := repository.NewGitLabRepoRepository(db)
	appSvc.SetGitLabRepositories(gitlabRepoRepo)
	pipelineSvc.SetGitLabRepos(gitlabRepoRepo)
	pipelineSvc.SetEnvironments(envRepo)
	// Native Builder：平台所在集群 in-cluster 构建（unideploy-builds 命名空间）；
	// 本地开发经 BUILDER_KUBECONFIG 指定 kubeconfig 文件（native.Client 消费）。
	// 同一 client 实例同时供构建触发与 WS 日志流使用
	nativeBuilderClient := native.NewClient(cfg.Build.Namespace)
	// 构建集群按环境解析：流水线所属应用绑定的环境（GitOps/接管）决定
	// 构建/克隆 Job 落哪个集群；无环境绑定的存量应用回退默认客户端
	nativeClusterResolver := native.NewResolver(nativeBuilderClient, envRepo)
	// Native 构建凭证库（Maven/NPM/Git 私仓）：provider 接线与凭证 CRUD 共用同一 repo
	buildCredentialRepo := repository.NewBuildCredentialRepository(db)
	// 平台托管 Dockerfile 模板库：provider 构建期渲染与模板 CRUD 共用同一 repo
	buildTemplateRepo := repository.NewBuildTemplateRepository(db)
	nativeProvider := service.NewNativeProvider(
		nativeBuilderClient,
		appRepo,
		credentialRepo,
		gitlabRepoRepo,
		service.NativeProviderConfig{
			BuildkitImage:  cfg.Build.BuildkitImage,
			GitCloneImage:  cfg.Build.GitCloneImage,
			BuildkitdToml:  cfg.Build.BuildkitdToml,
			TimeoutMinutes: cfg.Build.TimeoutMinutes,
		},
	)
	// 构建凭证库接线（build_credential_ids 解析来源；顺序晚于 0040 表就绪）
	nativeProvider.SetBuildCredentials(buildCredentialRepo)
	nativeProvider.SetBuildTemplates(buildTemplateRepo)
	nativeProvider.SetBuildConfigRepo(buildConfigRepo)
	nativeProvider.SetClusterResolver(nativeClusterResolver)
	// 流水线保存期同样校验绑定凭证存在（生产就绪第 12 项，与执行期解析同源）
	pipelineSvc.SetBuildCredentials(buildCredentialRepo)
	pipelineSvc.RegisterProvider(nativeProvider)

	// 对象存储（S3 兼容，git_clone 工作区中转）：未配置时降级为 Disabled，
	// 平台其余功能不受影响；桶缺失尽力创建（失败仅告警，执行时再暴露）
	storeClient, err := storage.New(storage.Config{
		Endpoint:        cfg.S3.Endpoint,
		PresignEndpoint: cfg.S3.PresignEndpoint,
		AccessKey:       cfg.S3.AccessKey,
		SecretKey:       cfg.S3.SecretKey,
		Bucket:          cfg.S3.BucketWorkspace,
		Secure:          cfg.S3.Secure,
	})
	if err != nil {
		logger.L.Warn("对象存储初始化失败，git_clone 节点不可用", zap.Error(err))
		storeClient = &storage.Client{}
	}
	if storeClient.Enabled() {
		if err := storeClient.EnsureBucket(context.Background()); err != nil {
			logger.L.Warn("工作区桶不可用（git_clone 执行时将失败）", zap.String("bucket", storeClient.Bucket()), zap.Error(err))
		}
	}

	// DAG 流水线引擎：pipeline 仓库即 RunStore（run_nodes 快照/日志拼接写），
	// 节点事件经平台事件总线广播（SSE 画布刷新 + Webhook）。
	// 执行器复用 native 构建链路与部署服务，注册表按 node_type 选路。
	// 租约 owner 用进程级随机 UUID：多副本同 run 仅一方调度（A7 单执行者）；
	// 心跳/TTL 走引擎生产默认（10s/30s，双副本演练确认前不调整）
	dagEngine := pipeline.NewEngine(pipelineRepo, eventbus.NewPipelineEventSink(
		sseHub,
		func(ctx context.Context, runID string) string {
			run, err := pipelineRepo.FindRunByID(ctx, runID)
			if err != nil || run.Pipeline == nil {
				return ""
			}
			return run.Pipeline.ApplicationID
		},
	), pipeline.LeaseConfig{Owner: uuid.NewString()})
	dagEngine.RegisterExecutor(executors.NewShellExecutor(nativeBuilderClient, cfg.Build.AlpineImage))
	dagEngine.RegisterExecutor(executors.NewBuildKitExecutor(nativeProvider, pipelineRepo, storeClient))
	dagEngine.RegisterExecutor(executors.NewArgoCDDeployExecutor(deploySvc, appRepo, envRepo))
	dagEngine.RegisterExecutor(executors.NewSSHDeployExecutor(nativeBuilderClient, cfg.Build.AlpineImage))
	dagEngine.RegisterExecutor(executors.NewGitCloneExecutor(nativeClusterResolver, pipelineRepo, nativeProvider, storeClient))
	if storeClient.Enabled() {
		// 工作区回收（19e）：引擎在 run 成功终态即时删除 ws.tar.gz；
		// 失败/中止保留重试窗口，由保留策略的周期补偿 GC 按 RETENTION_WORKSPACE_DAYS 回收
		dagEngine.SetWorkspaceReleaser(workspaceReleaser{store: storeClient})
		retentionSvc.SetWorkspaceStore(storeClient)
	}
	// 消息通知与人工审批：进程内 Webhook 直发 / 审批单轮询（重启重放幂等）
	pipelineApprovalRepo := repository.NewPipelineApprovalRepository(db)
	pipelineApprovalRepo.SetEventSink(eventRepo)
	pipelineApprovalSvc := service.NewPipelineApprovalService(pipelineApprovalRepo, pipelineRepo)
	dagEngine.RegisterExecutor(executors.NewNotifyExecutor())
	dagEngine.RegisterExecutor(executors.NewApprovalExecutor(pipelineApprovalRepo, outboxRepo, pipelineRepo, appRepo))
	pipelineSvc.SetDAGEngine(dagEngine)

	pipelineSvc.SetSSHDeployEnabled(cfg.Features.SSHDeployEnabled)
	pipelineHandler := handler.NewPipelineHandler(pipelineSvc, memberSvc, cfg.GitHook.Secret, cfg.Jenkins.WebhookToken, cfg.OpenCallback.Token)
	pipelineHandler.SetGuard(middleware.NewPermissionGuard(permSvc))
	pipelineHandler.SetNativeClient(nativeBuilderClient)
	pipelineHandler.SetNativeResolver(nativeClusterResolver)
	pipelineHandler.SetWSUpgrader(handler.NewLogWSUpgrader(cfg.Server.CORSOrigins))
	pipelineApprovalHandler := handler.NewPipelineApprovalHandler(pipelineApprovalSvc, memberSvc)
	var pipelineSSHHandler *handler.PipelineSSHHandler
	if cfg.Features.SSHDeployEnabled {
		pipelineSSHHandler = handler.NewPipelineSSHHandler(sshtest.NewService(nativeBuilderClient, cfg.Build.AlpineImage))
	}
	deploySvc.SetApplicationService(appSvc)
	appSvc.SetPullSecretRefresher(deploySvc.RefreshRegistryPullSecrets)
	takeoverSvc := service.NewTakeoverService(envRepo, gitlabRepoRepo, takeoverRepo)
	takeoverSvc.SetApplicationRepository(appRepo)
	takeoverSvc.SetGitOpsBindingRepository(gitopsBindingRepo)
	takeoverSvc.SetGitOpsLocker(gitOpsLocker)
	// registered 两段式删除第二段的接管资源清理（删除应用入口回调）

	// 平台运行参数（系统设置 → 平台设置）：环境变量引导 + 库覆盖 + 保存热更新。
	// applier 把生效值推送到各消费服务（并发信号量/审批窗口/构建超时/清理阈值）；
	// staleDays 由 leader 在途清理扫描器每轮读取（热更新，非启动期快照）
	var staleDays atomic.Int32
	staleDays.Store(int32(cfg.Deployment.StaleActiveDays))
	settingSvc.SetPlatformRuntime(service.PlatformDefaultsFromConfig(cfg), func(ps model.PlatformSettings) {
		deploySvc.UpdateMaxInflight(ps.MaxInflight)
		approvalExpire := time.Duration(ps.ApprovalExpireHours) * time.Hour
		deploySvc.UpdateApprovalExpire(approvalExpire)
		approvalSvc.UpdateApprovalExpire(approvalExpire)
		nativeProvider.UpdateTimeoutMinutes(ps.BuildTimeoutMinutes)
		pipelineSvc.SetBuildTimeoutMinutes(ps.BuildTimeoutMinutes)
		staleDays.Store(int32(ps.StaleActiveDays))
	})

	leaderDeps := leaderTaskDeps{
		cfg:              cfg,
		deploySvc:        deploySvc,
		pipelineSvc:      pipelineSvc,
		approvalSvc:      approvalSvc,
		outboxDispatcher: outboxDispatcher,
		auditDispatcher:  auditDispatcher,
		driftWatcher:     driftAttributionWatcher,
		eventDispatcher:  eventDispatcher,
		envSvc:           envSvc,
		retentionSvc:     retentionSvc,
		ldapSvc:          ldapSvc,
		appSvc:           appSvc,
		takeoverSvc:      takeoverSvc,
		artifactUsage:    artifactUsage,
		staleDays:        &staleDays,
	}
	var taskMu sync.Mutex
	var drainLeaderTasks func(context.Context)
	startTasks := func(parent context.Context) {
		taskMu.Lock()
		drainLeaderTasks = startLeaderTasks(parent, leaderDeps)
		taskMu.Unlock()
	}
	// stopTasks 幂等：仅当前任期的 drain 生效（失去 leadership 与进程退出只发生其一）
	stopTasks := func(drainCtx context.Context) {
		taskMu.Lock()
		drain := drainLeaderTasks
		drainLeaderTasks = nil
		taskMu.Unlock()
		if drain != nil {
			drain(drainCtx)
		}
	}
	rootCtx, rootCancel := context.WithCancel(context.Background())

	// Redis 连通性指标（unideploy_redis_up）：每副本独立探测（非 leader-only）。
	//   - 已连接（启动 Ping 通过）：周期探测，断连/恢复经状态翻转记日志；
	//   - 配置了但启动 Ping 失败降级（仅单实例形态）：真实故障，恒置 0 供告警；
	//   - REDIS_ADDR 未配置（单副本模式不需要）：恒置 1，不参与告警
	switch {
	case redisClient != nil:
		metrics.StartRedisProbe(rootCtx, metrics.PingFunc(func(pingCtx context.Context) error {
			return redisClient.Ping(pingCtx).Err()
		}), 10*time.Second)
	case cfg.Redis.Addr != "":
		metrics.SetRedisUp(false)
	default:
		metrics.SetRedisUp(true)
	}

	ctx := context.Background()
	// 启动时优先加载库中的通知配置（覆盖 env 初始值）
	if err := settingSvc.LoadNotificationSettingsOnStartup(ctx); err != nil {
		logger.L.Warn("加载通知配置失败，使用环境变量配置", zap.Error(err))
	}
	// 启动时优先加载库中的 Jenkins 配置（覆盖 env 初始值，热更新生效）
	if err := settingSvc.LoadJenkinsSettingsOnStartup(ctx); err != nil {
		logger.L.Warn("加载 Jenkins 配置失败，使用环境变量配置", zap.Error(err))
	}
	// 启动时应用库中的平台运行参数（并发上限/审批窗口/构建超时/清理阈值）
	if err := settingSvc.LoadPlatformSettingsOnStartup(ctx); err != nil {
		logger.L.Warn("加载平台运行参数失败，使用环境变量配置", zap.Error(err))
	}
	// 多副本收敛：非保存副本周期读库应用平台运行参数（保存副本保存即生效）
	safego.Go("settings.platformRefresh", func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			settingSvc.RefreshPlatformSettings(ctx)
		}
	})
	// 同款收敛覆盖通知渠道与 Jenkins 客户端：二者在保存副本外只生效于重启，
	// 通知派发（leader）与构建触发（任意副本）都会用到过期配置
	safego.Go("settings.notifyJenkinsRefresh", func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			settingSvc.RefreshNotificationSettings(ctx)
			settingSvc.RefreshJenkinsSettings(ctx)
		}
	})
	if cfg.Jenkins.URL != "" && cfg.Jenkins.WebhookToken == "" {
		logger.L.Warn("JENKINS_URL 已配置但 JENKINS_WEBHOOK_TOKEN 为空，Jenkins 构建回调将被全部拒绝（401）；" +
			"请在 Jenkins Notification Webhook 中配置请求头 X-UniDeploy-Token")
	}
	if cfg.Jenkins.WebhookToken != "" && cfg.Jenkins.URL == "" {
		logger.L.Warn("JENKINS_WEBHOOK_TOKEN 已配置但 JENKINS_URL 为空，Jenkins 集成未启用，回调路由未注册")
	}
	if cfg.ArgoCD.WebhookToken == "" {
		logger.L.Warn("ARGOCD_WEBHOOK_TOKEN 未配置，ArgoCD 状态回调路由未注册，" +
			"部署状态将退化为纯轮询检测（收敛更慢）；建议配置后启用 Webhook 推送")
	}
	if cfg.GitHook.Secret == "" {
		logger.L.Warn("GIT_WEBHOOK_SECRET 未配置，Git push 自动触发构建路由未注册，" +
			"需要手动触发流水线；建议配置后启用自动触发")
	}
	if err := authSvc.SeedAdmin(ctx); err != nil {
		logger.L.Fatal("初始化管理员账号失败", zap.Error(err))
	}
	// 内置角色（admin/ops/developer）seed
	if err := database.SeedSystemRoles(db); err != nil {
		logger.L.Warn("内置角色初始化失败", zap.Error(err))
	}
	// 内置构建模板 seed（SQL 迁移路径不经过 AutoMigrate，须与角色一样显式调用）
	if err := database.SeedBuildTemplates(db); err != nil {
		logger.L.Warn("内置构建模板初始化失败", zap.Error(err))
	}

	authHandler := handler.NewAuthHandler(cfg, authSvc)
	authHandler.SetPermissionService(permSvc)
	// WebSocket 一次性票据：签发（/ws-ticket）与消费（AuthWS）共享同一存储；
	// REDIS_ADDR 非空时迁 Redis（多副本共享，SET NX + GETDEL 一次性语义）
	wsTickets := middleware.TicketStore(middleware.NewMemoryTicketStore())
	if redisClient != nil {
		wsTickets = middleware.NewRedisTicketStore(redisClient, 60*time.Second)
	}
	authHandler.SetWSTickets(wsTickets)
	// JWT 会话吊销名单：登出即时 401、续期 jti 轮换；多副本须 Redis 共享
	sessionStore := middleware.SessionStore(middleware.NewMemorySessionStore())
	if redisClient != nil {
		sessionStore = middleware.NewRedisSessionStore(redisClient)
	}
	authSvc.SetSessions(sessionStore)
	// 登录限流：REDIS_ADDR 非空时迁 Redis（失败计数跨副本共享）
	if redisClient != nil {
		authHandler.SetLoginLimiter(service.NewRedisLoginLimiter(redisClient, 5, 15*time.Minute, 15*time.Minute))
	}
	// R06：WS 终端会话元数据（exec_start/exec_end）落审计库
	podHandler := handler.NewPodHandler(podSvc, middleware.NewPermissionGuard(permSvc), memberSvc, cfg.Server.CORSOrigins, cfg.Pod.ProdOperationsEnabled)
	podHandler.SetAuditRepo(auditRepo)

	gitlabRepoSvc := service.NewGitLabRepoService(gitlabRepoRepo, appRepo, gitopsBindingRepo)

	buildCredentialSvc := service.NewBuildCredentialService(buildCredentialRepo, pipelineRepo)
	baseImageRepo := repository.NewBaseImageRepository(db)
	baseImageSvc := service.NewBaseImageService(baseImageRepo)
	buildTemplateSvc := service.NewBuildTemplateService(buildTemplateRepo)
	appSvc.SetBuildTemplateRepository(buildTemplateRepo)
	// 接管毕业（归属转移）：接管应用部署成功自动毕业 + 详情页手动毕业入口
	appSvc.SetTakeoverRepository(takeoverRepo)
	appSvc.SetPlatformEvents(eventRepo)
	deploySvc.SetTakeoverGraduator(appSvc)

	// readiness 探针的数据库连通性检查：DB 不可达时返回 503 让负载均衡摘除流量
	sqlDB, sqlDBErr := db.DB()
	if sqlDBErr != nil {
		logger.L.Fatal("获取数据库连接池失败", zap.Error(sqlDBErr))
	}

	// SSE 排空上下文：关闭序列取消后 SSE 长连接立即退出，否则 Shutdown 会等满
	// 超时（http.Server.Shutdown 不取消在途请求 context，E5 发现 27）
	sseCtx, sseCancel := context.WithCancel(context.Background())
	sseHandler := handler.NewSSEHandler(sseHub, memberSvc, handler.NewPlatformEventReplayer(eventRepo))
	sseHandler.SetDrainContext(sseCtx)

	// 鉴权用户回查器附带有效角色解析：多角色用户的 admin/ops 判定按并集生效
	tokenValidator := service.NewTokenValidator(userRepo)
	tokenValidator.SetRoleRepository(roleRepo)

	userHandler := handler.NewUserHandler(userSvc, roleSvc)
	userHandler.SetPermissionService(permSvc)

	engine := router.New(cfg, router.Handlers{
		Auth:             authHandler,
		Application:      handler.NewApplicationHandler(appSvc, memberSvc),
		User:             userHandler,
		Environment:      handler.NewEnvironmentHandler(envSvc),
		Deployment:       handler.NewDeploymentHandler(deploySvc, memberSvc),
		Webhook:          handler.NewWebhookHandler(deploySvc, cfg.ArgoCD.WebhookToken),
		Pipeline:         pipelineHandler,
		PipelineApproval: pipelineApprovalHandler,
		PipelineSSH:      pipelineSSHHandler,
		Dashboard:        dashboard.NewHandler(dashboardSvc),
		Approval:         handler.NewApprovalHandler(approvalSvc, memberSvc),
		Setting:          handler.NewSettingHandler(settingSvc, ldapSvc),
		Role:             handler.NewRoleHandler(roleSvc, permSvc),
		LDAP:             handler.NewLDAPHandler(ldapSvc),
		Artifact:         handler.NewArtifactHandler(artifactSvc),
		Credential:       handler.NewCredentialHandler(credentialSvc),
		Pod:              podHandler,
		Audit:            handler.NewAuditHandler(auditRepo),
		Token:            handler.NewTokenHandler(tokenSvc),
		SSE:              sseHandler,
		Takeover:         handler.NewTakeoverHandler(takeoverSvc),
		GitLabRepo:       handler.NewGitLabRepoHandler(gitlabRepoSvc),
		BuildCredential:  handler.NewBuildCredentialHandler(buildCredentialSvc),
		BaseImage:        handler.NewBaseImageHandler(baseImageSvc),
		BuildTemplate:    handler.NewBuildTemplateHandler(buildTemplateSvc),
		AuditRecorder:    auditOutboxRepo,
		Permission:       permSvc,
		WSTickets:        wsTickets,
		Sessions:         sessionStore,
		TokenUser:        tokenValidator,
		TokenAuth:        tokenSvc,
		DBPing:           router.DrainAwarePing(sqlDB.PingContext, &shuttingDown),
	}, jwtMgr)

	// 选主与后台任务启动（P0-17 顺序修复）：必须在 DB 配置加载（通知/Jenkins/
	// 平台参数）与全部 Set* 依赖注入（TakeoverGraduator/MemberGate 等）完成之后，
	// 否则启动期恢复会在依赖就绪前跑——毕业/通知丢失且存在注入竞态。
	// HTTP 尚未 Listen，此窗口内无请求到达，顺序移动无行为影响
	if cfg.Leader.Namespace != "" && cfg.Leader.Mode != "off" {
		// 多副本（R08）：K8s Lease 选主（lease unideploy-backend-leader@POD_NAMESPACE，
		// 15s/10s/2s，主动退出即释放）；仅 leader 执行后台任务，非 leader 副本
		// 正常服务 HTTP/WS。非 K8s 形态（compose/本地）POD_NAMESPACE 为空，
		// 走 else 分支单实例直跑，行为向后兼容
		k8sClient, err := newKubernetesClient()
		if err != nil {
			logger.L.Fatal("构建 K8s 客户端失败（LEADER_ELECTION 需要）", zap.Error(err))
		}
		identity, identityErr := os.Hostname()
		if identityErr != nil || identity == "" {
			identity = "unideploy-backend-" + cfg.Server.Port
		}
		lock := leader.NewLeaseLock(k8sClient, cfg.Leader.Namespace, identity)
		// SSE 跨副本桥（批次 3.4）：事件到达任一副本 hub 后广播至全部副本，
		// 连非 leader 副本的 SSE 客户端实时可收；Redis 未配置/不可用时退化为
		// 现行为（leader-only 推送 + 前端 60s 兜底轮询）。装配须先于选主启动
		// （SetPublisher 写对 leader 分发 goroutine 的 OnEvent 读先行可见）
		if redisClient != nil {
			sseBridge := eventbus.NewRedisSSEBridge(sseHub, redisClient, identity)
			sseHub.SetPublisher(sseBridge.Publish)
			safego.Go("sse.redisBridge", func() { sseBridge.Start(rootCtx) })
		}
		// 轮询收敛（D8）：仅 leader 副本本地拉起部署轮询；onStarted/onStopped
		// 先翻转 State 再执行任务启停，保证 RecoverActiveDeployments 执行时
		// gate 已放行、失主副本在 DrainPollers 前已拒绝新拉起
		state := &leader.State{}
		deploySvc.SetPollingGate(state.IsLeader)
		safego.Go("leader.election", func() {
			leader.Run(rootCtx, lock, leader.Options{
				Namespace: cfg.Leader.Namespace,
				Identity:  identity,
			},
				func(leaderCtx context.Context) {
					state.Set(true)
					startTasks(leaderCtx)
				},
				func() {
					state.Set(false)
					drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
					stopTasks(drainCtx)
					drainCancel()
				})
		})
	} else {
		startTasks(rootCtx)
	}

	connTracker := graceful.NewConnTracker()
	srv := &http.Server{
		Addr:              ":" + cfg.Server.Port,
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
		ConnState:         connTracker.ConnState,
	}
	go func() {
		logger.L.Info("UniDeploy 后端启动", zap.String("addr", srv.Addr), zap.String("mode", cfg.Server.Mode))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.L.Fatal("HTTP 服务异常退出", zap.Error(err))
		}
	}()

	// pprof 诊断端口（默认关闭；UNIDEPLOY_PPROF_ADDR=127.0.0.1:6060 开启，
	// 仅绑定本机/内网，勿暴露公网）
	if pprofAddr := os.Getenv("UNIDEPLOY_PPROF_ADDR"); pprofAddr != "" {
		go func() {
			mux := http.NewServeMux()
			mux.HandleFunc("/debug/pprof/", pprof.Index)
			mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
			mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
			mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
			mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
			logger.L.Info("pprof 诊断端口已启动", zap.String("addr", pprofAddr))
			server := &http.Server{Addr: pprofAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
			if err := server.ListenAndServe(); err != nil {
				logger.L.Warn("pprof 服务退出", zap.Error(err))
			}
		}()
	}

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	// 先摘流再排空（评测 P1-8）：SIGTERM 即翻转 readiness 为 503，LB/Service
	// 摘除本副本流量；preStop 的 sleep 与此配合覆盖端点收敛窗口。
	// 直接 srv.Shutdown 只等在途请求完成，期间新请求仍可能被路由进来造成瞬窗 502
	shuttingDown.Store(true)
	logger.L.Info("正在关闭服务...", zap.Bool("readiness_draining", true))

	// 先释放 leader lease（ReleaseOnCancel）再排空 HTTP：关闭耗时不应推迟其他
	// 副本的 leader 接管（发现 36 附带影响：10s 停顿把接管从 ~6s 推到 ~18s）。
	// 在途 leader 任务由下方 stopTasks 的 5s 排空窗口收尾，未完成部分由接管副本
	// 的 recoveryScanner 兜底（发现 42 修复）；HTTP 在途请求不依赖 leadership
	rootCancel()
	sseCancel()
	// Shutdown 不关闭 StateNew（已 accept 未读到请求）连接，会阻塞至超时
	// （发现 36 间歇性停顿根因）；此类连接无在途请求，主动断开无副作用
	if n := connTracker.CloseNew(); n > 0 {
		logger.L.Info("已断开尚未读到请求的新建连接", zap.Int("count", n))
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// 超时兜底：在途请求已给满 10s，强制断开剩余连接避免拖穿退出预算；
		// 剩余连接计数用于定位泄漏的长请求（WebSocket 已 Hijack 不在计数内）
		newN, activeN, idleN := connTracker.Counts()
		logger.L.Warn("优雅关闭超时，强制断开剩余连接",
			zap.Int("new_conns", newN), zap.Int("active_conns", activeN), zap.Int("idle_conns", idleN), zap.Error(err))
		_ = srv.Close()
	}
	// 排空后台任务（最多 5 秒）：轮询/派发/扫描被硬杀会丢失终态收敛与通知投递
	// 时机，先取消在途工作再等待退出；超时后放弃（未完成部分由重启/接管后的
	// 恢复逻辑兜底）
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
	stopTasks(drainCtx)
	drainCancel()
	logger.L.Info("服务已停止")
}

// workspaceReleaser 工作区对象回收适配（19e）：引擎只依赖 pipeline.WorkspaceReleaser
type workspaceReleaser struct {
	store *storage.Client
}

func (r workspaceReleaser) ReleaseWorkspace(ctx context.Context, runID uuid.UUID) error {
	return r.store.DeletePrefix(ctx, pipeline.WorkspaceRunPrefix(runID))
}
