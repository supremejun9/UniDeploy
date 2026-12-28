package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
)

var errDeploymentTargetDrift = errors.New("发布目标归属无法确认")

func deploymentObservationTarget(record *model.DeploymentRecord, binding *model.GitOpsBinding) (model.DeploymentTarget, error) {
	if record.Application == nil || record.Environment == nil {
		return model.DeploymentTarget{}, fmt.Errorf("%w：应用或环境已删除", errDeploymentTargetDrift)
	}
	var target model.DeploymentTarget
	var err error
	if record.Target == nil && record.GitOpsImage != "" {
		// 早期按完整镜像跟踪的接管记录没有持久化 chart/branch，以仍匹配的接管绑定补齐；
		// 毕业后 takeover 已清空，用毕业环境的 GitOps 绑定补齐（旧 Argo 名保留在绑定中）
		graduatedBinding := binding != nil && binding.EnvironmentID == record.EnvironmentID
		if !isTakeoverEnv(record.Application, record.EnvironmentID) && !graduatedBinding {
			return target, errDeploymentTargetDrift
		}
		target, err = resolveDeploymentTarget(record.Application, record.Environment, stringValue(record.Path), stringValue(record.TargetRevision), binding)
		if err == nil && record.ArgoCDApplicationName != target.Name {
			err = errDeploymentTargetDrift
		}
	} else {
		target, err = deploymentTargetForRecord(record, record.Application, record.Environment, binding)
	}
	if err != nil || target.Name == "" || target.Project == "" || target.ArgoURL == "" {
		if err == nil {
			err = errors.New("发布绑定缺少 ArgoCD 地址、应用名或项目")
		}
		return model.DeploymentTarget{}, fmt.Errorf("%w：%v", errDeploymentTargetDrift, err)
	}
	return target, nil
}

func readDeploymentApplication(ctx context.Context, client *argocd.Client, record *model.DeploymentRecord, target model.DeploymentTarget) (map[string]any, map[string]any, error) {
	live, err := client.GetApplicationInProject(ctx, target.Name, target.Project)
	if err != nil {
		return nil, nil, err
	}
	source, err := liveDeploymentSource(live, deploymentSpec(target, record.Application, record.ImageTag), true)
	if err == nil {
		err = checkDeploymentArgoUID(live, target.ArgoUID)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w：%v", errDeploymentTargetDrift, err)
	}
	return live, source, nil
}

func sameDeploymentDestination(a, b model.DeploymentTarget) bool {
	return a.ArgoURL == b.ArgoURL && a.Project == b.Project && a.Name == b.Name &&
		a.Namespace == b.Namespace && a.ClusterURL == b.ClusterURL && a.Server == b.Server
}

func liveDeploymentSource(live map[string]any, target argocd.ApplicationSpec, exactSource bool) (map[string]any, error) {
	conflict := errx.Conflict("ArgoCD 应用的项目、目标或来源与本次发布不一致")
	meta, _ := live["metadata"].(map[string]any)
	spec, _ := live["spec"].(map[string]any)
	dest, _ := spec["destination"].(map[string]any)
	if meta["name"] != target.Name || meta["deletionTimestamp"] != nil || spec["project"] != target.Project ||
		dest["server"] != target.DestinationServer || dest["namespace"] != target.DestinationNamespace {
		return nil, conflict
	}
	source, _ := spec["source"].(map[string]any)
	prefix := ""
	if sources, _ := spec["sources"].([]any); len(sources) > 0 {
		if source != nil || len(sources) != 2 || len(target.ValuesFiles) != 1 {
			return nil, conflict
		}
		var values map[string]any
		for _, raw := range sources {
			part, _ := raw.(map[string]any)
			if part["ref"] == "values" {
				values = part
			} else {
				source = part
			}
		}
		if values == nil || values["repoURL"] != target.RepoURL || values["targetRevision"] != target.TargetRevision ||
			values["path"] != nil || values["chart"] != nil || values["helm"] != nil {
			return nil, conflict
		}
		prefix = "$values/"
	}
	if source == nil || source["repoURL"] != target.RepoURL || source["ref"] != nil || source["chart"] != nil {
		return nil, conflict
	}
	if target.Kustomize {
		if source["helm"] != nil || source["targetRevision"] != target.TargetRevision || source["path"] != target.Path {
			return nil, conflict
		}
		return source, nil
	}
	if (exactSource || len(target.ValuesFiles) != 0) && (source["targetRevision"] != target.TargetRevision || source["path"] != target.Path) {
		return nil, conflict
	}
	if exactSource || len(target.ValuesFiles) != 0 {
		helm, _ := source["helm"].(map[string]any)
		files, ok := helm["valueFiles"].([]any)
		if (helm["valueFiles"] != nil && !ok) || len(files) != len(target.ValuesFiles) {
			return nil, conflict
		}
		for i, path := range target.ValuesFiles {
			if prefix != "" {
				path = prefix + strings.TrimPrefix(path, "../../")
			}
			if files[i] != path {
				return nil, conflict
			}
		}
	}
	return source, nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func deploymentSpec(target model.DeploymentTarget, app *model.Application, tag string) argocd.ApplicationSpec {
	spec := deploymentTargetSpec(target)
	spec.ImageTag, spec.Replicas = tag, app.DefaultReplicas
	return spec
}

func deploymentTargetSpec(target model.DeploymentTarget) argocd.ApplicationSpec {
	spec := argocd.ApplicationSpec{
		Name: target.Name, Project: target.Project, RepoURL: target.RepoURL, TargetRevision: target.Revision, Path: target.Path,
		DestinationNamespace: target.Namespace, DestinationServer: target.Server, ReleaseName: target.ReleaseName,
	}
	if target.ValuesPath != "" {
		autoSync, selfHeal := target.AutoSync, target.SelfHeal
		spec.Kustomize = true
		spec.PureGitOps = true
		spec.UseValuesReplicas = true
		spec.HPAManaged = target.HPAManaged
		spec.AutoSync = &autoSync
		spec.SelfHeal = &selfHeal
	}
	return spec
}

// updateDeploymentApplication 写入 ArgoCD 应用；changed 表示本次是否真正改动了 spec。
// 同 Tag 重部署时 changed=false：调用方据此跳过「等待新 rollout」，直接复用当前健康状态（B12）。
// v2.0 Kustomize / PureGitOps：镜像版本由 Git kustomization.yaml 承载，不向 ArgoCD 写入 image.tag 参数。
func (s *DeploymentService) updateDeploymentApplication(ctx context.Context, client *argocd.Client, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec, uid string, force, approved bool) (bool, error) {
	allowNS := env.AllowCreateNamespace
	spec.AllowCreateNamespace = &allowNS
	spec.ApplicationID = app.ID
	spec.EnvironmentID = env.ID
	spec.EnvironmentName = env.Name
	imageOnly := approved && !spec.Kustomize
	patchTag := spec.ImageTag
	if spec.PureGitOps {
		patchTag = ""
	}
	changed := false
	err := client.EnsureApplicationChecked(ctx, spec, false, func(live, desired map[string]any) (bool, error) {
		change, err := func() (bool, error) {
			if err := checkDeploymentArgoUID(live, uid); err != nil {
				return false, err
			}
			source, err := liveDeploymentSource(live, spec, imageOnly || spec.Kustomize)
			if err != nil {
				return false, err
			}
			if imageOnly {
				return argocd.PatchDeploymentImage(source, patchTag, spec.ImagePullSecret, spec.ImagePullSecretIndex)
			}
			desiredSpec, _ := desired["spec"].(map[string]any)
			mergedSpec := make(map[string]any, len(desiredSpec)+1)
			for key, value := range desiredSpec {
				mergedSpec[key] = value
			}
			// 免管规则只存在于 ArgoCD 应用 live spec，desired 模板不渲染它；
			// 重建 spec 时必须原样保留，且不改写重试共享的 desired
			if _, has := mergedSpec["ignoreDifferences"]; !has {
				if liveSpec, ok := live["spec"].(map[string]any); ok {
					if rules, ok := liveSpec["ignoreDifferences"]; ok {
						mergedSpec["ignoreDifferences"] = rules
					}
				}
			}
			if reflect.DeepEqual(live["spec"], mergedSpec) {
				return false, nil
			}
			live["spec"] = mergedSpec
			return true, nil
		}()
		if err == nil && change {
			changed = true
		}
		return change, err
	}, func(live map[string]any) error {
		if err := checkDeploymentArgoUID(live, uid); err != nil {
			return err
		}
		if err := verifyDeploymentImageSpec(live, spec); err != nil {
			return err
		}
		if !imageOnly && spec.AutomatedEnabled() && !liveHasAutomatedSync(live) {
			return errx.Conflict("ArgoCD 应用尚未启用自动同步")
		}
		return nil
	})
	return changed, err
}

func liveHasAutomatedSync(live map[string]any) bool {
	spec, _ := live["spec"].(map[string]any)
	policy, _ := spec["syncPolicy"].(map[string]any)
	automated, ok := policy["automated"].(map[string]any)
	return ok && automated["enabled"] != false
}

func rollbackDeploymentSource(live map[string]any, spec argocd.ApplicationSpec, exactSource, requireMigrated bool) (map[string]any, error) {
	source, err := liveDeploymentSource(live, spec, exactSource)
	if err != nil {
		return nil, err
	}
	if requireMigrated && !spec.Kustomize {
		migrated := liveHasAutomatedSync(live)
		if !spec.PureGitOps {
			migrated = migrated && helmSourceParameter(source, "image.tag") != ""
		}
		if !migrated {
			return nil, errx.Conflict("接管应用尚未迁移到平台发布形态，请先完成首次发布")
		}
	}
	return source, nil
}

func verifyDeploymentImageSpec(live map[string]any, spec argocd.ApplicationSpec) error {
	source, err := liveDeploymentSource(live, spec, true)
	if err != nil {
		return err
	}
	if spec.Kustomize {
		return nil
	}
	wantTag := spec.ImageTag
	if spec.PureGitOps {
		wantTag = ""
	}
	if helmSourceParameter(source, "image.tag") != wantTag ||
		helmSourceParameter(source, argocd.ImagePullSecretParamKeyAt(spec.ImagePullSecretIndex)) != spec.ImagePullSecret {
		return errx.Conflict("ArgoCD 尚未确认本次镜像或拉取凭证配置")
	}
	return nil
}

func helmSourceParameter(source map[string]any, key string) string {
	return argocd.HelmParameterValue(map[string]any{"spec": map[string]any{"source": source}}, key)
}

func matchesGitOpsImage(record *model.DeploymentRecord, status *argocd.ApplicationStatus) bool {
	if record.GitOpsImage == "" {
		return false
	}
	for _, image := range status.Images {
		if image == record.GitOpsImage {
			return true
		}
	}
	return false
}

func matchesDeploymentImage(ctx context.Context, record *model.DeploymentRecord, status *argocd.ApplicationStatus, env *model.Environment) (bool, error) {
	if matchesGitOpsImage(record, status) {
		return true, nil
	}
	if len(status.Images) > 0 || record.GitOpsImage == "" || record.Application == nil || record.Application.Takeover == nil {
		return false, nil
	}
	b := record.Application.Takeover
	if b.EnvironmentID != record.EnvironmentID || b.ArgoCDApplication != record.ArgoCDApplicationName {
		return false, nil
	}
	workloadName := recordEffectiveWorkloadName(record, nil, record.Application.Name)
	return k8s.DeploymentHasImage(ctx, []byte(env.K8sKubeconfig), b.Namespace, workloadName, record.GitOpsImage, status.Health == model.ArgoHealthHealthy && status.Sync == model.ArgoSyncSynced)
}
