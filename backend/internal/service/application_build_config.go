package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"strings"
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
	BuildTemplateParams  map[string]string `json:"build_template_params,omitempty"`
	DockerfileInline     string            `json:"dockerfile_inline,omitempty"`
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
	BuildTemplateParams  map[string]string `json:"build_template_params"`
	DockerfileInline     string            `json:"dockerfile_inline"`
}

// SetBuildConfigRepo 装配按环境构建配置仓储（main 装配点）；
// 未装配时读取回退应用级初始值，保存报错（防静默放行）
func (s *ApplicationService) SetBuildConfigRepo(r *repository.ApplicationBuildConfigRepository) {
	s.buildConfigs = r
}

// effectiveBuildConfig 构建/部署链路的环境化配置解析：优先按环境行，
// 无行回退应用级初始值。不校验环境存在性（调用方自带环境上下文）。
func (s *ApplicationService) effectiveBuildConfig(ctx context.Context, app *model.Application, envID string) (*model.ApplicationBuildConfig, error) {
	envID = strings.TrimSpace(envID)
	if envID != "" && s.buildConfigs != nil {
		row, err := s.buildConfigs.Find(ctx, app.ID, envID)
		if err != nil {
			return nil, err
		}
		if row != nil {
			return row, nil
		}
	}
	return appLevelBuildConfig(app), nil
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
		BuildTemplateParams:  params,
		DockerfileInline:     app.DockerfileInline,
	}
}

func (s *ApplicationService) requireEnvForBuildConfig(ctx context.Context, envID string) (*model.Environment, error) {
	if _, perr := uuid.Parse(envID); perr != nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		return nil, err
	}
	if env == nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	return env, nil
}

func (s *ApplicationService) buildConfigDTO(ctx context.Context, appID, envID string) (*ApplicationBuildConfig, error) {
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	cfg, err := s.effectiveBuildConfig(ctx, app, envID)
	if err != nil {
		return nil, err
	}
	inherited := true
	if s.buildConfigs != nil {
		row, err := s.buildConfigs.Find(ctx, app.ID, envID)
		if err != nil {
			return nil, err
		}
		inherited = row == nil
	}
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
		BuildTemplateParams:  cfg.BuildTemplateParams,
		DockerfileInline:     cfg.DockerfileInline,
		Inherited:            inherited,
	}, nil
}

func (s *ApplicationService) GetBuildConfig(ctx context.Context, appID, envID string) (*ApplicationBuildConfig, error) {
	if _, err := s.requireEnvForBuildConfig(ctx, envID); err != nil {
		return nil, err
	}
	return s.buildConfigDTO(ctx, appID, envID)
}

// SaveBuildConfig 保存单个环境的构建配置；保存后该环境与应用级初始值脱钩
func (s *ApplicationService) SaveBuildConfig(ctx context.Context, appID, envID string, in SaveApplicationBuildConfig, operator string) (*ApplicationBuildConfig, error) {
	if _, err := s.requireEnvForBuildConfig(ctx, envID); err != nil {
		return nil, err
	}
	if s.buildConfigs == nil {
		return nil, errx.ServiceUnavailable("构建配置存储未装配")
	}
	deadline := time.Now().Add(30 * time.Second)
	const refreshBudget = 2 * time.Minute
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	_, release, err := claimApplicationWrite(ctx, s.apps, appID, deadline, false)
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
		return nil, err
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
		BuildTemplateParams:  in.BuildTemplateParams,
		DockerfileInline:     in.DockerfileInline,
	}
	probe := *app
	probe.RegistryType = row.RegistryType
	probe.RegistryURL = row.RegistryURL
	probe.RegistryProject = row.RegistryProject
	probe.RegistryCredentialID = row.RegistryCredentialID
	probe.DockerfileSource = row.DockerfileSource
	probe.DockerfilePath = row.DockerfilePath
	probe.BuildTemplateID = row.BuildTemplateID
	probe.BuildTemplateParams = row.BuildTemplateParams
	probe.DockerfileInline = row.DockerfileInline
	if err := s.validateDockerfileSource(ctx, &probe); err != nil {
		return nil, err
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
	credentialChanged := probe.RegistryCredentialID != app.RegistryCredentialID
	row.RegistryType = probe.RegistryType
	row.RegistryURL = probe.RegistryURL
	row.RegistryProject = probe.RegistryProject
	row.RegistryCredentialID = probe.RegistryCredentialID
	row.DockerfileSource = probe.DockerfileSource
	row.DockerfilePath = probe.DockerfilePath
	row.BuildTemplateID = probe.BuildTemplateID
	row.BuildTemplateParams = probe.BuildTemplateParams
	row.DockerfileInline = probe.DockerfileInline
	if err := s.buildConfigs.Save(ctx, row); err != nil {
		return nil, err
	}
	if refresh := s.pullSecretRefresher; credentialChanged && refresh != nil {
		transferred = true
		// 写入领取随后台刷新移交，不能在 HTTP 响应返回时释放
		goSafe("refresh-registry-pull-secrets", func() {
			defer release()
			// 独立 context：刷新须过请求生命周期（删除互斥依赖其存活）
			refreshCtx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), refreshBudget)
			defer rcancel()
			refresh(refreshCtx, app)
		})
	}
	return s.buildConfigDTO(ctx, app.ID, envID)
}
