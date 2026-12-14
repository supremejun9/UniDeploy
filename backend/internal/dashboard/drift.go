// drift.go ArgoCD 配置漂移检测（R29）：聚合全部环境的 OutOfSync 应用列表，
// 外部调用复用 dashboard 的 60s 进程级缓存；顺带导出 unideploy_argocd_drift_apps gauge
// 供 Prometheus 告警（ArgoCDDriftDetected：>0 持续 30m）。
package dashboard

import (
	"context"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

var driftCache = make(map[string]cachedValue[driftSnapshot])

// driftSnapshot 单环境的缓存载荷：指向本集群的应用名列表 + OutOfSync 列表；
// ok=false 表示 ArgoCD 列表拉取失败（同样写缓存，60s 内不重试打爆故障环境）
type driftSnapshot struct {
	names []string
	items []DriftItem
	ok    bool
}

type DriftItem struct {
	Application string    `json:"application"`
	Environment string    `json:"environment"`
	SyncStatus  string    `json:"sync_status"`
	CheckedAt   time.Time `json:"checked_at"`
}

type DriftSummary struct {
	TotalApps int         `json:"total_apps"`
	DriftApps int         `json:"drift_apps"`
	Items     []DriftItem `json:"items"`
	// UnavailableEnvs ArgoCD 应用列表拉取失败的环境名：这些环境不在 total_apps
	// 口径内，前端不得将它们显示为「已同步」
	UnavailableEnvs []string `json:"unavailable_envs,omitempty"`
}

// GetDriftSummary 遍历全部环境拉取 ArgoCD 应用列表（每环境 60s 缓存），
// 返回 Sync == OutOfSync 的应用清单。环境不可达时跳过该环境（不阻塞其余环境），
// 并将其环境名记入 UnavailableEnvs 供调用方显式提示「检测不可用」
func (s *Service) GetDriftSummary(ctx context.Context) (*DriftSummary, error) {
	envs, err := s.envs.List(ctx, repository.EnvironmentListFilter{})
	if err != nil {
		return nil, err
	}
	summary := &DriftSummary{Items: []DriftItem{}}
	seen := map[string]bool{}
	for i := range envs {
		env := &envs[i]
		names, items, ok := s.driftAppsOfEnv(ctx, env)
		if !ok {
			summary.UnavailableEnvs = append(summary.UnavailableEnvs, env.Name)
			continue
		}
		drifted := make(map[string]DriftItem, len(items))
		for _, it := range items {
			drifted[it.Application] = it
		}
		// total_apps 与 items 用同一 (ArgoCDURL|appName) seen 集合去重：
		// 每个 key 首次出现时计入 total，若为漂移应用同时产出条目，
		// 共享 ArgoCD 的多环境下 synced 与 drifted 应用均不得重复计数
		for _, name := range names {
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
	metrics.SetArgoCDDriftApps(summary.DriftApps)
	return summary, nil
}

// driftAppsOfEnv 单环境的（指向本集群的应用名列表, OutOfSync 列表, 是否拉取成功）
// （60s 缓存；ArgoCD 拉取失败返回 nil,nil,false 并写缓存，
// 避免故障环境在仪表盘自动刷新下被打爆）
func (s *Service) driftAppsOfEnv(ctx context.Context, env *model.Environment) ([]string, []DriftItem, bool) {
	cacheKey := env.ID
	externalMu.Lock()
	if cached, ok := driftCache[cacheKey]; ok && time.Now().Before(cached.expires) {
		externalMu.Unlock()
		return cached.value.names, cached.value.items, cached.value.ok
	}
	externalMu.Unlock()

	items := []DriftItem{}
	var names []string
	success := false
	callCtx, cancel := context.WithTimeout(ctx, externalCallTimeout)
	defer cancel()
	client := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
	if apps, err := client.ListApplications(callCtx); err == nil {
		success = true
		checkedAt := time.Now()
		for _, app := range apps {
			if app.DestinationServer != "" && app.DestinationServer != env.K8sClusterURL {
				continue // 与环境健康统计同口径：只统计指向本集群的应用
			}
			names = append(names, app.Name)
			if app.Sync == "OutOfSync" {
				items = append(items, DriftItem{
					Application: app.Name,
					Environment: env.Name,
					SyncStatus:  app.Sync,
					CheckedAt:   checkedAt,
				})
			}
		}
	}
	externalMu.Lock()
	driftCache[cacheKey] = cachedValue[driftSnapshot]{
		value:   driftSnapshot{names: names, items: items, ok: success},
		expires: time.Now().Add(externalCacheTTL),
	}
	externalMu.Unlock()
	return names, items, success
}
