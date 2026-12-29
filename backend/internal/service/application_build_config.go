package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// ApplicationBuildConfig 应用单个环境构建配置的读写 DTO。
// Inherited=true 表示该环境尚未单独保存，当前值即创建应用时填写的应用级初始值；
// 保存后各环境完全独立，互不影响。
type ApplicationBuildConfig struct {
	EnvironmentID        string            `json:"environment_id"`
	GitRepo              string            `json:"git_repo"`
	RegistryType         string            `json:"registry_type"`
	RegistryURL          string            `json:"registry_url"`
	RegistryProject      string            `json:"registry_project"`
	RegistryCredentialID string            `json:"registry_credential_id"`
	DockerfileSource     string            `json:"dockerfile_source"`
	DockerfilePath       string            `json:"dockerfile_path"`
	BuildTemplateID      string            `json:"build_template_id,omitempty"`
	BuildTemplateVersion int               `json:"build_template_version,omitempty"`
	BuildTemplateParams  map[string]string `json:"build_template_params,omitempty"`
	DockerfileInline     string            `json:"dockerfile_inline,omitempty"`
	InlineParams         map[string]string `json:"inline_params,omitempty"`
	Inherited            bool              `json:"inherited"`
}

type SaveApplicationBuildConfig struct {
	RegistryType         string            `json:"registry_type"`
	RegistryURL          string            `json:"registry_url"`
	RegistryProject      string            `json:"registry_project"`
	RegistryCredentialID string            `json:"registry_credential_id"`
	DockerfileSource     string            `json:"dockerfile_source"`
	DockerfilePath       string            `json:"dockerfile_path"`
	BuildTemplateID      string            `json:"build_template_id"`
	BuildTemplateVersion int               `json:"build_template_version"`
	BuildTemplateParams  map[string]string `json:"build_template_params"`
	DockerfileInline     string            `json:"dockerfile_inline"`
	InlineParams         map[string]string `json:"inline_params"`
}

// SetBuildConfigRepo 装配按环境构建配置仓储（main 装配点）；
// 未装配时读取回退应用级初始值，保存报错（防静默放行）
func (s *ApplicationService) SetBuildConfigRepo(r *repository.ApplicationBuildConfigRepository) {
	s.buildConfigs = r
}

// effectiveBuildConfig 构建/部署链路的环境化配置解析：优先按环境行，
// 无行回退应用级初始值；若镜像凭证/项目仍为空，回退目标环境的默认镜像仓库配置。
func (s *ApplicationService) effectiveBuildConfig(ctx context.Context, app *model.Application, envID string) (*model.ApplicationBuildConfig, error) {
	envID = strings.TrimSpace(envID)
	var cfg *model.ApplicationBuildConfig
	if envID != "" && s.buildConfigs != nil {
		row, err := s.buildConfigs.Find(ctx, app.ID, envID)
		if err != nil {
			return nil, err
		}
		if row != nil {
			cfg = row
		}
	}
	if cfg == nil {
		cfg = appLevelBuildConfig(app)
	}
	s.applyEnvDefaultRegistryFallback(ctx, envID, cfg)
	return cfg, nil
}

// applyEnvDefaultRegistryFallback 当应用/环境行未显式配置镜像凭证或项目时，
// 回退使用环境的 DefaultRegistryCredentialID / DefaultRegistryProject 及对应凭证的 RegistryURL/Type。
func (s *ApplicationService) applyEnvDefaultRegistryFallback(ctx context.Context, envID string, cfg *model.ApplicationBuildConfig) {
	if cfg == nil || envID == "" || s.envs == nil {
		return
	}
	if strings.TrimSpace(cfg.RegistryCredentialID) != "" &&
		strings.TrimSpace(cfg.RegistryProject) != "" &&
		strings.TrimSpace(cfg.RegistryURL) != "" {
		return
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil || env == nil {
		return
	}
	if strings.TrimSpace(cfg.RegistryCredentialID) == "" && strings.TrimSpace(env.DefaultRegistryCredentialID) != "" {
		cfg.RegistryCredentialID = strings.TrimSpace(env.DefaultRegistryCredentialID)
	}
	if strings.TrimSpace(cfg.RegistryProject) == "" && strings.TrimSpace(env.DefaultRegistryProject) != "" {
		cfg.RegistryProject = strings.TrimSpace(env.DefaultRegistryProject)
	}
	if strings.TrimSpace(cfg.RegistryCredentialID) != "" &&
		(strings.TrimSpace(cfg.RegistryURL) == "" || strings.TrimSpace(cfg.RegistryType) == "") &&
		s.creds != nil {
		if cred, cerr := s.creds.FindByID(ctx, cfg.RegistryCredentialID); cerr == nil && cred != nil {
			if strings.TrimSpace(cfg.RegistryURL) == "" {
				cfg.RegistryURL = strings.TrimSpace(cred.RegistryURL)
			}
			if strings.TrimSpace(cfg.RegistryType) == "" {
				cfg.RegistryType = strings.TrimSpace(cred.Type)
			}
		}
	}
}

// appLevelBuildConfig 应用级初始值（创建表单字段）派生的构建配置
func appLevelBuildConfig(app *model.Application) *model.ApplicationBuildConfig {
	params := app.BuildTemplateParams
	if params == nil {
		params = map[string]string{}
	}
	path := app.DockerfilePath
	if strings.TrimSpace(path) == "" {
		path = "/Dockerfile"
	}
	return &model.ApplicationBuildConfig{
		ApplicationID:        app.ID,
		RegistryType:         app.RegistryType,
		RegistryURL:          app.RegistryURL,
		RegistryProject:      app.RegistryProject,
		RegistryCredentialID: app.RegistryCredentialID,
		DockerfileSource:     app.DockerfileSource,
		DockerfilePath:       path,
		BuildTemplateID:      app.BuildTemplateID,
		BuildTemplateVersion: app.BuildTemplateVersion,
		BuildTemplateParams:  params,
		DockerfileInline:     app.DockerfileInline,
		InlineParams:         map[string]string{},
	}
}

func (s *ApplicationService) requireEnvForBuildConfig(ctx context.Context, envID string) (*model.Environment, error) {
	if _, perr := uuid.Parse(envID); perr != nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if env == nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	return env, nil
}

func (s *ApplicationService) findAppForBuildConfig(ctx context.Context, appID string) (*model.Application, error) {
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if app == nil {
		return nil, errx.NotFound("应用不存在")
	}
	return app, nil
}

// buildConfigDTO 组装 DTO：环境行存在即独立配置，否则回退应用级初始值（inherited=true）。
// 环境行只查一次，同时用于取值与继承判定
func (s *ApplicationService) buildConfigDTO(ctx context.Context, app *model.Application, envID string) (*ApplicationBuildConfig, error) {
	var row *model.ApplicationBuildConfig
	if s.buildConfigs != nil {
		found, err := s.buildConfigs.Find(ctx, app.ID, envID)
		if err != nil {
			return nil, err
		}
		row = found
	}
	cfg := row
	if cfg == nil {
		cfg = appLevelBuildConfig(app)
	}
	s.applyEnvDefaultRegistryFallback(ctx, envID, cfg)
	return &ApplicationBuildConfig{
		EnvironmentID:        envID,
		GitRepo:              app.GitRepo,
		RegistryType:         cfg.RegistryType,
		RegistryURL:          cfg.RegistryURL,
		RegistryProject:      cfg.RegistryProject,
		RegistryCredentialID: cfg.RegistryCredentialID,
		DockerfileSource:     cfg.DockerfileSource,
		DockerfilePath:       cfg.DockerfilePath,
		BuildTemplateID:      cfg.BuildTemplateID,
		BuildTemplateVersion: cfg.BuildTemplateVersion,
		BuildTemplateParams:  cfg.BuildTemplateParams,
		DockerfileInline:     cfg.DockerfileInline,
		InlineParams:         cfg.InlineParams,
		Inherited:            row == nil,
	}, nil
}

func (s *ApplicationService) GetBuildConfig(ctx context.Context, appID, envID string) (*ApplicationBuildConfig, error) {
	if _, err := s.requireEnvForBuildConfig(ctx, envID); err != nil {
		return nil, err
	}
	app, err := s.findAppForBuildConfig(ctx, appID)
	if err != nil {
		return nil, err
	}
	return s.buildConfigDTO(ctx, app, envID)
}

// SaveBuildConfig 保存单个环境的构建配置；保存后该环境与应用级初始值脱钩
func (s *ApplicationService) SaveBuildConfig(ctx context.Context, appID, envID string, in SaveApplicationBuildConfig, operator string) (*ApplicationBuildConfig, error) {
	if _, err := s.requireEnvForBuildConfig(ctx, envID); err != nil {
		return nil, err
	}
	if s.buildConfigs == nil {
		return nil, errx.ServiceUnavailable("构建配置存储未装配")
	}
	// B4 租约拆分：普通保存路径只用 30s 租约，崩溃残留窗口从 2m50s 降到 50s；
	// 凭证变更需要后台刷新时才在移交前把租约延长到 refreshBudget，
	// 保证后台 Secret 刷新期间不被删除互斥/其他副本抢占
	const refreshBudget = 2 * time.Minute
	deadline := time.Now().Add(30 * time.Second)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	claimUntil, release, err := claimApplicationWrite(ctx, s.apps, appID, deadline, false)
	if err != nil {
		return nil, err
	}
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if app == nil {
		return nil, errx.NotFound("应用不存在")
	}
	// B5 凭证变更基线：先读出当前环境已保存的行（而非应用级初始值），
	// 用户把环境行改回与应用级相同的凭证时也应触发 Secret 刷新
	// 读取失败 fail closed：同文件 B13 已要求 effectiveBuildConfig 失败时不得静默继续
	existingRow, err := s.buildConfigs.Find(ctx, app.ID, envID)
	if err != nil {
		return nil, err
	}
	prevCredentialID := app.RegistryCredentialID
	prevTemplateID := app.BuildTemplateID
	prevTemplateVersion := app.BuildTemplateVersion
	if existingRow != nil {
		prevCredentialID = existingRow.RegistryCredentialID
		prevTemplateID = existingRow.BuildTemplateID
		prevTemplateVersion = existingRow.BuildTemplateVersion
	}
	row := &model.ApplicationBuildConfig{
		ApplicationID:        app.ID,
		EnvironmentID:        envID,
		RegistryType:         strings.TrimSpace(in.RegistryType),
		RegistryURL:          strings.TrimSpace(in.RegistryURL),
		RegistryProject:      strings.TrimSpace(in.RegistryProject),
		RegistryCredentialID: strings.TrimSpace(in.RegistryCredentialID),
		DockerfileSource:     strings.TrimSpace(in.DockerfileSource),
		DockerfilePath:       strings.TrimSpace(in.DockerfilePath),
		BuildTemplateID:      strings.TrimSpace(in.BuildTemplateID),
		BuildTemplateVersion: in.BuildTemplateVersion,
		BuildTemplateParams:  normalizeBuildTemplateParams(in.BuildTemplateParams),
		DockerfileInline:     in.DockerfileInline,
		InlineParams:         normalizeInlineParams(in.InlineParams),
	}
	if row.BuildTemplateVersion < 0 {
		return nil, errx.Validation("构建模板版本非法")
	}
	// 旧客户端未携带版本（0）：同模板保留既有钉住版本，避免改其他字段时被静默升级到最新；
	// 新绑定/换模板保持 0，由 validateDockerfileSource 解析当前版本后回写钉住
	if row.DockerfileSource == model.DockerfileSourceTemplate && row.BuildTemplateVersion == 0 &&
		prevTemplateVersion > 0 && row.BuildTemplateID == prevTemplateID {
		row.BuildTemplateVersion = prevTemplateVersion
	}
	probe := *app
	probe.RegistryType = row.RegistryType
	probe.RegistryURL = row.RegistryURL
	probe.RegistryProject = row.RegistryProject
	probe.RegistryCredentialID = row.RegistryCredentialID
	probe.DockerfileSource = row.DockerfileSource
	probe.DockerfilePath = row.DockerfilePath
	probe.BuildTemplateID = row.BuildTemplateID
	probe.BuildTemplateVersion = row.BuildTemplateVersion
	probe.BuildTemplateParams = row.BuildTemplateParams
	probe.DockerfileInline = row.DockerfileInline
	if err := s.validateDockerfileSource(ctx, &probe); err != nil {
		return nil, err
	}
	// inline 参数校验：probe 是应用模型无 inline_params 字段，直接用环境行值校验
	if probe.DockerfileSource == model.DockerfileSourceInline {
		if _, err := ResolveInlineParams(row.DockerfileInline, row.InlineParams); err != nil {
			return nil, errx.Validation("自定义 Dockerfile 参数校验失败: " + err.Error())
		}
	}
	if err := model.ValidateRegistryProject(probe.RegistryType, probe.RegistryProject); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.validateCredentialLink(ctx, probe.RegistryCredentialID, probe.RegistryType); err != nil {
		return nil, err
	}
	if err := s.applyRegistryProject(ctx, &probe); err != nil {
		return nil, err
	}
	if err := model.ValidateRegistryConfig(probe.RegistryType, probe.RegistryURL); err != nil {
		return nil, errx.Validation(err.Error())
	}
	credentialChanged := probe.RegistryCredentialID != prevCredentialID
	row.RegistryType = probe.RegistryType
	row.RegistryURL = probe.RegistryURL
	row.RegistryProject = probe.RegistryProject
	row.RegistryCredentialID = probe.RegistryCredentialID
	row.DockerfileSource = probe.DockerfileSource
	row.DockerfilePath = probe.DockerfilePath
	row.BuildTemplateID = probe.BuildTemplateID
	row.BuildTemplateVersion = probe.BuildTemplateVersion
	row.BuildTemplateParams = probe.BuildTemplateParams
	row.DockerfileInline = probe.DockerfileInline
	if err := s.buildConfigs.SaveWithExisting(ctx, row, existingRow); err != nil {
		return nil, err
	}
	if refresh := s.pullSecretRefresher; credentialChanged && refresh != nil {
		transferred = true
		// 写入领取随后台刷新移交：先延长租约覆盖刷新预算，再移交释放。
		// 延长失败时退回原租约释放，刷新仍会执行（失败会记录日志）
		refreshUntil := claimUntil
		renewUntil := time.Now().Add(refreshBudget + appWriteReleaseGrace).Truncate(time.Microsecond)
		if err := s.apps.RenewExternalWrite(context.WithoutCancel(ctx), app.ID, claimUntil, renewUntil); err != nil {
			logger.WithCtx(ctx).Warn("延长应用写入领取失败，后台刷新降级执行",
				zap.String("application", app.ID), zap.Bool("degraded", true), zap.Error(err))
		} else {
			refreshUntil = renewUntil
		}
		goSafe("refresh-registry-pull-secrets", func() {
			defer func() {
				releaseCtx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer rcancel()
				if err := s.apps.ReleaseExternalWrite(releaseCtx, app.ID, refreshUntil); err != nil {
					logger.WithCtx(releaseCtx).Warn("释放应用写入领取失败",
						zap.String("application", app.ID), zap.Error(err))
				}
			}()
			// 独立 context：刷新须过请求生命周期（删除互斥依赖其存活）
			refreshCtx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), refreshBudget)
			defer rcancel()
			refresh(refreshCtx, app)
		})
	}
	// 保存路径已持有最终行，直接组装 DTO，避免再查一次同行
	return &ApplicationBuildConfig{
		EnvironmentID:        envID,
		GitRepo:              app.GitRepo,
		RegistryType:         row.RegistryType,
		RegistryURL:          row.RegistryURL,
		RegistryProject:      row.RegistryProject,
		RegistryCredentialID: row.RegistryCredentialID,
		DockerfileSource:     row.DockerfileSource,
		DockerfilePath:       row.DockerfilePath,
		BuildTemplateID:      row.BuildTemplateID,
		BuildTemplateVersion: row.BuildTemplateVersion,
		BuildTemplateParams:  row.BuildTemplateParams,
		DockerfileInline:     row.DockerfileInline,
		InlineParams:         row.InlineParams,
		Inherited:            false,
	}, nil
}

// normalizeBuildTemplateParams 把 nil 归一成空 map：
// Postgres JSONB 不接受 NULL，保存时统一存为 {}。Create 路径
// （repository BeforeCreate）已做过，Update 路径（repository Save）
// 不触发 hook，这里在 service 层兜底
func normalizeBuildTemplateParams(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// normalizeInlineParams nil 归一空 map 并剪掉空白值：空值=未提供（ARG 默认值生效），
// 与 ResolveInlineParams 的注入语义一致，不落库占位
func normalizeInlineParams(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if strings.TrimSpace(v) == "" {
			continue
		}
		out[k] = v
	}
	return out
}
