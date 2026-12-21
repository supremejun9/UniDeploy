package main

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"go.uber.org/zap"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/graceful"
	"github.com/unideploy/unideploy/internal/leader"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/database"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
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
		if err := database.RunMigrations(cfg); err != nil {
			logger.L.Fatal("SQL 迁移执行失败", zap.Error(err))
		}
	}

	rootCtx, rootCancel := context.WithCancel(context.Background())
	// SSE 排空上下文：关闭序列取消后 SSE 长连接立即退出，否则 Shutdown 会等满超时（E5 发现 27）
	sseCtx, sseCancel := context.WithCancel(context.Background())

	app := wireApplication(cfg, db, rootCtx, sseCtx)

	var taskMu sync.Mutex
	var drainLeaderTasks func(context.Context)
	startTasks := func(parent context.Context) {
		taskMu.Lock()
		drainLeaderTasks = startLeaderTasks(parent, app.leaderDeps)
		taskMu.Unlock()
	}
	stopTasks := func(drainCtx context.Context) {
		taskMu.Lock()
		drain := drainLeaderTasks
		drainLeaderTasks = nil
		taskMu.Unlock()
		if drain != nil {
			drain(drainCtx)
		}
	}

	// 选主与后台任务启动：在 DB 配置加载与全部依赖注入完成后再拉起
	if cfg.Leader.Namespace != "" && cfg.Leader.Mode != "off" {
		k8sClient, err := newKubernetesClient()
		if err != nil {
			logger.L.Fatal("构建 K8s 客户端失败（LEADER_ELECTION 需要）", zap.Error(err))
		}
		identity, identityErr := os.Hostname()
		if identityErr != nil || identity == "" {
			identity = "unideploy-backend-" + cfg.Server.Port
		}
		lock := leader.NewLeaseLock(k8sClient, cfg.Leader.Namespace, identity)
		if app.redisClient != nil {
			sseBridge := eventbus.NewRedisSSEBridge(app.sseHub, app.redisClient, identity)
			app.sseHub.SetPublisher(sseBridge.Publish)
			safego.Go("sse.redisBridge", func() { sseBridge.Start(rootCtx) })
		}
		state := &leader.State{}
		app.deploySvc.SetPollingGate(state.IsLeader)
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
		Handler:           app.engine,
		ReadHeaderTimeout: 10 * time.Second,
		ConnState:         connTracker.ConnState,
	}
	go func() {
		logger.L.Info("UniDeploy 后端启动", zap.String("addr", srv.Addr), zap.String("mode", cfg.Server.Mode))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.L.Fatal("HTTP 服务异常退出", zap.Error(err))
		}
	}()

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

	shuttingDown.Store(true)
	logger.L.Info("正在关闭服务...", zap.Bool("readiness_draining", true))

	rootCancel()
	sseCancel()
	if n := connTracker.CloseNew(); n > 0 {
		logger.L.Info("已断开尚未读到请求的新建连接", zap.Int("count", n))
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		newN, activeN, idleN := connTracker.Counts()
		logger.L.Warn("优雅关闭超时，强制断开剩余连接",
			zap.Int("new_conns", newN), zap.Int("active_conns", activeN), zap.Int("idle_conns", idleN), zap.Error(err))
		_ = srv.Close()
	}
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
	stopTasks(drainCtx)
	drainCancel()
	logger.L.Info("服务已停止")
}
