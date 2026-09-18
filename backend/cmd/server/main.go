package main

import (
	"context"
	"errors"
	"io/fs"
	"math/rand"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/dashboard"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/router"
	"github.com/unideploy/unideploy/internal/service"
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
func main() {
	_ = godotenv.Load()
	cfg := config.Load()
	logger.Init(cfg.Server.Mode, cfg.Log.Level)
	defer logger.Sync()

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
	if cfg.Database.AutoMigrate {
		if err := database.AutoMigrate(db); err != nil {
			logger.L.Fatal("数据库自动迁移失败", zap.Error(err))
		}
	}

	userRepo := repository.NewUserRepository(db)
	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	pipelineRepo := repository.NewPipelineRepository(db)
	approvalRepo := repository.NewApprovalRepository(db)
	settingRepo := repository.NewSystemSettingRepository(db)
	roleRepo := repository.NewRoleRepository(db)
	artifactRepo := repository.NewArtifactRepository(db)
	credentialRepo := repository.NewRegistryCredentialRepository(db)
	outboxRepo := repository.NewOutboxRepository(db)
	auditRepo := repository.NewAuditRepository(db)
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
	// SSRF 端点白名单开关：release 默认禁止仓库端点指向内网/回环地址
	// （内网 Harbor 部署可经 REGISTRY_ALLOW_PRIVATE_ENDPOINTS=1 显式放行）
	registry.SetAllowPrivateEndpoints(cfg.Registry.AllowPrivateEndpoints)
	authSvc := service.NewAuthService(cfg, userRepo, jwtMgr)
	// 应用成员归属（R01）：创建者自动写 owner；非 admin 用户对应用的可见/可操作按归属过滤
	memberSvc := service.NewApplicationMemberService(memberRepo, appRepo, deployRepo, pipelineRepo, userRepo)
	appSvc := service.NewApplicationService(appRepo, registryManager, credentialRepo, envRepo, deployRepo, memberRepo, service.DefaultArgoCDClientFactory)
	envSvc := service.NewEnvironmentService(envRepo)
	userSvc := service.NewUserService(userRepo)
	permSvc := service.NewPermissionService(roleRepo, userRepo)
	roleSvc := service.NewRoleService(roleRepo, userRepo, permSvc)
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
	swrSvc := service.NewSWRService(settingRepo, registryManager)
	deploySvc := service.NewDeploymentService(appRepo, envRepo, deployRepo, service.DefaultArgoCDClientFactory, approvalRepo, dynamicNotifier, cfg.Notify.ApprovalExpire)
	deploySvc.SetOutbox(outboxRepo)
	pipelineSvc := service.NewPipelineService(appRepo, pipelineRepo, service.NewJenkinsProvider(jenkinsClient))
	podSvc := service.NewPodService(appRepo, envRepo, cfg.Pod.ProdOperationsEnabled)
	credentialSvc := service.NewCredentialService(credentialRepo, appRepo)
	dashboardSvc := dashboard.NewService(db, envRepo)
	approvalSvc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, dynamicNotifier, cfg.Notify.ApprovalExpire)
	approvalSvc.SetOutbox(outboxRepo)
	// 制品存储：本地文件系统（ARTIFACT_STORAGE_DIR 可覆盖根目录），OSS 后端预留
	artifactStorage, artifactStorageErr := artifact.NewStorage("local", os.Getenv("ARTIFACT_STORAGE_DIR"))
	if artifactStorageErr != nil {
		logger.L.Warn("制品本地存储初始化失败，制品功能将不可用", zap.Error(artifactStorageErr))
	}
	artifactSvc := service.NewArtifactService(artifactRepo, appRepo, artifactStorage)

	// R13：制品磁盘用量周期导出（每 10 分钟全量扫描根目录；制品目录规模小，全扫成本可接受）
	if localStore, ok := artifactStorage.(*artifact.LocalStorage); ok {
		storageRoot := localStore.Root()
		safego.Go("artifact.storageMetrics", func() {
			scan := func() {
				var total int64
				_ = filepath.WalkDir(storageRoot, func(_ string, entry fs.DirEntry, err error) error {
					if err != nil || entry.IsDir() {
						return nil // 跳过不可读条目，不影响其余部分累计
					}
					if info, ierr := entry.Info(); ierr == nil {
						total += info.Size()
					}
					return nil
				})
				metrics.SetArtifactStorageBytes(total)
			}
			scan()
			ticker := time.NewTicker(10 * time.Minute)
			defer ticker.Stop()
			for range ticker.C {
				scan()
			}
		})
	}
	authSvc.SetLDAP(ldapSvc)

	// 启动审批超时扫描器：每 10 分钟将超时未审批的部署申请自动拒绝；
	// 同时清理无审批单的孤儿 pending_approval 记录（占用并发互斥索引）。
	// 扫描的 DB 操作用独立 context（不随 scannerStop 取消），关停时等待其在途一轮完成
	approvalScannerStop := make(chan struct{})
	approvalScannerDone := make(chan struct{})
	safego.Go("approval.autoExpireScanner", func() {
		defer close(approvalScannerDone)
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-approvalScannerStop:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				if _, err := approvalSvc.AutoExpire(ctx); err != nil {
					logger.L.Error("审批超时扫描失败", zap.Error(err))
				}
				cancel()
			}
		}
	})
	// 通知发件箱派发器：审批类通知先落库后投递，带退避重试，进程重启不丢；
	// 派发链路注入 trace_id，单条通知再叠加 deployment_id（见 dispatch）
	outboxDispatcher := service.NewOutboxDispatcher(outboxRepo, deployRepo, dynamicNotifier)
	safego.Go("outbox.dispatcher", func() {
		outboxDispatcher.Start(logger.WithTraceID(context.Background(), "outbox-dispatcher"))
	})

	// 环境健康周期探活（每 5 分钟）：仪表盘环境健康卡片读取落库的连通状态，
	// 只靠手动 test-connection 时状态可能停留在几天前。
	// 探活的 DB/外部调用用独立 context（不随 proberStop 取消），关停时等待在途一轮完成
	envProberStop := make(chan struct{})
	envProberDone := make(chan struct{})
	safego.Go("environment.healthProber", func() {
		defer close(envProberDone)
		probe := func() {
			// 整轮超时兜底意外挂死（单环境自身还有 45s 探测超时）
			probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if _, err := envSvc.ProbeAllEnvironments(probeCtx); err != nil {
				logger.L.Warn("环境周期探活失败", zap.Error(err))
			}
		}
		// 启动立即探活一轮：进程重启后仪表盘尽快拿到新鲜数据，而非等满一个周期
		probe()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-envProberStop:
				return
			case <-ticker.C:
				probe()
			}
		}
	})

	// 数据保留策略（R07）：audit_logs（默认 180 天）/ outbox 终态（默认 30 天）/ 制品 TTL（默认关闭）。
	// 启动后随机抖动 0-30 分钟再执行首轮，之后每 24 小时一轮（防多副本同刻齐发清理）；
	// 分批幂等删除，多副本并发执行安全，无租约需求
	retentionSvc := service.NewRetentionService(auditRepo, outboxRepo, artifactRepo)
	retentionStop := make(chan struct{})
	retentionDone := make(chan struct{})
	safego.Go("retention.cleaner", func() {
		defer close(retentionDone)
		jitter := time.Duration(rand.Int63n(int64(30 * time.Minute)))
		select {
		case <-retentionStop:
			return
		case <-time.After(jitter):
		}
		run := func() {
			// 单轮整体超时兜底（分批小事务，超时后剩余部分等下一轮）
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			jobs := []struct {
				table string
				days  int
				fn    func(ctx context.Context, olderThan time.Duration) (int64, error)
			}{
				{"audit_logs", cfg.Retention.AuditDays, retentionSvc.CleanAuditLogs},
				{"notification_outbox", cfg.Retention.OutboxDays, retentionSvc.CleanOutbox},
				{"artifacts", cfg.Retention.ArtifactDays, retentionSvc.CleanArtifacts},
			}
			for _, j := range jobs {
				if j.days <= 0 {
					continue // 0=关闭该表清理
				}
				n, err := j.fn(ctx, time.Duration(j.days)*24*time.Hour)
				if err != nil {
					logger.L.Error("保留策略清理失败",
						zap.String("table", j.table), zap.Int64("deleted", n), zap.Error(err))
					continue
				}
				logger.L.Info("保留策略清理完成", zap.String("table", j.table), zap.Int64("deleted", n))
			}
		}
		run()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-retentionStop:
				return
			case <-ticker.C:
				run()
			}
		}
	})

	ctx := context.Background()
	// 启动时优先加载库中的通知配置（覆盖 env 初始值）
	if err := settingSvc.LoadNotificationSettingsOnStartup(ctx); err != nil {
		logger.L.Warn("加载通知配置失败，使用环境变量配置", zap.Error(err))
	}
	// 启动时优先加载库中的 Jenkins 配置（覆盖 env 初始值，热更新生效）
	if err := settingSvc.LoadJenkinsSettingsOnStartup(ctx); err != nil {
		logger.L.Warn("加载 Jenkins 配置失败，使用环境变量配置", zap.Error(err))
	}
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
	// 启动时加载库中的华为云 SWR 配置
	if err := swrSvc.LoadOnStartup(ctx); err != nil {
		logger.L.Warn("加载 SWR 配置失败", zap.Error(err))
	}
	// LDAP 定时同步（按配置周期）
	ldapSvc.StartSyncScheduler(ctx)

	// 进程重启后的在途任务恢复：轮询 goroutine 存活于进程内存，重启即丢失；
	// 不恢复则 pending/running 的部署/构建记录永久悬挂（滚动更新场景必现）
	recCtx, recCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if recovered, expired, err := deploySvc.RecoverActiveDeployments(recCtx); err != nil {
		logger.L.Warn("恢复在途部署失败", zap.Error(err))
	} else if recovered > 0 || expired > 0 {
		logger.L.Info("在途部署恢复完成", zap.Int("recovered", recovered), zap.Int("expired", expired))
	}
	if recovered, expired, err := pipelineSvc.RecoverActiveRuns(recCtx); err != nil {
		logger.L.Warn("恢复在途构建失败", zap.Error(err))
	} else if recovered > 0 || expired > 0 {
		logger.L.Info("在途构建恢复完成", zap.Int("recovered", recovered), zap.Int("expired", expired))
	}
	recCancel()

	authHandler := handler.NewAuthHandler(cfg, authSvc)
	authHandler.SetPermissionService(permSvc)
	// WebSocket 一次性票据：签发（/ws-ticket）与消费（AuthWS）共享同一存储
	wsTickets := middleware.NewWSTicketStore()
	authHandler.SetWSTickets(wsTickets)
	// R06：WS 终端会话元数据（exec_start/exec_end）落审计库
	podHandler := handler.NewPodHandler(podSvc, middleware.NewPermissionGuard(permSvc), memberSvc, cfg.Server.CORSOrigins, cfg.Pod.ProdOperationsEnabled)
	podHandler.SetAuditRepo(auditRepo)

	// readiness 探针的数据库连通性检查：DB 不可达时返回 503 让负载均衡摘除流量
	sqlDB, sqlDBErr := db.DB()
	if sqlDBErr != nil {
		logger.L.Fatal("获取数据库连接池失败", zap.Error(sqlDBErr))
	}

	engine := router.New(cfg, router.Handlers{
		Auth:        authHandler,
		Application: handler.NewApplicationHandler(appSvc, memberSvc),
		User:        handler.NewUserHandler(userSvc, roleSvc),
		Environment: handler.NewEnvironmentHandler(envSvc),
		Deployment:  handler.NewDeploymentHandler(deploySvc, memberSvc),
		Webhook:     handler.NewWebhookHandler(deploySvc, cfg.ArgoCD.WebhookToken),
		Pipeline:    handler.NewPipelineHandler(pipelineSvc, memberSvc, cfg.GitHook.Secret, cfg.Jenkins.WebhookToken, cfg.OpenCallback.Token),
		Dashboard:   dashboard.NewHandler(dashboardSvc),
		Approval:    handler.NewApprovalHandler(approvalSvc, memberSvc),
		Setting:     handler.NewSettingHandler(settingSvc, ldapSvc, swrSvc),
		Role:        handler.NewRoleHandler(roleSvc),
		LDAP:        handler.NewLDAPHandler(ldapSvc),
		Artifact:    handler.NewArtifactHandler(artifactSvc),
		Credential:  handler.NewCredentialHandler(credentialSvc),
		Pod:         podHandler,
		Audit:       handler.NewAuditHandler(auditRepo),
		AuditRepo:   auditRepo,
		Permission:  permSvc,
		WSTickets:   wsTickets,
		TokenUser:   service.NewTokenValidator(userRepo),
		DBPing:      sqlDB.PingContext,
	}, jwtMgr)

	srv := &http.Server{
		Addr:              ":" + cfg.Server.Port,
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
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
			if err := http.ListenAndServe(pprofAddr, mux); err != nil {
				logger.L.Warn("pprof 服务退出", zap.Error(err))
			}
		}()
	}

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	logger.L.Info("正在关闭服务...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.L.Error("服务关闭异常", zap.Error(err))
	}
	// 后台任务排空（最多 5 秒）：轮询/派发/扫描被硬杀会丢失终态收敛与通知投递时机，
	// 先取消在途工作再等待其退出；超时后放弃（未完成部分由重启恢复逻辑兜底）
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
	pipelineSvc.DrainPollers(drainCtx)
	deploySvc.DrainPollers(drainCtx)
	outboxDispatcher.GracefulStop(drainCtx)
	close(approvalScannerStop)
	select {
	case <-approvalScannerDone:
	case <-drainCtx.Done():
		logger.L.Warn("等待审批超时扫描器退出超时", zap.Error(drainCtx.Err()))
	}
	close(envProberStop)
	select {
	case <-envProberDone:
	case <-drainCtx.Done():
		logger.L.Warn("等待环境健康探活退出超时", zap.Error(drainCtx.Err()))
	}
	close(retentionStop)
	select {
	case <-retentionDone:
	case <-drainCtx.Done():
		logger.L.Warn("等待保留策略清理退出超时", zap.Error(drainCtx.Err()))
	}
	drainCancel()
	logger.L.Info("服务已停止")
}
