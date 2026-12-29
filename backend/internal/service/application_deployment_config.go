package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"k8s.io/apimachinery/pkg/api/resource"
)

// UpdateDeploymentConfig 结构化部署配置更新（PUT /deployment-config）：
// 副本数、主容器成对 request/limit、环境变量覆盖、就绪探针，以及绑定级 auto_sync/self_heal。
type UpdateDeploymentConfig struct {
	Replicas              *int                    `json:"replicas"`
	CPURequest            *string                 `json:"cpu_request"`
	MemoryRequest         *string                 `json:"memory_request"`
	CPULimit              *string                 `json:"cpu_limit"`
	MemoryLimit           *string                 `json:"memory_limit"`
	Envs                  []kustomize.EnvOverride `json:"envs"`
	ReplaceAllLiteralEnvs bool                    `json:"replace_all_literal_envs"`
	ReadinessProbe        *kustomize.ProbeSpec    `json:"readiness_probe"`
	AutoSync              *bool                   `json:"auto_sync"`
	SelfHeal              *bool                   `json:"self_heal"`
	// Containers 兼容按容器名修改配额（仅主容器生效）
	Containers    []UpdateContainerLimit `json:"containers"`
	LastCommitID  string                 `json:"last_commit_id"`
	BaseCommitSHA string                 `json:"base_commit_sha"`
	Description   string                 `json:"description"`
}

type UpdateContainerLimit struct {
	Name          string  `json:"name"`
	CPURequest    *string `json:"cpu_request"`
	MemoryRequest *string `json:"memory_request"`
	CPULimit      *string `json:"cpu_limit"`
	MemoryLimit   *string `json:"memory_limit"`
}

func validateResourceLimit(value string) error {
	q, err := resource.ParseQuantity(value)
	if err != nil || q.Sign() < 0 {
		return errx.Validation("资源配置须为非负 Kubernetes 数量，例如 500m、1Gi；留空可移除")
	}
	return nil
}

func trimmedPtr(v *string) *string {
	if v == nil {
		return nil
	}
	t := strings.TrimSpace(*v)
	return &t
}

// effectiveQuantity 合并「请求值优先、否则现值」后的数量（空串表示未设置）。
func effectiveQuantity(patch *string, current string) string {
	if patch != nil {
		return *patch
	}
	return current
}

// validateRequestLimitPair 成对校验 request <= limit（任一侧为空不校验）。
func validateRequestLimitPair(kind, request, limit string) error {
	if request == "" || limit == "" {
		return nil
	}
	rq, err1 := resource.ParseQuantity(request)
	lq, err2 := resource.ParseQuantity(limit)
	if err1 != nil || err2 != nil {
		return errx.Validation(kind + " 资源配置格式不合法")
	}
	if lq.Cmp(rq) < 0 {
		return errx.Validation(kind + " limit 不能低于 request")
	}
	return nil
}

// quantitiesEqual 比较两个 K8s 资源配额字符串在语义上是否相等（如 "100m" == "0.1"、"" == ""）。
func quantitiesEqual(a, b string) bool {
	ta, tb := strings.TrimSpace(a), strings.TrimSpace(b)
	if ta == tb {
		return true
	}
	if ta == "" || tb == "" {
		return false
	}
	qa, errA := resource.ParseQuantity(ta)
	qb, errB := resource.ParseQuantity(tb)
	if errA != nil || errB != nil {
		return false
	}
	return qa.Cmp(qb) == 0
}

// buildResourcePatch 汇总资源配置补丁并校验格式与成对关系。
// 若前端回传了包含非主容器（sidecar）的完整 summary.containers，只要非主容器配额与现值一致则静默忽略，
// 仅在调用方实际试图修改非主容器资源配额时返回 400。
func buildResourcePatch(in UpdateDeploymentConfig, target *kustomize.ContainerSummary, allContainers []kustomize.ContainerSummary) (*kustomize.ResourceQuotaPatch, error) {
	byName := make(map[string]kustomize.ContainerSummary, len(allContainers))
	for _, cs := range allContainers {
		if cs.Name != "" {
			byName[cs.Name] = cs
		}
	}
	cpuReq, memReq, cpuLim, memLim := trimmedPtr(in.CPURequest), trimmedPtr(in.MemoryRequest), trimmedPtr(in.CPULimit), trimmedPtr(in.MemoryLimit)
	for _, c := range in.Containers {
		if target != nil && c.Name != "" && c.Name != target.Name {
			existing, ok := byName[c.Name]
			mutated := false
			if !ok {
				mutated = (c.CPURequest != nil && strings.TrimSpace(*c.CPURequest) != "") ||
					(c.MemoryRequest != nil && strings.TrimSpace(*c.MemoryRequest) != "") ||
					(c.CPULimit != nil && strings.TrimSpace(*c.CPULimit) != "") ||
					(c.MemoryLimit != nil && strings.TrimSpace(*c.MemoryLimit) != "")
			} else {
				if c.CPURequest != nil && !quantitiesEqual(*c.CPURequest, existing.CPURequest) {
					mutated = true
				}
				if c.MemoryRequest != nil && !quantitiesEqual(*c.MemoryRequest, existing.MemoryRequest) {
					mutated = true
				}
				if c.CPULimit != nil && !quantitiesEqual(*c.CPULimit, existing.CPULimit) {
					mutated = true
				}
				if c.MemoryLimit != nil && !quantitiesEqual(*c.MemoryLimit, existing.MemoryLimit) {
					mutated = true
				}
			}
			if mutated {
				return nil, errx.Validation("仅支持修改主容器 " + target.Name + " 的资源配置")
			}
			continue
		}
		if c.CPURequest != nil {
			cpuReq = trimmedPtr(c.CPURequest)
		}
		if c.MemoryRequest != nil {
			memReq = trimmedPtr(c.MemoryRequest)
		}
		if c.CPULimit != nil {
			cpuLim = trimmedPtr(c.CPULimit)
		}
		if c.MemoryLimit != nil {
			memLim = trimmedPtr(c.MemoryLimit)
		}
	}
	if cpuReq == nil && memReq == nil && cpuLim == nil && memLim == nil {
		return nil, nil
	}
	for _, v := range []*string{cpuReq, memReq, cpuLim, memLim} {
		if v != nil && *v != "" {
			if err := validateResourceLimit(*v); err != nil {
				return nil, err
			}
		}
	}
	var cur kustomize.ContainerSummary
	if target != nil {
		cur = *target
	}
	// 若传入的主容器配额与当前摘要完全一致（前端原样回显），视为未修改资源，不产生冗余补丁
	if (cpuReq == nil || quantitiesEqual(*cpuReq, cur.CPURequest)) &&
		(memReq == nil || quantitiesEqual(*memReq, cur.MemoryRequest)) &&
		(cpuLim == nil || quantitiesEqual(*cpuLim, cur.CPULimit)) &&
		(memLim == nil || quantitiesEqual(*memLim, cur.MemoryLimit)) {
		return nil, nil
	}
	if err := validateRequestLimitPair("CPU", effectiveQuantity(cpuReq, cur.CPURequest), effectiveQuantity(cpuLim, cur.CPULimit)); err != nil {
		return nil, err
	}
	if err := validateRequestLimitPair("内存", effectiveQuantity(memReq, cur.MemoryRequest), effectiveQuantity(memLim, cur.MemoryLimit)); err != nil {
		return nil, err
	}
	return &kustomize.ResourceQuotaPatch{CPURequest: cpuReq, MemoryRequest: memReq, CPULimit: cpuLim, MemoryLimit: memLim}, nil
}

func targetContainerSummary(sum *kustomize.ManifestSummary) *kustomize.ContainerSummary {
	if sum == nil {
		return nil
	}
	for i := range sum.Containers {
		if sum.Containers[i].IsTarget || sum.Containers[i].Name == sum.TargetContainer {
			return &sum.Containers[i]
		}
	}
	return nil
}

// SaveDeploymentConfig 结构化部署配置更新：清单变更走配置变更单（免审批直接提交 / 审批环境 pending_approval），
// auto_sync/self_heal 仅更新绑定行并同步 ArgoCD syncPolicy。
func (s *ApplicationService) SaveDeploymentConfig(ctx context.Context, id string, in UpdateDeploymentConfig, operator, envID string) (*ConfigChangeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	t, err := s.resolveEnvAppTarget(ctx, id, envID)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	sum, err := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		return nil, errx.Validation("Kustomize 清单无法渲染: " + err.Error())
	}
	req := kustomize.PatchUpdateRequest{
		Header: t.header(), WorkloadKind: t.binding.EffectiveWorkloadKind(), WorkloadName: t.binding.EffectiveWorkloadName(t.app.Name),
		TargetContainer: sum.TargetContainer, HPAManaged: t.binding.HPAManaged,
	}
	manifestChange := false
	if in.Replicas != nil {
		if *in.Replicas < 0 {
			return nil, errx.Validation("副本数必须大于等于 0")
		}
		if t.binding.HPAManaged {
			return nil, errx.Validation("该工作负载副本数由 HPA 托管，不能通过平台修改副本数")
		}
		if int32(*in.Replicas) != sum.Replicas {
			r := int32(*in.Replicas)
			req.Replicas = &r
			manifestChange = true
		}
	}
	resPatch, err := buildResourcePatch(in, targetContainerSummary(sum), sum.Containers)
	if err != nil {
		return nil, err
	}
	if resPatch != nil {
		req.Resources = resPatch
		manifestChange = true
	}
	if len(in.Envs) > 0 || in.ReplaceAllLiteralEnvs {
		for _, e := range in.Envs {
			if strings.TrimSpace(e.Name) == "" {
				return nil, errx.Validation("环境变量名不能为空")
			}
			if !e.Delete {
				if err := kustomize.ValidatePlaintextEnv(e.Name, e.Value); err != nil {
					return nil, errx.Validation(err.Error())
				}
			}
		}
		req.Envs = in.Envs
		req.ReplaceAllLiteralEnvs = in.ReplaceAllLiteralEnvs
		manifestChange = true
	}
	if in.ReadinessProbe != nil {
		probeUnchanged := (!in.ReadinessProbe.Enabled && (sum.ReadinessProbe == nil || !sum.ReadinessProbe.Enabled)) ||
			in.ReadinessProbe.Equal(sum.ReadinessProbe)
		if !probeUnchanged {
			req.ReadinessProbe = in.ReadinessProbe
			manifestChange = true
		}
	}
	syncChange := (in.AutoSync != nil && *in.AutoSync != t.binding.AutoSync) || (in.SelfHeal != nil && *in.SelfHeal != t.binding.SelfHeal)
	if !manifestChange && !syncChange {
		return nil, errx.Validation("部署配置没有变化，无需提交")
	}
	var result *ConfigChangeResult
	if manifestChange {
		baseToken := effectiveBaseCommit(in.BaseCommitSHA, in.LastCommitID)
		if baseToken == "" {
			return nil, errx.Validation("缺少文件版本（last_commit_id）")
		}
		kust, _, _, err := kustomize.ApplyPatchUpdate(snap.files, req)
		if err != nil {
			return nil, errx.Validation("生成部署配置补丁失败: " + err.Error())
		}
		next := make(map[string]string, len(snap.files))
		for k, v := range snap.files {
			next[k] = v
		}
		next["kustomization.yaml"] = kust
		summary := strings.TrimSpace(in.Description)
		if summary == "" {
			summary = "update deployment config"
		}
		result, err = s.submitConfigChange(ctx, t, snap, next, baseToken, model.DeploymentChangeTypeConfig, summary, operator)
		if err != nil {
			return nil, err
		}
	}
	if syncChange {
		if err := s.updateBindingSyncPolicy(ctx, t, in.AutoSync, in.SelfHeal); err != nil {
			return nil, err
		}
		if result == nil {
			result = &ConfigChangeResult{}
		}
	}
	return result, nil
}

// RestartApplication 滚动重启：写入 kubectl.kubernetes.io/restartedAt 注解补丁，
// 免审批环境直写 GitLab 并落 change_type="restart" 部署记录，生产/审批环境生成 pending_approval 审批单。
func (s *ApplicationService) RestartApplication(ctx context.Context, appID, envID, reason, operator string) (*ConfigChangeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	t, err := s.resolveEnvAppTarget(ctx, appID, envID)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	sum, err := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		return nil, errx.Validation("Kustomize 清单无法渲染: " + err.Error())
	}
	now := time.Now().UTC().Format(time.RFC3339)
	kust, _, _, err := kustomize.ApplyPatchUpdate(snap.files, kustomize.PatchUpdateRequest{
		Header: t.header(), WorkloadKind: t.binding.EffectiveWorkloadKind(), WorkloadName: t.binding.EffectiveWorkloadName(t.app.Name),
		TargetContainer: sum.TargetContainer, HPAManaged: t.binding.HPAManaged, RestartedAt: &now,
	})
	if err != nil {
		return nil, errx.Validation("生成重启补丁失败: " + err.Error())
	}
	next := make(map[string]string, len(snap.files))
	for k, v := range snap.files {
		next[k] = v
	}
	next["kustomization.yaml"] = kust
	summary := "rolling restart at " + now
	if r := strings.TrimSpace(reason); r != "" {
		summary = "rolling restart: " + r
	}
	return s.submitConfigChange(ctx, t, snap, next, snap.token, model.DeploymentChangeTypeRestart, summary, operator)
}

// UpdateGitOpsSyncPolicy 更新应用在指定环境的 auto_sync / self_heal 策略，并同步更新 ArgoCD Application syncPolicy.automated。
func (s *ApplicationService) UpdateGitOpsSyncPolicy(ctx context.Context, appID, envID string, autoSync, selfHeal *bool) (*model.GitOpsBinding, error) {
	envID = strings.TrimSpace(envID)
	if envID == "" {
		return nil, errx.Validation("environment_id 必填")
	}
	if autoSync == nil && selfHeal == nil {
		return nil, errx.Validation("请至少指定 auto_sync 或 self_heal")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	t, err := s.resolveEnvAppTarget(ctx, appID, envID)
	if err != nil {
		return nil, err
	}
	if err := s.updateBindingSyncPolicy(ctx, t, autoSync, selfHeal); err != nil {
		return nil, err
	}
	s.refreshArgoAppForGitOpsBinding(ctx, t.env, t.app, t.binding)
	return t.binding.ToBinding(), nil
}

// updateBindingSyncPolicy 更新绑定行 auto_sync/self_heal 并同步 ArgoCD syncPolicy.automated（ArgoCD 写失败不落库）。
func (s *ApplicationService) updateBindingSyncPolicy(ctx context.Context, t *envAppTarget, autoSync, selfHeal *bool) error {
	row := *t.binding
	if autoSync != nil {
		row.AutoSync = *autoSync
	}
	if selfHeal != nil {
		row.SelfHeal = *selfHeal
		// ArgoCD 的 selfHeal 依赖 syncPolicy.automated：仅开启 selfHeal 且未显式关闭 autoSync 时自动联动开启 autoSync
		if *selfHeal && autoSync == nil {
			row.AutoSync = true
		}
	}
	if !row.AutoSync {
		row.SelfHeal = false
	}
	if strings.TrimSpace(t.env.ArgoCDURL) != "" {
		client, err := s.driftArgoClient(t.env)
		if err != nil {
			return err
		}
		name := strings.TrimSpace(row.ArgoCDApplication)
		if name == "" {
			name = ArgoCDApplicationName(t.app.Name, t.env.Name)
		}
		project := strings.TrimSpace(row.Project)
		if project == "" {
			project = t.env.EffectiveArgoCDProject()
		}
		live, err := client.GetApplicationInProject(ctx, name, project)
		if err != nil && !errors.Is(err, argocd.ErrApplicationNotFound) {
			return errx.ServiceUnavailableDetail("读取 ArgoCD 应用失败: ", err)
		}
		if err == nil {
			before := deepCloneAny(live["spec"])
			setAutomatedPolicy(live, row.AutoSync, row.SelfHeal)
			if perr := client.PatchApplicationSpecInProject(ctx, name, project, live, before, live["spec"]); perr != nil {
				return errx.ServiceUnavailableDetail("写入 ArgoCD 同步策略失败: ", perr)
			}
		}
	}
	if err := s.gitopsBindings.Save(ctx, &row); err != nil {
		return err
	}
	*t.binding = row
	return nil
}

// setAutomatedPolicy 设置/移除 spec.syncPolicy.automated（prune 与 selfHeal 同步）。
func setAutomatedPolicy(manifest map[string]any, autoSync, selfHeal bool) {
	spec, _ := manifest["spec"].(map[string]any)
	if spec == nil {
		spec = map[string]any{}
		manifest["spec"] = spec
	}
	policy, _ := spec["syncPolicy"].(map[string]any)
	if policy == nil {
		policy = map[string]any{}
		spec["syncPolicy"] = policy
	}
	if !autoSync {
		delete(policy, "automated")
		return
	}
	policy["automated"] = map[string]any{"prune": true, "selfHeal": selfHeal}
}

// loadDeploymentConfig 装配展示用部署配置(stale-while-revalidate):只读库内快照即时返回，
// 快照缺失时标记"尚未同步"并触发异步补齐，过期时先返回旧值再异步刷新。
func (s *ApplicationService) loadDeploymentConfig(ctx context.Context, app *model.Application) {
	if app.DeploymentConfigSnapshot != nil {
		app.DeploymentConfig = app.DeploymentConfigSnapshot
	} else {
		app.DeploymentConfigError = notSyncedDeploymentConfigMessage
	}
	if snapshotNeedsRefresh(app) {
		s.scheduleSnapshotRefresh(app.ID)
	}
}

// loadDeploymentConfigs 装配列表部署配置:全部读库内快照(内存操作)
func (s *ApplicationService) loadDeploymentConfigs(ctx context.Context, apps []model.Application) {
	for i := range apps {
		s.loadDeploymentConfig(ctx, &apps[i])
	}
}
