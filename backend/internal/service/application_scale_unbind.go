package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

// validateProjectGroupID 校验可选 project_id 为合法 UUID 且指向存在的活跃项目组。
func (s *ApplicationService) validateProjectGroupID(ctx context.Context, projectID string) (string, error) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return "", nil
	}
	if _, err := uuid.Parse(pid); err != nil {
		return "", errx.Validation("项目组 ID 格式非法")
	}
	if s.projectGroups != nil {
		if _, err := s.projectGroups.FindByID(ctx, pid); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return "", errx.Validation("所选项目组不存在或已删除")
			}
			return "", err
		}
	}
	return pid, nil
}

// attachEnvVersionMatrix 批量为当前页应用装配按环境 sort_order ASC 排序的多环境版本矩阵（零 N+1 查询）。
func (s *ApplicationService) attachEnvVersionMatrix(ctx context.Context, items []model.Application) error {
	if len(items) == 0 || s.envs == nil {
		return nil
	}
	appIDs := make([]string, 0, len(items))
	for i := range items {
		items[i].EnvVersions = nil
		if items[i].ID != "" {
			appIDs = append(appIDs, items[i].ID)
		}
	}
	if len(appIDs) == 0 {
		return nil
	}

	activeTrue := true
	envs, err := s.envs.List(ctx, repository.EnvironmentListFilter{IsActive: &activeTrue})
	if err != nil {
		return err
	}
	envByID := make(map[string]model.Environment, len(envs))
	promoteNext := make(map[string]string, len(envs))
	for _, e := range envs {
		envByID[e.ID] = e
		if e.PromoteFromEnvID != nil && *e.PromoteFromEnvID != "" {
			if _, exists := promoteNext[*e.PromoteFromEnvID]; !exists {
				promoteNext[*e.PromoteFromEnvID] = e.ID
			}
		}
	}

	bindingsByApp := make(map[string][]model.ApplicationGitOpsBinding, len(appIDs))
	if s.gitopsBindings != nil {
		rows, berr := s.gitopsBindings.ListByAppIDs(ctx, appIDs)
		if berr != nil {
			return berr
		}
		for _, row := range rows {
			bindingsByApp[row.ApplicationID] = append(bindingsByApp[row.ApplicationID], row)
		}
	}

	latestDeploys, err := s.apps.LatestDeploymentsByAppAndEnv(ctx, appIDs)
	if err != nil {
		return err
	}

	for i := range items {
		app := &items[i]
		// 汇总运行态按环境名/命名空间索引（若 with_runtime=true 已加载）
		runtimeByEnvNS := make(map[string]model.ApplicationRuntimeLocation)
		runtimeByEnv := make(map[string]model.ApplicationRuntimeLocation)
		if app.RuntimeStatus != nil {
			for _, loc := range app.RuntimeStatus.Locations {
				runtimeByEnvNS[loc.EnvironmentName+"|"+loc.Namespace] = loc
				if _, ok := runtimeByEnv[loc.EnvironmentName]; !ok {
					runtimeByEnv[loc.EnvironmentName] = loc
				}
			}
		}

		// 收集该应用涉及的环境：优先取绑定行，补充 DeploymentLocations
		seenEnv := make(map[string]bool)
		versions := make([]model.ApplicationEnvVersion, 0, len(bindingsByApp[app.ID]))

		buildEntry := func(env model.Environment, ns, workloadName string, hpaManaged bool) model.ApplicationEnvVersion {
			entry := model.ApplicationEnvVersion{
				EnvironmentID:    env.ID,
				EnvironmentName:  env.Name,
				IsProduction:     env.IsProduction,
				EnvType:          env.EnvType,
				SortOrder:        env.SortOrder,
				Namespace:        ns,
				WorkloadName:     workloadName,
				HPAManaged:       hpaManaged,
				HealthStatus:     model.RuntimeUnknown,
				PromoteNextEnvID: promoteNext[env.ID],
			}
			if dep, ok := latestDeploys[app.ID+"|"+env.ID]; ok {
				entry.DeploymentID = dep.DeploymentID
				entry.ImageTag = dep.ImageTag
				entry.ImageDigest = dep.ImageDigest
				entry.DeploymentStatus = dep.DeploymentStatus
				ts := dep.DeployedAt
				entry.DeployedAt = &ts
			}
			loc, hasLoc := runtimeByEnvNS[env.Name+"|"+ns]
			if !hasLoc {
				loc, hasLoc = runtimeByEnv[env.Name]
			}
			if hasLoc && loc.Error == "" {
				if !loc.NotFound {
					d, r := loc.DesiredReplicas, loc.ReadyReplicas
					entry.DesiredReplicas = &d
					entry.ReadyReplicas = &r
					switch {
					case d == 0 && r == 0:
						entry.IsSleeping = true
						entry.HealthStatus = model.RuntimeSleeping
					case r < d:
						entry.HealthStatus = model.RuntimeUnhealthy
					default:
						entry.HealthStatus = model.RuntimeHealthy
					}
				} else {
					entry.HealthStatus = model.RuntimeUnknown
				}
			}
			return entry
		}

		for _, b := range bindingsByApp[app.ID] {
			env, ok := envByID[b.EnvironmentID]
			if !ok {
				continue
			}
			seenEnv[env.ID] = true
			ns := strings.TrimSpace(b.Namespace)
			if ns == "" {
				ns = app.Name
			}
			versions = append(versions, buildEntry(env, ns, b.EffectiveWorkloadName(app.Name), b.HPAManaged))
		}
		for _, loc := range app.DeploymentLocations {
			if seenEnv[loc.EnvironmentID] {
				continue
			}
			env, ok := envByID[loc.EnvironmentID]
			if !ok {
				continue
			}
			seenEnv[env.ID] = true
			versions = append(versions, buildEntry(env, loc.Namespace, app.Name, false))
		}

		sort.Slice(versions, func(a, b int) bool {
			if versions[a].SortOrder != versions[b].SortOrder {
				return versions[a].SortOrder < versions[b].SortOrder
			}
			return versions[a].EnvironmentName < versions[b].EnvironmentName
		})
		app.EnvVersions = versions
	}
	return nil
}

// GetAppEnvPermissions 返回应用在指定环境下的完整操作权限矩阵（供前端 <DisabledWithReason> 消费）。
func (s *ApplicationService) GetAppEnvPermissions(ctx context.Context, appID, envID string, user middleware.CurrentUser) (*AppEnvPermissionMatrix, error) {
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	envID = strings.TrimSpace(envID)
	if envID == "" {
		return nil, errx.Validation("environment_id 必填")
	}
	if _, err := uuid.Parse(envID); err != nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	return EvaluateAppEnvPermissions(ctx, s.memberGate, s.perms, user, app, env)
}

// CheckEnvPermission 写路径统一调用：按应用 ID 与环境 ID 校验用户在目标环境能否执行指定操作。
func (s *ApplicationService) CheckEnvPermission(ctx context.Context, appID, envID string, user middleware.CurrentUser, action string, opts ...EnvPermissionOptions) error {
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return errx.NotFound("应用不存在")
		}
		return err
	}
	resolvedEnvID := strings.TrimSpace(envID)
	if resolvedEnvID == "" && s.gitopsBindings != nil {
		if rows, berr := s.gitopsBindings.ListByApp(ctx, app.ID); berr == nil && len(rows) == 1 {
			resolvedEnvID = rows[0].EnvironmentID
		}
	}
	if resolvedEnvID == "" {
		return errx.Validation("请指定目标环境（environment_id）")
	}
	if _, err := uuid.Parse(resolvedEnvID); err != nil {
		return errx.NotFound("目标环境不存在")
	}
	env, err := s.envs.FindByID(ctx, resolvedEnvID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return errx.NotFound("目标环境不存在")
		}
		return err
	}
	return EnforceAppEnvPermission(ctx, s.memberGate, s.perms, user, app, env, action, opts...)
}

// ScaleApplicationInput 非生产环境一键停机休眠 / 恢复运行输入。
type ScaleApplicationInput struct {
	EnvironmentID string `json:"environment_id"`
	Action        string `json:"action"` // "sleep" | "wake"
	Replicas      *int   `json:"replicas,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// ScaleApplication 一键停机休眠（replicas -> 0，记住 last_nonzero_replicas）或按原副本数恢复运行。
// 生产环境禁止休眠；需审批环境生成 pending_approval 配置变更单，免审批环境直写并落 change_type="scale" 部署记录。
func (s *ApplicationService) ScaleApplication(ctx context.Context, appID string, in ScaleApplicationInput, user middleware.CurrentUser) (*ConfigChangeResult, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action != "sleep" && action != "wake" {
		return nil, errx.Validation("action 仅支持 sleep 或 wake")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	t, err := s.resolveEnvAppTarget(ctx, appID, in.EnvironmentID)
	if err != nil {
		return nil, err
	}
	if err := EnforceAppEnvPermission(ctx, s.memberGate, s.perms, user, t.app, t.env, EnvActionScale); err != nil {
		return nil, err
	}
	if t.env.IsHost() {
		return nil, errx.Validation("Docker 主机环境不支持休眠/恢复操作")
	}
	if t.binding.HPAManaged {
		return nil, errx.Validation("该工作负载副本数由 HPA 托管，不能通过平台执行休眠/恢复")
	}
	if t.binding.EffectiveWorkloadKind() == model.WorkloadKindCronJob {
		return nil, errx.Validation("CronJob 类型工作负载不支持扩缩容或休眠/恢复操作")
	}
	if action == "sleep" && t.env.IsProduction {
		return nil, errx.Forbidden("生产环境禁止停机休眠")
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	sum, err := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		return nil, errx.Validation("Kustomize 清单无法渲染: " + err.Error())
	}

	var targetReplicas int32
	var summary string
	persistLastNonzeroReplicas := 0
	if action == "sleep" {
		if sum.Replicas > 0 {
			persistLastNonzeroReplicas = int(sum.Replicas)
		}
		targetReplicas = 0
		summary = "scale to 0 (sleep)"
		if r := strings.TrimSpace(in.Reason); r != "" {
			summary = "scale to 0 (sleep): " + r
		}
	} else {
		desired := t.binding.LastNonzeroReplicas
		if in.Replicas != nil && *in.Replicas > 0 {
			desired = *in.Replicas
		}
		if desired <= 0 {
			desired = 1
		}
		targetReplicas = int32(desired)
		persistLastNonzeroReplicas = desired
		summary = fmt.Sprintf("wake to %d replicas", desired)
		if r := strings.TrimSpace(in.Reason); r != "" {
			summary = fmt.Sprintf("wake to %d replicas: %s", desired, r)
		}
	}

	kust, _, _, err := kustomize.ApplyPatchUpdate(snap.files, kustomize.PatchUpdateRequest{
		Header:          t.header(),
		WorkloadKind:    t.binding.EffectiveWorkloadKind(),
		WorkloadName:    t.binding.EffectiveWorkloadName(t.app.Name),
		TargetContainer: sum.TargetContainer,
		HPAManaged:      false,
		Replicas:        &targetReplicas,
	})
	if err != nil {
		return nil, errx.Validation("生成扩缩容补丁失败: " + err.Error())
	}
	next := make(map[string]string, len(snap.files))
	for k, v := range snap.files {
		next[k] = v
	}
	next["kustomization.yaml"] = kust

	res, err := s.submitConfigChange(ctx, t, snap, next, snap.token, model.DeploymentChangeTypeScale, summary, user.Username)
	if err != nil {
		return nil, err
	}
	if persistLastNonzeroReplicas > 0 {
		if uerr := s.gitopsBindings.UpdateLastNonzeroReplicas(ctx, t.binding.ID, persistLastNonzeroReplicas); uerr != nil {
			return nil, uerr
		}
		t.binding.LastNonzeroReplicas = persistLastNonzeroReplicas
	}
	// 失效该位置的运行态缓存，使列表页尽快展示休眠/恢复后的真实副本态
	if s.runtimeCache != nil {
		s.runtimeCache.clear()
	}
	return res, nil
}

// UnbindEnvironmentInput 单环境解绑请求参数（默认非级联仅解除纳管，保留集群现网负载）。
type UnbindEnvironmentInput struct {
	DestroyWorkload bool   `json:"destroy_workload"`
	ConfirmName     string `json:"confirm_name"`
	Reason          string `json:"reason"`
}

// UnbindEnvironmentResult 单环境解绑结果摘要。
type UnbindEnvironmentResult struct {
	ApplicationID   string   `json:"application_id"`
	EnvironmentID   string   `json:"environment_id"`
	EnvironmentName string   `json:"environment_name"`
	ArgoAppDeleted  string   `json:"argo_app_deleted,omitempty"`
	CascadeDestroy  bool     `json:"cascade_destroy"`
	GitFilesDeleted []string `json:"git_files_deleted,omitempty"`
}

// UnbindEnvironment 单环境解绑：严格按 §1.3 #6 顺序执行：
// ① 非级联删除该环境的 ArgoCD Application（仅管理员显式传 destroy_workload=true + confirm_name==app.Name 时才 cascade=true）并核验 404 不存在
// → ② 清理 GitLab 仅该环境对应的 envs/<env>/<app>/ 目录
// → ③ 软删除 application_gitops_bindings 中该单行记录（绝不影响该应用其他环境）。
func (s *ApplicationService) UnbindEnvironment(ctx context.Context, appID, envID string, in UnbindEnvironmentInput, user middleware.CurrentUser) (*UnbindEnvironmentResult, error) {
	appID, envID = strings.TrimSpace(appID), strings.TrimSpace(envID)
	if _, err := uuid.Parse(envID); err != nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if s.envs == nil || s.gitopsBindings == nil {
		return nil, errx.ServiceUnavailable("环境或绑定仓储未装配")
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if err := EnforceAppEnvPermission(ctx, s.memberGate, s.perms, user, app, env, EnvActionUnbind); err != nil {
		return nil, err
	}
	if in.DestroyWorkload {
		if !user.IsAdmin() {
			return nil, errx.Forbidden("仅管理员可执行销毁集群负载的级联解绑")
		}
		if strings.TrimSpace(in.ConfirmName) != app.Name {
			return nil, errx.Validation("销毁集群工作负载须输入完整应用名确认: " + app.Name)
		}
	}
	binding, err := s.gitopsBindings.Find(ctx, app.ID, env.ID)
	if err != nil {
		return nil, err
	}
	if binding == nil {
		return nil, errx.NotFound("该应用尚未绑定环境 " + env.Name)
	}
	if err := s.ensureNoActiveDeployment(ctx, app.ID, env.ID, "解绑环境"); err != nil {
		return nil, err
	}

	opCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	res := &UnbindEnvironmentResult{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		EnvironmentName: env.Name,
		CascadeDestroy:  in.DestroyWorkload,
	}

	if !env.IsHost() {
		// ① 先摘除 ArgoCD Application（默认 cascade=false 非级联）并核验 404 已不存在
		argoName := strings.TrimSpace(binding.ArgoCDApplication)
		if argoName == "" {
			argoName = ArgoCDApplicationName(app.Name, env.Name)
		}
		project := strings.TrimSpace(binding.Project)
		if project == "" {
			project = env.EffectiveArgoCDProject()
		}
		if strings.TrimSpace(env.ArgoCDURL) != "" && s.argo != nil {
			client := s.argo(env)
			_, gerr := client.GetApplicationInProject(opCtx, argoName, project)
			if gerr == nil {
				if derr := client.DeleteApplicationWithCascade(opCtx, argoName, project, in.DestroyWorkload); derr != nil {
					return nil, errx.Conflict("删除 ArgoCD 应用失败，解绑已中止以保护线上负载: " + derr.Error())
				}
				wait := 10 * time.Second
				if in.DestroyWorkload {
					wait = 30 * time.Second
				}
				if verr := confirmLiveCleanupArgoAbsentWait(opCtx, client, argoName, project, wait); verr != nil {
					return nil, verr
				}
				res.ArgoAppDeleted = argoName
			} else if !errors.Is(gerr, argocd.ErrApplicationAbsent) && !errors.Is(gerr, argocd.ErrApplicationNotFound) {
				return nil, errx.ServiceUnavailableDetail("查询 ArgoCD 应用失败，解绑已中止: ", gerr)
			}
		}

		// ② 清理 GitLab 仅该环境对应的 envs/<env>/<app>/ 目录
		dir := binding.EffectiveKustomizePath(env.Name, app.Name)
		if strings.TrimSpace(binding.RepoURL) != "" && strings.TrimSpace(binding.Revision) != "" &&
			kustomize.IsManagedEnvAppDir(dir, env.Name, app.Name) && s.gitlabs != nil {
			gitClient, projectID, cerr := s.gitopsClientForRepo(opCtx, binding.RepoURL)
			if cerr != nil {
				return nil, cerr
			}
			lockKey := gitopsLockTarget(binding.RepoURL, binding.Revision)
			lockCtx, release, lerr := lockGitOpsRepo(opCtx, s.gitOpsLocker, lockKey)
			if lerr != nil {
				return nil, lerr
			}
			defer release()
			gitCtx, gitCancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
			defer gitCancel()

			blobPaths, terr := listEnvAppDirBlobs(gitCtx, gitClient, projectID, dir, binding.Revision)
			if terr != nil && !errors.Is(terr, gitlab.ErrNotFound) {
				return nil, errx.Conflict("读取 GitOps 环境目录失败，解绑已中止: " + terr.Error())
			}
			if terr == nil && len(blobPaths) > 0 {
				actions := make([]gitlab.CommitAction, 0, len(blobPaths))
				for _, p := range blobPaths {
					actions = append(actions, gitlab.CommitAction{Action: "delete", FilePath: p})
				}
				summary := "unbind environment " + env.Name
				if r := strings.TrimSpace(in.Reason); r != "" {
					summary = "unbind environment: " + r
				}
				msg := kustomize.FormatCommitMessage("unbind", env.Name, app.Name, summary, user.Username)
				if _, werr := gitClient.CommitFiles(gitCtx, projectID, binding.Revision, msg, actions); werr != nil {
					return nil, errx.Conflict("清理 GitOps 环境目录失败，解绑已中止: " + werr.Error())
				}
				res.GitFilesDeleted = append(res.GitFilesDeleted, blobPaths...)
			}
		}
	}

	// ③ 软删除 application_gitops_bindings 中该单行记录（绝不影响该应用其他环境）及该环境的加密业务 Secret 记录
	if err := s.gitopsBindings.DeleteByAppAndEnv(opCtx, app.ID, env.ID); err != nil {
		return nil, err
	}
	if s.secrets != nil {
		if err := s.secrets.DeleteByAppAndEnv(opCtx, app.ID, env.ID); err != nil {
			return nil, err
		}
	} else if s.apps != nil {
		if err := s.apps.DeleteSecretsByAppAndEnv(opCtx, app.ID, env.ID); err != nil {
			return nil, err
		}
	}
	s.notifyEnvCountsChanged()
	s.notifyDriftChanged(env.ID)
	if s.runtimeCache != nil {
		s.runtimeCache.clear()
	}
	return res, nil
}

// listEnvAppDirBlobs 递归列出受管环境目录（含 configs/ 等子目录）下的全部 blob 文件路径，
// 防止解绑或删除应用时遗留孤儿 configs/* 文件。
func listEnvAppDirBlobs(ctx context.Context, client *gitlab.Client, projectID, dir, ref string) ([]string, error) {
	var blobs []string
	queue := []string{dir}
	visited := map[string]struct{}{dir: {}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		entries, err := client.ListTreeEntries(ctx, projectID, cur, ref)
		if err != nil {
			if errors.Is(err, gitlab.ErrNotFound) && cur == dir {
				return nil, gitlab.ErrNotFound
			}
			if errors.Is(err, gitlab.ErrNotFound) {
				continue
			}
			return nil, err
		}
		for _, e := range entries {
			switch e.Type {
			case "blob":
				if e.Path != "" {
					blobs = append(blobs, e.Path)
				}
			case "tree":
				if e.Path != "" {
					if _, seen := visited[e.Path]; !seen {
						visited[e.Path] = struct{}{}
						queue = append(queue, e.Path)
					}
				}
			}
		}
	}
	sort.Strings(blobs)
	return blobs, nil
}
