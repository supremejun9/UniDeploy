package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// newRuntimeStateCache 部署位置运行状态短 TTL 缓存（15s）：列表页刷新/自动轮询时
// 避免每次全量直连各集群；Ready 数变化在 15s 内可见，与页面手动刷新节奏匹配
func newRuntimeStateCache() *simpleTTLCache[deploymentState] {
	return newSimpleTTLCache[deploymentState](15*time.Second, 1024)
}

func runtimeCacheKey(envID, namespace, workloadKind, workloadName string) string {
	if workloadKind == "" || workloadKind == model.WorkloadKindDeployment {
		return envID + "|" + namespace + "|" + workloadName
	}
	return envID + "|" + namespace + "|" + workloadKind + "|" + workloadName
}

// deploymentState 单个部署位置的集群读取结果（runtimeCache 缓存载荷）
type deploymentState struct {
	Desired   int32
	Ready     int32
	NotFound  bool
	Error     string
	IsCronJob bool
	Suspended bool
}

// ApplicationRuntimeConfig 应用在单个部署位置的实际运行配置(集群读取,只读运维视角,
// 与 GitOps 期望配置 deployment_config 并排展示、互不替代)
type ApplicationRuntimeConfig struct {
	EnvironmentID   string                            `json:"environment_id"`
	EnvironmentName string                            `json:"environment_name"`
	Namespace       string                            `json:"namespace"`
	DesiredReplicas int32                             `json:"desired_replicas"`
	ReadyReplicas   int32                             `json:"ready_replicas"`
	Containers      []model.ApplicationContainerLimit `json:"containers"`
	// NotFound 集群中无此应用的 Deployment(尚未部署或已清理)
	NotFound bool `json:"not_found"`
	// Error 该位置读取失败原因(单位置失败不阻断其他位置)
	Error string `json:"error,omitempty"`
}

// RuntimeConfigs 逐部署位置读取集群 Deployment 的实际副本数与资源限制。
// 位置口径与列表一致:接管应用取 registered binding,普通应用取部署记录去重位置;
// Deployment 名即应用名(与 Pod 面板 ListDeploymentPods 同口径)。
func (s *ApplicationService) RuntimeConfigs(ctx context.Context, id string) ([]ApplicationRuntimeConfig, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if err := s.apps.AttachDeploymentLocationsByID(ctx, app); err != nil {
		return nil, err
	}
	// 各位置并行读取：环境不可达时单次 GET 最长等满超时,串行时延迟随位置数叠加;
	// 并发上限 4 与快照同步侧一致;results 按 index 回填,输出顺序与串行版一致
	results := make([]ApplicationRuntimeConfig, len(app.DeploymentLocations))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 4)
	// 预批量加载所需环境，消除每个部署位置 N+1 查库
	envIDSet := make(map[string]struct{}, len(app.DeploymentLocations))
	envIDs := make([]string, 0, len(app.DeploymentLocations))
	for _, loc := range app.DeploymentLocations {
		if loc.EnvironmentID != "" {
			if _, ok := envIDSet[loc.EnvironmentID]; !ok {
				envIDSet[loc.EnvironmentID] = struct{}{}
				envIDs = append(envIDs, loc.EnvironmentID)
			}
		}
	}
	envByID := make(map[string]model.Environment, len(envIDs))
	if loaded, lerr := s.envs.FindByIDs(ctx, envIDs); lerr == nil {
		for _, e := range loaded {
			envByID[e.ID] = e
		}
	}
	bindingByEnvID := make(map[string]model.ApplicationGitOpsBinding)
	if s.gitopsBindings != nil {
		if rows, berr := s.gitopsBindings.ListByApp(ctx, app.ID); berr == nil {
			for _, r := range rows {
				bindingByEnvID[r.EnvironmentID] = r
			}
		}
	}
	for i := range app.DeploymentLocations {
		wg.Add(1)
		go func(i int, loc model.DeploymentLocation) {
			defer wg.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
			case <-ctx.Done():
				results[i] = ApplicationRuntimeConfig{
					EnvironmentID:   loc.EnvironmentID,
					EnvironmentName: loc.EnvironmentName,
					Namespace:       loc.Namespace,
					Error:           "读取集群 Deployment 超时，请刷新重试",
				}
				return
			}
			item := ApplicationRuntimeConfig{
				EnvironmentID:   loc.EnvironmentID,
				EnvironmentName: loc.EnvironmentName,
				Namespace:       loc.Namespace,
			}
			env, ok := envByID[loc.EnvironmentID]
			if !ok {
				item.Error = "环境不存在或已删除"
				results[i] = item
				return
			}
			workloadKind := model.WorkloadKindDeployment
			workloadName := app.Name
			if row, hasRow := bindingByEnvID[loc.EnvironmentID]; hasRow {
				workloadKind = row.EffectiveWorkloadKind()
				workloadName = row.EffectiveWorkloadName(app.Name)
			} else if app.GitOps != nil && (app.GitOps.EnvironmentID == loc.EnvironmentID || app.GitOps.EnvironmentID == "") {
				if app.GitOps.WorkloadKind != "" {
					workloadKind = app.GitOps.WorkloadKind
				}
				workloadName = effectiveWorkloadName(app.GitOps, app.Name)
			}
			summary, getErr := k8s.GetWorkloadSummary(ctx, []byte(env.K8sKubeconfig), loc.Namespace, workloadKind, workloadName)
			switch {
			case getErr == nil:
				item.DesiredReplicas = summary.Desired
				item.ReadyReplicas = summary.Ready
				for _, c := range summary.Containers {
					item.Containers = append(item.Containers, model.ApplicationContainerLimit{
						Name:          c.Name,
						CPURequest:    c.CPURequest,
						MemoryRequest: c.MemoryRequest,
						CPULimit:      c.CPULimit,
						MemoryLimit:   c.MemoryLimit,
					})
				}
			case apierrors.IsNotFound(getErr):
				item.NotFound = true
			default:
				item.Error = "读取集群工作负载失败，请检查环境连接"
			}
			results[i] = item
		}(i, app.DeploymentLocations[i])
	}
	wg.Wait()
	return results, nil
}

// attachRuntimeStatuses 为一批应用装配聚合运行状态（列表接口 with_runtime 路径）：
// 按（环境, 命名空间）分组，每组一次 LIST Deployments 取代逐应用 GET（15s 进程级缓存、
// 组间并发上限 8、总超时 10s），聚合为 ready/desired 总量与健康状态；
// 无部署位置的应用保持 nil（前端展示为未部署）
func (s *ApplicationService) attachRuntimeStatuses(ctx context.Context, apps []model.Application) {
	type job struct {
		appIdx int
		locIdx int
		loc    model.DeploymentLocation
	}
	jobs := make([]job, 0)
	for i := range apps {
		for j, loc := range apps[i].DeploymentLocations {
			jobs = append(jobs, job{appIdx: i, locIdx: j, loc: loc})
		}
	}
	if len(jobs) == 0 {
		return
	}
	states := make([]deploymentState, len(jobs))
	// 并发前一次性批量预加载 kubeconfig，避免持锁 DB I/O 串行化全部并发协程
	envIDSet := make(map[string]struct{})
	envIDs := make([]string, 0)
	for _, jb := range jobs {
		if jb.loc.EnvironmentID != "" {
			if _, ok := envIDSet[jb.loc.EnvironmentID]; !ok {
				envIDSet[jb.loc.EnvironmentID] = struct{}{}
				envIDs = append(envIDs, jb.loc.EnvironmentID)
			}
		}
	}
	kubeconfigs := make(map[string][]byte, len(envIDs))
	if loaded, err := s.envs.FindByIDs(ctx, envIDs); err == nil {
		for _, env := range loaded {
			if env.K8sKubeconfig != "" {
				kubeconfigs[env.ID] = []byte(env.K8sKubeconfig)
			}
		}
	}
	workloadByAppEnv := make(map[string]string)
	workloadKindByAppEnv := make(map[string]string)
	if s.gitopsBindings != nil {
		appIDs := make([]string, 0, len(apps))
		for i := range apps {
			if apps[i].ID != "" {
				appIDs = append(appIDs, apps[i].ID)
			}
		}
		if len(appIDs) > 0 {
			if rows, berr := s.gitopsBindings.ListByAppIDs(ctx, appIDs); berr == nil {
				for i := range rows {
					key := rows[i].ApplicationID + "|" + rows[i].EnvironmentID
					if w := rows[i].EffectiveWorkloadName(""); w != "" {
						workloadByAppEnv[key] = w
					}
					workloadKindByAppEnv[key] = rows[i].EffectiveWorkloadKind()
				}
			}
		}
	}
	resolveWorkload := func(appIdx int, envID string) (string, string) {
		app := &apps[appIdx]
		kind := model.WorkloadKindDeployment
		if k, ok := workloadKindByAppEnv[app.ID+"|"+envID]; ok && k != "" {
			kind = k
		} else if app.GitOps != nil && (app.GitOps.EnvironmentID == envID || app.GitOps.EnvironmentID == "") && app.GitOps.WorkloadKind != "" {
			kind = app.GitOps.WorkloadKind
		}
		name := app.Name
		if w, ok := workloadByAppEnv[app.ID+"|"+envID]; ok && w != "" {
			name = w
		} else if app.GitOps != nil && (app.GitOps.EnvironmentID == envID || app.GitOps.EnvironmentID == "") {
			name = effectiveWorkloadName(app.GitOps, app.Name)
		}
		return kind, name
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// 同一（环境, 命名空间）合并为一次 LIST：应用数十级时集群调用数从 N 收敛到组合数
	type groupKey struct{ envID, namespace string }
	groupJobs := map[groupKey][]int{}
	for idx, jb := range jobs {
		k := groupKey{jb.loc.EnvironmentID, jb.loc.Namespace}
		groupJobs[k] = append(groupJobs[k], idx)
	}
	var wg sync.WaitGroup
	limit := make(chan struct{}, 8)
	for k, idxs := range groupJobs {
		wg.Add(1)
		go func(k groupKey, idxs []int) {
			defer wg.Done()
			// 缓存命中的位置直接回填，未命中的才参与本次 LIST
			pending := make([]int, 0, len(idxs))
			needDeploy, needSTS, needCJ := false, false, false
			for _, idx := range idxs {
				jb := jobs[idx]
				wKind, workloadName := resolveWorkload(jb.appIdx, jb.loc.EnvironmentID)
				key := runtimeCacheKey(jb.loc.EnvironmentID, jb.loc.Namespace, wKind, workloadName)
				if st, ok := s.runtimeCache.get(key); ok {
					states[idx] = st
				} else {
					pending = append(pending, idx)
					switch wKind {
					case model.WorkloadKindStatefulSet:
						needSTS = true
					case model.WorkloadKindCronJob:
						needCJ = true
					default:
						needDeploy = true
					}
				}
			}
			if len(pending) == 0 {
				return
			}
			// 瞬时错误/超时仅填充本次响应，不写入全局缓存，防止单次抖动污染其他请求 15 秒
			fillNoCache := func(st deploymentState) {
				for _, idx := range pending {
					states[idx] = st
				}
			}
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
			case <-ctx.Done():
				fillNoCache(deploymentState{Error: "读取集群工作负载超时"})
				return
			}
			kubeconfig := kubeconfigs[k.envID]
			if kubeconfig == nil {
				fillNoCache(deploymentState{Error: "环境不存在或 kubeconfig 缺失"})
				return
			}
			var deploySummaries, stsSummaries, cjSummaries map[string]*k8s.DeploymentSummary
			var deployErr, stsErr, cjErr error
			if needDeploy {
				deploySummaries, deployErr = k8s.ListDeploymentSummaries(ctx, kubeconfig, k.namespace)
			}
			if needSTS {
				stsSummaries, stsErr = k8s.ListStatefulSetSummaries(ctx, kubeconfig, k.namespace)
			}
			if needCJ {
				cjSummaries, cjErr = k8s.ListCronJobSummaries(ctx, kubeconfig, k.namespace)
			}
			for _, idx := range pending {
				jb := jobs[idx]
				wKind, workloadName := resolveWorkload(jb.appIdx, jb.loc.EnvironmentID)
				key := runtimeCacheKey(jb.loc.EnvironmentID, jb.loc.Namespace, wKind, workloadName)
				var summaries map[string]*k8s.DeploymentSummary
				var listErr error
				switch wKind {
				case model.WorkloadKindStatefulSet:
					summaries, listErr = stsSummaries, stsErr
				case model.WorkloadKindCronJob:
					summaries, listErr = cjSummaries, cjErr
				default:
					summaries, listErr = deploySummaries, deployErr
				}
				if listErr != nil {
					states[idx] = deploymentState{Error: "读取集群工作负载失败"}
					continue
				}
				st := deploymentState{IsCronJob: wKind == model.WorkloadKindCronJob}
				if summary, ok := summaries[workloadName]; ok {
					st.Desired, st.Ready, st.Suspended = summary.Desired, summary.Ready, summary.Suspended
				} else {
					st.NotFound = true
				}
				states[idx] = st
				s.runtimeCache.put(key, st)
			}
		}(k, idxs)
	}
	wg.Wait()
	// 按 appIdx 回填聚合：多位置副本数求和；unhealthy 优先，其余存在读取失败抬升 unknown
	agg := make(map[int]*model.ApplicationRuntimeStatus, len(apps))
	hasNonCronJob := make(map[int]bool, len(apps))
	allCronJobSuspended := make(map[int]bool, len(apps))
	for idx, jb := range jobs {
		st := states[idx]
		rs, ok := agg[jb.appIdx]
		if !ok {
			rs = &model.ApplicationRuntimeStatus{Status: model.RuntimeHealthy}
			agg[jb.appIdx] = rs
			allCronJobSuspended[jb.appIdx] = true
			for _, loc := range apps[jb.appIdx].DeploymentLocations {
				rs.Locations = append(rs.Locations, model.ApplicationRuntimeLocation{
					EnvironmentName: loc.EnvironmentName,
					Namespace:       loc.Namespace,
				})
			}
		}
		if !st.IsCronJob {
			hasNonCronJob[jb.appIdx] = true
			allCronJobSuspended[jb.appIdx] = false
		} else if !st.Suspended && !st.NotFound {
			allCronJobSuspended[jb.appIdx] = false
		}
		rs.DesiredReplicas += st.Desired
		rs.ReadyReplicas += st.Ready
		entry := &rs.Locations[jb.locIdx]
		entry.DesiredReplicas, entry.ReadyReplicas = st.Desired, st.Ready
		entry.NotFound, entry.Error = st.NotFound, st.Error
		if !st.IsCronJob && st.Ready < st.Desired {
			rs.Status = model.RuntimeUnhealthy
		} else if st.Error != "" && rs.Status == model.RuntimeHealthy {
			rs.Status = model.RuntimeUnknown
		}
	}
	for i, rs := range agg {
		if rs.Status == model.RuntimeHealthy && len(rs.Locations) > 0 {
			hasActiveWorkload := false
			allZero := true
			for _, loc := range rs.Locations {
				if loc.Error != "" {
					allZero = false
					break
				}
				if loc.NotFound {
					continue
				}
				hasActiveWorkload = true
				if loc.DesiredReplicas != 0 || loc.ReadyReplicas != 0 {
					allZero = false
					break
				}
			}
			if hasActiveWorkload && ((hasNonCronJob[i] && allZero) || (!hasNonCronJob[i] && allCronJobSuspended[i])) {
				rs.Status = model.RuntimeSleeping
				rs.Sleeping = true
			}
		}
		apps[i].RuntimeStatus = rs
	}
}
