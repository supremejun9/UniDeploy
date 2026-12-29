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

func normalizeArgoURL(raw string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(raw)), "/")
}

func argoInstanceCacheKey(env *model.Environment) string {
	if env == nil {
		return ""
	}
	if u := normalizeArgoURL(env.ArgoCDURL); u != "" {
		return u
	}
	return "env:" + env.ID
}

// buildArgoEnvGroups 按归一化 ArgoCDURL 把环境分组（返回 env.ID → 所属组）：
// 仅被两个及以上环境共用的实例标记 shared；空 URL 视为未配置 ArgoCD，
// 各自独立成组，不与其它未配置环境成组
func buildArgoEnvGroups(envs []model.Environment) map[string]*argoEnvGroup {
	byURL := make(map[string]*argoEnvGroup)
	out := make(map[string]*argoEnvGroup, len(envs))
	for i := range envs {
		env := &envs[i]
		normURL := normalizeArgoURL(env.ArgoCDURL)
		if normURL == "" {
			out[env.ID] = &argoEnvGroup{names: []string{env.Name}, fallback: env.Name}
			continue
		}
		g, ok := byURL[normURL]
		if !ok {
			g = &argoEnvGroup{fallback: env.Name}
			byURL[normURL] = g
		} else {
			g.shared = true
		}
		g.names = append(g.names, env.Name)
		out[env.ID] = g
	}
	return out
}

// bindingArgoOwner 绑定表解析出的 ArgoCD 应用归属环境与平台应用名
type bindingArgoOwner struct {
	EnvironmentID   string
	ApplicationName string
}

// loadBindingArgoOwners 加载活跃的 application_gitops_bindings 映射：
// key = normalizeArgoURL(env.ArgoCDURL) + "|" + argocd_application -> value = {environment_id, application_name}
// 返回非 nil map（哪怕 0 条绑定也返回空 map）表示数据库已成功查询，调用方据此严格仅纳入平台纳管应用。
func (s *Service) loadBindingArgoOwners(ctx context.Context) map[string]bindingArgoOwner {
	if s.db == nil {
		return nil
	}
	var rows []struct {
		EnvironmentID     string `gorm:"column:environment_id"`
		ApplicationName   string `gorm:"column:application_name"`
		ArgoCDURL         string `gorm:"column:argocd_url"`
		ArgoCDApplication string `gorm:"column:argocd_application"`
	}
	err := s.db.WithContext(ctx).Raw(`
SELECT b.environment_id, a.name AS application_name, e.argocd_url, b.argocd_application
FROM application_gitops_bindings b
JOIN environments e ON e.id = b.environment_id AND e.deleted_at IS NULL
JOIN applications a ON a.id = b.application_id AND a.deleted_at IS NULL
WHERE b.deleted_at IS NULL AND b.argocd_application <> ''`).Scan(&rows).Error
	if err != nil {
		return nil
	}
	owners := make(map[string]bindingArgoOwner, len(rows))
	for _, r := range rows {
		norm := normalizeArgoURL(r.ArgoCDURL)
		if norm != "" && r.ArgoCDApplication != "" {
			owners[norm+"|"+r.ArgoCDApplication] = bindingArgoOwner{
				EnvironmentID:   r.EnvironmentID,
				ApplicationName: r.ApplicationName,
			}
		}
	}
	return owners
}

// resolvePlatformAppName 将 ArgoCD Application 名称解析为平台侧应用名：
// 优先采用 application_gitops_bindings 关联的真实应用名（兼容 63 字符哈希截断名与原地收编自定义名），
// 仅在无绑定表上下文时回退剥离 -{env.Name} 后缀。
func resolvePlatformAppName(argoAppName string, env *model.Environment, bindingOwners map[string]bindingArgoOwner) string {
	if env != nil && bindingOwners != nil {
		normURL := normalizeArgoURL(env.ArgoCDURL)
		if normURL != "" {
			if owner, ok := bindingOwners[normURL+"|"+argoAppName]; ok && owner.ApplicationName != "" {
				return owner.ApplicationName
			}
		}
	}
	if env != nil {
		return strings.TrimSuffix(argoAppName, "-"+env.Name)
	}
	return argoAppName
}

// argoAppManagedByPlatform 严格判定 ArgoCD 应用是否为本平台在目标环境已绑定纳管的应用：
// 当 bindingOwners != nil（已成功查询 application_gitops_bindings）时，仅放行命中本环境绑定记录的应用，
// 彻底排除集群内非本平台管辖的外部 ArgoCD 应用（如其他 Jenkins/手工自建应用）；
// 当 bindingOwners == nil（无 DB 上下文的单测或查询降级）时回退 argoAppOwnedByEnvWithBindings。
func argoAppManagedByPlatform(app *argocd.ApplicationSummary, env *model.Environment, group *argoEnvGroup, bindingOwners map[string]bindingArgoOwner) bool {
	if app == nil || env == nil {
		return false
	}
	if bindingOwners != nil {
		normURL := normalizeArgoURL(env.ArgoCDURL)
		if normURL == "" {
			return false
		}
		owner, ok := bindingOwners[normURL+"|"+app.Name]
		return ok && owner.EnvironmentID != "" && owner.EnvironmentID == env.ID
	}
	return argoAppOwnedByEnvWithBindings(app, env, group, nil)
}

// argoAppTargetsEnv 判定 ArgoCD 应用是否指向该环境（无共享组上下文时的单环境口径）
func argoAppTargetsEnv(app *argocd.ApplicationSummary, env *model.Environment) bool {
	return argoAppOwnedByEnv(app, env, nil)
}

// argoAppOwnedByEnvWithBindings 按 v2.0 优先级精确判定 ArgoCD 应用归属环境：
//  1. 优先读取 ArgoCD Application CR 顶层标签 unideploy.io/environment-id 精确匹配；
//  2. 其次按 application_gitops_bindings 绑定表 (normalize(argocd_url), argocd_application) 精确匹配；
//  3. 未纳管的外部游离应用回退 destination.server 与后缀消歧规则。
func argoAppOwnedByEnvWithBindings(app *argocd.ApplicationSummary, env *model.Environment, group *argoEnvGroup, bindingOwners map[string]bindingArgoOwner) bool {
	if app == nil || env == nil {
		return false
	}
	if labelEnvID := strings.TrimSpace(app.Labels["unideploy.io/environment-id"]); labelEnvID != "" && env.ID != "" {
		return labelEnvID == env.ID
	}
	if normURL := normalizeArgoURL(env.ArgoCDURL); normURL != "" && len(bindingOwners) > 0 {
		if owner, ok := bindingOwners[normURL+"|"+app.Name]; ok && owner.EnvironmentID != "" {
			return owner.EnvironmentID == env.ID
		}
	}
	return argoAppOwnedByEnv(app, env, group)
}

// argoAppOwnedByEnv 判定未带绑定元数据的 ArgoCD 应用归属该环境：
//   - 显式 destination：地址匹配环境 argocd_destination_server（非 in-cluster）或 k8s_cluster_url 时归属
//   - in-cluster（https://kubernetes.default.svc 等）或空 destination：独占 ArgoCD
//     实例下即该环境自身集群；共享 ArgoCD 的多个环境下按 {appName}-{envName} 最长后缀匹配归属，
//     无后缀匹配时归组内首个环境兜底
func argoAppOwnedByEnv(app *argocd.ApplicationSummary, env *model.Environment, group *argoEnvGroup) bool {
	dest := strings.TrimSpace(app.DestinationServer)
	if dest == "" || inClusterServers[dest] {
		if group == nil || !group.shared {
			return true
		}
		return resolveInClusterOwner(app.Name, group.names, group.fallback) == env.Name
	}
	normDest := normalizeArgoURL(dest)
	if envDest := strings.TrimSpace(env.ArgoCDDestinationServer); envDest != "" && !inClusterServers[envDest] {
		if normDest == normalizeArgoURL(envDest) {
			return true
		}
	}
	return normDest != "" && normDest == normalizeArgoURL(env.K8sClusterURL)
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
	clear(s.argoCache)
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
	allEnvs, err := s.envs.List(ctx, repository.EnvironmentListFilter{})
	if err != nil {
		return nil, err
	}
	envs := filterActiveDriftEnvs(allEnvs)
	groups := buildArgoEnvGroups(envs)
	bindingOwners := s.loadBindingArgoOwners(ctx)
	summary := &DriftSummary{Items: []DriftItem{}}
	seen := map[string]bool{}
	for i := range envs {
		env := &envs[i]
		if env.IsHost() && strings.TrimSpace(env.ArgoCDURL) == "" {
			continue
		}
		names, items, ok := s.driftAppsOfEnv(ctx, env, groups[env.ID], bindingOwners)
		if !ok {
			summary.UnavailableEnvs = append(summary.UnavailableEnvs, env.Name)
			continue
		}
		drifted := make(map[string]DriftItem, len(items))
		for _, it := range items {
			drifted[it.Application] = it
		}
		normURL := normalizeArgoURL(env.ArgoCDURL)
		for _, name := range names {
			if allowedApps != nil {
				platformName := resolvePlatformAppName(name, env, bindingOwners)
				_, hitExact := allowedApps[name]
				_, hitPlatform := allowedApps[platformName]
				if !hitExact && !hitPlatform {
					continue
				}
			}
			key := normURL + "|" + name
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

// filterActiveDriftEnvs 过滤停用环境（is_active == false），避免停用环境进入漂移检测或误报 UnavailableEnvs。
func filterActiveDriftEnvs(envs []model.Environment) []model.Environment {
	out := make([]model.Environment, 0, len(envs))
	for i := range envs {
		if envs[i].IsActive {
			out = append(out, envs[i])
		}
	}
	return out
}

// driftAppsOfEnv 单环境的（归属本环境集群的应用名列表, OutOfSync 列表, 是否拉取成功）。
// 外部调用按 normalize(argocd_url) 合并 60s 缓存 + singleflight，共享 ArgoCD 仅拉取单次；
// 归属过滤按绑定表 + CR 标签 + 环境组实时计算，不在缓存里固化归属
func (s *Service) driftAppsOfEnv(ctx context.Context, env *model.Environment, group *argoEnvGroup, bindingOwners map[string]bindingArgoOwner) ([]string, []DriftItem, bool) {
	cacheKey := argoInstanceCacheKey(env)
	v, _, _ := s.driftGroup.Do("drift|"+cacheKey, func() (any, error) {
		s.externalMu.Lock()
		if cached, ok := s.driftCache[cacheKey]; ok && time.Now().Before(cached.expires) {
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
		s.driftCache[cacheKey] = cachedValue[driftSnapshot]{value: snap, expires: time.Now().Add(externalCacheTTL)}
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
		if !argoAppManagedByPlatform(app, env, group, bindingOwners) {
			continue // 仅统计本平台已绑定纳管的应用，排除集群内非管辖/外部游离应用
		}
		names = append(names, app.Name)
		if app.Sync == "OutOfSync" {
			// 存量接管刚完成导入、尚未完成首次手动同步的应用不属于配置漂移，不计入漂移告警
			if app.Takeover && !app.AutoSync {
				continue
			}
			syncing := app.OperationPhase == "Running" || app.OperationPhase == "Terminating"
			category := "drift"
			if syncing {
				category = "syncing"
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
