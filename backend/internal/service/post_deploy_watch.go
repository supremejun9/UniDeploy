package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

const (
	defaultPostWatchDuration = 5 * time.Minute
	defaultPostWatchInterval = 30 * time.Second
)

// PodHealthCheckItem 上线后稳定观察窗单 Pod 健康采样项（与 Track C1 解耦）。
type PodHealthCheckItem struct {
	PodName        string `json:"pod_name"`
	Phase          string `json:"phase"`
	Ready          bool   `json:"ready"`
	Restarts       int32  `json:"restarts"`
	WaitingReason  string `json:"waiting_reason,omitempty"`
	LastTermReason string `json:"last_term_reason,omitempty"`
}

// SetCollectPodHealthFn 注入上线后稳定观察窗 Pod 健康采集钩子（Phase 3.3 装配 Track C1）。
func (s *DeploymentService) SetCollectPodHealthFn(fn func(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName string) ([]PodHealthCheckItem, error)) {
	s.CollectPodHealthFn = fn
}

// SetOutboxRepository 装配通知发件箱仓储（供上线后 5 分钟稳定观察窗异常告警入队）。
func (s *DeploymentService) SetOutboxRepository(r *repository.OutboxRepository) {
	s.postWatchOutbox = r
}

// SetPostWatchDuration 配置上线后稳定观察窗总时长（默认 5 分钟；单测可设为短时长快速验证）。
func (s *DeploymentService) SetPostWatchDuration(d time.Duration) {
	if d > 0 {
		s.postWatchDuration = d
	}
}

// SetPostWatchInterval 配置上线后稳定观察窗轮询间隔（默认 30 秒；单测可设为短间隔快速验证）。
func (s *DeploymentService) SetPostWatchInterval(d time.Duration) {
	if d > 0 {
		s.postWatchInterval = d
	}
}

func (s *DeploymentService) effectivePostWatchDuration() time.Duration {
	if s.postWatchDuration > 0 {
		return s.postWatchDuration
	}
	return defaultPostWatchDuration
}

func (s *DeploymentService) effectivePostWatchInterval() time.Duration {
	if s.postWatchInterval > 0 {
		return s.postWatchInterval
	}
	return defaultPostWatchInterval
}

// startPostDeployWatch 在 GitOps 部署收敛为 success 后异步启动 5 分钟稳定观察窗（非阻塞，绝不延迟 success 或 DAG 节点）：
//   - 立即落库 post_watch_status = "watching" 与 post_watch_until = finishedAt + window；
//   - 后台按间隔检测 Pod 重启增量与 OOMKilled / CrashLoopBackOff；
//   - 命中异常即置为 "alerted" 并幂等写入 1 条 post_deploy_watch 告警 outbox；
//   - 观察窗平稳度过则置为 "healthy"。
func (s *DeploymentService) startPostDeployWatch(ctx context.Context, record *model.DeploymentRecord, finishedAt time.Time) {
	if record == nil || record.Status != model.DeploymentStatusSuccess {
		return
	}
	if record.ChangeType == model.DeploymentChangeTypeCanary {
		return
	}
	if record.PostWatchStatus != "" {
		return
	}
	if !s.pollingAllowed() {
		return
	}

	env := record.Environment
	if env == nil && s.envs != nil {
		env, _ = s.envs.FindByID(ctx, record.EnvironmentID)
	}
	if env == nil || env.IsHost() {
		return
	}
	if s.CollectPodHealthFn == nil && strings.TrimSpace(env.K8sKubeconfig) == "" {
		return
	}

	app := record.Application
	if app == nil && s.apps != nil {
		app, _ = s.apps.FindByID(ctx, record.ApplicationID)
	}
	if app == nil {
		return
	}

	binding, _ := s.envBinding(ctx, app, env.ID)
	ns := deploymentNamespace(record, app)
	if ns == "" {
		return
	}
	workloadKind := model.WorkloadKindDeployment
	if binding != nil && strings.TrimSpace(binding.WorkloadKind) != "" {
		workloadKind = binding.WorkloadKind
	} else if record.Target != nil && strings.TrimSpace(record.Target.WorkloadKind) != "" {
		workloadKind = record.Target.WorkloadKind
	}
	// CronJob 仅按定时触发，无需上线后常驻 Pod 稳定观察
	if workloadKind == model.WorkloadKindCronJob {
		return
	}
	workloadName := recordEffectiveWorkloadName(record, binding, app.Name)

	baseTime := finishedAt
	if baseTime.IsZero() {
		baseTime = time.Now().UTC()
	}
	window := s.effectivePostWatchDuration()
	until := baseTime.Add(window)

	if err := s.deploys.UpdatePostWatch(ctx, record.ID, model.PostWatchStatusWatching, &until, ""); err != nil {
		logger.L.Warn("写入上线后稳定观察窗初始状态失败", zap.String("deployment", record.ID), zap.Error(err))
		return
	}
	record.PostWatchStatus = model.PostWatchStatusWatching
	record.PostWatchUntil = &until

	recCopy := *record
	appName := app.Name
	envName := env.Name
	kubeconfig := []byte(env.K8sKubeconfig)
	interval := s.effectivePostWatchInterval()
	if interval > window {
		interval = window
	}
	if interval <= 0 {
		interval = 10 * time.Millisecond
	}

	safego.Go("deployment.postWatch", func() {
		s.runPostDeployWatch(&recCopy, appName, envName, kubeconfig, ns, workloadKind, workloadName, until, interval)
	})
}

// RecoverExpiredPostWatches 进程重启/多副本故障补偿：扫描已超过 post_watch_until 仍停留在 watching 的记录，
// 执行一次 Pod 终检后收敛为 healthy 或 alerted，避免后端滚动重启导致观察窗永久卡死在「观察中」。
func (s *DeploymentService) RecoverExpiredPostWatches(ctx context.Context) error {
	if s.deploys == nil {
		return nil
	}
	records, err := s.deploys.FindExpiredPostWatches(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	collect := s.CollectPodHealthFn
	if collect == nil {
		collect = defaultCollectPodHealth
	}
	for i := range records {
		rec := &records[i]
		var env *model.Environment
		if s.envs != nil {
			env, _ = s.envs.FindByID(ctx, rec.EnvironmentID)
		}
		var app *model.Application
		if s.apps != nil {
			app, _ = s.apps.FindByID(ctx, rec.ApplicationID)
		}
		if env != nil && app != nil && !env.IsHost() && (s.CollectPodHealthFn != nil || strings.TrimSpace(env.K8sKubeconfig) != "") {
			binding, _ := s.envBinding(ctx, app, env.ID)
			ns := deploymentNamespace(rec, app)
			workloadKind := model.WorkloadKindDeployment
			if binding != nil && strings.TrimSpace(binding.WorkloadKind) != "" {
				workloadKind = binding.WorkloadKind
			} else if rec.Target != nil && strings.TrimSpace(rec.Target.WorkloadKind) != "" {
				workloadKind = rec.Target.WorkloadKind
			}
			workloadName := recordEffectiveWorkloadName(rec, binding, app.Name)
			if ns != "" && workloadKind != model.WorkloadKindCronJob {
				if alerted, msg := s.checkPostWatchOnce(collect, []byte(env.K8sKubeconfig), ns, workloadKind, workloadName, nil); alerted {
					s.markPostWatchAlerted(rec, app.Name, env.Name, ns, msg)
					continue
				}
			}
		}
		if uerr := s.deploys.UpdatePostWatch(ctx, rec.ID, model.PostWatchStatusHealthy, nil, "观察窗内无异常重启或 OOM"); uerr != nil {
			logger.L.Warn("补偿收敛上线后观察窗状态失败", zap.String("deployment", rec.ID), zap.Error(uerr))
		}
	}
	return nil
}

func (s *DeploymentService) runPostDeployWatch(
	record *model.DeploymentRecord,
	appName, envName string,
	kubeconfig []byte,
	namespace, workloadKind, workloadName string,
	until time.Time,
	interval time.Duration,
) {
	collect := s.CollectPodHealthFn
	if collect == nil {
		collect = defaultCollectPodHealth
	}

	// 1) 采集基线重启次数
	baseCtx, baseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	baselineItems, baseErr := collect(baseCtx, kubeconfig, namespace, workloadKind, workloadName)
	baseCancel()
	baseline := make(map[string]int32, len(baselineItems))
	if baseErr == nil {
		for _, item := range baselineItems {
			baseline[item.PodName] = item.Restarts
		}
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		remaining := time.Until(until)
		if remaining <= 0 {
			// 最后做一次终检
			if alerted, msg := s.checkPostWatchOnce(collect, kubeconfig, namespace, workloadKind, workloadName, baseline); alerted {
				s.markPostWatchAlerted(record, appName, envName, namespace, msg)
				return
			}
			dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := s.deploys.UpdatePostWatch(dbCtx, record.ID, model.PostWatchStatusHealthy, nil, "观察窗内无异常重启或 OOM"); err != nil {
				logger.L.Warn("更新上线后观察窗健康状态失败", zap.String("deployment", record.ID), zap.Error(err))
			}
			cancel()
			return
		}

		select {
		case <-ticker.C:
			if alerted, msg := s.checkPostWatchOnce(collect, kubeconfig, namespace, workloadKind, workloadName, baseline); alerted {
				s.markPostWatchAlerted(record, appName, envName, namespace, msg)
				return
			}
		case <-time.After(remaining):
			if alerted, msg := s.checkPostWatchOnce(collect, kubeconfig, namespace, workloadKind, workloadName, baseline); alerted {
				s.markPostWatchAlerted(record, appName, envName, namespace, msg)
				return
			}
			dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := s.deploys.UpdatePostWatch(dbCtx, record.ID, model.PostWatchStatusHealthy, nil, "观察窗内无异常重启或 OOM"); err != nil {
				logger.L.Warn("更新上线后观察窗健康状态失败", zap.String("deployment", record.ID), zap.Error(err))
			}
			cancel()
			return
		}
	}
}

func (s *DeploymentService) checkPostWatchOnce(
	collect func(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName string) ([]PodHealthCheckItem, error),
	kubeconfig []byte,
	namespace, workloadKind, workloadName string,
	baseline map[string]int32,
) (bool, string) {
	checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	items, err := collect(checkCtx, kubeconfig, namespace, workloadKind, workloadName)
	cancel()
	if err != nil {
		return false, ""
	}
	return detectPodHealthAnomaly(baseline, items)
}

func (s *DeploymentService) markPostWatchAlerted(record *model.DeploymentRecord, appName, envName, namespace, msg string) {
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.deploys.UpdatePostWatch(dbCtx, record.ID, model.PostWatchStatusAlerted, nil, msg); err != nil {
		logger.L.Warn("更新上线后观察窗告警状态失败", zap.String("deployment", record.ID), zap.Error(err))
	}
	if s.postWatchOutbox != nil {
		payload := model.JSONValue{
			"deployment_id":    record.ID,
			"application_id":   record.ApplicationID,
			"application_name": appName,
			"environment_id":   record.EnvironmentID,
			"environment_name": envName,
			"namespace":        namespace,
			"image_tag":        record.ImageTag,
			"operator":         record.Operator,
			"message":          msg,
			"detected_at":      time.Now().UTC().Format(time.RFC3339),
		}
		if _, err := s.postWatchOutbox.EnqueuePostDeployWatchOnce(dbCtx, record.ID, payload); err != nil {
			logger.L.Warn("上线后观察窗告警入队失败", zap.String("deployment", record.ID), zap.Error(err))
		}
	}
}

// detectPodHealthAnomaly 检测采样期内是否出现 OOMKilled、CrashLoopBackOff 或容器重启次数增加。
func detectPodHealthAnomaly(baseline map[string]int32, current []PodHealthCheckItem) (bool, string) {
	for _, item := range current {
		waitLower := strings.ToLower(strings.TrimSpace(item.WaitingReason))
		termLower := strings.ToLower(strings.TrimSpace(item.LastTermReason))
		if strings.Contains(waitLower, "oomkilled") || strings.Contains(termLower, "oomkilled") {
			return true, fmt.Sprintf("上线后观察窗检测到异常：Pod %s 发生 OOMKilled（当前重启 %d 次）", item.PodName, item.Restarts)
		}
		if strings.Contains(waitLower, "crashloopbackoff") || strings.Contains(termLower, "crashloopbackoff") {
			return true, fmt.Sprintf("上线后观察窗检测到异常：Pod %s 进入 CrashLoopBackOff（当前重启 %d 次）", item.PodName, item.Restarts)
		}
		baseRestarts, existed := baseline[item.PodName]
		if existed && item.Restarts > baseRestarts {
			return true, fmt.Sprintf("上线后观察窗检测到异常：Pod %s 重启次数增加（%d -> %d）", item.PodName, baseRestarts, item.Restarts)
		}
		if !existed && item.Restarts > 0 {
			return true, fmt.Sprintf("上线后观察窗检测到异常：新建 Pod %s 发生容器重启（%d 次）", item.PodName, item.Restarts)
		}
	}
	return false, ""
}

func defaultCollectPodHealth(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName string) ([]PodHealthCheckItem, error) {
	snaps, err := k8s.CollectWorkloadPodHealth(ctx, kubeconfig, namespace, workloadKind, workloadName)
	if err != nil {
		return nil, err
	}
	order := make([]string, 0, len(snaps))
	byPod := make(map[string]*PodHealthCheckItem, len(snaps))
	for _, s := range snaps {
		item, exists := byPod[s.PodName]
		if !exists {
			item = &PodHealthCheckItem{
				PodName: s.PodName,
				Ready:   true,
			}
			byPod[s.PodName] = item
			order = append(order, s.PodName)
		}
		item.Restarts += s.Restarts
		if s.CrashLoop || s.WaitingReason != "" {
			item.Ready = false
			if s.CrashLoop {
				item.WaitingReason = "CrashLoopBackOff"
			} else if item.WaitingReason == "" {
				item.WaitingReason = s.WaitingReason
			}
		}
		if s.OOMKilled {
			item.LastTermReason = "OOMKilled"
		}
	}
	out := make([]PodHealthCheckItem, 0, len(order))
	for _, name := range order {
		out = append(out, *byPod[name])
	}
	return out, nil
}
