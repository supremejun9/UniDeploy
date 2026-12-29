package service

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/pkg/errx"
)

// SetInsecureSkipTLSVerify 更新镜像仓库凭证的自签证书 TLS 校验跳过开关（仅内网自签证书 Harbor 显式开启）。
func (s *CredentialService) SetInsecureSkipTLSVerify(ctx context.Context, id string, skip bool) (*model.RegistryCredential, error) {
	cred, err := s.creds.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return nil, errx.NotFound("凭证不存在")
		}
		return nil, err
	}
	cred.InsecureSkipTLSVerify = skip
	if err := s.creds.Update(ctx, cred); err != nil {
		return nil, err
	}
	return cred, nil
}

// TestWithTLS 测试凭证连通性（遵循已保存的 InsecureSkipTLSVerify 设置）。
func (s *CredentialService) TestWithTLS(ctx context.Context, id string) error {
	cred, err := s.creds.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return errx.NotFound("凭证不存在")
		}
		return err
	}
	if err := registry.ProbeCredential(ctx, registry.CredentialParams{
		Type:                  cred.Type,
		RegistryURL:           cred.RegistryURL,
		Username:              cred.Username,
		Secret:                cred.Secret,
		Region:                cred.Region,
		ProjectID:             cred.ProjectID,
		InsecureSkipTLSVerify: cred.InsecureSkipTLSVerify,
	}); err != nil {
		return errx.Validation("凭证验证失败: " + err.Error())
	}
	return nil
}

// ListProjectsWithTLS 拉取凭证对应仓库的项目/组织列表（遵循已保存的 InsecureSkipTLSVerify 设置）。
func (s *CredentialService) ListProjectsWithTLS(ctx context.Context, id string) ([]string, error) {
	cred, err := s.creds.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return nil, errx.NotFound("凭证不存在")
		}
		return nil, err
	}
	projects, err := registry.ListCredentialProjects(ctx, registry.CredentialParams{
		Type:                  cred.Type,
		RegistryURL:           cred.RegistryURL,
		Username:              cred.Username,
		Secret:                cred.Secret,
		Region:                cred.Region,
		ProjectID:             cred.ProjectID,
		InsecureSkipTLSVerify: cred.InsecureSkipTLSVerify,
	})
	if err != nil {
		return nil, errx.Validation("拉取项目列表失败: " + err.Error())
	}
	return projects, nil
}
