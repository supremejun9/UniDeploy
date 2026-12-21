package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func (s *EnvironmentService) ListNamespaces(ctx context.Context, id string) ([]string, error) {
	return listEnvironmentNamespaces(ctx, s.envs, id)
}

func listEnvironmentNamespaces(ctx context.Context, envs *repository.EnvironmentRepository, id string) ([]string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.Validation("环境 ID 无效")
	}
	if envs == nil {
		return nil, errx.ServiceUnavailable("环境服务未配置")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	env, err := envs.FindByID(ctx, id)
	if errors.Is(err, model.ErrEnvironmentNotFound) {
		return nil, errx.NotFound("环境不存在")
	}
	if err != nil {
		return nil, err
	}
	if !env.IsActive {
		return nil, errx.Validation("所选环境未启用")
	}
	if env.IsHost() {
		return nil, errx.Validation("Docker 主机环境无 K8s 名称空间")
	}
	names, err := k8s.ListNamespaces(ctx, []byte(env.K8sKubeconfig))
	if err != nil {
		return nil, errx.ServiceUnavailable("读取 K8s 名称空间失败，请检查环境连接和 namespaces 的 list 权限")
	}
	return names, nil
}
