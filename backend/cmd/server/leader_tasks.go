package main

// R08 多副本：leader-only 后台任务的集中装配。
//
// 仅 leader 执行的后台任务完整清单（非 leader 副本只服务 HTTP/WS，读接口无状态）：
//  1. RecoverActiveDeployments / RecoverActiveRuns —— 启动时在途部署/构建恢复
//     （DAG 重放 goroutine 绑定本任期 leader ctx：失主取消 → 引擎收敛 aborted
//     终态，新 leader 不再重放同一 run，排空时经 DrainReplays 等待退出）
//  2. approval.autoExpireScanner —— 审批超时扫描、孤儿审批单清理与
//     DAG 终态孤儿收敛（发现 39/44）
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
	"sync/atomic"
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
	cfg                       *config.Config
	deploySvc                 *service.DeploymentService
	pipelineSvc               *service.PipelineService
	approvalSvc               *service.ApprovalService
	outboxDispatcher          *service.OutboxDispatcher
	auditDispatcher           *service.AuditOutboxDispatcher
	driftWatcher              *service.DriftAttributionWatcher
	eventDispatcher           *eventbus.Dispatcher
	envSvc                    *service.EnvironmentService
	retentionSvc              *service.RetentionService
	ldapSvc                   *service.LDAPService
	appSvc                    *service.ApplicationService
	takeoverSvc               *service.TakeoverService
	releaseTrainSvc           *service.ReleaseTrainService
	credExpiryScanner         *service.CredentialExpiryScanner
	autoSleepScheduler        *service.EnvAutoSleepScheduler
	prepareGitOpsSnapshotSync func(ctx context.Context)
	// artifactUsage 制品用量统计入口（按后端分派：local 目录扫描 / s3 桶聚合；
	// nil 表示制品存储不可用，跳过用量导出）
	artifactUsage artifact.UsageReporter
	// staleDays 在途部署清理阈值（天，0=关闭）：平台设置可运行期热更新，
	// 扫描器每轮读取（原为 cfg 启动期快照）
	staleDays *atomic.Int32
}

// startLeaderTicker leader 周期任务统一注册（批次4 复核收敛：ticker 型任务的
// run closure + 单轮超时 + NewTicker + for/select 样板收敛为单实现）。
// initialDelay 后执行首轮（0=立即；等于 interval 复刻 NewTicker 首等到点语义），
// 此后每 interval 一轮。timeout>0 时单轮从 leader ctx 派生超时 runCtx，
// 失主后立即取消避免双主窗口继续推进；timeout=0 直接沿用 leader ctx。
func startLeaderTicker(ctx context.Context, name string, initialDelay, interval, timeout time.Duration, run func(ctx context.Context) error) <-chan struct{} {
	done := make(chan struct{})
	safego.Go(name, func() {
		defer close(done)
		exec := func() {
			runCtx := ctx
			if timeout > 0 {
				var cancel context.CancelFunc
				runCtx, cancel = context.WithTimeout(ctx, timeout)
				defer cancel()
			}
			if err := run(runCtx); err != nil {
				logger.L.Error("后台周期任务执行失败", zap.String("task", name), zap.Error(err))
			}
		}
		if initialDelay > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(initialDelay):
			}
		}
		exec()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				exec()
			}
		}
	})
	return done
}

// startLeaderTasks 启动全部 leader-only 后台任务（任务生命周期随 ctx 取消结束），
// 返回排空函数：取消任务并等待在途工作退出（受 drainCtx 超时约束）。
// 失去 leadership 后重新当选时须再次调用本函数（各任务从头启动）。
func startLeaderTasks(parent context.Context, d leaderTaskDeps) func(drainCtx context.Context) {
	ctx, cancel := context.WithCancel(parent)
	// 周期任务排空表：startLeaderTicker 返回的 done 由调用方按任务登记
	// （无排空语义或条件关闭的任务不登记）
	drainTasks := map[string]<-chan struct{}{}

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

	// 1.5 DAG 过期租约接管（A7）：owner 副本崩溃但本 leader 存活时，租约过期的
	// 在途 DAG run 仍会被周期扫描自动接管（启动恢复只覆盖进程重启场景）。
	// 已带取消请求的 stale 运行直接落 aborted（取消与接管互斥，见服务层注释）。
	// 扫描周期 30s ≈ 一个租约 TTL；生产值待双副本演练确认
	drainTasks["DAG过期接管"] = startLeaderTicker(ctx, "pipeline.dagTakeoverScanner", 30*time.Second, 30*time.Second, 30*time.Second, func(runCtx context.Context) error {
		taken, aborted, err := d.pipelineSvc.TakeOverStaleDAGRuns(runCtx, ctx)
		if err != nil {
			return err
		}
		if taken > 0 || aborted > 0 {
			logger.L.Info("DAG 过期租约扫描完成", zap.Int("taken", taken), zap.Int("aborted", aborted))
		}
		return nil
	})

	// 1.7 部署孤儿恢复扫描（发现 42）：启动恢复只覆盖「本进程重启」——follower
	// 执行中断等无重启的孤儿记录此前无人恢复，只能等 stale 清理（7 天）且期间
	// 占用 app+env 在途互斥（新部署全 409）。周期 60s、initialDelay 60s 错开
	// 启动恢复；扫描跳过本实例在执行/跟踪的记录（见 SweepOrphanedDeployments）
	drainTasks["部署孤儿恢复"] = startLeaderTicker(ctx, "deployment.recoveryScanner", 60*time.Second, 60*time.Second, 60*time.Second, func(runCtx context.Context) error {
		recovered, expired, err := d.deploySvc.SweepOrphanedDeployments(runCtx)
		if err != nil {
			return err
		}
		if recovered > 0 || expired > 0 {
			logger.L.Info("部署孤儿恢复扫描完成", zap.Int("recovered", recovered), zap.Int("expired", expired))
		}
		return nil
	})

	// 2. 审批超时扫描器：每 10 分钟将超时未审批的部署申请自动拒绝；
	// 同时清理无审批单的孤儿 pending_approval 记录（占用并发互斥索引）。
	// 首轮与 ticker 同周期（原 NewTicker 到点语义）；扫描的 DB 操作用独立
	// context（不随 ctx 取消），停止时等待其在途一轮完成。
	// 同轮收敛终态 DAG 的节点/审批单及已失效但尚未领取执行的部署。
	drainTasks["审批超时扫描器"] = startLeaderTicker(ctx, "approval.autoExpireScanner", 10*time.Minute, 10*time.Minute, 30*time.Second, func(runCtx context.Context) error {
		if _, err := d.approvalSvc.AutoExpire(runCtx); err != nil {
			logger.L.Error("审批超时扫描失败", zap.Error(err))
		}
		if expired, converged, err := d.pipelineSvc.SweepTerminalRunOrphans(runCtx); err != nil {
			logger.L.Error("DAG 终态孤儿收敛失败", zap.Error(err))
		} else if expired > 0 || converged > 0 {
			logger.L.Info("DAG 终态孤儿收敛完成",
				zap.Int64("approvals_expired", expired), zap.Int64("nodes_converged", converged))
		}
		if closed, err := d.deploySvc.CloseUnclaimedDAGDeployments(runCtx); err != nil {
			logger.L.Error("收敛失效的 DAG 部署失败", zap.Error(err))
		} else if closed > 0 {
			logger.L.Info("已收敛失效的 DAG 部署并释放并发占位", zap.Int64("closed", closed))
		}
		return nil
	})

	// 3. 通知发件箱派发器：审批类通知先落库后投递，带退避重试，进程重启不丢；
	// 派发链路注入 trace_id，单条通知再叠加 deployment_id（见 dispatch）
	safego.Go("outbox.dispatcher", func() {
		d.outboxDispatcher.Start(logger.WithTraceID(ctx, "outbox-dispatcher"))
	})

	// 3.2 审计发件箱派发器（生产就绪第 15 项）：请求内即时投递失败/进程崩溃
	// 遗留的 pending 审计事件由本派发器按退避补派；投递幂等（主键 ON CONFLICT）
	safego.Go("audit.outboxDispatcher", func() {
		d.auditDispatcher.Start(logger.WithTraceID(ctx, "audit-outbox-dispatcher"))
	})

	// 3.5 平台事件分发器（R27）：业务事务内落库的事件投递给订阅者
	// （通知转写/出站 Webhook/SSE），分发失败退避重试
	safego.Go("eventbus.dispatcher", func() {
		d.eventDispatcher.Start(logger.WithTraceID(ctx, "eventbus-dispatcher"))
	})

	// 4. 环境健康周期探活（每 5 分钟）：仪表盘环境健康卡片读取落库的连通状态，
	// 只靠手动 test-connection 时状态可能停留在几天前。启动立即探活一轮：
	// 进程重启后仪表盘尽快拿到新鲜数据，而非等满一个周期。探活的 DB/外部调用
	// 用独立 context（不随 ctx 取消），停止时等待在途一轮完成
	drainTasks["环境健康探活"] = startLeaderTicker(ctx, "environment.healthProber", 0, 5*time.Minute, 5*time.Minute, func(runCtx context.Context) error {
		if _, err := d.envSvc.ProbeAllEnvironments(runCtx); err != nil {
			logger.L.Warn("环境周期探活失败", zap.Error(err))
		}
		return nil
	})

	// 5. 数据保留策略（R07）：audit_logs（默认 180 天）/ outbox 终态（默认 30 天）/
	// 制品 TTL（默认关闭）/ platform_events 已终态事件（默认 30 天）/
	// 终态 pipeline_runs 含节点与审批单（默认 90 天）/ 终态部署记录含审批单（默认 180 天）。
	// 启动后随机抖动 0-30 分钟再执行首轮，之后每 24 小时一轮；
	// 分批幂等删除，重复执行安全（leader-only 后抖动仅是错峰价值）。
	// 单轮整体超时兜底（分批小事务，超时后剩余部分等下一轮）
	drainTasks["保留策略清理"] = startLeaderTicker(ctx, "retention.cleaner",
		time.Duration(rand.Int63n(int64(30*time.Minute))), 24*time.Hour, 10*time.Minute,
		func(runCtx context.Context) error {
			jobs := []struct {
				table string
				days  int
				fn    func(ctx context.Context, olderThan time.Duration) (int64, error)
			}{
				{"audit_logs", d.cfg.Retention.AuditDays, d.retentionSvc.CleanAuditLogs},
				{"notification_outbox", d.cfg.Retention.OutboxDays, d.retentionSvc.CleanOutbox},
				{"audit_outbox", d.cfg.Retention.OutboxDays, d.retentionSvc.CleanAuditOutbox},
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
			// 制品墓碑 GC（D2）：物理清理失败/历史遗留的软删对象对账回收；
			// 与 TTL 开关无关（手动删除/覆盖上传同样产生墓碑）
			gc, err := d.retentionSvc.GcArtifactTombstones(runCtx)
			if err != nil {
				logger.L.Error("制品墓碑 GC 失败", zap.Int64("gc", gc), zap.Error(err))
			} else if gc > 0 {
				logger.L.Info("制品墓碑 GC 完成", zap.Int64("gc", gc))
			}
			// 工作区对象补偿 GC（19e）：成功终态已即时回收，这里兜底进程崩溃/
			// 回收失败/失败重试窗口到期的遗留对象。删除幂等，单批 1000 条
			if days := d.cfg.Retention.WorkspaceDays; days > 0 {
				n, err := d.retentionSvc.CleanRunWorkspaces(runCtx, time.Duration(days)*24*time.Hour)
				if err != nil {
					logger.L.Error("工作区补偿 GC 失败", zap.Int64("deleted", n), zap.Error(err))
				} else if n > 0 {
					logger.L.Info("工作区补偿 GC 完成", zap.Int64("deleted", n))
				}
			}
			return nil
		})

	// 6. LDAP 定时同步（按配置周期，30s 粒度检查）：ctx 取消即退出（无在途排空语义）
	d.ldapSvc.StartSyncScheduler(ctx)

	// 7. 制品存储用量周期导出（R13，每 10 分钟全量统计；制品规模小，全量成本可接受）：
	// 统计按后端分派到 UsageReporter（local WalkDir / s3 ListObjects 聚合）。
	// 无单轮超时（沿用 leader ctx）、不登记排空表——与原实现一致
	if d.artifactUsage != nil {
		usage := d.artifactUsage
		startLeaderTicker(ctx, "artifact.storageMetrics", 0, 10*time.Minute, 0, func(runCtx context.Context) error {
			if total, err := usage.UsageBytes(runCtx); err == nil {
				metrics.SetArtifactStorageBytes(total)
			}
			return nil
		})
	}

	// 8. 应用部署配置快照刷新(每 5 分钟):展示层读库内快照,GitLab 抖动不影响
	// 列表/详情;编辑入口(template-values)仍实时读 GitLab。
	// 每轮同步前轻量探测配置仓分支 HEAD 变化，一旦外部 Git 有新提交立即刷新对应绑定应用快照与 external_git 记录
	drainTasks["配置快照刷新"] = startLeaderTicker(ctx, "application.configSnapshotSyncer", time.Minute, 5*time.Minute, 10*time.Minute, func(runCtx context.Context) error {
		if d.prepareGitOpsSnapshotSync != nil {
			d.prepareGitOpsSnapshotSync(runCtx)
		}
		d.appSvc.SyncDeploymentConfigSnapshots(runCtx)
		return nil
	})

	// 8.2 多服务组合发版单周期对账与 auto_advance 自动推进（每 15s）：
	// 同步 running 发版单子项状态，任一子项失败/驳回自动暂停发版单，当前波次全部成功且开启 auto_advance 时自动推进下一波次
	if d.releaseTrainSvc != nil {
		drainTasks["组合发版单对账"] = startLeaderTicker(ctx, "releaseTrain.reconciler", 15*time.Second, 15*time.Second, 30*time.Second, d.releaseTrainSvc.ReconcileRunningTrains)
	}

	// 8.4 基础设施凭证到期 7 天预警巡检（启动 30s 首轮，此后每 12h）：
	// 按每日幂等键 cred_expiry:<kind>:<id>:<YYYY-MM-DD> 投递发件箱，由企微/飞书/钉钉卡片提醒管理员每天一次
	if d.credExpiryScanner != nil {
		drainTasks["凭证到期巡检"] = startLeaderTicker(ctx, "credential.expiryScanner", 30*time.Second, 12*time.Hour, 2*time.Minute, func(runCtx context.Context) error {
			n, err := d.credExpiryScanner.ScanOnce(runCtx)
			if n > 0 {
				logger.L.Info("基础设施凭证到期预警通知已入箱", zap.Int("enqueued", n))
			}
			return err
		})
	}

	// 8.6 非生产 GitOps 环境定时自动休眠与唤醒调度器（FinOps，每 60s 巡检）：
	// 支持 HH:MM 简写与 5 段式 Cron，按环境配置自动执行夜间/周末休眠与工作日唤醒
	if d.autoSleepScheduler != nil {
		drainTasks["环境定时休眠调度"] = startLeaderTicker(ctx, "environment.autoSleepScheduler", 30*time.Second, time.Minute, 3*time.Minute, d.autoSleepScheduler.RunOnce)
	}

	// 9. 超期在途部署清理（每 1 小时）：超过平台设置「在途部署清理阈值」
	// （引导默认 DEPLOYMENT_STALE_THRESHOLD_DAYS=7 天，0=关闭）仍停留在
	// pending/running/approved 的记录强制收敛为 failed 并发终态通知
	// （deployment.failed → 通知转写 → outbox → 钉钉/飞书）。
	// 释放存量在途记录对 GitOpsImage 轮询匹配字段的依赖（第二步 C）——悬挂记录
	// 会永久占用 app+env 在途互斥索引。启动立即执行一轮（恢复逻辑先于本任务
	// 完成，7 天阈值远大于恢复收敛窗口，不会误杀刚被恢复跟踪的记录）。
	// 阈值每轮从运行时读取（热更新）；单轮超时兜底意外挂死（逐条 CAS+事件写，量级极小）
	drainTasks["在途部署清理"] = startLeaderTicker(ctx, "deployment.staleActiveCleaner", 0, time.Hour, 5*time.Minute, func(runCtx context.Context) error {
		days := int(d.staleDays.Load())
		if days <= 0 {
			return nil
		}
		threshold := time.Duration(days) * 24 * time.Hour
		n, err := d.deploySvc.FailStaleActiveDeployments(runCtx, threshold)
		if err != nil {
			logger.L.Error("超期在途部署清理失败", zap.Error(err))
			return nil
		}
		if n > 0 {
			logger.L.Warn("超期在途部署清理完成",
				zap.Int64("converged", n), zap.Duration("threshold", threshold))
		}
		return nil
	})

	// 已发送或无法证明未发送的同步只回查，不重发。
	drainTasks["接管同步恢复"] = startLeaderTicker(ctx, "takeover.staleSyncRecover", 0, 5*time.Minute, 30*time.Second, d.takeoverSvc.RecoverStaleItemSync)

	// 执行进程中断遗留的悬挂接管任务收敛 failed（未完结明细同步收敛，恢复重试入口）
	drainTasks["接管任务恢复"] = startLeaderTicker(ctx, "takeover.staleTaskRecover", 0, 5*time.Minute, 30*time.Second, d.takeoverSvc.RecoverStaleTasks)

	// 进程重启/故障后补偿收敛已超过观察截止时间仍停留在 watching 的部署观察窗
	drainTasks["部署观察窗收敛"] = startLeaderTicker(ctx, "deployment.postWatchRecover", 15*time.Second, time.Minute, 30*time.Second, d.deploySvc.RecoverExpiredPostWatches)

	// 高频轮询截止后保留五分钟宽限，再由对账确认发布终态。
	drainTasks["部署终态收敛"] = startLeaderTicker(ctx, "deployment.terminalReconciler", time.Minute, 10*time.Minute, 5*time.Minute, func(runCtx context.Context) error {
		n, err := d.deploySvc.ReconcileTimedOutDeployments(runCtx)
		if err != nil {
			logger.L.Error("部署终态收敛 reconciler 失败", zap.Error(err))
			return nil
		}
		if n > 0 {
			logger.L.Info("部署终态收敛 reconciler 完成", zap.Int64("converged", n))
		}
		return nil
	})

	// 漂移归因扫描（治理层 1，每 5 分钟）：对漂移应用做 managedFields 写入者归因，
	// 旁路写入按签名去重后入通知发件箱（由 outbox.dispatcher 投递 @应用负责人）；
	// 漂移列表复用 dashboard 60s 缓存，归因只读集群/ArgoCD
	drainTasks["漂移归因"] = startLeaderTicker(ctx, "dashboard.driftAttributionWatcher", 2*time.Minute, 5*time.Minute, 4*time.Minute, func(runCtx context.Context) error {
		n, err := d.driftWatcher.ScanOnce(runCtx)
		if n > 0 {
			logger.L.Warn("漂移旁路写入通知已入箱", zap.Int("enqueued", n))
		}
		return err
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
		d.auditDispatcher.GracefulStop(drainCtx)
		d.eventDispatcher.GracefulStop(drainCtx)
		for name, done := range drainTasks {
			select {
			case <-done:
			case <-drainCtx.Done():
				logger.L.Warn("等待后台任务退出超时", zap.String("task", name), zap.Error(drainCtx.Err()))
			}
		}
	}
}
