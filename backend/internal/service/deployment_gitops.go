package service

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"gopkg.in/yaml.v3"
)

var imageTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// Select the named application container; never change an unrelated sidecar.
func primaryImageNode(content, name, namespace string) (*yaml.Node, *yaml.Node, string, error) {
	if _, err := validateValues(content, name, namespace); err != nil {
		return nil, nil, "", err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return nil, nil, "", err
	}
	root := doc.Content[0]
	containers := yamlField(root, "containers")
	if containers == nil || containers.Kind != yaml.SequenceNode || len(containers.Content) == 0 {
		return nil, nil, "", errx.Validation("values 缺少可识别的应用容器")
	}
	var primary *yaml.Node
	for _, c := range containers.Content {
		if n := yamlField(c, "name"); n != nil && n.Value == name {
			if primary != nil {
				return nil, nil, "", errx.Validation("values 存在重复的应用容器")
			}
			primary = c
		}
	}
	if primary == nil && len(containers.Content) == 1 {
		primary = containers.Content[0]
	}
	if primary == nil || primary.Kind != yaml.MappingNode || primary.Anchor != "" || yamlField(primary, "<<") != nil {
		return nil, nil, "", errx.Validation("无法确定主容器，请在部署模板中配置容器名称")
	}
	if img := yamlField(primary, "image"); img != nil && img.Value != "" {
		if img.Kind != yaml.ScalarNode || img.Tag != "!!str" || img.Anchor != "" {
			return nil, nil, "", errx.Validation("主容器镜像必须为字符串，不能使用 YAML 别名")
		}
		return &doc, primary, img.Value, nil
	}
	img := yamlField(root, "image")
	for _, c := range containers.Content {
		if c != primary {
			other := yamlField(c, "image")
			if other == nil || other.Value == "" {
				return nil, nil, "", errx.Validation("多个容器共用默认镜像，请在部署模板中为各容器单独配置镜像")
			}
		}
	}
	if img == nil || img.Kind != yaml.MappingNode || img.Anchor != "" || yamlField(img, "<<") != nil {
		return nil, nil, "", errx.Validation("values 未配置应用镜像仓库")
	}
	repo, tag := yamlField(img, "repository"), yamlField(img, "tag")
	if repo == nil || repo.Kind != yaml.ScalarNode || repo.Tag != "!!str" || repo.Anchor != "" || repo.Value == "" {
		return nil, nil, "", errx.Validation("values 镜像仓库必须为字符串")
	}
	image := repo.Value
	if tag != nil {
		if tag.Kind != yaml.ScalarNode || tag.Anchor != "" {
			return nil, nil, "", errx.Validation("values 镜像版本不受支持")
		}
		image += ":" + tag.Value
	}
	return &doc, img, image, nil
}

func imageRepository(image string) string {
	image = strings.SplitN(strings.TrimSpace(image), "@", 2)[0]
	if colon := strings.LastIndex(image, ":"); colon > strings.LastIndex(image, "/") {
		image = image[:colon]
	}
	return image
}

func registryImageLocation(image string) (string, string) {
	repo := imageRepository(image)
	parts := strings.SplitN(repo, "/", 2)
	if len(parts) == 2 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		return strings.ToLower(parts[0]), parts[1]
	}
	if len(parts) == 1 {
		repo = "library/" + repo
	}
	return "docker.io", repo
}

func credentialRegistryHost(c model.RegistryCredential) string {
	if c.Type == "dockerhub" {
		return "docker.io"
	}
	// SWR 无 RegistryURL 概念（认证走 Region），拉取端点按 Region 派生，
	// 与 registry.SWRClient.swrHost 同构
	if c.Type == model.CredentialTypeHuaweiCloudSWR {
		if c.Region == "" {
			return ""
		}
		return strings.ToLower("swr." + c.Region + ".myhuaweicloud.com")
	}
	base, _ := registry.SplitBaseAndPrefix(c.RegistryURL)
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// Only a credential explicitly associated with this host may be sent to it.
func (s *ApplicationService) takeoverImageClient(ctx context.Context, app *model.Application) (registry.Client, string, error) {
	bound, c, project, err := s.valuesTarget(ctx, app.ID)
	if err != nil {
		return nil, "", err
	}
	f, err := c.GetFile(ctx, project, bound.Takeover.ValuesPath, bound.Takeover.Revision)
	if err != nil {
		return nil, "", valuesGitError(err)
	}
	content, err := f.DecodedContent()
	if err != nil {
		return nil, "", errx.Validation("values 文件无法解码")
	}
	_, _, image, err := primaryImageNode(content, app.Name, bound.Takeover.Namespace)
	if err != nil {
		return nil, "", err
	}
	host, repo := registryImageLocation(image)
	if host == "index.docker.io" || host == "registry-1.docker.io" {
		host = "docker.io"
	}
	if s.creds == nil {
		return nil, "", errx.Validation("镜像凭证服务未配置")
	}
	var chosen *model.RegistryCredential
	if app.RegistryCredentialID != "" {
		chosen, err = s.creds.FindByID(ctx, app.RegistryCredentialID)
		if err != nil {
			return nil, "", errx.Validation("应用关联的镜像凭证不存在，请重新选择")
		}
		if credentialRegistryHost(*chosen) != host {
			return nil, "", errx.Validation("values 镜像地址与应用镜像凭证不匹配")
		}
	} else {
		creds, e := s.creds.List(ctx)
		if e != nil {
			return nil, "", e
		}
		for i := range creds {
			if credentialRegistryHost(creds[i]) == host {
				if chosen != nil {
					return nil, "", errx.Validation("该镜像仓库有多个凭证，请在编辑应用中选择")
				}
				chosen = &creds[i]
			}
		}
	}
	if chosen != nil {
		client, _, e := registry.ClientForCredential(registry.CredentialParams{Type: chosen.Type, RegistryURL: chosen.RegistryURL, Username: chosen.Username, Secret: chosen.Secret, Region: chosen.Region, ProjectID: chosen.ProjectID})
		return client, repo, e
	}
	if app.RegistryType != "" && s.registry != nil {
		if credentialRegistryHost(model.RegistryCredential{Type: app.RegistryType, RegistryURL: app.RegistryURL}) != host {
			return nil, "", errx.Validation("values 镜像地址与应用镜像仓库不匹配")
		}
		client, _, e := s.registry.ClientFor(app.RegistryType, app.RegistryURL)
		return client, repo, e
	}
	if host == "docker.io" {
		return registry.NewDockerHubClient("", ""), repo, nil
	}
	return nil, "", errx.Validation("未找到 values 镜像仓库对应的凭证，请在编辑应用中配置")
}

func validateTakeoverEnvironment(app *model.Application, env *model.Environment) error {
	b := app.Takeover
	if b == nil || b.Status != "registered" || b.EnvironmentID != env.ID || b.Namespace == "" || b.ArgoCDApplication == "" || !env.IsActive {
		return errx.Validation("只能发布到此应用已绑定的活跃环境")
	}
	return nil
}

// 接管应用仅允许操作当前 GitOps 绑定对应的发布记录，防止旧部署记录
// 或绑定变化后的请求回退到普通 Helm 参数更新路径。
func validateTakeoverDeployment(app *model.Application, env *model.Environment, record *model.DeploymentRecord) error {
	if app.Takeover == nil {
		return nil
	}
	if err := validateTakeoverEnvironment(app, env); err != nil {
		return err
	}
	b := app.Takeover
	if b.Revision == "" || b.ChartPath == "" || record.EnvironmentID != b.EnvironmentID ||
		record.ArgoCDApplicationName != b.ArgoCDApplication || record.TargetRevision == nil ||
		*record.TargetRevision != b.Revision || record.Path == nil || *record.Path != b.ChartPath {
		return errx.Conflict("发布记录与当前 GitOps 绑定不一致")
	}
	return nil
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

// EnsureApplicationSafe 统一部署写入入口：接管应用迁移首部署（live 尚无 image.tag
// 参数、本次 spec 将开启 auto-sync 并注入镜像参数）前做干跑安全校验——渲染目标与
// live 工作负载存在非预期差异时返回 40901 + 差异详情，用户确认后带 force 重提交；
// 其余场景（普通应用、已迁移、首次创建、用户已确认）直接 EnsureApplication upsert
func (s *DeploymentService) EnsureApplicationSafe(ctx context.Context, client *argocd.Client, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec, force bool) error {
	if app.Takeover == nil {
		return client.EnsureApplication(ctx, spec)
	}
	live, err := client.GetApplication(ctx, spec.Name)
	if err != nil {
		if errors.Is(err, argocd.ErrApplicationNotFound) {
			// 首次创建/被外部删除：无 live 工作负载可破坏，直接建（同步目标=用户指定镜像）
			return client.EnsureApplication(ctx, spec)
		}
		return errx.ServiceUnavailableDetail("无法读取 ArgoCD 应用: ", err)
	}
	if force || liveHasImageTagParameter(live) {
		return client.EnsureApplication(ctx, spec)
	}
	// 迁移首部署：spec 变化会触发 ArgoCD 立即 Sync，先干跑确认不会意外 patch
	details, targetImage, err := s.dryRunWorkloadDiff(ctx, app, env, spec.ImageTag)
	if err != nil {
		return err
	}
	unexpected := hasUnexpectedWorkloadChange(details, targetImage)
	if len(unexpected) == 0 {
		return client.EnsureApplication(ctx, spec)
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
	if bound.Takeover == nil || *bound.Takeover != *b {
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

	// 干跑渲染目标与实际部署对齐：绑定凭证的应用部署时会注入
	// imagePullSecrets 参数，渲染 values 同步补齐，避免差异误报
	if app.RegistryCredentialID != "" {
		values["imagePullSecrets"] = []any{map[string]any{"name": registryPullSecretName(app.Name)}}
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
