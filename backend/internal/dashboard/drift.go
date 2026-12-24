// drift.go ArgoCD 配置漂移检测（R29）：聚合全部环境的 OutOfSync 应用列表，
// 外部调用复用 dashboard 的 60s 进程级缓存 + singleflight；顺带导出
// unideploy_argocd_drift_apps gauge 供 Prometheus 告警（ArgoCDDriftDetected：>0 持续 30m）。
package dashboard

import (
	"context"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// driftSnapshot 单环境 ArgoCD 应用列表的缓存载荷：只缓存外部调用原始结果，
// destination 归属过滤在每次请求按当前环境组（共享 ArgoCD 归属消歧）计算；
// ok=false 表示 ArgoCD 列表拉取失败（同样写缓存，60s 内不重试打爆故障环境）
type driftSnapshot struct {
	apps      []argocd.ApplicationSummary
	ok        bool
	fetchedAt time.Time
}

type DriftItem struct {
	Application string    `json:"application"`
	Environment string    `json:"environment"`
	SyncStatus  string    `json:"sync_status"`
	CheckedAt   time.Time `json:"checked_at"`
	// AutoSync 该 ArgoCD 应用是否开启自动同步；Takeover 是否为存量接管应用；
	// Syncing 是否正在同步中；Category 分类：syncing / takeover_pending_sync / drift
	AutoSync bool   `json:"auto_sync"`
	Takeover bool   `json:"takeover,omitempty"`
	Syncing  bool   `json:"syncing,omitempty"`
	Category string `json:"category,omitempty"`
}

type DriftSummary struct {
	TotalApps int         `json:"total_apps"`
	DriftApps int         `json:"drift_apps"`
	Items     []DriftItem `json:"items"`
	// UnavailableEnvs ArgoCD 应用列表拉取失败的环境名：这些环境不在 total_apps
	// 口径内，前端不得将它们显示为「已同步」
	UnavailableEnvs []string `json:"unavailable_envs,omitempty"`
}

// argoEnvGroup 共享同一 ArgoCDURL 的环境组：in-cluster 应用不再等价于每个环境
// 自身集群，需按命名约定在组内消歧。fallback 为组内首个环境（按列表顺序）
type argoEnvGroup struct {
	shared   bool
	names    []string
	fallback string
}

// buildArgoEnvGroups 按 ArgoCDURL 把环境分组（返回 env.ID → 所属组）：
// 仅被两个及以上环境共用的实例标记 shared；空 URL 视为未配置 ArgoCD，
// 各自独立成组，不与其它未配置环境成组
func buildArgoEnvGroups(envs []model.Environment) map[string]*argoEnvGroup {
	byURL := make(map[string]*argoEnvGroup)
	out := make(map[string]*argoEnvGroup, len(envs))
	for i := range envs {
		env := &envs[i]
		if env.ArgoCDURL == "" {
			out[env.ID] = &argoEnvGroup{names: []string{env.Name}, fallback: env.Name}
			continue
		}
		g, ok := byURL[env.ArgoCDURL]
		if !ok {
			g = &argoEnvGroup{fallback: env.Name}
			byURL[env.ArgoCDURL] = g
		} else {
			g.shared = true
		}
		g.names = append(g.names, env.Name)
		out[env.ID] = g
	}
	return out
}

// argoAppTargetsEnv 判定 ArgoCD 应用是否指向该环境（无共享组上下文时的单环境口径）
func argoAppTargetsEnv(app *argocd.ApplicationSummary, env *model.Environment) bool {
	return argoAppOwnedByEnv(app, env, nil)
}

// argoAppOwnedByEnv 判定 ArgoCD 应用归属该环境：
//   - 显式 destination：仅地址等于环境 k8s_cluster_url 时归属（多环境共用同一集群
//     应用时，由汇总按 ArgoCDURL|appName 去重）
//   - in-cluster（https://kubernetes.default.svc 等）或空 destination：独占 ArgoCD
//     实例下即该环境自身集群；共享 ArgoCD 的多个环境下 in-cluster 指向的是 ArgoCD
//     所在集群而非各环境集群，按平台命名约定 {appName}-{envName} 最长后缀匹配归属，
//     无后缀匹配时归组内首个环境兜底（不静默丢失应用）
func argoAppOwnedByEnv(app *argocd.ApplicationSummary, env *model.Environment, group *argoEnvGroup) bool {
	if app.DestinationServer == "" || inClusterServers[app.DestinationServer] {
		if group == nil || !group.shared {
			return true
		}
		return resolveInClusterOwner(app.Name, group.names, group.fallback) == env.Name
	}
	return app.DestinationServer == env.K8sClusterURL
}

// resolveInClusterOwner 共享 ArgoCD 组内解析 in-cluster 应用归属：
// 取名称后缀 -{envName} 最长匹配的环境（防 env 名互为后缀时误判），
// 无匹配时回退 fallback（组内首个环境）
func resolveInClusterOwner(appName string, names []string, fallback string) string {
	best := ""
	for _, name := range names {
		if name == "" {
			continue
		}
		if appName == name || strings.HasSuffix(appName, "-"+name) {
			if len(name) > len(best) {
				best = name
			}
		}
	}
	if best == "" {
		return fallback
	}
	return best
}

var inClusterServers = map[string]bool{
	"https://kubernetes.default.svc":               true,
	"https://kubernetes.default.svc.cluster.local": true,
	"https://kubernetes.default":                   true,
	"http://kubernetes.default.svc":                true,
	"http://kubernetes.default.svc.cluster.local":  true,
	"http://kubernetes.default":                    true,
}

// InvalidateDriftCache 失效漂移检测与 ArgoCD 应用列表缓存：
// 回填提交/在线编辑 values/更新免管字段/部署终态/Webhook 到达后调用，
// 避免仪表盘 60s 缓存导致状态已收敛却继续展示旧漂移。
// 多环境可能共享同一 ArgoCD 实例，清空全部 driftCache 条目成本极低且可消除跨环境滞后。
func (s *Service) InvalidateDriftCache(envID string) {
	s.externalMu.Lock()
	clear(s.driftCache)
	if envID == "" {
		clear(s.argoCache)
	} else {
		delete(s.argoCache, envID)
	}
	s.externalMu.Unlock()
}

// GetDriftSummary 遍历全部环境拉取 ArgoCD 应用列表（每环境 60s 缓存），
// 返回 Sync == OutOfSync 的应用清单。环境不可达时跳过该环境（不阻塞其余环境），
// 并将其环境名记入 UnavailableEnvs 供调用方显式提示「检测不可用」
func (s *Service) GetDriftSummary(ctx context.Context) (*DriftSummary, error) {
	return s.GetDriftSummaryForUser(ctx, "", true)
}

// GetDriftSummaryForUser 按 R01 成员隔离过滤漂移列表：admin 视角全量并刷新全局指标，
// 非 admin 视角仅返回用户可见应用的漂移条目。
func (s *Service) GetDriftSummaryForUser(ctx context.Context, userID string, isAdmin bool) (*DriftSummary, error) {
	var allowedApps map[string]struct{}
	if !isAdmin && strings.TrimSpace(userID) != "" {
		var err error
		allowedApps, err = s.visibleAppNameSet(ctx, userID)
		if err != nil {
			return nil, err
		}
	}
	envs, err := s.envs.List(ctx, repository.EnvironmentListFilter{})
	if err != nil {
		return nil, err
	}
	groups := buildArgoEnvGroups(envs)
	summary := &DriftSummary{Items: []DriftItem{}}
	seen := map[string]bool{}
	for i := range envs {
		env := &envs[i]
		names, items, ok := s.driftAppsOfEnv(ctx, env, groups[env.ID])
		if !ok {
			summary.UnavailableEnvs = append(summary.UnavailableEnvs, env.Name)
			continue
		}
		drifted := make(map[string]DriftItem, len(items))
		for _, it := range items {
			drifted[it.Application] = it
		}
		// total_apps 与 items 用同一 (ArgoCDURL|appName) seen 集合去重：
		// 每个 key 首次出现时计入 total，若为漂移应用同时产出条目；
		// in-cluster 应用已按环境组归属过滤，归属环境独占该 key，
		// 共享 ArgoCD 环境下 synced 与 drifted 应用均不得重复计数
		for _, name := range names {
			if allowedApps != nil {
				platformName := strings.TrimSuffix(name, "-"+env.Name)
				_, hitExact := allowedApps[name]
				_, hitPlatform := allowedApps[platformName]
				if !hitExact && !hitPlatform {
					continue
				}
			}
			key := env.ArgoCDURL + "|" + name
			if seen[key] {
				continue
			}
			seen[key] = true
			summary.TotalApps++
			if it, ok := drifted[name]; ok {
				summary.Items = append(summary.Items, it)
			}
		}
	}
	summary.DriftApps = len(summary.Items)
	if allowedApps == nil {
		metrics.SetArgoCDDriftApps(summary.DriftApps)
	}
	return summary, nil
}

// driftAppsOfEnv 单环境的（归属本环境集群的应用名列表, OutOfSync 列表, 是否拉取成功）。
// 外部调用经 60s 缓存 + singleflight（失败写缓存，避免故障环境在仪表盘自动刷新下被打爆）；
// 归属过滤按本次请求的环境组实时计算，不在缓存里固化归属
func (s *Service) driftAppsOfEnv(ctx context.Context, env *model.Environment, group *argoEnvGroup) ([]string, []DriftItem, bool) {
	v, _, _ := s.driftGroup.Do("drift|"+env.ID, func() (any, error) {
		s.externalMu.Lock()
		if cached, ok := s.driftCache[env.ID]; ok && time.Now().Before(cached.expires) {
			snap := cached.value
			s.externalMu.Unlock()
			return snap, nil
		}
		s.externalMu.Unlock()

		snap := driftSnapshot{fetchedAt: time.Now()}
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), externalCallTimeout)
		defer cancel()
		client := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
		if apps, err := client.ListApplications(callCtx); err == nil {
			snap.ok = true
			snap.apps = apps
		}
		s.externalMu.Lock()
		s.driftCache[env.ID] = cachedValue[driftSnapshot]{value: snap, expires: time.Now().Add(externalCacheTTL)}
		s.externalMu.Unlock()
		return snap, nil
	})
	snap, _ := v.(driftSnapshot)
	if !snap.ok {
		return nil, nil, false
	}
	items := []DriftItem{}
	names := make([]string, 0, len(snap.apps))
	for i := range snap.apps {
		app := &snap.apps[i]
		if !argoAppOwnedByEnv(app, env, group) {
			continue // 只统计归属本环境的应用
		}
		names = append(names, app.Name)
		if app.Sync == "OutOfSync" {
			syncing := app.OperationPhase == "Running" || app.OperationPhase == "Terminating"
			category := "drift"
			switch {
			case syncing:
				category = "syncing"
			case app.Takeover && !app.AutoSync:
				category = "takeover_pending_sync"
			}
			items = append(items, DriftItem{
				Application: app.Name,
				Environment: env.Name,
				SyncStatus:  app.Sync,
				CheckedAt:   snap.fetchedAt,
				AutoSync:    app.AutoSync,
				Takeover:    app.Takeover,
				Syncing:     syncing,
				Category:    category,
			})
		}
	}
	return names, items, true
}
