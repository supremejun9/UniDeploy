package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// Secret 内容上限：settings.xml 全文实测在 KB 量级，256KiB 已远超正常场景，
// 同时防止把凭证表当文件存储滥用（K8s Secret 单对象上限 1MiB，挂载前留足余量）
const maxBuildCredentialSecretBytes = 256 << 10

// BuildCredentialService Native 构建凭证管理（settings:manage）
type BuildCredentialService struct {
	creds     *repository.BuildCredentialRepository
	pipelines *repository.PipelineRepository
}

func NewBuildCredentialService(creds *repository.BuildCredentialRepository, pipelines *repository.PipelineRepository) *BuildCredentialService {
	return &BuildCredentialService{creds: creds, pipelines: pipelines}
}

// List 返回凭证列表（Secret 不回显）
func (s *BuildCredentialService) List(ctx context.Context) ([]model.BuildCredential, error) {
	return s.creds.List(ctx)
}

// SaveBuildCredentialInput 创建输入；Update 复用（指针字段语义见 UpdateBuildCredentialInput）
type SaveBuildCredentialInput struct {
	Name      string
	Type      string
	Secret    string
	Host      string
	Remarks   string
	ExpiresAt *time.Time
}

func validateBuildCredentialInput(in SaveBuildCredentialInput) error {
	if in.Name == "" {
		return errx.Validation("凭证名称不能为空")
	}
	if !model.IsValidBuildCredentialType(in.Type) {
		return errx.Validation("不支持的凭证类型（可选 maven_settings / npmrc / git_token）")
	}
	if in.Secret == "" {
		return errx.Validation("凭证内容不能为空")
	}
	if len(in.Secret) > maxBuildCredentialSecretBytes {
		return errx.Validation("凭证内容超过上限（256KiB），请检查是否误粘贴了无关文件")
	}
	// maven_settings 轻量防呆：合法 settings.xml 必含 <settings> 根元素，
	// 拦截最常见的内容粘错类型问题；npmrc/git_token 格式自由不校验
	if in.Type == model.BuildCredentialTypeMavenSettings && !strings.Contains(in.Secret, "<settings") {
		return errx.Validation("Maven 凭证内容应包含 <settings> 根元素，请确认粘贴的是 settings.xml 全文")
	}
	if in.Type == model.BuildCredentialTypeGitToken && strings.TrimSpace(in.Host) == "" {
		return errx.Validation("Git 令牌必须填写私仓 Host（如 gitlab.example.com），用于构建期仓库地址重写")
	}
	// Host 将拼进构建容器内的 .gitconfig insteadOf 行，白名单拦截换行/方括号等
	// 结构字符，防止注入任意 gitconfig 指令（credential.helper 等具命令执行语义）
	if in.Type == model.BuildCredentialTypeGitToken && !model.IsValidGitHost(strings.TrimSpace(in.Host)) {
		return errx.Validation("Git 令牌 Host 格式非法（仅允许字母、数字、点、下划线、连字符与端口）")
	}
	return nil
}

// Create 创建凭证（Secret 加密落库）
func (s *BuildCredentialService) Create(ctx context.Context, in SaveBuildCredentialInput, createdBy string) (*model.BuildCredential, error) {
	in.Name = trim(in.Name)
	in.Host = trim(in.Host)
	in.Remarks = trim(in.Remarks)
	if err := validateBuildCredentialInput(in); err != nil {
		return nil, err
	}
	if exists, err := s.creds.ExistsByName(ctx, in.Name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("凭证名称已存在: " + in.Name)
	}
	cred := &model.BuildCredential{
		Name:      in.Name,
		Type:      in.Type,
		Secret:    in.Secret,
		Host:      in.Host,
		Remarks:   in.Remarks,
		CreatedBy: createdBy,
		ExpiresAt: in.ExpiresAt,
	}
	if err := s.creds.Create(ctx, cred); err != nil {
		return nil, err
	}
	return cred, nil
}

// UpdateBuildCredentialInput 部分更新；Secret 为 nil 或空串表示沿用已保存值
type UpdateBuildCredentialInput struct {
	Name           *string
	Type           *string
	Secret         *string
	Host           *string
	Remarks        *string
	ExpiresAt      *time.Time
	ClearExpiresAt bool
}

func (s *BuildCredentialService) Update(ctx context.Context, id string, in UpdateBuildCredentialInput) (*model.BuildCredential, error) {
	cred, err := s.findCredential(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		cred.Name = trim(*in.Name)
	}
	if in.Type != nil {
		cred.Type = trim(*in.Type)
	}
	if in.Secret != nil && *in.Secret != "" {
		cred.Secret = *in.Secret
	}
	if in.Host != nil {
		cred.Host = trim(*in.Host)
	}
	if in.Remarks != nil {
		cred.Remarks = trim(*in.Remarks)
	}
	if in.ClearExpiresAt {
		cred.ExpiresAt = nil
	} else if in.ExpiresAt != nil {
		cred.ExpiresAt = in.ExpiresAt
	}
	if err := validateBuildCredentialInput(SaveBuildCredentialInput{
		Name:    cred.Name,
		Type:    cred.Type,
		Secret:  cred.Secret,
		Host:    cred.Host,
		Remarks: cred.Remarks,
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

// Delete 删除凭证；已被流水线绑定时拒绝
func (s *BuildCredentialService) Delete(ctx context.Context, id string) error {
	if _, err := s.findCredential(ctx, id); err != nil {
		return err
	}
	bound, err := s.creds.CountBoundPipelines(ctx, id)
	if err != nil {
		return err
	}
	if bound > 0 {
		return errx.Conflict("凭证已被流水线绑定，请先在应用流水线配置中解除绑定")
	}
	if err := s.creds.Delete(ctx, id); err != nil {
		if errors.Is(err, model.ErrBuildCredentialNotFound) {
			return errx.NotFound("凭证不存在")
		}
		return err
	}
	return nil
}

// BuildCredentialOption 流水线配置凭证下拉的轻量选项（不含 Secret，登录用户可读）
type BuildCredentialOption struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Host    string `json:"host,omitempty"`
	Remarks string `json:"remarks,omitempty"`
}

// ListOptions 返回流水线配置凭证下拉的轻量选项
func (s *BuildCredentialService) ListOptions(ctx context.Context) ([]BuildCredentialOption, error) {
	creds, err := s.creds.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]BuildCredentialOption, 0, len(creds))
	for _, cred := range creds {
		out = append(out, BuildCredentialOption{
			ID:      cred.ID,
			Name:    cred.Name,
			Type:    cred.Type,
			Host:    cred.Host,
			Remarks: cred.Remarks,
		})
	}
	return out, nil
}

func (s *BuildCredentialService) findCredential(ctx context.Context, id string) (*model.BuildCredential, error) {
	cred, err := s.creds.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrBuildCredentialNotFound) {
			return nil, errx.NotFound("凭证不存在")
		}
		return nil, err
	}
	return cred, nil
}
