package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// ResolveImageDigest 尽力查询指定应用+环境中目标 Tag 对应的镜像 Digest（sha256:...）。
// 仅用于溯源记录与晋升校验，查询超时或仓库不可达时静默返回空串，不阻断正常发布。
func (s *ApplicationService) ResolveImageDigest(ctx context.Context, appID, envID, imageTag string) string {
	tag := strings.TrimSpace(imageTag)
	if tag == "" || s.registry == nil {
		return ""
	}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tags, err := s.ListImageTags(qctx, appID, envID, 50)
	if err != nil {
		return ""
	}
	for _, t := range tags {
		if t.Tag == tag {
			return strings.TrimSpace(t.Digest)
		}
	}
	return ""
}

// ImageTagCheckResult 跨环境晋升前的目标仓库镜像存在性预检结果。
type ImageTagCheckResult struct {
	TargetRepo string
	SourceRepo string
	Checked    bool
	Exists     bool
}

// VerifyImageTagForEnv 校验指定镜像 Tag 是否存在于目标环境的镜像仓库中（用于跨环境晋升防错）。
// 优先读取目标环境 GitOps values.yaml 声明的实际拉取仓库，无 values 绑定时回退目标环境构建配置；
// 仅在明确查证仓库或 Tag 不存在时返回 Checked=true, Exists=false，网络抖动/未配置凭据时不误拦。
func (s *ApplicationService) VerifyImageTagForEnv(ctx context.Context, appID, sourceEnvID, targetEnvID, imageTag string) ImageTagCheckResult {
	tag := strings.TrimSpace(imageTag)
	if tag == "" || (s.creds == nil && s.registry == nil) {
		return ImageTagCheckResult{}
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		return ImageTagCheckResult{}
	}
	targetRepo, _ := s.ValuesImageRepositoryForEnv(ctx, appID, targetEnvID)
	sourceRepo, _ := s.ValuesImageRepositoryForEnv(ctx, appID, sourceEnvID)
	result := ImageTagCheckResult{
		TargetRepo: targetRepo,
		SourceRepo: sourceRepo,
	}

	client, repoPath, displayRepo := s.resolveEnvImageClient(ctx, app, sourceEnvID, targetEnvID, targetRepo)
	if client == nil || repoPath == "" {
		return result
	}
	if result.TargetRepo == "" && displayRepo != "" {
		result.TargetRepo = displayRepo
	}

	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if checker, ok := client.(registry.TagExistenceChecker); ok {
		exists, checkErr := checker.TagExists(qctx, repoPath, tag)
		if checkErr == nil {
			result.Checked = true
			result.Exists = exists
			return result
		}
		if errors.Is(checkErr, registry.ErrRepositoryNotFound) {
			result.Checked = true
			result.Exists = false
			return result
		}
		logger.WithCtx(ctx).Warn("晋升前镜像精确校验跳过（仓库暂不可达或认证失败）",
			zap.String("app", appID), zap.String("target_env", targetEnvID),
			zap.String("repo", repoPath), zap.String("tag", tag), zap.Error(checkErr))
		return result
	}

	const probeLimit = 100
	tags, listErr := client.ListTags(qctx, repoPath, probeLimit)
	if errors.Is(listErr, registry.ErrRepositoryNotFound) {
		result.Checked = true
		result.Exists = false
		return result
	}
	if listErr != nil {
		logger.WithCtx(ctx).Warn("晋升前镜像列表校验跳过（仓库暂不可达或认证失败）",
			zap.String("app", appID), zap.String("target_env", targetEnvID),
			zap.String("repo", repoPath), zap.String("tag", tag), zap.Error(listErr))
		return result
	}
	for _, t := range tags {
		if t.Tag == tag {
			result.Checked = true
			result.Exists = true
			return result
		}
	}
	if len(tags) < probeLimit {
		result.Checked = true
		result.Exists = false
	}
	return result
}

func (s *ApplicationService) resolveEnvImageClient(ctx context.Context, app *model.Application, sourceEnvID, targetEnvID, targetRepo string) (registry.Client, string, string) {
	targetCfg, _ := s.effectiveBuildConfig(ctx, app, targetEnvID)
	sourceCfg, _ := s.effectiveBuildConfig(ctx, app, sourceEnvID)
	var targetCredID, sourceCredID string
	if targetCfg != nil {
		targetCredID = targetCfg.RegistryCredentialID
	}
	if sourceCfg != nil {
		sourceCredID = sourceCfg.RegistryCredentialID
	}

	if strings.TrimSpace(targetRepo) != "" {
		host, repoPath := normalizedImageLocation(targetRepo)
		if s.creds != nil {
			for _, credID := range []string{targetCredID, sourceCredID} {
				if credID == "" {
					continue
				}
				cred, err := s.creds.FindByID(ctx, credID)
				if err == nil && credentialRegistryHost(*cred) == host {
					if c, _, cerr := registry.ClientForCredential(registry.CredentialParams{
						Type:        cred.Type,
						RegistryURL: cred.RegistryURL,
						Username:    cred.Username,
						Secret:      cred.Secret,
						Region:      cred.Region,
						ProjectID:   cred.ProjectID,
					}); cerr == nil {
						return c, repoPath, targetRepo
					}
				}
			}
			if creds, err := s.creds.List(ctx); err == nil {
				var matched []model.RegistryCredential
				for i := range creds {
					if credentialRegistryHost(creds[i]) == host {
						matched = append(matched, creds[i])
					}
				}
				var chosen *model.RegistryCredential
				if len(matched) == 1 {
					chosen = &matched[0]
				} else if len(matched) > 1 {
					for i := range matched {
						_, pfx := registry.SplitBaseAndPrefix(matched[i].RegistryURL)
						if pfx != "" && (repoPath == pfx || strings.HasPrefix(repoPath, pfx+"/")) {
							chosen = &matched[i]
							break
						}
					}
				}
				if chosen != nil {
					if c, _, cerr := registry.ClientForCredential(registry.CredentialParams{
						Type:        chosen.Type,
						RegistryURL: chosen.RegistryURL,
						Username:    chosen.Username,
						Secret:      chosen.Secret,
						Region:      chosen.Region,
						ProjectID:   chosen.ProjectID,
					}); cerr == nil {
						return c, repoPath, targetRepo
					}
				}
			}
		}
		if s.registry != nil {
			for _, cfg := range []*model.ApplicationBuildConfig{targetCfg, sourceCfg} {
				if cfg != nil && cfg.RegistryType != "" && credentialRegistryHost(model.RegistryCredential{Type: cfg.RegistryType, RegistryURL: cfg.RegistryURL}) == host {
					if c, _, cerr := s.registry.ClientFor(cfg.RegistryType, cfg.RegistryURL); cerr == nil {
						return c, repoPath, targetRepo
					}
				}
			}
		}
		if host == "docker.io" {
			return registry.NewDockerHubClient("", ""), repoPath, targetRepo
		}
		return nil, "", targetRepo
	}

	// 无 GitOps values 仓库声明时，按目标环境构建配置解析
	if targetCfg != nil && targetCfg.RegistryCredentialID != "" && s.creds != nil {
		if cred, err := s.creds.FindByID(ctx, targetCfg.RegistryCredentialID); err == nil {
			regURL, urlErr := applicationRegistryURL(targetCfg.RegistryURL, cred.RegistryURL)
			if urlErr == nil {
				if c, pfx, cerr := registry.ClientForCredential(registry.CredentialParams{
					Type:        cred.Type,
					RegistryURL: regURL,
					Username:    cred.Username,
					Secret:      cred.Secret,
					Region:      cred.Region,
					ProjectID:   cred.ProjectID,
				}); cerr == nil {
					rp := registry.JoinRepo(pfx, app.Name)
					h := credentialRegistryHost(*cred)
					display := rp
					if h != "" {
						display = h + "/" + rp
					}
					return c, rp, display
				}
			}
		}
	}
	if targetCfg != nil && targetCfg.RegistryType != "" && s.registry != nil {
		if c, pfx, cerr := s.registry.ClientFor(targetCfg.RegistryType, targetCfg.RegistryURL); cerr == nil {
			rp := registry.JoinRepo(pfx, app.Name)
			h := credentialRegistryHost(model.RegistryCredential{Type: targetCfg.RegistryType, RegistryURL: targetCfg.RegistryURL})
			display := rp
			if h != "" {
				display = h + "/" + rp
			}
			return c, rp, display
		}
	}
	return nil, "", ""
}

