package service

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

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
		// validateValues 已做过一遍强校验，此处为防御分支；同样带上下文避免裸 err
		return nil, nil, "", errx.Validation(fmt.Sprintf("应用 %s 的 values YAML 解析失败：%s", name, err.Error()))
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
	// 兼容多容器存量纳管形态（reverse.go 约定 Containers[0] 为主容器且省略其 image 以继承顶层 image.repository/tag，
	// 其余 sidecar 容器均显式声明各自 image）：唯一省略 image 的首容器可无歧义识别为主容器。
	if primary == nil && len(containers.Content) > 1 {
		first := containers.Content[0]
		firstImg := yamlField(first, "image")
		if firstImg == nil || firstImg.Value == "" {
			allOthersExplicit := true
			for _, c := range containers.Content[1:] {
				otherImg := yamlField(c, "image")
				if otherImg == nil || otherImg.Value == "" {
					allOthersExplicit = false
					break
				}
			}
			if allOthersExplicit {
				primary = first
			}
		}
	}
	// 兜底 2：多容器且自定义了容器名、但用户在在线编辑中给主容器显式填了 image 时，
	// 若顶层存在 image.repository 且仅唯一一个容器的 image 与顶层仓库同源（或首容器同源且无其他同源容器），无歧义识别为主容器。
	if primary == nil && len(containers.Content) > 1 {
		if topImg := yamlField(root, "image"); topImg != nil && topImg.Kind == yaml.MappingNode {
			if topRepo := yamlField(topImg, "repository"); topRepo != nil && topRepo.Kind == yaml.ScalarNode && topRepo.Value != "" {
				var matched []*yaml.Node
				for _, c := range containers.Content {
					if cImg := yamlField(c, "image"); cImg != nil && cImg.Kind == yaml.ScalarNode && cImg.Value != "" {
						if sameImageRepository(cImg.Value, topRepo.Value) {
							matched = append(matched, c)
						}
					}
				}
				if len(matched) == 1 {
					primary = matched[0]
				}
			}
		}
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

// normalizedImageLocation 归一 docker.io 别名后的仓库定位（host, repo）
func normalizedImageLocation(image string) (string, string) {
	host, repo := registryImageLocation(image)
	if host == "index.docker.io" || host == "registry-1.docker.io" {
		host = "docker.io"
	}
	return host, repo
}

// sameImageRepository 两个镜像仓库引用是否指向同一仓库（host 归一化比较）
func sameImageRepository(a, b string) bool {
	ah, ar := normalizedImageLocation(a)
	bh, br := normalizedImageLocation(b)
	return ah == bh && ar == br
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
	// 接管应用的镜像仓库/凭证按绑定环境的构建配置解析（回退应用级初始值）
	cfg, err := s.effectiveBuildConfig(ctx, app, bound.Takeover.EnvironmentID)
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
	if cfg.RegistryCredentialID != "" {
		chosen, err = s.creds.FindByID(ctx, cfg.RegistryCredentialID)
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
					return nil, "", errx.Validation("该镜像仓库有多个凭证，请在环境构建配置中选择")
				}
				chosen = &creds[i]
			}
		}
	}
	if chosen != nil {
		client, _, e := registry.ClientForCredential(registry.CredentialParams{Type: chosen.Type, RegistryURL: chosen.RegistryURL, Username: chosen.Username, Secret: chosen.Secret, Region: chosen.Region, ProjectID: chosen.ProjectID})
		return client, repo, e
	}
	if cfg.RegistryType != "" && s.registry != nil {
		if credentialRegistryHost(model.RegistryCredential{Type: cfg.RegistryType, RegistryURL: cfg.RegistryURL}) != host {
			return nil, "", errx.Validation("values 镜像地址与应用镜像仓库不匹配")
		}
		client, _, e := s.registry.ClientFor(cfg.RegistryType, cfg.RegistryURL)
		return client, repo, e
	}
	if host == "docker.io" {
		return registry.NewDockerHubClient("", ""), repo, nil
	}
	return nil, "", errx.Validation("未找到 values 镜像仓库对应的凭证，请在编辑应用中配置")
}

// isTakeoverEnv 判断应用在目标环境是否处于进行中的接管绑定（跨环境接管并存时，
// 仅接管环境本身走接管分支，其他已毕业/GitOps 绑定环境走标准 GitOps 路径）
func isTakeoverEnv(app *model.Application, envID string) bool {
	if app == nil || app.Takeover == nil || app.Takeover.Status != model.TakeoverBindingStatusRegistered {
		return false
	}
	return app.Takeover.EnvironmentID == "" || (envID != "" && app.Takeover.EnvironmentID == envID)
}

func validateTakeoverEnvironment(app *model.Application, env *model.Environment) error {
	b := app.Takeover
	if b == nil || b.Status != "registered" || b.EnvironmentID != env.ID || b.Namespace == "" || b.ArgoCDApplication == "" || !env.IsActive {
		return errx.Validation("只能发布到此应用已绑定的活跃环境")
	}
	return nil
}
