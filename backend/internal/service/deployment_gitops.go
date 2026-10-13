package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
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

func patchValuesImage(content, name, namespace, tag string) (string, string, error) {
	if !imageTagPattern.MatchString(tag) {
		return "", "", errx.Validation("镜像 Tag 格式无效")
	}
	doc, target, current, err := primaryImageNode(content, name, namespace)
	if err != nil {
		return "", "", err
	}
	repo := imageRepository(current)
	if repo == "" || strings.ContainsAny(repo, " \t\n") {
		return "", "", errx.Validation("values 镜像地址无效")
	}
	expected := repo + ":" + tag
	if current == expected {
		return content, expected, nil
	}
	if yamlField(target, "repository") != nil {
		// Pinning by digest must be removed only from the selected image repository.
		if err = setYAMLScalar(target, "repository", repo, "!!str"); err == nil {
			err = setYAMLScalar(target, "tag", tag, "!!str")
		}
	} else {
		err = setYAMLScalar(target, "image", expected, "!!str")
	}
	if err != nil {
		return "", "", err
	}
	var out strings.Builder
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err = encoder.Encode(doc); err != nil {
		return "", "", err
	}
	if err = encoder.Close(); err != nil {
		return "", "", err
	}
	return out.String(), expected, nil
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

// Check the live source before committing. Preserve all Argo configuration.
func validateGitOpsSource(live map[string]any, b *model.TakeoverBinding) error {
	spec, _ := live["spec"].(map[string]any)
	dest, _ := spec["destination"].(map[string]any)
	if dest["namespace"] != b.Namespace || spec["project"] != b.Project {
		return errx.Conflict("ArgoCD 环境绑定已改变，请重新关联应用")
	}
	sources, multi := spec["sources"].([]any)
	if !multi {
		sources = []any{spec["source"]}
	}
	var chart map[string]any
	refs := map[string]map[string]any{}
	canonical := func(v any) string { s, _ := v.(string); return strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git") }
	for _, source := range sources {
		s, ok := source.(map[string]any)
		if !ok || canonical(s["repoURL"]) != canonical(b.RepoURL) || s["targetRevision"] != b.Revision {
			return errx.Conflict("ArgoCD 仓库或分支与应用绑定不一致")
		}
		if s["path"] == b.ChartPath {
			if chart != nil {
				return errx.Conflict("ArgoCD 存在多个 Chart 来源")
			}
			chart = s
		} else if ref, ok := s["ref"].(string); ok && ref != "" && (s["path"] == nil || s["path"] == "") {
			refs[ref] = s
		} else {
			return errx.Conflict("ArgoCD 包含未绑定的部署来源")
		}
	}
	if chart == nil {
		return errx.Conflict("ArgoCD Chart 与应用绑定不一致")
	}
	helm, _ := chart["helm"].(map[string]any)
	if helm["values"] != nil && helm["values"] != "" {
		return errx.Conflict("ArgoCD 存在内联 values 覆盖，请先在部署配置中统一镜像来源")
	}
	if v, ok := helm["valuesObject"].(map[string]any); ok && len(v) > 0 {
		return errx.Conflict("ArgoCD 存在 valuesObject 覆盖")
	}
	for _, field := range []string{"parameters", "fileParameters"} {
		if v, ok := helm[field].([]any); ok && len(v) > 0 {
			return errx.Conflict("ArgoCD 存在 Helm 参数覆盖，请先统一 values 配置")
		}
	}
	files, _ := helm["valueFiles"].([]any)
	if len(files) != 1 {
		return errx.Conflict("ArgoCD values 来源不唯一")
	}
	file, _ := files[0].(string)
	if strings.HasPrefix(file, "$") {
		parts := strings.SplitN(strings.TrimPrefix(file, "$"), "/", 2)
		if len(parts) == 2 && refs[parts[0]] != nil && parts[1] == b.ValuesPath {
			return nil
		}
	} else if path.Clean(path.Join(b.ChartPath, file)) == b.ValuesPath {
		return nil
	}
	return errx.Conflict("ArgoCD 未引用此应用绑定的 values 文件")
}

func (s *DeploymentService) deployGitOpsImage(ctx context.Context, app *model.Application, env *model.Environment, record *model.DeploymentRecord) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := validateTakeoverDeployment(app, env, record); err != nil {
		return err
	}
	b := app.Takeover
	if s.applicationSvc == nil {
		return errx.ServiceUnavailable("GitOps 发布服务未配置")
	}
	client := s.argo(env)
	live, err := client.GetApplication(ctx, b.ArgoCDApplication)
	if err != nil {
		return errx.ServiceUnavailable("无法读取已绑定的 ArgoCD 应用")
	}
	if err = validateGitOpsSource(live, b); err != nil {
		return err
	}
	bound, c, project, err := s.applicationSvc.valuesTarget(ctx, app.ID)
	if err != nil {
		return err
	}
	if bound.Takeover == nil || *bound.Takeover != *b {
		return errx.Conflict("应用绑定已变化，请重新发起发布")
	}
	// 锁内读-改-写 image.tag：乐观锁冲突时基于最新内容重新 patch（只动本应用的
	// image.tag，保留其他应用对文件其余字段的并发修改），最多 5 次；冲突不收敛
	// 则明确报错，绝不强制覆盖
	writer := gitops.NewGitLabWriter(c, project, s.applicationSvc.GitOpsLocker(), gitops.WithPolicy(s.applicationSvc.GitOpsWriterPolicy()))
	_, _, err = writer.PatchFile(ctx, b.RepoURL, b.Revision, b.ValuesPath,
		func(current string) (string, error) {
			updated, img, err := patchValuesImage(current, app.Name, b.Namespace, record.ImageTag)
			if err != nil {
				return "", err
			}
			// patch 后内容仍是本应用的合法 values（image.tag 注入不得破坏结构）
			if _, err := validateValues(updated, app.Name, b.Namespace); err != nil {
				return "", err
			}
			// Persist the intended image before any external write, also surviving restart.
			// 幂等刷新：冲突重试可能基于新内容得到不同 img（他人改了 repository 等），
			// DB 与 record 必须跟随最终提交的内容，否则轮询匹配持续失败误判部署
			if err := s.deploys.UpdateGitOpsImage(ctx, record.ID, img); err != nil {
				return "", err
			}
			record.GitOpsImage = img
			return updated, nil
		},
		fmt.Sprintf("Deploy %s image %s\n\nUpdated via UniDeploy by %s", app.Name, record.ImageTag, record.Operator))
	if err != nil {
		return gitOpsPatchError(err)
	}
	if err = client.RefreshApplication(ctx, b.ArgoCDApplication); err != nil {
		return errx.Wrap(50301, "镜像配置已提交 GitLab，ArgoCD 刷新失败，请检查应用状态", 503, err)
	}
	live, err = client.GetApplication(ctx, b.ArgoCDApplication)
	if err != nil {
		return errx.Wrap(50301, "镜像配置已提交 GitLab，无法确认 ArgoCD 同步方式，请检查应用状态", 503, err)
	}
	// Auto-sync may already start during the hard refresh. A second Sync request
	// would race with it and falsely fail the record after Git was committed.
	// Keep polling the intended image and health instead of submitting a duplicate.
	if gitOpsAutoSyncEnabled(live) {
		return nil
	}
	if err = client.SyncApplication(ctx, b.ArgoCDApplication); err != nil {
		return errx.Wrap(50301, "镜像配置已提交 GitLab，ArgoCD 同步请求失败，请检查应用状态", 503, err)
	}
	return nil
}

// gitOpsPatchError PatchFile 错误映射为对外 API 语义；transform 内的校验错误
// （errx 语义）原样透传
func gitOpsPatchError(err error) error {
	switch {
	case errors.Is(err, gitops.ErrRetryExhausted):
		return errx.Conflict("配置仓库并发修改冲突未收敛，请稍后重试；持续冲突请人工核对仓库状态")
	case errors.Is(err, gitops.ErrLockBudgetExhausted):
		return errx.ServiceUnavailable("GitOps 锁内操作超时，请稍后重试；持续出现请调大 GITOPS_LOCK_TIMEOUT")
	case errors.Is(err, gitops.ErrLockTimeout):
		return errx.ServiceUnavailable("等待配置仓库锁超时，请稍后重试")
	case errors.Is(err, gitlab.ErrUnauthorized), errors.Is(err, gitlab.ErrForbidden):
		return errx.Forbidden("GitLab 凭据无效或没有访问权限，请检查系统设置及分支保护")
	case errors.Is(err, gitlab.ErrNotFound):
		return errx.NotFound("GitLab 仓库、分支或 values 文件不存在")
	case errors.Is(err, gitlab.ErrBadRequest):
		return errx.Conflict("GitLab 文件已发生变化，请重新加载后合并修改")
	default:
		return err
	}
}

func gitOpsAutoSyncEnabled(live map[string]any) bool {
	spec, _ := live["spec"].(map[string]any)
	policy, _ := spec["syncPolicy"].(map[string]any)
	automated, ok := policy["automated"].(map[string]any)
	if !ok {
		return false
	}
	// ArgoCD treats an omitted/null enabled flag as enabled; explicit false
	// keeps manual synchronization even when prune/selfHeal are configured.
	if enabled, exists := automated["enabled"]; exists && enabled != nil {
		flag, valid := enabled.(bool)
		return valid && flag
	}
	return true
}

func matchesGitOpsImage(record *model.DeploymentRecord, status *argocd.ApplicationStatus) bool {
	if record.GitOpsImage == "" {
		return record.Application == nil || record.Application.Takeover == nil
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
