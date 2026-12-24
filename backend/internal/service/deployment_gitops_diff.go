package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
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
		spec.ValuesFiles = []string{"../../" + target.ValuesPath}
		spec.UseValuesReplicas = true
		spec.PureGitOps = true
	}
	return spec
}

// takeoverUnified 应用已迁移到统一平台部署形态的判定：live spec 的 Helm source
// 带 image.tag 参数（接管登记时是无参数 + 手动 Sync 形态）
func liveHasImageTagParameter(live map[string]any) bool {
	spec, _ := live["spec"].(map[string]any)
	sources, multi := spec["sources"].([]any)
	if !multi {
		if spec["source"] != nil {
			sources = []any{spec["source"]}
		}
	}
	for _, raw := range sources {
		source, _ := raw.(map[string]any)
		helm, _ := source["helm"].(map[string]any)
		parameters, _ := helm["parameters"].([]any)
		for _, p := range parameters {
			if pm, ok := p.(map[string]any); ok && pm["name"] == "image.tag" {
				return true
			}
		}
	}
	return false
}

// workloadDiffPaths 迁移安全校验关注的工作负载字段前缀：差异落在这些路径上
// 意味着统一 spec 后 ArgoCD 会立即改写现有工作负载
var workloadDiffPaths = []string{
	"spec.replicas",
	"spec.template.spec.containers",
	"spec.template.spec.initContainers",
	"spec.template.spec.volumes",
	"spec.template.spec.nodeSelector",
	"spec.template.spec.tolerations",
	"spec.strategy",
}

// hasUnexpectedWorkloadChange 把渲染目标与 live 的工作负载差异分为两类：
//   - 用户主动升级镜像：容器 image 变为目标镜像（本次部署请求的 image.tag 注入结果）→ 放行
//   - 其余工作负载差异（replicas/env/resources/volumes/亲和容忍/策略等）：values/chart
//     与 live 的非预期偏差，迁移后 auto-sync 会立即 patch 工作负载 → 拦截
//
// 返回需要确认的差异明细；空切片表示可安全迁移
func hasUnexpectedWorkloadChange(details []takeover.DiffDetail, targetImage string) []takeover.DiffDetail {
	unexpected := make([]takeover.DiffDetail, 0)
	for _, d := range details {
		hit := false
		for _, prefix := range workloadDiffPaths {
			if d.Path == prefix || strings.HasPrefix(d.Path, prefix+".") || strings.HasPrefix(d.Path, prefix+"[") {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		// 用户主动升级的镜像差异：目标容器的 image 变为本次部署指定的镜像
		if strings.HasSuffix(d.Path, ".image") && d.Rendered == targetImage {
			continue
		}
		unexpected = append(unexpected, d)
	}
	return unexpected
}

// updateDeploymentApplication 写入 ArgoCD 应用；changed 表示本次是否真正改动了 spec。
// 同 Tag 重部署时 changed=false：调用方据此跳过「等待新 rollout」，直接复用当前健康状态（B12）。
// S5 纯 GitOps（spec.PureGitOps=true）：不再向 ArgoCD 写入 image.tag 参数，并对存量遗留的
// image.tag 参数执行自动清除（传空 tag 给 PatchDeploymentImage），确保 Git values.yaml 是唯一真相源。
func (s *DeploymentService) updateDeploymentApplication(ctx context.Context, client *argocd.Client, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec, uid string, force, approved bool) (bool, error) {
	envTakeover := isTakeoverEnv(app, env.ID)
	imageOnly := approved && !envTakeover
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
			source, err := liveDeploymentSource(live, spec, envTakeover || imageOnly)
			if err != nil {
				return false, err
			}
			if imageOnly {
				return argocd.PatchDeploymentImage(source, patchTag, spec.ImagePullSecret, spec.ImagePullSecretIndex)
			}
			if envTakeover {
				migrated := liveHasAutomatedSync(live)
				if !spec.PureGitOps {
					migrated = migrated && liveHasImageTagParameter(live)
				}
				if migrated {
					return argocd.PatchDeploymentImage(source, patchTag, spec.ImagePullSecret, spec.ImagePullSecretIndex)
				}
				if !force {
					if err := s.checkTakeoverWorkloadDiff(ctx, app, env, spec.ImageTag); err != nil {
						return false, err
					}
				}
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
		if !imageOnly && !liveHasAutomatedSync(live) {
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
	if requireMigrated {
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

func (s *DeploymentService) checkTakeoverWorkloadDiff(ctx context.Context, app *model.Application, env *model.Environment, imageTag string) error {
	details, targetImage, err := s.dryRunWorkloadDiff(ctx, app, env, imageTag)
	if err != nil {
		return err
	}
	unexpected := hasUnexpectedWorkloadChange(details, targetImage)
	if len(unexpected) == 0 {
		return nil
	}
	return errx.Conflict("接管应用迁移首次部署会变更工作负载，请核对差异详情后确认执行").WithDetail(WorkloadChangeDetail{
		Type:        "workload_change_requires_confirmation",
		TargetImage: targetImage,
		Diff:        unexpected,
	})
}

// WorkloadChangeDetail 迁移首部署安全校验失败的错误详情（40901 响应 detail 字段）
type WorkloadChangeDetail struct {
	Type        string                `json:"type"`
	TargetImage string                `json:"target_image"`
	Diff        []takeover.DiffDetail `json:"diff"`
}

// dryRunWorkloadDiff 迁移首部署干跑对比：读取最新 values + 模板仓 chart，
// 注入 image.tag 参数渲染目标 Deployment，与集群 live Deployment 逐字段对比。
// 返回差异明细与目标镜像（image.tag 参数注入后的主容器镜像，用于区分
// 用户主动升级与其他工作负载差异）
func (s *DeploymentService) dryRunWorkloadDiff(ctx context.Context, app *model.Application, env *model.Environment, imageTag string) ([]takeover.DiffDetail, string, error) {
	b := app.Takeover
	if s.applicationSvc == nil {
		return nil, "", errx.ServiceUnavailable("GitOps 发布服务未配置")
	}
	bound, c, project, err := s.applicationSvc.valuesTarget(ctx, app.ID)
	if err != nil {
		return nil, "", err
	}
	if bound.Takeover == nil || !bound.Takeover.Equal(*b) {
		return nil, "", errx.Conflict("应用绑定已变化，请重新发起发布")
	}
	f, err := c.GetFile(ctx, project, b.ValuesPath, b.Revision)
	if err != nil {
		return nil, "", valuesGitError(err)
	}
	content, err := f.DecodedContent()
	if err != nil {
		return nil, "", errx.Validation("values 文件无法解码")
	}
	// 镜像结构前置校验：image.tag 参数只能覆盖 repository/tag 分离结构，
	// 整串镜像的定制 chart 需先拆分模板（迁移瞬间不得用默认镜像覆盖）
	_, node, current, err := primaryImageNode(content, app.Name, b.Namespace)
	if err != nil {
		return nil, "", err
	}
	if yamlField(node, "repository") == nil {
		return nil, "", errx.Conflict("values 镜像为整串结构，image.tag 参数无法覆盖；请先将 chart 模板拆分为 image.repository/image.tag 分离结构")
	}
	repo := imageRepository(current)
	if repo == "" || strings.ContainsAny(repo, " \t\n") {
		return nil, "", errx.Conflict("values 镜像地址无效")
	}
	targetImage := repo + ":" + imageTag

	values, err := validateValues(content, app.Name, b.Namespace)
	if err != nil {
		return nil, "", err
	}
	image, _ := values["image"].(map[string]any)
	image["tag"] = imageTag

	// 干跑渲染目标与实际部署对齐：绑定凭证的应用部署时会把平台凭证追加到
	// imagePullSecrets 列表末尾（索引=列表长度），渲染 values 同步追加，避免差异误报
	// B13 读取失败 fail closed：否则干跑会漏注入凭证，与真实部署产生假差异
	envHasPullCredential := false
	if s.applicationSvc != nil {
		cfg, cerr := s.applicationSvc.effectiveBuildConfig(ctx, app, env.ID)
		if cerr != nil {
			return nil, "", errx.InternalDetail("读取目标环境构建配置失败: ", cerr)
		}
		envHasPullCredential = cfg.RegistryCredentialID != ""
	}
	if envHasPullCredential {
		list, _ := values["imagePullSecrets"].([]any)
		secretName := registryPullSecretName(app.Name)
		alreadyPresent := false
		for _, item := range list {
			if m, ok := item.(map[string]any); ok && m["name"] == secretName {
				alreadyPresent = true
				break
			}
		}
		if !alreadyPresent {
			values["imagePullSecrets"] = append(list, map[string]any{"name": secretName})
		}
	}

	source, err := takeover.NewRemoteChartSource(&gitlabChartFetcher{client: c, projectID: project, branch: b.Revision})
	if err != nil {
		return nil, "", err
	}
	defer source.Close()
	dir, err := source.ChartDir(ctx, strings.TrimPrefix(b.ChartPath, "templates/"))
	if err != nil {
		return nil, "", errx.ServiceUnavailable("无法读取部署模板 Chart，请稍后重试")
	}
	rendered, err := takeover.RenderChart(dir, values, app.Name, b.Namespace)
	if err != nil {
		return nil, "", errx.Validation("目标形态渲染失败，请检查部署模板与 values")
	}
	target, err := takeover.ExtractRenderedDeployment(rendered, app.Name)
	if err != nil {
		return nil, "", err
	}
	// 与 live 同一 typed 表达（Quantity 规范化等），避免字面差异误判
	target, err = takeover.NormalizeDeploymentTyped(target)
	if err != nil {
		return nil, "", err
	}
	liveDep, err := k8s.GetDeployment(ctx, []byte(env.K8sKubeconfig), b.Namespace, app.Name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// 集群无此工作负载：迁移不会 patch 任何现有资源
			return nil, targetImage, nil
		}
		return nil, "", errx.ServiceUnavailableDetail("无法读取集群工作负载: ", err)
	}
	liveMap, err := takeover.DeploymentToMap(liveDep)
	if err != nil {
		return nil, "", err
	}
	return takeover.ValidateRendering(liveMap, target).Details, targetImage, nil
}

func matchesGitOpsImage(record *model.DeploymentRecord, status *argocd.ApplicationStatus) bool {
	if record.GitOpsImage == "" {
		// 统一后新部署不写 GitOpsImage：与普通应用一致按 summary 匹配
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
	// A nonempty summary with a different image remains authoritative; never mask it.
	if len(status.Images) > 0 || record.GitOpsImage == "" || record.Application == nil || record.Application.Takeover == nil {
		return false, nil
	}
	b := record.Application.Takeover
	if b.EnvironmentID != record.EnvironmentID || b.ArgoCDApplication != record.ArgoCDApplicationName {
		return false, nil
	}
	return k8s.DeploymentHasImage(ctx, []byte(env.K8sKubeconfig), b.Namespace, record.Application.Name, record.GitOpsImage, status.Health == model.ArgoHealthHealthy && status.Sync == model.ArgoSyncSynced)
}
