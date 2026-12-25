package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// resolveGitOpsRepoForEnv 解析环境的 GitOps 配置仓与目标分支（v2.0 §4）：
//   - 环境显式配置 gitops_repo_id 时取该仓库；否则回退唯一 purpose=template 的部署配置仓；
//   - 分支优先 env.GitOpsBranch，未配置时取仓库默认分支。
//
// 无论是否按环境分分支，目录路径恒为 envs/<env>/<app>（由调用方用 kustomize.EnvAppDir 构造）。
func resolveGitOpsRepoForEnv(ctx context.Context, repos *repository.GitLabRepoRepository, env *model.Environment) (*model.GitLabRepo, string, error) {
	if repos == nil {
		return nil, "", fmt.Errorf("GitLab 仓库服务未配置")
	}
	var repo *model.GitLabRepo
	var err error
	if env != nil && strings.TrimSpace(env.GitOpsRepoID) != "" {
		repo, err = repos.FindByID(ctx, strings.TrimSpace(env.GitOpsRepoID))
		if err != nil {
			return nil, "", fmt.Errorf("读取环境绑定的 GitOps 配置仓失败: %w", err)
		}
	} else {
		repo, err = repos.FindFirstByPurpose(ctx, model.GitLabRepoPurposeTemplate)
		if err != nil {
			return nil, "", fmt.Errorf("未配置 GitOps 部署配置仓（purpose=template 的 GitLab 仓库），请先在系统设置中配置: %w", err)
		}
	}
	if repo == nil {
		return nil, "", fmt.Errorf("未找到 GitOps 部署配置仓")
	}
	branch := ""
	if env != nil {
		branch = strings.TrimSpace(env.GitOpsBranch)
	}
	if branch == "" {
		branch = strings.TrimSpace(repo.DefaultBranch)
	}
	if branch == "" {
		branch = "main"
	}
	return repo, branch, nil
}

// normalizeEndpointURL 归一化 ArgoCD / K8s API 地址用于跨环境防撞比较。
func normalizeEndpointURL(u string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(u), "/"))
}

// ensureBindingUnique 共享 ArgoCD / 共享集群防撞校验（§2 P1-9）：
//  1. 同一 normalize(env.ArgoCDURL) 下跨环境 argocd_application 全局唯一；
//  2. 同一 normalize(env.K8sClusterURL) 下跨环境禁止绑定相同 (namespace, workload_kind, workload_name)。
func (s *ApplicationService) ensureBindingUnique(ctx context.Context, env *model.Environment, row *model.ApplicationGitOpsBinding) error {
	if s.gitopsBindings == nil || env == nil || row == nil {
		return nil
	}
	rows, err := s.gitopsBindings.ListAllActive(ctx)
	if err != nil {
		return err
	}
	return checkBindingCollisions(ctx, s.envs, env, row, rows)
}

func checkBindingCollisions(ctx context.Context, envRepo *repository.EnvironmentRepository, env *model.Environment, row *model.ApplicationGitOpsBinding, rows []model.ApplicationGitOpsBinding) error {
	ids := make([]string, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		if r.ApplicationID == row.ApplicationID && r.EnvironmentID == row.EnvironmentID {
			continue
		}
		ids = append(ids, r.EnvironmentID)
	}
	if len(ids) == 0 || envRepo == nil {
		return nil
	}
	envs, err := envRepo.FindByIDs(ctx, ids)
	if err != nil {
		return err
	}
	byID := make(map[string]*model.Environment, len(envs))
	for i := range envs {
		byID[envs[i].ID] = &envs[i]
	}
	argoURL := normalizeEndpointURL(env.ArgoCDURL)
	clusterURL := normalizeEndpointURL(env.K8sClusterURL)
	workload := row.EffectiveWorkloadName("")
	for i := range rows {
		r := &rows[i]
		if r.ApplicationID == row.ApplicationID && r.EnvironmentID == row.EnvironmentID {
			continue
		}
		other := byID[r.EnvironmentID]
		if other == nil || other.IsHost() {
			continue
		}
		if argoURL != "" && normalizeEndpointURL(other.ArgoCDURL) == argoURL && row.ArgoCDApplication != "" && r.ArgoCDApplication == row.ArgoCDApplication {
			return errx.Conflict(fmt.Sprintf("ArgoCD Application %s 已被环境 %s 的其他绑定占用（共享 ArgoCD 实例）", row.ArgoCDApplication, other.Name))
		}
		if clusterURL != "" && normalizeEndpointURL(other.K8sClusterURL) == clusterURL && workload != "" &&
			r.Namespace == row.Namespace && r.EffectiveWorkloadKind() == row.EffectiveWorkloadKind() && r.WorkloadName == workload {
			return errx.Conflict(fmt.Sprintf("工作负载 %s/%s/%s 已被环境 %s 绑定（共享集群）", row.Namespace, row.EffectiveWorkloadKind(), workload, other.Name))
		}
	}
	return nil
}
