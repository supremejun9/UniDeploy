package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// CredentialService 镜像仓库凭证管理（Admin）
type CredentialService struct {
	creds            *repository.RegistryCredentialRepository
	apps             *repository.ApplicationRepository
	buildConfigs     *repository.ApplicationBuildConfigRepository
	envs             *repository.EnvironmentRepository
	bindings         *repository.ApplicationGitOpsBindingRepository
	pullSecretPusher PullSecretEnvPusher
}

func NewCredentialService(creds *repository.RegistryCredentialRepository, apps *repository.ApplicationRepository) *CredentialService {
	return &CredentialService{creds: creds, apps: apps}
}

// SetBuildConfigRepo 装配按环境构建配置仓储（删除凭证前检查环境级构建配置引用）
func (s *CredentialService) SetBuildConfigRepo(r *repository.ApplicationBuildConfigRepository) {
	s.buildConfigs = r
}

// SetGovernanceDeps 装配引用反查与 PullSecret 批量重推所需依赖。
func (s *CredentialService) SetGovernanceDeps(
	envs *repository.EnvironmentRepository,
	bindings *repository.ApplicationGitOpsBindingRepository,
	pusher PullSecretEnvPusher,
) {
	s.envs = envs
	s.bindings = bindings
	s.pullSecretPusher = pusher
}

// List 返回凭证列表（Secret 不回显）
func (s *CredentialService) List(ctx context.Context) ([]model.RegistryCredential, error) {
	return s.creds.List(ctx)
}

func (s *CredentialService) Get(ctx context.Context, id string) (*model.RegistryCredential, error) {
	cred, err := s.creds.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return nil, errx.NotFound("凭证不存在")
		}
		return nil, err
	}
	return cred, nil
}

type SaveCredentialInput struct {
	Name        string
	Type        string
	Username    string
	Secret      string
	RegistryURL string
	Region      string
	ProjectID   string
	ExpiresAt   *time.Time
}

func validateCredentialInput(in SaveCredentialInput) error {
	if in.Name == "" {
		return errx.Validation("凭证名称不能为空")
	}
	if !model.IsValidCredentialType(in.Type) {
		return errx.Validation("不支持的凭证类型（可选 harbor / dockerhub / huaweicloud_swr）")
	}
	if in.Username == "" {
		return errx.Validation("用户名/AK 不能为空")
	}
	if in.Secret == "" {
		return errx.Validation("密码/SecretKey 不能为空")
	}
	if in.Type == model.CredentialTypeHuaweiCloudSWR && in.Region == "" {
		return errx.Validation("华为云 SWR 凭证必须填写区域（region）")
	}
	if in.Type == model.CredentialTypeHarbor && in.RegistryURL == "" {
		return errx.Validation("Harbor 凭证必须填写仓库地址（registry_url）")
	}
	return nil
}

// Create 创建凭证
func (s *CredentialService) Create(ctx context.Context, in SaveCredentialInput) (*model.RegistryCredential, error) {
	in.Name = trim(in.Name)
	in.Username = trim(in.Username)
	if err := validateCredentialInput(in); err != nil {
		return nil, err
	}
	if exists, err := s.creds.ExistsByName(ctx, in.Name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("凭证名称已存在: " + in.Name)
	}
	cred := &model.RegistryCredential{
		Name:        in.Name,
		Type:        in.Type,
		Username:    in.Username,
		Secret:      in.Secret,
		RegistryURL: trim(in.RegistryURL),
		Region:      trim(in.Region),
		ProjectID:   trim(in.ProjectID),
		ExpiresAt:   in.ExpiresAt,
	}
	if err := s.creds.Create(ctx, cred); err != nil {
		return nil, err
	}
	return cred, nil
}

type UpdateCredentialInput struct {
	Name           *string
	Type           *string
	Username       *string
	Secret         *string // nil = 不修改；指针指向空串也视为不修改
	RegistryURL    *string
	Region         *string
	ProjectID      *string
	ExpiresAt      *time.Time
	ClearExpiresAt bool
}

// Update 更新凭证（Secret 留空表示沿用已保存值）
func (s *CredentialService) Update(ctx context.Context, id string, in UpdateCredentialInput) (*model.RegistryCredential, error) {
	cred, err := s.creds.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return nil, errx.NotFound("凭证不存在")
		}
		return nil, err
	}
	origURL, origType, origUsername, origRegion := cred.RegistryURL, cred.Type, cred.Username, cred.Region
	if in.Name != nil {
		cred.Name = trim(*in.Name)
	}
	if in.Type != nil {
		cred.Type = trim(*in.Type)
	}
	if in.Username != nil {
		cred.Username = trim(*in.Username)
	}
	if in.RegistryURL != nil {
		cred.RegistryURL = trim(*in.RegistryURL)
	}
	if in.Region != nil {
		cred.Region = trim(*in.Region)
	}
	if in.ProjectID != nil {
		cred.ProjectID = trim(*in.ProjectID)
	}
	if in.ClearExpiresAt {
		cred.ExpiresAt = nil
	} else if in.ExpiresAt != nil {
		cred.ExpiresAt = in.ExpiresAt
	}
	secretProvided := in.Secret != nil && *in.Secret != ""
	// 防 SSRF 凭据窃取：修改目标仓库地址、类型、区域或用户名时禁止静默沿用旧密钥，
	// 避免把已保存的旧密钥经 Test/ListProjects 透传到新的攻击者端点
	if !secretProvided && (cred.RegistryURL != origURL || cred.Type != origType || cred.Username != origUsername || cred.Region != origRegion) {
		return nil, errx.Validation("修改仓库地址、类型、区域或用户名时必须重新填写凭据密钥")
	}
	if secretProvided {
		cred.Secret = *in.Secret
	}
	if err := validateCredentialInput(SaveCredentialInput{
		Name:        cred.Name,
		Type:        cred.Type,
		Username:    cred.Username,
		Secret:      cred.Secret,
		RegistryURL: cred.RegistryURL,
		Region:      cred.Region,
		ProjectID:   cred.ProjectID,
	}); err != nil {
		return nil, err
	}
	if exists, err := s.creds.ExistsByName(ctx, cred.Name, id); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("凭证名称已存在: " + cred.Name)
	}
	if err := s.creds.Update(ctx, cred); err != nil {
		return nil, err
	}
	return cred, nil
}

// Delete 删除凭证；有关联应用时拒绝删除
func (s *CredentialService) Delete(ctx context.Context, id string) error {
	if _, err := s.creds.FindByID(ctx, id); err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return errx.NotFound("凭证不存在")
		}
		return err
	}
	linked, err := s.apps.CountByCredential(ctx, id)
	if err != nil {
		return err
	}
	if linked > 0 {
		return errx.Conflict("凭证已被应用关联，请先在应用中解除关联")
	}
	if s.buildConfigs != nil {
		cfgLinked, err := s.buildConfigs.CountByCredential(ctx, id)
		if err != nil {
			return err
		}
		if cfgLinked > 0 {
			return errx.Conflict("凭证已被应用环境构建配置关联，请先在对应环境的构建配置中解除关联")
		}
	}
	if err := s.creds.Delete(ctx, id); err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return errx.NotFound("凭证不存在")
		}
		return err
	}
	return nil
}

// Test 测试凭证连通性（密钥沿用已保存值）
func (s *CredentialService) Test(ctx context.Context, id string) error {
	cred, err := s.creds.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return errx.NotFound("凭证不存在")
		}
		return err
	}
	if err := registry.ProbeCredential(ctx, registry.CredentialParams{
		Type:        cred.Type,
		RegistryURL: cred.RegistryURL,
		Username:    cred.Username,
		Secret:      cred.Secret,
		Region:      cred.Region,
		ProjectID:   cred.ProjectID,
	}); err != nil {
		return errx.Validation("凭证验证失败: " + err.Error())
	}
	return nil
}

// CredentialOption 应用表单凭证下拉的轻量选项（不含密钥与审计字段，登录用户可读）
type CredentialOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Username    string `json:"username"`
	RegistryURL string `json:"registry_url,omitempty"`
	Region      string `json:"region,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
}

// ListOptions 返回应用表单凭证下拉的轻量选项（新建/编辑应用时普通用户也可读取）
func (s *CredentialService) ListOptions(ctx context.Context) ([]CredentialOption, error) {
	creds, err := s.creds.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]CredentialOption, 0, len(creds))
	for _, cred := range creds {
		out = append(out, CredentialOption{
			ID:          cred.ID,
			Name:        cred.Name,
			Type:        cred.Type,
			Username:    cred.Username,
			RegistryURL: cred.RegistryURL,
			Region:      cred.Region,
			ProjectID:   cred.ProjectID,
		})
	}
	return out, nil
}

// ListProjects 拉取凭证对应仓库的项目/组织列表（应用表单项目下拉数据源）
func (s *CredentialService) ListProjects(ctx context.Context, id string) ([]string, error) {
	cred, err := s.creds.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return nil, errx.NotFound("凭证不存在")
		}
		return nil, err
	}
	projects, err := registry.ListCredentialProjects(ctx, registry.CredentialParams{
		Type:        cred.Type,
		RegistryURL: cred.RegistryURL,
		Username:    cred.Username,
		Secret:      cred.Secret,
		Region:      cred.Region,
		ProjectID:   cred.ProjectID,
	})
	if err != nil {
		return nil, errx.Validation("拉取项目列表失败: " + err.Error())
	}
	return projects, nil
}

func trim(s string) string {
	return strings.TrimSpace(s)
}
