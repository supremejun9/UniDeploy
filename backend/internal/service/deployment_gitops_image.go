package service

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/pkg/errx"
)

var imageTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// imageRefTagPattern 镜像版本：普通 tag，或 tag@sha256:<digest> 固定摘要引用。
func imageRefTagPattern(tag string) bool {
	tag = strings.TrimSpace(tag)
	if name, digest, ok := strings.Cut(tag, "@"); ok {
		return imageTagPattern.MatchString(name) && imageDigestPattern.MatchString(digest)
	}
	return imageTagPattern.MatchString(tag)
}

var imageDigestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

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
// envImageClient 按目标环境 GitOps 清单主容器实际镜像地址定位仓库与凭证（绑定环境镜像远端 Tag 列表）。
func (s *ApplicationService) envImageClient(ctx context.Context, app *model.Application, envID string) (registry.Client, string, error) {
	cfg, err := s.effectiveBuildConfig(ctx, app, envID)
	if err != nil {
		return nil, "", err
	}
	image, err := s.currentEnvImage(ctx, app.ID, envID)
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

// isTakeoverEnv v2.0 起导入即落绑定表（origin=imported），不再存在“接管中”专属分支，恒返回 false。
func isTakeoverEnv(app *model.Application, envID string) bool {
	return false
}

func validateTakeoverEnvironment(app *model.Application, env *model.Environment) error {
	return errx.Validation("只能发布到此应用已绑定的活跃环境")
}
