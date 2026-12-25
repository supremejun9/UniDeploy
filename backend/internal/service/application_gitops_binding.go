package service

import (
	"context"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// SetGitOpsBindingRepo 装配按环境 GitOps 绑定仓储（main 装配点）；
// 未装配时解析回退 applications.gitops 主绑定，保存/登记报错（防静默放行）
func (s *ApplicationService) SetGitOpsBindingRepo(r *repository.ApplicationGitOpsBindingRepository) {
	s.gitopsBindings = r
}

// GitOpsBindingForEnv 导出版按环境绑定解析（不修改 app），供 Pod/部署等同进程服务复用。
// 返回 nil 表示该环境无绑定（非绑定环境，走标准路径）。
func (s *ApplicationService) GitOpsBindingForEnv(ctx context.Context, app *model.Application, envID string) (*model.GitOpsBinding, error) {
	return s.gitopsBindingForEnv(ctx, app, envID)
}

// gitopsBindingForEnv 按 environmentId 解析 GitOps 绑定（部署/values/回滚等链路的唯一入口）：
//  1. 按环境查绑定表（权威来源）；
//  2. 无行回退 applications.gitops 主绑定：environment_id 命中，或存量全局绑定（environment_id 为空）；
//  3. 都无则返回 nil（非绑定环境，调用方走标准路径 apps/<env>/<app>）。
//
// 不处理 Takeover 优先级（Takeover 进行中由调用方先判断）；不校验环境存在性。
func (s *ApplicationService) gitopsBindingForEnv(ctx context.Context, app *model.Application, envID string) (*model.GitOpsBinding, error) {
	envID = strings.TrimSpace(envID)
	if envID == "" {
		return nil, nil
	}
	if s.gitopsBindings != nil {
		row, err := s.gitopsBindings.Find(ctx, app.ID, envID)
		if err != nil {
			return nil, err
		}
		if row != nil {
			return row.ToBinding(), nil
		}
	}
	if app.GitOps != nil && (app.GitOps.EnvironmentID == envID || app.GitOps.EnvironmentID == "") {
		return app.GitOps, nil
	}
	return nil, nil
}

func effectiveWorkloadName(binding *model.GitOpsBinding, appName string) string {
	if binding != nil && strings.TrimSpace(binding.WorkloadName) != "" {
		return strings.TrimSpace(binding.WorkloadName)
	}
	return appName
}

func recordEffectiveWorkloadName(record *model.DeploymentRecord, binding *model.GitOpsBinding, appName string) string {
	if binding != nil && strings.TrimSpace(binding.WorkloadName) != "" {
		return strings.TrimSpace(binding.WorkloadName)
	}
	if record != nil && record.Target != nil && strings.TrimSpace(record.Target.WorkloadName) != "" {
		return strings.TrimSpace(record.Target.WorkloadName)
	}
	return appName
}
