package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

// MaxAppNameLength 应用名称长度上限（RFC1123 标签最长 63 字符）
const MaxAppNameLength = 63

// appNamePattern RFC1123 规范正则：小写字母/数字/中划线，以字母数字开头和结尾。
// 应用名直接用作 K8s Namespace 与 ArgoCD Application 名称的一部分，
// 非法名称会导致下游部署 API 拒绝、资源创建失败
var appNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ValidateAppName 校验应用名称符合 RFC1123 规范（可作 K8s Namespace / ArgoCD 应用名）
func ValidateAppName(name string) error {
	if name == "" {
		return errx.Validation("应用名称不能为空")
	}
	if len(name) > MaxAppNameLength {
		return errx.Validation(fmt.Sprintf("应用名称长度不能超过 %d 字符（RFC1123 上限）", MaxAppNameLength))
	}
	if !appNamePattern.MatchString(name) {
		return errx.Validation("应用名称须符合 RFC1123 规范：仅小写字母、数字与中划线（-），并以字母或数字开头和结尾")
	}
	return nil
}

type ApplicationService struct {
	gitlabs  *repository.GitLabRepoRepository
	apps     *repository.ApplicationRepository
	registry *registry.Manager
	creds    *repository.RegistryCredentialRepository
	envs     *repository.EnvironmentRepository
	deploys  *repository.DeploymentRepository
	// members 应用成员归属表（R01）：应用创建者自动写入 owner；
	// 仅用于创建时的归属初始化，归属判定统一走 ApplicationMemberService
	members *repository.ApplicationMemberRepository
	argo    ArgoCDClientFactory
}

// 默认副本与资源限制通过部署配置仓库读写。
func NewApplicationService(
	apps *repository.ApplicationRepository,
	registryMgr *registry.Manager,
	creds *repository.RegistryCredentialRepository,
	envs *repository.EnvironmentRepository,
	deploys *repository.DeploymentRepository,
	members *repository.ApplicationMemberRepository,
	argo ArgoCDClientFactory,
) *ApplicationService {
	return &ApplicationService{apps: apps, registry: registryMgr, creds: creds, envs: envs, deploys: deploys, members: members, argo: argo}
}

type CreateApplicationInput struct {
	Name                 string
	GitRepo              string
	DockerfilePath       string
	DefaultReplicas      int
	CPULimit             string
	MemoryLimit          string
	RegistryType         string
	RegistryURL          string
	RegistryCredentialID string
}

type UpdateApplicationInput struct {
	Name                 *string
	GitRepo              *string
	DockerfilePath       *string
	DefaultReplicas      *int
	CPULimit             *string
	MemoryLimit          *string
	RegistryType         *string
	RegistryURL          *string
	RegistryCredentialID *string
}

// validateCredentialLink 校验应用关联的凭证存在且类型匹配
func (s *ApplicationService) validateCredentialLink(ctx context.Context, credentialID string, registryType string) error {
	if credentialID == "" {
		return nil
	}
	cred, err := s.creds.FindByID(ctx, credentialID)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return errx.Validation("关联的镜像凭证不存在")
		}
		return err
	}
	if registryType != "" && cred.Type != registryType {
		return errx.Validation("镜像凭证类型（" + cred.Type + "）与镜像仓库类型（" + registryType + "）不匹配")
	}
	return nil
}

// Create 创建应用；operator 为操作人用户名（落 created_by），operatorID 为其用户 ID，
// 创建成功后自动写入 owner 成员记录（R01 归属初始化）
func (s *ApplicationService) Create(ctx context.Context, in CreateApplicationInput, operator string, operatorID string) (*model.Application, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.GitRepo = strings.TrimSpace(in.GitRepo)
	if in.Name == "" {
		return nil, errx.Validation("应用名称不能为空")
	}
	if err := ValidateAppName(in.Name); err != nil {
		return nil, err
	}
	if in.GitRepo == "" {
		return nil, errx.Validation("Git 仓库地址不能为空")
	}
	exists, err := s.apps.ExistsByName(ctx, in.Name, "")
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errx.Conflict("应用名称已存在: " + in.Name)
	}
	app := &model.Application{
		Name:                 in.Name,
		GitRepo:              in.GitRepo,
		DockerfilePath:       in.DockerfilePath,
		DefaultReplicas:      in.DefaultReplicas,
		CPULimit:             in.CPULimit,
		MemoryLimit:          in.MemoryLimit,
		RegistryType:         strings.TrimSpace(in.RegistryType),
		RegistryURL:          strings.TrimSpace(in.RegistryURL),
		RegistryCredentialID: strings.TrimSpace(in.RegistryCredentialID),
		CreatedBy:            operator,
	}
	if err := model.ValidateRegistryConfig(app.RegistryType, app.RegistryURL); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.validateCredentialLink(ctx, app.RegistryCredentialID, app.RegistryType); err != nil {
		return nil, err
	}
	if err := s.apps.Create(ctx, app); err != nil {
		return nil, err
	}
	// 创建者自动成为 owner（归属初始化；members 未装配属于装配错误，失败即返回）
	if err := s.members.Add(ctx, app.ID, operatorID, model.AppMemberRoleOwner); err != nil {
		return nil, err
	}
	return app, nil
}

func (s *ApplicationService) Get(ctx context.Context, id string) (*model.Application, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s.loadDeploymentConfig(ctx, app)
	return app, nil
}

func (s *ApplicationService) List(ctx context.Context, filter repository.ApplicationListFilter) (*repository.ApplicationListResult, error) {
	result, err := s.apps.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	s.loadDeploymentConfigs(ctx, result.Items)
	return result, nil
}

func (s *ApplicationService) Update(ctx context.Context, id string, in UpdateApplicationInput) (*model.Application, error) {
	if in.DefaultReplicas != nil || in.CPULimit != nil || in.MemoryLimit != nil {
		return nil, errx.Validation("副本数和资源限制请通过部署配置表单修改并同步到 Git YAML")
	}
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if app.Takeover != nil && (in.Name != nil || in.DockerfilePath != nil ||
		(in.GitRepo == nil && in.RegistryType == nil && in.RegistryURL == nil && in.RegistryCredentialID == nil)) {
		return nil, errx.Validation("接管应用仅支持修改源码仓库和镜像仓库配置")
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, errx.Validation("应用名称不能为空")
		}
		if err := ValidateAppName(name); err != nil {
			return nil, err
		}
		if name != app.Name {
			exists, err := s.apps.ExistsByName(ctx, name, id)
			if err != nil {
				return nil, err
			}
			if exists {
				return nil, errx.Conflict("应用名称已存在: " + name)
			}
		}
		app.Name = name
	}
	if in.GitRepo != nil {
		gitRepo := strings.TrimSpace(*in.GitRepo)
		if gitRepo == "" && app.Takeover == nil {
			return nil, errx.Validation("Git 仓库地址不能为空")
		}
		app.GitRepo = gitRepo
	}
	if in.DockerfilePath != nil {
		app.DockerfilePath = *in.DockerfilePath
	}
	if in.RegistryType != nil {
		app.RegistryType = strings.TrimSpace(*in.RegistryType)
	}
	if in.RegistryURL != nil {
		app.RegistryURL = strings.TrimSpace(*in.RegistryURL)
	}
	if in.RegistryCredentialID != nil {
		app.RegistryCredentialID = strings.TrimSpace(*in.RegistryCredentialID)
	}
	if err := model.ValidateRegistryConfig(app.RegistryType, app.RegistryURL); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.validateCredentialLink(ctx, app.RegistryCredentialID, app.RegistryType); err != nil {
		return nil, err
	}
	if err := s.apps.Update(ctx, app); err != nil {
		return nil, err
	}
	s.loadDeploymentConfig(ctx, app)
	return app, nil
}

func (s *ApplicationService) Delete(ctx context.Context, id string) error {
	if _, err := s.apps.FindByID(ctx, id); err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return errx.NotFound("应用不存在")
		}
		return err
	}
	if err := s.apps.Delete(ctx, id); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("应用不存在")
		}
		return err
	}
	return nil
}

// ListImageTags 从应用的镜像仓库拉取 Tag 列表，按推送时间倒序，默认最多 50 个
func (s *ApplicationService) ListImageTags(ctx context.Context, id string, limit int) ([]registry.TagInfo, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if app.RegistryType == "" && app.Takeover == nil {
		return nil, errx.Validation("应用未配置镜像仓库类型，请先在应用中设置 registry_type")
	}
	if limit <= 0 {
		limit = registry.DefaultTagLimit
	}
	var client registry.Client
	var prefix string
	// 优先使用应用关联的凭证；未关联时回退到全局仓库配置
	if app.Takeover != nil {
		client, prefix, err = s.takeoverImageClient(ctx, app)
	} else if app.RegistryCredentialID != "" {
		cred, credErr := s.creds.FindByID(ctx, app.RegistryCredentialID)
		if credErr != nil {
			if errors.Is(credErr, model.ErrCredentialNotFound) {
				return nil, errx.Validation("应用关联的镜像凭证不存在，请重新选择")
			}
			return nil, credErr
		}
		registryURL, urlErr := applicationRegistryURL(app.RegistryURL, cred.RegistryURL)
		if urlErr != nil {
			return nil, urlErr
		}
		client, prefix, err = registry.ClientForCredential(registry.CredentialParams{
			Type:        cred.Type,
			RegistryURL: registryURL,
			Username:    cred.Username,
			Secret:      cred.Secret,
			Region:      cred.Region,
			ProjectID:   cred.ProjectID,
		})
	} else {
		client, prefix, err = s.registry.ClientFor(app.RegistryType, app.RegistryURL)
	}
	if err != nil {
		return nil, errx.Validation(err.Error())
	}
	repo := registry.JoinRepo(prefix, app.Name)
	if app.Takeover != nil {
		repo = prefix
	}
	tags, err := client.ListTags(ctx, repo, limit)
	if err != nil {
		switch {
		case errors.Is(err, registry.ErrUnauthorized):
			return nil, errx.Validation("镜像仓库认证失败，请检查仓库凭证配置")
		case errors.Is(err, registry.ErrRepositoryNotFound):
			return nil, errx.NotFound("镜像仓库不存在: " + repo)
		default:
			return nil, errx.InternalDetail("拉取镜像 Tag 失败: ", err)
		}
	}
	return tags, nil
}

// 应用决定项目路径，凭证提供认证；禁止将凭证发送给不同仓库。
func applicationRegistryURL(appURL, credentialURL string) (string, error) {
	appURL, credentialURL = strings.TrimSpace(appURL), strings.TrimSpace(credentialURL)
	if appURL == "" {
		return credentialURL, nil
	}
	appBase, _ := registry.SplitBaseAndPrefix(appURL)
	credentialBase, _ := registry.SplitBaseAndPrefix(credentialURL)
	if credentialBase != "" && !strings.EqualFold(appBase, credentialBase) {
		return "", errx.Validation("应用仓库地址与镜像凭证地址不一致，请选择对应仓库的凭证")
	}
	return appURL, nil
}

func (s *ApplicationService) SetGitLabRepositories(r *repository.GitLabRepoRepository) { s.gitlabs = r }
