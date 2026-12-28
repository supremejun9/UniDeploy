package service

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

const (
	snapshotCaptureBudget    = 4 * time.Second
	snapshotMaxResources     = 80
	snapshotMaxPods          = 20
	snapshotMaxEvents        = 40
	snapshotMaxLogPods       = 3
	snapshotLogTailLines     = 150
	snapshotPrevLogTailLines = 100
	snapshotMaxLogBytes      = 16 * 1024
)

// trimLogTailBytes 按字节上限保留日志尾部并确保 UTF-8 边界完整
func trimLogTailBytes(raw string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(raw) <= maxBytes {
		return raw, false
	}
	start := len(raw) - maxBytes
	for start < len(raw) && !utf8.RuneStart(raw[start]) {
		start++
	}
	// 尽量对齐到下一行行首，避免首行半截乱码
	if nl := strings.IndexByte(raw[start:], '\n'); nl >= 0 && start+nl+1 < len(raw) {
		start += nl + 1
	}
	return raw[start:], true
}

func isPodHealthyForSnapshot(p k8s.WorkloadPod) bool {
	if p.Status != "Running" && p.Status != "Succeeded" {
		return false
	}
	for _, c := range p.Containers {
		if !c.Ready && p.Status != "Succeeded" {
			return false
		}
		if c.State == "Waiting" || c.State == "Terminated" {
			return false
		}
	}
	return true
}

func sortPodsAnomalyFirst(pods []k8s.WorkloadPod) []k8s.WorkloadPod {
	out := make([]k8s.WorkloadPod, len(pods))
	copy(out, pods)
	sort.SliceStable(out, func(i, j int) bool {
		hi, hj := isPodHealthyForSnapshot(out[i]), isPodHealthyForSnapshot(out[j])
		if hi != hj {
			return !hi
		}
		if out[i].Restarts != out[j].Restarts {
			return out[i].Restarts > out[j].Restarts
		}
		ti, tj := time.Time{}, time.Time{}
		if out[i].StartTime != nil {
			ti = *out[i].StartTime
		}
		if out[j].StartTime != nil {
			tj = *out[j].StartTime
		}
		return ti.After(tj)
	})
	return out
}

func sortResourcesAnomalyFirst(nodes []argocd.ResourceNode) []argocd.ResourceNode {
	out := make([]argocd.ResourceNode, len(nodes))
	copy(out, nodes)
	rank := func(h string) int {
		switch h {
		case "Degraded", "Missing":
			return 0
		case "Progressing", "Suspended":
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return rank(out[i].Health) < rank(out[j].Health)
	})
	return out
}

// captureTerminalSnapshot 在部署收敛为 success/failed 瞬间抓取一次发布现场快照并不可变落库：
//   - ArgoCD 健康/同步状态、SyncRevision 与资源列表（优先复用已观测到的 liveApp，不额外发 /resource-tree 请求）
//   - K8s 本应用 Deployment 副本数、Pod/容器状态（异常/重启置顶）
//   - 本应用相关 K8s Events（Warning 置顶，最多 40 条）
//   - 最关键的最多 3 个 Pod 末尾 150 行主容器日志（存在重启时额外抓取崩溃前 --previous 日志）
//
// 仅对已确认应用（AppliedAt != nil）的部署采样，避免受理前/身份冲突拒绝时触碰集群或固化旧工作负载；
// 采集严格受 4 秒预算保护且永不阻断主状态收敛流程；集群不可达时静默降级。
func (s *DeploymentService) captureTerminalSnapshot(ctx context.Context, record *model.DeploymentRecord, finishedAt time.Time, liveApp map[string]any) {
	if record == nil || record.TerminalSnapshot != nil || record.AppliedAt == nil {
		return
	}
	if record.Status != model.DeploymentStatusSuccess && record.Status != model.DeploymentStatusFailed {
		return
	}
	app := record.Application
	if app == nil && s.apps != nil {
		app, _ = s.apps.FindByID(ctx, record.ApplicationID)
	}
	env := record.Environment
	if env == nil && s.envs != nil {
		env, _ = s.envs.FindByID(ctx, record.EnvironmentID)
	}
	if env == nil {
		return
	}
	hasKube := strings.TrimSpace(env.K8sKubeconfig) != "" && app != nil
	hasArgo := record.ArgoCDApplicationName != "" && strings.TrimSpace(env.ArgoCDURL) != "" && app != nil
	if !hasKube && !hasArgo {
		return
	}

	capCtx, cancel := context.WithTimeout(ctx, snapshotCaptureBudget)
	defer cancel()

	ns := record.Namespace
	if app != nil {
		ns = deploymentNamespace(record, app)
	}
	capturedAt := finishedAt.UTC()
	if capturedAt.IsZero() {
		capturedAt = time.Now().UTC()
	}

	snap := &model.DeploymentTerminalSnapshot{
		CapturedAt:  capturedAt,
		FinalStatus: record.Status,
		Namespace:   ns,
	}
	capturedAny := false

	// 1) ArgoCD 状态与托管资源快照（优先复用本轮观测到的 liveApp，避免重复回读与额外 /resource-tree 调用）
	if hasArgo {
		application := liveApp
		if application == nil {
			if binding, err := s.envBinding(capCtx, app, env.ID); err == nil {
				if target, err := deploymentObservationTarget(record, binding); err == nil {
					client := s.argo(env)
					if appObj, _, err := readDeploymentApplication(capCtx, client, record, target); err == nil {
						application = appObj
					} else {
						snap.CaptureErrors = append(snap.CaptureErrors, "ArgoCD 状态采集失败")
					}
				}
			}
		}
		if application != nil {
			live := argocd.StatusFromApplication(application)
			snap.ArgocdHealth = live.Health
			snap.ArgocdSync = live.Sync
			snap.SyncRevision = live.SyncRevision
			if live.Health != "" || live.Sync != "" {
				capturedAny = true
			}
			if resources := argocd.ResourcesFromApplication(application); len(resources) > 0 {
				sorted := sortResourcesAnomalyFirst(resources)
				if len(sorted) > snapshotMaxResources {
					sorted = sorted[:snapshotMaxResources]
				}
				snap.Resources = make([]model.DeploymentSnapshotResource, 0, len(sorted))
				for _, n := range sorted {
					snap.Resources = append(snap.Resources, model.DeploymentSnapshotResource{
						Group:     n.Group,
						Kind:      n.Kind,
						Namespace: n.Namespace,
						Name:      n.Name,
						Health:    n.Health,
					})
				}
				capturedAny = true
			}
		}
	}

	// 2) K8s 工作负载 Pod、Events 与容器末尾日志快照
	if hasKube && ns != "" && capCtx.Err() == nil {
		kubeconfig := []byte(env.K8sKubeconfig)
		binding, _ := s.envBinding(capCtx, app, env.ID)
		workloadName := recordEffectiveWorkloadName(record, binding, app.Name)
		ownedPods := make(map[string]struct{})
		var orderedPods []k8s.WorkloadPod

		if tree, err := k8s.WorkloadTree(capCtx, kubeconfig, ns); err == nil {
			for _, dep := range tree {
				if dep.Name != workloadName {
					continue
				}
				dRep, rRep, aRep := dep.Replicas, dep.Ready, dep.Available
				snap.DesiredReplicas = &dRep
				snap.ReadyReplicas = &rRep
				snap.AvailableReplicas = &aRep
				capturedAny = true

				orderedPods = sortPodsAnomalyFirst(dep.Pods)
				for _, p := range orderedPods {
					ownedPods[p.Name] = struct{}{}
				}
				limit := orderedPods
				if len(limit) > snapshotMaxPods {
					limit = limit[:snapshotMaxPods]
				}
				snap.Pods = make([]model.DeploymentSnapshotPod, 0, len(limit))
				for _, p := range limit {
					cs := make([]model.DeploymentSnapshotContainer, 0, len(p.Containers))
					for _, c := range p.Containers {
						cs = append(cs, model.DeploymentSnapshotContainer{
							Name:        c.Name,
							Image:       c.Image,
							Ready:       c.Ready,
							Restarts:    c.Restarts,
							State:       c.State,
							StateReason: c.StateReason,
						})
					}
					snap.Pods = append(snap.Pods, model.DeploymentSnapshotPod{
						Name:       p.Name,
						Status:     p.Status,
						Restarts:   p.Restarts,
						StartTime:  p.StartTime,
						Containers: cs,
					})
				}
				break
			}
		} else {
			snap.CaptureErrors = append(snap.CaptureErrors, "K8s Pod 状态采集失败")
		}

		// K8s Events（Warning 优先，最多 40 条）
		if capCtx.Err() == nil {
			if rawEvents, err := k8s.ListPodEvents(capCtx, kubeconfig, ns, ""); err == nil {
				filtered := make([]k8s.PodEvent, 0, len(rawEvents))
				for _, e := range rawEvents {
					if _, ok := ownedPods[e.ObjectName]; ok || e.ObjectName == workloadName {
						filtered = append(filtered, e)
					}
				}
				sort.SliceStable(filtered, func(i, j int) bool {
					wi, wj := filtered[i].Type == "Warning", filtered[j].Type == "Warning"
					if wi != wj {
						return wi
					}
					return filtered[i].LastSeen.After(filtered[j].LastSeen)
				})
				if len(filtered) > snapshotMaxEvents {
					filtered = filtered[:snapshotMaxEvents]
				}
				if len(filtered) > 0 {
					snap.Events = make([]model.DeploymentSnapshotEvent, 0, len(filtered))
					for _, e := range filtered {
						snap.Events = append(snap.Events, model.DeploymentSnapshotEvent{
							FirstSeen:  e.FirstSeen,
							LastSeen:   e.LastSeen,
							Type:       e.Type,
							Reason:     e.Reason,
							Message:    e.Message,
							Count:      e.Count,
							ObjectName: e.ObjectName,
						})
					}
					capturedAny = true
				}
			}
		}

		// 容器末尾日志（最多 3 个最关键 Pod，重启过额外采集 --previous）
		if capCtx.Err() == nil && len(orderedPods) > 0 {
			logPods := orderedPods
			if len(logPods) > snapshotMaxLogPods {
				logPods = logPods[:snapshotMaxLogPods]
			}
			for _, p := range logPods {
				if capCtx.Err() != nil {
					break
				}
				container := ""
				if len(p.Containers) > 0 {
					container = p.Containers[0].Name
				}
				if text, err := k8s.GetPodLog(capCtx, kubeconfig, ns, p.Name, container, snapshotLogTailLines, false); err == nil {
					trimmed, truncated := trimLogTailBytes(text, snapshotMaxLogBytes)
					snap.PodLogs = append(snap.PodLogs, model.DeploymentSnapshotPodLog{
						Pod:       p.Name,
						Container: container,
						Previous:  false,
						TailLines: snapshotLogTailLines,
						Truncated: truncated,
						Log:       trimmed,
					})
					capturedAny = true
				}
				if p.Restarts > 0 && capCtx.Err() == nil {
					if prevText, err := k8s.GetPodLog(capCtx, kubeconfig, ns, p.Name, container, snapshotPrevLogTailLines, true); err == nil && strings.TrimSpace(prevText) != "" {
						trimmed, truncated := trimLogTailBytes(prevText, snapshotMaxLogBytes)
						snap.PodLogs = append(snap.PodLogs, model.DeploymentSnapshotPodLog{
							Pod:       p.Name,
							Container: container,
							Previous:  true,
							TailLines: snapshotPrevLogTailLines,
							Truncated: truncated,
							Log:       trimmed,
						})
						capturedAny = true
					}
				}
			}
		}
	}

	if !capturedAny {
		return
	}
	if err := s.deploys.SaveTerminalSnapshot(ctx, record.ID, snap); err != nil {
		logger.WithCtx(ctx).Warn("保存部署终态快照失败", zap.String("deployment", record.ID), zap.Error(err))
		return
	}
	record.TerminalSnapshot = snap
}

// sanitizeSnapshotForUser 遵循生产环境 pods:logs 门禁：无权限时脱敏日志与事件内容，保留结构化资源与 Pod 状态
func (s *DeploymentService) sanitizeSnapshotForUser(
	ctx context.Context,
	env *model.Environment,
	user *middleware.CurrentUser,
	snap *model.DeploymentTerminalSnapshot,
) *model.DeploymentTerminalSnapshot {
	if snap == nil {
		return nil
	}
	if user == nil || env == nil || !env.IsProduction {
		return snap
	}
	if err := s.guardProdPodAccess(ctx, env, *user, "Pod 日志"); err == nil {
		return snap
	}
	redacted := *snap
	redacted.PodLogs = nil
	redacted.Events = nil
	redacted.LogsRestricted = true
	return &redacted
}
