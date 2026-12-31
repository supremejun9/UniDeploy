package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"gorm.io/gorm"
	appsv1 "k8s.io/api/apps/v1"

	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/dashboard"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/k8s"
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
	"github.com/unideploy/unideploy/internal/webhook"
	"github.com/unideploy/unideploy/pkg/database"
	"github.com/unideploy/unideploy/pkg/jwtx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
)

// wiredApp 后端全部装配产物，交由 main 控制生命周期（选主 / HTTP 服务 / 优雅退出）
type wiredApp struct {
	engine      http.Handler
	leaderDeps  leaderTaskDeps
	deploySvc   *service.DeploymentService
	sseHub      *eventbus.SSEHub
	redisClient *redis.Client
}

// wireApplication 完成仓储、客户端、领域服务、DAG 引擎、运行时参数回填与 HTTP 路由装配。
func wireApplication(cfg *config.Config, db *gorm.DB, rootCtx, sseCtx context.Context) *wiredApp {
	userRepo := repository.NewUserRepository(db)
	appRepo := repository.NewApplicationRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	pipelineRepo := repository.NewPipelineRepository(db)
	eventRepo := repository.NewPlatformEventRepository(db)
	approvalRepo := repository.NewApprovalRepository(db)
	approvalRepo.SetEventSink(eventRepo)
	settingRepo := repository.NewSystemSettingRepository(db)
	roleRepo := repository.NewRoleRepository(db)
	artifactRepo := repository.NewArtifactRepository(db)
	credentialRepo := repository.NewRegistryCredentialRepository(db)
	buildConfigRepo := repository.NewApplicationBuildConfigRepository(db)
	gitopsBindingRepo := repository.NewApplicationGitOpsBindingRepository(db)
	outboxRepo := repository.NewOutboxRepository(db)
	auditRepo := repository.NewAuditRepository(db)
	auditOutboxRepo := repository.NewAuditOutboxRepository(db)
	memberRepo := repository.NewApplicationMemberRepository(db)
	projectGroupRepo := repository.NewProjectGroupRepository(db)
	appSecretRepo := repository.NewApplicationSecretRepository(db)
	releaseTrainRepo := repository.NewReleaseTrainRepository(db)

	jenkinsClient := jenkins.NewClient(cfg.Jenkins.URL, cfg.Jenkins.Username, cfg.Jenkins.APIToken)
	jwtMgr := jwtx.NewManager(cfg.JWT.Secret, cfg.JWT.Issuer, cfg.JWT.TTL)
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
	registry.SetAllowPrivateEndpoints(cfg.Registry.AllowPrivateEndpoints)
	if err := netguard.SetAllowlist(cfg.Security.OutboundWebhookAllowlist); err != nil {
		logger.L.Fatal("出站 Webhook allowlist 配置非法", zap.Error(err))
	}

	authSvc := service.NewAuthService(cfg, userRepo, jwtMgr)
	authSvc.SetRoleRepository(roleRepo)
	tokenSvc := service.NewTokenService(repository.NewAPITokenRepository(db), userRepo)
	tokenSvc.SetAudit(auditOutboxRepo)
	tokenSvc.SetRoleRepository(roleRepo)
	memberSvc := service.NewApplicationMemberService(memberRepo, appRepo, deployRepo, pipelineRepo, userRepo)
	memberSvc.SetProjectGroupRepository(projectGroupRepo)
	appSvc := service.NewApplicationService(appRepo, registryManager, credentialRepo, envRepo, deployRepo, memberRepo, service.DefaultArgoCDClientFactory)
	appSvc.SetBuildConfigRepo(buildConfigRepo)
	appSvc.SetGitOpsBindingRepo(gitopsBindingRepo)
	appSvc.SetProjectGroupRepository(projectGroupRepo)
	appSvc.SetAudits(auditRepo)
	envSvc := service.NewEnvironmentService(envRepo, deployRepo, appRepo, userRepo)
	appSvc.SetOnEnvCountsChanged(envSvc.InvalidateCountsCache)
	userSvc := service.NewUserService(userRepo, roleRepo)
	permSvc := service.NewPermissionService(roleRepo)
	appSvc.SetPermissionService(permSvc)
	projectGroupSvc := service.NewProjectGroupService(projectGroupRepo, userRepo, permSvc)
	roleSvc := service.NewRoleService(roleRepo)
	settingSvc := service.NewSettingService(settingRepo, dynamicNotifier, jenkinsClient)
	settingSvc.SetNotificationTester(func(ctx context.Context, cfg model.NotificationSettings, channel string) error {
		results := notification.SendTestNotification(ctx, cfg, channel)
		if len(results) == 0 {
			return fmt.Errorf("未配置可用的通知渠道 Webhook URL")
		}
		var failed []string
		for _, r := range results {
			if !r.OK {
				failed = append(failed, fmt.Sprintf("%s: %s", r.Channel, r.Error))
			}
		}
		if len(failed) > 0 {
			return fmt.Errorf("通知测试发送失败: %s", strings.Join(failed, "; "))
		}
		return nil
	})
	ldapSvc := service.NewLDAPService(settingRepo, userRepo)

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
	takeoverRepo := repository.NewTakeoverRepository(db)
	takeoverRepo.SetGitOpsBindingRepository(gitopsBindingRepo)
	deploySvc.SetPermissionService(permSvc)
	deploySvc.SetMemberService(memberSvc)
	deploySvc.SetCrossRegistrySyncer(func(ctx context.Context, req service.CrossRegistrySyncRequest) (*service.CrossRegistrySyncResult, error) {
		var srcCred, dstCred registry.CredentialParams
		if req.SourceCred != nil {
			srcCred = registry.CredentialParams{
				Type:        req.SourceCred.Type,
				Username:    req.SourceCred.Username,
				Secret:      req.SourceCred.Secret,
				RegistryURL: req.SourceCred.RegistryURL,
				Region:      req.SourceCred.Region,
				ProjectID:   req.SourceCred.ProjectID,
			}
		}
		if req.TargetCred != nil {
			dstCred = registry.CredentialParams{
				Type:        req.TargetCred.Type,
				Username:    req.TargetCred.Username,
				Secret:      req.TargetCred.Secret,
				RegistryURL: req.TargetCred.RegistryURL,
				Region:      req.TargetCred.Region,
				ProjectID:   req.TargetCred.ProjectID,
			}
		}
		res, err := registry.SyncImageAcrossRegistries(ctx, registry.SyncImageRequest{
			SourceRef:          req.SourceRef,
			TargetRef:          req.TargetRef,
			SourceCred:         srcCred,
			TargetCred:         dstCred,
			InsecureSkipVerify: req.InsecureSkipVerify,
		})
		if err != nil {
			return nil, err
		}
		return &service.CrossRegistrySyncResult{
			SourceDigest: res.SourceDigest,
			TargetDigest: res.TargetDigest,
			Copied:       res.Copied,
			Skipped:      res.Skipped,
		}, nil
	})
	deploySvc.SetProdOpsEnabled(cfg.Pod.ProdOperationsEnabled)
	deploySvc.SetMaxInflight(cfg.Deployment.MaxInflight)
	deploySvc.SetOutboxRepository(outboxRepo)
	deploySvc.SetApplyCanaryFn(func(ctx context.Context, kubeconfig []byte, canary *appsv1.Deployment) error {
		_, err := k8s.ApplyCanaryDeployment(ctx, kubeconfig, canary)
		return err
	})
	deploySvc.SetDeleteCanaryFn(k8s.DeleteCanaryDeployment)
	deploySvc.SetCollectPodHealthFn(func(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName string) ([]service.PodHealthCheckItem, error) {
		snaps, err := k8s.CollectWorkloadPodHealth(ctx, kubeconfig, namespace, workloadKind, workloadName)
		if err != nil {
			return nil, err
		}
		items := make([]service.PodHealthCheckItem, 0, len(snaps))
		for _, s := range snaps {
			lastTerm := ""
			if s.OOMKilled {
				lastTerm = "OOMKilled"
			}
			waiting := s.WaitingReason
			if s.CrashLoop && waiting == "" {
				waiting = "CrashLoopBackOff"
			}
			items = append(items, service.PodHealthCheckItem{
				PodName:        s.PodName,
				Restarts:       s.Restarts,
				WaitingReason:  waiting,
				LastTermReason: lastTerm,
			})
		}
		return items, nil
	})
	deploySvc.SetDiagnoseFailureFn(k8s.DiagnoseDeploymentFailure)
	appConfigSecretSvc := service.NewApplicationConfigSecretService(appSvc, appSecretRepo, appRepo, envRepo, gitopsBindingRepo)
	appConfigSecretSvc.SetTriggerCronJobFn(func(ctx context.Context, kubeconfig []byte, namespace, cronJobName, triggeredBy string) (string, error) {
		job, err := k8s.TriggerCronJobOnce(ctx, kubeconfig, namespace, cronJobName, triggeredBy)
		if err != nil {
			return "", err
		}
		return job.Name, nil
	})
	releaseTrainSvc := service.NewReleaseTrainService(releaseTrainRepo, envRepo, appRepo, deployRepo, deploySvc)

	jenkinsProvider := service.NewJenkinsProvider(jenkinsClient)
	pipelineSvc := service.NewPipelineService(appRepo, pipelineRepo, jenkinsProvider)
	jenkinsProvider.SetBuildResolver(pipelineSvc.BackfillBuildID)
	pipelineSvc.SetEvents(eventRepo)
	pipelineSvc.SetAudits(auditRepo)
	releaseTrainSvc.SetPipelineDeps(pipelineRepo, pipelineSvc)
	releaseTrainSvc.SetEvents(eventRepo)
	podSvc := service.NewPodService(appRepo, envRepo, cfg.Pod.ProdOperationsEnabled)
	podSvc.SetApplicationService(appSvc)
	credentialSvc := service.NewCredentialService(credentialRepo, appRepo)
	credentialSvc.SetBuildConfigRepo(buildConfigRepo)
	credentialSvc.SetGovernanceDeps(envRepo, gitopsBindingRepo, deploySvc.PushPullSecretForAppEnv)
	dashboardSvc := dashboard.NewService(db, envRepo)
	appSvc.SetOnDriftChanged(dashboardSvc.InvalidateDriftCache)
	deploySvc.SetOnDriftChanged(dashboardSvc.InvalidateDriftCache)
	approvalSvc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, cfg.Notify.ApprovalExpire)

	artifactStorage, artifactUsage := initArtifactStorage(cfg)
	artifactSvc := service.NewArtifactService(artifactRepo, appRepo, artifactStorage)
	artifactSvc.SetMemberGate(memberSvc)
	authSvc.SetLDAP(ldapSvc)

	redisClient := initRedisClient(cfg, rootCtx)

	retentionSvc := service.NewRetentionService(auditRepo, outboxRepo, artifactRepo, eventRepo, pipelineRepo, deployRepo, artifactStorage)
	retentionSvc.SetAuditOutbox(auditOutboxRepo)
	outboxDispatcher := service.NewOutboxDispatcher(outboxRepo, deployRepo, dynamicNotifier)
	outboxDispatcher.SetSendPostWatchAlertFn(func(ctx context.Context, payload map[string]any) error {
		strVal := func(k string) string {
			if v, ok := payload[k]; ok && v != nil {
				return strings.TrimSpace(fmt.Sprint(v))
			}
			return ""
		}
		msg := strVal("message")
		msgLower := strings.ToLower(msg)
		occurred := time.Now().UTC()
		if raw := strVal("detected_at"); raw != "" {
			if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
				occurred = parsed
			}
		}
		return dynamicNotifier.SendPostDeployWatchAlert(ctx, notification.PostDeployWatchNotice{
			DeploymentID: strVal("deployment_id"),
			AppName:      strVal("application_name"),
			EnvName:      strVal("environment_name"),
			Namespace:    strVal("namespace"),
			ImageTag:     strVal("image_tag"),
			Reason:       msg,
			OOMKilled:    strings.Contains(msgLower, "oomkilled"),
			CrashLoop:    strings.Contains(msgLower, "crashloop"),
			OccurredAt:   occurred,
		})
	})
	auditDispatcher := service.NewAuditOutboxDispatcher(auditOutboxRepo)
	driftAttributionWatcher := service.NewDriftAttributionWatcher(dashboardSvc.GetDriftSummary, appSvc, outboxRepo)

	sseHub := eventbus.NewSSEHub()
	eventDispatcher := eventbus.NewDispatcher(
		eventRepo,
		eventbus.NewNotificationBridge(outboxRepo),
		eventbus.NewWebhookSubscriber(settingRepo),
		sseHub,
		eventbus.NewDeploymentPollSubscriber(deploySvc),
	)

	gitOpsLocker := initGitOpsLocker(cfg, redisClient)
	appSvc.SetGitOpsLocker(gitOpsLocker)
	appSvc.SetMemberGate(memberSvc)

	gitlabRepoRepo := repository.NewGitLabRepoRepository(db)
	appSvc.SetGitLabRepositories(gitlabRepoRepo)
	pipelineSvc.SetGitLabRepos(gitlabRepoRepo)
	pipelineSvc.SetEnvironments(envRepo)

	nativeBuilderClient := native.NewClient(cfg.Build.Namespace)
	nativeClusterResolver := native.NewResolver(nativeBuilderClient, envRepo)
	nativeClusterResolver.SetDefaultBuildkitOptions(cfg.Build.BuildkitMode, cfg.Build.BuildkitDaemonAddr)
	buildCredentialRepo := repository.NewBuildCredentialRepository(db)
	buildTemplateRepo := repository.NewBuildTemplateRepository(db)
	cacheEnabled := cfg.Build.CacheEnabled
	nativeProvider := service.NewNativeProvider(
		nativeBuilderClient,
		appRepo,
		credentialRepo,
		gitlabRepoRepo,
		service.NativeProviderConfig{
			BuildkitImage:      cfg.Build.BuildkitImage,
			GitCloneImage:      cfg.Build.GitCloneImage,
			BuildkitdToml:      cfg.Build.BuildkitdToml,
			TimeoutMinutes:     cfg.Build.TimeoutMinutes,
			ResourceProfile:    cfg.Build.ResourceProfile,
			CacheEnabled:       &cacheEnabled,
			BuildkitMode:       cfg.Build.BuildkitMode,
			BuildkitDaemonAddr: cfg.Build.BuildkitDaemonAddr,
		},
	)
	nativeProvider.SetBuildCredentials(buildCredentialRepo)
	nativeProvider.SetBuildTemplates(buildTemplateRepo)
	nativeProvider.SetBuildConfigRepo(buildConfigRepo)
	nativeProvider.SetEnvironmentRepo(envRepo)
	nativeProvider.SetClusterResolver(nativeClusterResolver)
	pipelineSvc.SetBuildCredentials(buildCredentialRepo)
	pipelineSvc.RegisterProvider(nativeProvider)

	storeClient := initWorkspaceStore(cfg)
	reportStore := initSecurityReportStore(cfg)
	pipelineSvc.SetReportStore(reportStore)

	deployHostRepo := repository.NewDeployHostRepository(db)
	envSvc.SetDeployHosts(deployHostRepo)
	pipelineSvc.SetDeployHosts(deployHostRepo)
	appSvc.SetPipelines(pipelineRepo)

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
	sshDeployExec := executors.NewSSHDeployExecutor(nativeBuilderClient, cfg.Build.AlpineImage)
	sshDeployExec.SetDeployHosts(deployHostRepo)
	sshDeployExec.SetEnvironments(envRepo)
	sshDeployExec.SetRegistryLookup(func(ctx context.Context, appID, envID string) (*executors.RegistryAuthInfo, error) {
		regURL, user, pass, lerr := appSvc.LookupRegistryAuth(ctx, appID, envID)
		if lerr != nil || regURL == "" || user == "" || pass == "" {
			return nil, lerr
		}
		return &executors.RegistryAuthInfo{
			RegistryHost: regURL,
			Username:     user,
			Password:     pass,
		}, nil
	})
	dagEngine.RegisterExecutor(sshDeployExec)
	gitCloneExec := executors.NewGitCloneExecutor(nativeClusterResolver, pipelineRepo, nativeProvider, storeClient)
	gitCloneExec.SetApplications(appRepo)
	dagEngine.RegisterExecutor(gitCloneExec)
	if storeClient.Enabled() {
		dagEngine.SetWorkspaceReleaser(workspaceReleaser{store: storeClient})
		retentionSvc.SetWorkspaceStore(storeClient)
	}

	secExecDeps := executors.SecurityExecutorDeps{
		Resolver:       nativeClusterResolver,
		Runs:           pipelineRepo,
		Apps:           appRepo,
		BuildCreds:     buildCredentialRepo,
		Provider:       nativeProvider,
		Settings:       settingSvc,
		WorkspaceStore: storeClient,
		ReportStore:    reportStore,
	}
	initialMaxCodeQL := 2
	if secSaved, serr := settingSvc.LoadSecurityScannersSettings(context.Background()); serr == nil && secSaved != nil && secSaved.CodeQL.MaxConcurrentJobs > 0 {
		initialMaxCodeQL = secSaved.CodeQL.MaxConcurrentJobs
	}
	codeqlLimiter := executors.NewCodeQLConcurrencyLimiter(initialMaxCodeQL)
	if redisClient != nil {
		codeqlLimiter.SetRedis(redisClient)
	}
	settingSvc.SetSecurityScannersApply(func(ss model.SecurityScannersSettings) {
		codeqlLimiter.UpdateMax(ss.CodeQL.MaxConcurrentJobs)
	})
	dagEngine.RegisterExecutor(executors.NewJavaCompileExecutor(secExecDeps))
	dagEngine.RegisterExecutor(executors.NewMurphySecExecutor(secExecDeps))
	dagEngine.RegisterExecutor(executors.NewCodeQLExecutor(secExecDeps, codeqlLimiter))
	dagEngine.RegisterExecutor(executors.NewSonarQubeExecutor(secExecDeps))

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
	appSvc.SetConfigChangeSubmitter(deploySvc)
	appSvc.SetPullSecretRefresher(deploySvc.RefreshRegistryPullSecrets)
	takeoverSvc := service.NewTakeoverService(envRepo, gitlabRepoRepo, takeoverRepo)
	takeoverSvc.SetApplicationRepository(appRepo)
	takeoverSvc.SetGitOpsBindingRepository(gitopsBindingRepo)
	takeoverSvc.SetGitOpsLocker(gitOpsLocker)
	takeoverSvc.SetOnDriftChanged(dashboardSvc.InvalidateDriftCache)
	takeoverSvc.SetOnStatusChanged(deploySvc.InvalidateAppEnvStatus)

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

	bootstrapRuntimeSettingsAndSeeds(rootCtx, cfg, db, authSvc, settingSvc)

	authHandler := handler.NewAuthHandler(cfg, authSvc)
	authHandler.SetPermissionService(permSvc)
	wsTickets := middleware.TicketStore(middleware.NewMemoryTicketStore())
	if redisClient != nil {
		wsTickets = middleware.NewRedisTicketStore(redisClient, 60*time.Second)
	}
	authHandler.SetWSTickets(wsTickets)
	sessionStore := middleware.SessionStore(middleware.NewMemorySessionStore())
	if redisClient != nil {
		sessionStore = middleware.NewRedisSessionStore(redisClient)
	}
	authSvc.SetSessions(sessionStore)
	if redisClient != nil {
		authHandler.SetLoginLimiter(service.NewRedisLoginLimiter(redisClient, 5, 15*time.Minute, 15*time.Minute))
	}
	permGuard := middleware.NewPermissionGuard(permSvc)
	podHandler := handler.NewPodHandler(podSvc, permGuard, memberSvc, cfg.Server.CORSOrigins, cfg.Pod.ProdOperationsEnabled)
	podHandler.SetPermissionService(permSvc)
	podHandler.SetAuditRepo(auditRepo)

	gitlabRepoSvc := service.NewGitLabRepoService(gitlabRepoRepo, appRepo, gitopsBindingRepo)
	gitlabRepoSvc.SetGitOpsLocker(gitOpsLocker)
	gitlabRepoSvc.SetEnvironments(envRepo)
	buildCredentialSvc := service.NewBuildCredentialService(buildCredentialRepo, pipelineRepo)
	settingSvc.SetExpiringCredentialRepos(credentialRepo, gitlabRepoRepo, buildCredentialRepo, envRepo)
	credExpiryScanner := service.NewCredentialExpiryScanner(db, settingSvc)
	autoSleepScheduler := service.NewEnvAutoSleepScheduler(envRepo, gitopsBindingRepo, deployRepo, appSvc)
	baseImageRepo := repository.NewBaseImageRepository(db)
	baseImageSvc := service.NewBaseImageService(baseImageRepo)
	buildTemplateSvc := service.NewBuildTemplateService(buildTemplateRepo)
	deployHostSvc := service.NewDeployHostService(deployHostRepo, envRepo)
	hostDockerSvc := service.NewHostDockerService(appRepo, envRepo, deployHostRepo, pipelineRepo)
	hostDockerSvc.SetProdOperationsEnabled(cfg.Pod.ProdOperationsEnabled)
	pipelineTemplateRepo := repository.NewPipelineTemplateRepository(db)
	pipelineTemplateSvc := service.NewPipelineTemplateService(
		pipelineTemplateRepo,
		pipelineRepo,
		pipelineSvc,
		appRepo,
		envRepo,
		deployHostRepo,
	)
	if err := pipelineTemplateSvc.SeedBuiltin(context.Background()); err != nil {
		logger.L.Warn("初始化内置 DAG 流水线模板失败", zap.Error(err))
	}
	appSvc.SetBuildTemplateRepository(buildTemplateRepo)
	appSvc.SetTakeoverRepository(takeoverRepo)
	appSvc.SetPlatformEvents(eventRepo)

	sqlDB, sqlDBErr := db.DB()
	if sqlDBErr != nil {
		logger.L.Fatal("获取数据库连接池失败", zap.Error(sqlDBErr))
	}

	sseHandler := handler.NewSSEHandler(sseHub, memberSvc, handler.NewPlatformEventReplayer(eventRepo))
	sseHandler.SetDrainContext(sseCtx)

	tokenValidator := service.NewTokenValidator(userRepo)
	tokenValidator.SetRoleRepository(roleRepo)

	userHandler := handler.NewUserHandler(userSvc, roleSvc)
	userHandler.SetPermissionService(permSvc)

	webhookHandler := handler.NewWebhookHandler(deploySvc, cfg.ArgoCD.WebhookToken)
	webhookHandler.SetGitWebhookSecret(cfg.GitHook.Secret)
	webhookHandler.SetPipelineService(pipelineSvc)
	webhookHandler.SetGitOpsRepoMatcher(buildGitOpsRepoMatcher(gitlabRepoRepo, gitopsBindingRepo))
	webhookHandler.SetOnGitOpsPushEvent(buildGitOpsPushInvalidator(db, gitopsBindingRepo))
	webhookHandler.SetOnGitOpsRepoPush(func(ctx context.Context) {
		appSvc.SyncDeploymentConfigSnapshots(ctx)
		dashboardSvc.InvalidateDriftCache("")
	})
	pipelineHandler.SetOnGitWebhookEvent(webhookHandler.MaybeTriggerGitOpsSync)
	prepareGitOpsSnapshotSync := buildResponsiveGitOpsHeadChecker(db, gitlabRepoRepo, gitopsBindingRepo, envRepo, dashboardSvc.InvalidateDriftCache)

	engine := router.New(cfg, router.Handlers{
		Auth:             authHandler,
		Application:      handler.NewApplicationHandler(appSvc, memberSvc),
		User:             userHandler,
		Environment:      handler.NewEnvironmentHandler(envSvc),
		Deployment:       handler.NewDeploymentHandler(deploySvc, memberSvc),
		Webhook:          webhookHandler,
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
		DeployHost:       handler.NewDeployHostHandler(deployHostSvc),
		PipelineTemplate: handler.NewPipelineTemplateHandler(pipelineTemplateSvc, memberSvc),
		HostDocker:       handler.NewHostDockerHandler(hostDockerSvc, memberSvc, permGuard),
		ProjectGroup:     handler.NewProjectGroupHandler(projectGroupSvc, permSvc),
		AppConfigSecret:  handler.NewApplicationConfigSecretHandler(appConfigSecretSvc, appSvc, memberSvc),
		ReleaseTrain:     handler.NewReleaseTrainHandler(releaseTrainSvc),
		AuditRecorder:    auditOutboxRepo,
		Permission:       permSvc,
		WSTickets:        wsTickets,
		Sessions:         sessionStore,
		TokenUser:        tokenValidator,
		TokenAuth:        tokenSvc,
		DBPing:           router.DrainAwarePing(sqlDB.PingContext, &shuttingDown),
	}, jwtMgr)

	return &wiredApp{
		engine: engine,
		leaderDeps: leaderTaskDeps{
			cfg:                       cfg,
			deploySvc:                 deploySvc,
			pipelineSvc:               pipelineSvc,
			approvalSvc:               approvalSvc,
			outboxDispatcher:          outboxDispatcher,
			auditDispatcher:           auditDispatcher,
			driftWatcher:              driftAttributionWatcher,
			eventDispatcher:           eventDispatcher,
			envSvc:                    envSvc,
			retentionSvc:              retentionSvc,
			ldapSvc:                   ldapSvc,
			appSvc:                    appSvc,
			takeoverSvc:               takeoverSvc,
			releaseTrainSvc:           releaseTrainSvc,
			credExpiryScanner:         credExpiryScanner,
			autoSleepScheduler:        autoSleepScheduler,
			prepareGitOpsSnapshotSync: prepareGitOpsSnapshotSync,
			artifactUsage:             artifactUsage,
			staleDays:                 &staleDays,
		},
		deploySvc:   deploySvc,
		sseHub:      sseHub,
		redisClient: redisClient,
	}
}

func initArtifactStorage(cfg *config.Config) (artifact.Storage, artifact.UsageReporter) {
	var artifactS3Opts artifact.S3Options
	if strings.EqualFold(strings.TrimSpace(cfg.Artifact.StorageBackend), "s3") {
		artifactS3Opts = artifact.S3Options{
			Endpoint:       cfg.S3.Endpoint,
			AccessKey:      cfg.S3.AccessKey,
			SecretKey:      cfg.S3.SecretKey,
			Bucket:         cfg.S3.BucketArtifacts,
			Secure:         cfg.S3.Secure,
			Region:         cfg.S3.Region,
			BucketLookup:   cfg.S3.BucketLookup,
			SkipMakeBucket: cfg.S3.SkipMakeBucket,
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
	var artifactUsage artifact.UsageReporter
	if artifactStorage != nil {
		if reporter, ok := artifactStorage.(artifact.UsageReporter); ok {
			artifactUsage = reporter
		}
	}
	return artifactStorage, artifactUsage
}

func initRedisClient(cfg *config.Config, rootCtx context.Context) *redis.Client {
	var redisClient *redis.Client
	if cfg.Redis.Addr != "" {
		redisOpts := &redis.Options{
			Addr:         cfg.Redis.Addr,
			Username:     cfg.Redis.Username,
			Password:     cfg.Redis.Password,
			DB:           cfg.Redis.DB,
			DialTimeout:  2 * time.Second,
			ReadTimeout:  2 * time.Second,
			WriteTimeout: 2 * time.Second,
			MaxRetries:   2,
		}
		if cfg.Redis.TLSEnabled {
			redisOpts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		candidate := redis.NewClient(redisOpts)
		pingCtx, pingCancel := context.WithTimeout(context.Background(), 3*time.Second)
		pingErr := candidate.Ping(pingCtx).Err()
		pingCancel()
		if pingErr != nil {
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
	return redisClient
}

func initGitOpsLocker(cfg *config.Config, redisClient *redis.Client) gitops.Locker {
	lockTTL := cfg.GitOps.LockTTL
	if lockTTL <= 0 {
		logger.L.Warn("GITOPS_LOCK_TIMEOUT 配置非法（<=0），回退默认 30s")
		lockTTL = gitops.DefaultTTL
	}
	locker := gitops.NewLocker(redisClient, lockTTL, gitops.DefaultWaitTimeout)
	if redisClient == nil {
		logger.L.Warn("REDIS_ADDR 未配置，GitOps 并发锁降级为进程内 Mutex（仅单副本部署安全；多副本部署必须启用 Redis）")
	}
	return locker
}

func initWorkspaceStore(cfg *config.Config) *storage.Client {
	storeClient, err := storage.New(storage.Config{
		Endpoint:        cfg.S3.Endpoint,
		PresignEndpoint: cfg.S3.PresignEndpoint,
		AccessKey:       cfg.S3.AccessKey,
		SecretKey:       cfg.S3.SecretKey,
		Bucket:          cfg.S3.BucketWorkspace,
		Secure:          cfg.S3.Secure,
		Region:          cfg.S3.Region,
		BucketLookup:    cfg.S3.BucketLookup,
		SkipMakeBucket:  cfg.S3.SkipMakeBucket,
	})
	if err != nil {
		logger.L.Warn("对象存储初始化失败，git_clone 节点不可用", zap.Error(err))
		storeClient = &storage.Client{}
	}
	if storeClient.Enabled() {
		ctx := context.Background()
		if err := storeClient.EnsureBucket(ctx); err != nil {
			logger.L.Warn("工作区桶不可用（git_clone 执行时将失败）", zap.String("bucket", storeClient.Bucket()), zap.Error(err))
		} else if err := storeClient.EnsureWorkspaceLifecycle(ctx, 3); err != nil {
			logger.L.Warn("配置工作区桶生命周期失败（由后台补偿 GC 兜底）", zap.String("bucket", storeClient.Bucket()), zap.Error(err))
		}
	}
	return storeClient
}

func initSecurityReportStore(cfg *config.Config) *storage.Client {
	reportStore, err := storage.New(storage.Config{
		Endpoint:        cfg.S3.Endpoint,
		PresignEndpoint: cfg.S3.PresignEndpoint,
		AccessKey:       cfg.S3.AccessKey,
		SecretKey:       cfg.S3.SecretKey,
		Bucket:          cfg.S3.BucketArtifacts,
		Secure:          cfg.S3.Secure,
		Region:          cfg.S3.Region,
		BucketLookup:    cfg.S3.BucketLookup,
		SkipMakeBucket:  cfg.S3.SkipMakeBucket,
	})
	if err != nil {
		logger.L.Warn("安全报告持久化对象存储初始化失败，CodeQL SARIF 归档不可用", zap.Error(err))
		return &storage.Client{}
	}
	if reportStore.Enabled() {
		if err := reportStore.EnsureBucket(context.Background()); err != nil {
			logger.L.Warn("安全报告制品桶不可用（SARIF 报告归档将失败）", zap.String("bucket", reportStore.Bucket()), zap.Error(err))
		}
	}
	return reportStore
}

func bootstrapRuntimeSettingsAndSeeds(rootCtx context.Context, cfg *config.Config, db *gorm.DB, authSvc *service.AuthService, settingSvc *service.SettingService) {
	ctx := context.Background()
	if err := settingSvc.LoadNotificationSettingsOnStartup(ctx); err != nil {
		logger.L.Warn("加载通知配置失败，使用环境变量配置", zap.Error(err))
	}
	if err := settingSvc.LoadJenkinsSettingsOnStartup(ctx); err != nil {
		logger.L.Warn("加载 Jenkins 配置失败，使用环境变量配置", zap.Error(err))
	}
	if err := settingSvc.LoadPlatformSettingsOnStartup(ctx); err != nil {
		logger.L.Warn("加载平台运行参数失败，使用环境变量配置", zap.Error(err))
	}
	if rootCtx == nil {
		rootCtx = context.Background()
	}
	safego.Go("settings.platformRefresh", func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-rootCtx.Done():
				return
			case <-ticker.C:
				settingSvc.RefreshPlatformSettings(rootCtx)
			}
		}
	})
	safego.Go("settings.notifyJenkinsRefresh", func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-rootCtx.Done():
				return
			case <-ticker.C:
				settingSvc.RefreshNotificationSettings(rootCtx)
				settingSvc.RefreshJenkinsSettings(rootCtx)
			}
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
	if err := database.SeedSystemRoles(db); err != nil {
		logger.L.Warn("内置角色初始化失败", zap.Error(err))
	}
	if err := database.SeedBuildTemplates(db); err != nil {
		logger.L.Warn("内置构建模板初始化失败", zap.Error(err))
	}
}

// workspaceReleaser 工作区对象回收适配（19e）：引擎只依赖 pipeline.WorkspaceReleaser
type workspaceReleaser struct {
	store *storage.Client
}

func (r workspaceReleaser) ReleaseWorkspace(ctx context.Context, runID uuid.UUID) error {
	return r.store.DeletePrefix(ctx, pipeline.WorkspaceRunPrefix(runID))
}

// buildGitOpsRepoMatcher 构造 GitOps 配置仓 URL 匹配器（命中 purpose=template 配置仓或活跃应用绑定仓）。
func buildGitOpsRepoMatcher(
	gitlabRepos *repository.GitLabRepoRepository,
	gitopsBindings *repository.ApplicationGitOpsBindingRepository,
) func(ctx context.Context, repoURLs []string) bool {
	return func(ctx context.Context, repoURLs []string) bool {
		pushed := make(map[string]struct{}, len(repoURLs))
		for _, u := range repoURLs {
			if norm := service.NormalizeGitURL(u); norm != "" {
				pushed[norm] = struct{}{}
			}
		}
		if len(pushed) == 0 {
			return false
		}
		if gitlabRepos != nil {
			if repos, err := gitlabRepos.List(ctx, model.GitLabRepoPurposeTemplate); err == nil {
				for i := range repos {
					if _, ok := pushed[service.NormalizeGitURL(repos[i].URL)]; ok {
						return true
					}
				}
			}
		}
		if gitopsBindings != nil {
			if urls, err := gitopsBindings.ListRepoURLs(ctx); err == nil {
				for _, u := range urls {
					if _, ok := pushed[service.NormalizeGitURL(u)]; ok {
						return true
					}
				}
			}
		}
		return false
	}
}

// buildGitOpsPushInvalidator 在配置仓收到 Webhook push 后将受影响应用的 deployment_config_synced_at 置空，
// 使 SyncDeploymentConfigSnapshots 不受 24h 新鲜度窗口限制立即对账并写入 external_git 变更记录。
func buildGitOpsPushInvalidator(
	db *gorm.DB,
	gitopsBindings *repository.ApplicationGitOpsBindingRepository,
) func(ctx context.Context, event *webhook.GitPushEvent) {
	return func(ctx context.Context, event *webhook.GitPushEvent) {
		if db == nil || event == nil {
			return
		}
		appNames := make([]string, 0)
		seenNames := make(map[string]struct{})
		for _, raw := range event.ChangedFiles {
			clean := strings.Trim(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/")
			clean = strings.TrimPrefix(clean, "./")
			parts := strings.Split(clean, "/")
			if len(parts) >= 4 && parts[0] == "envs" && parts[1] != "" && parts[2] != "" {
				if _, ok := seenNames[parts[2]]; !ok {
					seenNames[parts[2]] = struct{}{}
					appNames = append(appNames, parts[2])
				}
			}
		}
		if len(appNames) > 0 {
			_ = db.WithContext(ctx).
				Model(&model.Application{}).
				Where("name IN ?", appNames).
				Update("deployment_config_synced_at", nil).Error
			return
		}

		// 若 payload 未携带文件清单，则按推送仓库 URL 失效所有绑定至该配置仓的应用快照新鲜度
		if gitopsBindings == nil {
			return
		}
		pushed := make(map[string]struct{}, len(event.RepoURLs))
		for _, u := range event.RepoURLs {
			if norm := service.NormalizeGitURL(u); norm != "" {
				pushed[norm] = struct{}{}
			}
		}
		bindings, err := gitopsBindings.ListAllActive(ctx)
		if err != nil || len(bindings) == 0 {
			return
		}
		appIDs := make([]string, 0)
		seenIDs := make(map[string]struct{})
		for i := range bindings {
			normRepo := service.NormalizeGitURL(bindings[i].RepoURL)
			if len(pushed) > 0 && normRepo != "" {
				if _, ok := pushed[normRepo]; !ok {
					continue
				}
			}
			if _, dup := seenIDs[bindings[i].ApplicationID]; !dup {
				seenIDs[bindings[i].ApplicationID] = struct{}{}
				appIDs = append(appIDs, bindings[i].ApplicationID)
			}
		}
		if len(appIDs) > 0 {
			_ = db.WithContext(ctx).
				Model(&model.Application{}).
				Where("id IN ?", appIDs).
				Update("deployment_config_synced_at", nil).Error
		}
	}
}

// buildResponsiveGitOpsHeadChecker 供 leader 5 分钟周期任务在调用 SyncDeploymentConfigSnapshots 前快速探测
// GitOps 配置仓分支最新 HEAD SHA：仅当分支 HEAD 较上轮发生变化（或首次启动对账）时，将对应绑定应用的快照时间戳失效，
// 在零额外日常负载下将无 Webhook 场景的外部 Git 感知延迟从 24h 缩短到 5 分钟以内。
func buildResponsiveGitOpsHeadChecker(
	db *gorm.DB,
	gitlabRepos *repository.GitLabRepoRepository,
	gitopsBindings *repository.ApplicationGitOpsBindingRepository,
	envs *repository.EnvironmentRepository,
	onDriftChanged func(string),
) func(ctx context.Context) {
	var (
		mu       sync.Mutex
		lastHead = make(map[string]string)
	)
	return func(ctx context.Context) {
		if db == nil || gitlabRepos == nil || gitopsBindings == nil {
			return
		}
		bindings, err := gitopsBindings.ListAllActive(ctx)
		if err != nil || len(bindings) == 0 {
			return
		}
		repos, err := gitlabRepos.List(ctx, model.GitLabRepoPurposeTemplate)
		if err != nil || len(repos) == 0 {
			return
		}
		repoByID := make(map[string]model.GitLabRepo, len(repos))
		repoByNormURL := make(map[string]model.GitLabRepo, len(repos))
		for i := range repos {
			repoByID[repos[i].ID] = repos[i]
			if norm := service.NormalizeGitURL(repos[i].URL); norm != "" {
				repoByNormURL[norm] = repos[i]
			}
		}
		envByID := make(map[string]model.Environment)
		if envs != nil {
			if envRows, eerr := envs.List(ctx, repository.EnvironmentListFilter{}); eerr == nil {
				for i := range envRows {
					envByID[envRows[i].ID] = envRows[i]
				}
			}
		}

		type repoTarget struct {
			repo    model.GitLabRepo
			repoURL string
			branch  string
			appIDs  map[string]struct{}
		}
		targets := make(map[string]*repoTarget)
		for i := range bindings {
			b := &bindings[i]
			repoURL := strings.TrimSpace(b.RepoURL)
			branch := strings.TrimSpace(b.Revision)
			var matchedRepo *model.GitLabRepo
			if repoURL != "" {
				if r, ok := repoByNormURL[service.NormalizeGitURL(repoURL)]; ok {
					rc := r
					matchedRepo = &rc
				}
			}
			if env, ok := envByID[b.EnvironmentID]; ok {
				if matchedRepo == nil && strings.TrimSpace(env.GitOpsRepoID) != "" {
					if r, rok := repoByID[strings.TrimSpace(env.GitOpsRepoID)]; rok {
						rc := r
						matchedRepo = &rc
						if repoURL == "" {
							repoURL = r.URL
						}
					}
				}
				if branch == "" {
					branch = strings.TrimSpace(env.GitOpsBranch)
				}
			}
			if matchedRepo == nil || repoURL == "" {
				continue
			}
			if branch == "" {
				branch = "main"
			}
			key := service.NormalizeGitURL(repoURL) + "@" + branch
			tgt, ok := targets[key]
			if !ok {
				tgt = &repoTarget{
					repo:    *matchedRepo,
					repoURL: repoURL,
					branch:  branch,
					appIDs:  make(map[string]struct{}),
				}
				targets[key] = tgt
			}
			tgt.appIDs[b.ApplicationID] = struct{}{}
		}

		changedAppIDs := make(map[string]struct{})
		for key, tgt := range targets {
			project, perr := gitlab.ParseProjectID(tgt.repoURL)
			if perr != nil || project == "" {
				continue
			}
			client := gitlab.NewClient(tgt.repo.URL, tgt.repo.Token, gitlab.WithTimeout(5*time.Second), gitlab.WithRetries(1))
			br, berr := client.GetBranch(ctx, project, tgt.branch)
			if berr != nil || br == nil || strings.TrimSpace(br.Commit.ID) == "" {
				continue
			}
			headSHA := strings.TrimSpace(br.Commit.ID)
			mu.Lock()
			prevSHA := lastHead[key]
			lastHead[key] = headSHA
			mu.Unlock()

			if prevSHA != headSHA {
				for appID := range tgt.appIDs {
					changedAppIDs[appID] = struct{}{}
				}
			}
		}

		if len(changedAppIDs) > 0 {
			ids := make([]string, 0, len(changedAppIDs))
			for id := range changedAppIDs {
				ids = append(ids, id)
			}
			_ = db.WithContext(ctx).
				Model(&model.Application{}).
				Where("id IN ?", ids).
				Update("deployment_config_synced_at", nil).Error
			if onDriftChanged != nil {
				onDriftChanged("")
			}
		}
	}
}
