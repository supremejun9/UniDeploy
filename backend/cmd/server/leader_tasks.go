package main

// R08 多副本：leader-only 后台任务的集中装配。
//
// 仅 leader 执行的后台任务完整清单（非 leader 副本只服务 HTTP/WS，读接口无状态）：
//  1. RecoverActiveDeployments / RecoverActiveRuns —— 启动时在途部署/构建恢复
//     （DAG 重放 goroutine 绑定本任期 leader ctx：失主取消 → 引擎收敛 aborted
//     终态，新 leader 不再重放同一 run，排空时经 DrainReplays 等待退出）
//  2. approval.autoExpireScanner —— 审批超时扫描与孤儿审批单清理
//  3. outbox.dispatcher —— 通知发件箱派发（领取为 SKIP LOCKED，本就多副本安全，
//     收敛到 leader 执行是为减少重复投递尝试）
//  4. environment.healthProber —— 环境周期探活
//  5. retention.cleaner —— 审计/发件箱/制品保留策略清理
//  6. ldap.syncScheduler —— LDAP 定时同步
//  7. artifact.storageMetrics —— 制品磁盘用量周期导出
//  8. application.configSnapshotSyncer —— 应用部署配置快照周期刷新
//  9. deployment.staleActiveCleaner —— 超期在途部署记录强制收敛 failed（第二步 C）
//  10. takeover.staleSyncRecover —— 中断/超时的接管同步明细周期恢复
//      （原挂在任务列表读接口上，读路径隐式写收敛为 leader 单点周期任务）
//
// 部署/构建状态轮询（poller）本身不做分布式，仍由 leader 单点轮询：
// 副本扩容是为 HTTP/WS 可用性，不是为水平扩展轮询吞吐（取舍见任务包 08 禁区）。

import (
	"context"
	"math/rand"
	"time"

	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
	clientset "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// newKubernetesClient 选主用 K8s 客户端：Pod 内走 ServiceAccount（InCluster），
// Pod 外（本地调试/迁移期）回退 KUBECONFIG 或默认 kubeconfig 路径
func newKubernetesClient() (clientset.Interface, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		cfg, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			clientcmd.NewDefaultClientConfigLoadingRules(),
			&clientcmd.ConfigOverrides{}).ClientConfig()
		if err != nil {
			return nil, err
		}
	}
	return clientset.NewForConfig(cfg)
}

// leaderTaskDeps leader-only 任务的依赖集中注入（main.go 装配后传入）
type leaderTaskDeps struct {
	cfg              *config.Config
	deploySvc        *service.DeploymentService
	pipelineSvc      *service.PipelineService
	approvalSvc      *service.ApprovalService
	outboxDispatcher *service.OutboxDispatcher
	eventDispatcher  *eventbus.Dispatcher
	envSvc           *service.EnvironmentService
	retentionSvc     *service.RetentionService
	ldapSvc          *service.LDAPService
	appSvc           *service.ApplicationService
	takeoverSvc      *service.TakeoverService
	// artifactUsage 制品用量统计入口（按后端分派：local 目录扫描 / s3 桶聚合；
	// nil 表示制品存储不可用，跳过用量导出）
	artifactUsage artifact.UsageReporter
}

// startLeaderTasks 启动全部 leader-only 后台任务（任务生命周期随 ctx 取消结束），
// 返回排空函数：取消任务并等待在途工作退出（受 drainCtx 超时约束）。
// 失去 leadership 后重新当选时须再次调用本函数（各任务从头启动）。
func startLeaderTasks(parent context.Context, d leaderTaskDeps) func(drainCtx context.Context) {
	ctx, cancel := context.WithCancel(parent)

	// 1. 启动恢复：轮询 goroutine 存活于进程内存，leader 切换即丢失；
	// 不恢复则 pending/running 的部署/构建记录永久悬挂（滚动更新场景必现）。
	// 同步执行：单实例形态保持「恢复完成才起 HTTP」的原行为；
	// 选主形态在 OnStartedLeading 的独立 goroutine 内执行，不阻塞选主循环
	// 恢复扫描用 30s 超时 ctx；重放 goroutine 用本任期 leader ctx：
	// 失主取消后引擎把在跑 run 收敛 aborted 终态，新 leader 不再重放同一 run
	recCtx, recCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if recovered, expired, err := d.deploySvc.RecoverActiveDeployments(recCtx); err != nil {
		logger.L.Warn("恢复在途部署失败", zap.Error(err))
	} else if recovered > 0 || expired > 0 {
		logger.L.Info("在途部署恢复完成", zap.Int("recovered", recovered), zap.Int("expired", expired))
	}
	if recovered, expired, err := d.pipelineSvc.RecoverActiveRuns(recCtx, ctx); err != nil {
		logger.L.Warn("恢复在途构建失败", zap.Error(err))
	} else if recovered > 0 || expired > 0 {
		logger.L.Info("在途构建恢复完成", zap.Int("recovered", recovered), zap.Int("expired", expired))
	}
	recCancel()

	// 2. 审批超时扫描器：每 10 分钟将超时未审批的部署申请自动拒绝；
	// 同时清理无审批单的孤儿 pending_approval 记录（占用并发互斥索引）。
	// 扫描的 DB 操作用独立 context（不随 ctx 取消），停止时等待其在途一轮完成
	scannerDone := make(chan struct{})
	safego.Go("approval.autoExpireScanner", func() {
		defer close(scannerDone)
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				scanCtx, scanCancel := context.WithTimeout(context.Background(), 30*time.Second)
				if _, err := d.approvalSvc.AutoExpire(scanCtx); err != nil {
					logger.L.Error("审批超时扫描失败", zap.Error(err))
				}
				scanCancel()
			}
		}
	})

	// 3. 通知发件箱派发器：审批类通知先落库后投递，带退避重试，进程重启不丢；
	// 派发链路注入 trace_id，单条通知再叠加 deployment_id（见 dispatch）
	safego.Go("outbox.dispatcher", func() {
		d.outboxDispatcher.Start(logger.WithTraceID(ctx, "outbox-dispatcher"))
	})

	// 3.5 平台事件分发器（R27）：业务事务内落库的事件投递给订阅者
	// （通知转写/出站 Webhook/SSE），分发失败退避重试
	safego.Go("eventbus.dispatcher", func() {
		d.eventDispatcher.Start(logger.WithTraceID(ctx, "eventbus-dispatcher"))
	})

	// 4. 环境健康周期探活（每 5 分钟）：仪表盘环境健康卡片读取落库的连通状态，
	// 只靠手动 test-connection 时状态可能停留在几天前。
	// 探活的 DB/外部调用用独立 context（不随 ctx 取消），停止时等待在途一轮完成
	proberDone := make(chan struct{})
	safego.Go("environment.healthProber", func() {
		defer close(proberDone)
		probe := func() {
			// 整轮超时兜底意外挂死（单环境自身还有 45s 探测超时）
			probeCtx, probeCancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer probeCancel()
			if _, err := d.envSvc.ProbeAllEnvironments(probeCtx); err != nil {
				logger.L.Warn("环境周期探活失败", zap.Error(err))
			}
		}
		// 启动立即探活一轮：进程重启后仪表盘尽快拿到新鲜数据，而非等满一个周期
		probe()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				probe()
			}
		}
	})

	// 5. 数据保留策略（R07）：audit_logs（默认 180 天）/ outbox 终态（默认 30 天）/
	// 制品 TTL（默认关闭）/ platform_events 已终态事件（默认 30 天）/
	// 终态 pipeline_runs 含节点与审批单（默认 90 天）/ 终态部署记录含审批单（默认 180 天）。
	// 启动后随机抖动 0-30 分钟再执行首轮，之后每 24 小时一轮；
	// 分批幂等删除，重复执行安全（leader-only 后抖动仅是错峰价值）
	retentionDone := make(chan struct{})
	safego.Go("retention.cleaner", func() {
		defer close(retentionDone)
		jitter := time.Duration(rand.Int63n(int64(30 * time.Minute)))
		select {
		case <-ctx.Done():
			return
		case <-time.After(jitter):
		}
		run := func() {
			// 单轮整体超时兜底（分批小事务，超时后剩余部分等下一轮）
			runCtx, runCancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer runCancel()
			jobs := []struct {
				table string
				days  int
				fn    func(ctx context.Context, olderThan time.Duration) (int64, error)
			}{
				{"audit_logs", d.cfg.Retention.AuditDays, d.retentionSvc.CleanAuditLogs},
				{"notification_outbox", d.cfg.Retention.OutboxDays, d.retentionSvc.CleanOutbox},
				{"artifacts", d.cfg.Retention.ArtifactDays, d.retentionSvc.CleanArtifacts},
				{"platform_events", d.cfg.Retention.PlatformEventDays, d.retentionSvc.CleanPlatformEvents},
				{"pipeline_runs", d.cfg.Retention.RunDays, d.retentionSvc.CleanPipelineRuns},
				{"deployment_records", d.cfg.Retention.DeploymentDays, d.retentionSvc.CleanDeploymentRecords},
			}
			for _, j := range jobs {
				if j.days <= 0 {
					continue // 0=关闭该表清理
				}
				n, err := j.fn(runCtx, time.Duration(j.days)*24*time.Hour)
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
			case <-ctx.Done():
				return
			case <-ticker.C:
				run()
			}
		}
	})

	// 6. LDAP 定时同步（按配置周期，30s 粒度检查）：ctx 取消即退出（无在途排空语义）
	d.ldapSvc.StartSyncScheduler(ctx)

	// 7. 制品存储用量周期导出（R13，每 10 分钟全量统计；制品规模小，全量成本可接受）：
	// 统计按后端分派到 UsageReporter（local WalkDir / s3 ListObjects 聚合）
	if d.artifactUsage != nil {
		usage := d.artifactUsage
		safego.Go("artifact.storageMetrics", func() {
			scan := func() {
				if total, err := usage.UsageBytes(ctx); err == nil {
					metrics.SetArtifactStorageBytes(total)
				}
			}
			scan()
			ticker := time.NewTicker(10 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					scan()
				}
			}
		})
	}

	// 8. 应用部署配置快照刷新(每 5 分钟):展示层读库内快照,GitLab 抖动不影响
	// 列表/详情;编辑入口(template-values)仍实时读 GitLab。
	// 启动延迟 1 分钟错开启动高峰;快照缺失时 API 读取路径已有同步兜底
	configSyncDone := make(chan struct{})
	safego.Go("application.configSnapshotSyncer", func() {
		defer close(configSyncDone)
		runSync := func() {
			syncCtx, syncCancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer syncCancel()
			d.appSvc.SyncDeploymentConfigSnapshots(syncCtx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		runSync()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runSync()
			}
		}
	})

	// 9. 超期在途部署清理（每 1 小时）：超过 DEPLOYMENT_STALE_THRESHOLD_DAYS
	// （默认 7 天，0=关闭）仍停留在 pending/running/approved 的记录强制收敛为
	// failed 并发终态通知（deployment.failed → 通知转写 → outbox → 钉钉/飞书）。
	// 释放存量在途记录对 GitOpsImage 轮询匹配字段的依赖（第二步 C）——悬挂记录
	// 会永久占用 app+env 在途互斥索引。启动立即执行一轮（恢复逻辑先于本任务
	// 完成，7 天阈值远大于恢复收敛窗口，不会误杀刚被恢复跟踪的记录）
	staleCleanDone := make(chan struct{})
	safego.Go("deployment.staleActiveCleaner", func() {
		defer close(staleCleanDone)
		staleDays := d.cfg.Deployment.StaleActiveDays
		if staleDays <= 0 {
			return // 0=关闭清理
		}
		threshold := time.Duration(staleDays) * 24 * time.Hour
		run := func() {
			// 单轮超时兜底意外挂死（逐条 CAS+事件写，量级极小）
			runCtx, runCancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer runCancel()
			n, err := d.deploySvc.FailStaleActiveDeployments(runCtx, threshold)
			if err != nil {
				logger.L.Error("超期在途部署清理失败", zap.Error(err))
				return
			}
			if n > 0 {
				logger.L.Warn("超期在途部署清理完成",
					zap.Int64("converged", n), zap.Duration("threshold", threshold))
			}
		}
		run()
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				run()
			}
		}
	})

	// 10. 接管 stale 同步明细周期恢复（每 5 分钟）：sync_status=syncing 且
	// 超过 10 分钟未更新的明细收敛为 failed（sync 进程自带 6 分钟 deadline，
	// 超窗即进程已中断），使其回到可重试态。原挂在 takeover 读接口
	// （ListTasks/GetTask）上——读路径隐式写在多副本下非 leader 副本也会
	// 触发写，现收敛为 leader 单点周期任务；无 stale 行时 UPDATE 空转成本可忽略
	staleSyncDone := make(chan struct{})
	safego.Go("takeover.staleSyncRecover", func() {
		defer close(staleSyncDone)
		run := func() {
			// 单轮超时兜底意外挂死（单条批量 UPDATE，量级极小）
			runCtx, runCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer runCancel()
			if err := d.takeoverSvc.RecoverStaleItemSync(runCtx); err != nil {
				logger.L.Error("接管 stale 同步明细恢复失败", zap.Error(err))
			}
		}
		// 启动立即恢复一轮：滚动更新后尽快把上次任期中断的 syncing 明细收敛
		run()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				run()
			}
		}
	})

	// 排空：取消全部任务并等待在途工作退出（超时放弃，未完成部分由 leader 切换后恢复兜底）
	return func(drainCtx context.Context) {
		cancel()
		// 轮询/发件箱/事件分发在途 goroutine 排空：硬杀会丢失终态收敛与投递时机；
		// DAG 恢复重放随 leader ctx 取消收敛 aborted，此处等待其退出
		d.deploySvc.DrainPollers(drainCtx)
		d.pipelineSvc.DrainPollers(drainCtx)
		d.pipelineSvc.DrainReplays(drainCtx)
		d.outboxDispatcher.GracefulStop(drainCtx)
		d.eventDispatcher.GracefulStop(drainCtx)
		for name, done := range map[string]chan struct{}{
			"审批超时扫描器": scannerDone,
			"环境健康探活":  proberDone,
			"保留策略清理":  retentionDone,
			"配置快照刷新":  configSyncDone,
			"在途部署清理":  staleCleanDone,
			"接管同步恢复":  staleSyncDone,
		} {
			select {
			case <-done:
			case <-drainCtx.Done():
				logger.L.Warn("等待后台任务退出超时", zap.String("task", name), zap.Error(drainCtx.Err()))
			}
		}
	}
}
