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

// GitOpsBindingRepo 暴露仓储给部署/接管等同进程服务复用（避免各自重复装配）
func (s *ApplicationService) GitOpsBindingRepo() *repository.ApplicationGitOpsBindingRepository {
	return s.gitopsBindings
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

// ScopeAppToEnv 把 app.GitOps 指向目标环境的绑定（已登记的绑定环境），使后续
// resolveDeploymentTarget / valuesClient 等直接读 app.GitOps 的纯函数无需改签名。
// 接管进行中（Takeover 命中该环境）时不动 app.GitOps —— Takeover 分支优先。
// 非绑定环境保留 app.GitOps 原值（主绑定可能指向他环境，default 分支走标准路径）。
func (s *ApplicationService) ScopeAppToEnv(ctx context.Context, app *model.Application, envID string) error {
	if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered &&
		app.Takeover.EnvironmentID == envID {
		return nil
	}
	b, err := s.gitopsBindingForEnv(ctx, app, envID)
	if err != nil {
		return err
	}
	if b != nil {
		app.GitOps = b
	}
	return nil
}

// PlatformBindingEnvSet 批量返回各应用已登记绑定的环境集合（绑定表 + 主绑定），
// 扫描占用判定一次性加载，避免逐应用 N+1。
func (s *ApplicationService) PlatformBindingEnvSet(ctx context.Context, appIDs []string) (map[string]map[string]struct{}, error) {
	out := make(map[string]map[string]struct{}, len(appIDs))
	if len(appIDs) == 0 {
		return out, nil
	}
	seen := make(map[string]struct{}, len(appIDs))
	for _, id := range appIDs {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out[id] = map[string]struct{}{}
	}
	if s.gitopsBindings != nil {
		rows, err := s.gitopsBindings.ListByAppIDs(ctx, appIDs)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			r := &rows[i]
			if set, ok := out[r.ApplicationID]; ok {
				set[r.EnvironmentID] = struct{}{}
			}
		}
	}
	return out, nil
}

// platformBindingEnvSetFromApps 纯函数版（不查库）：从已加载的应用对象提取主绑定环境，
// 供仓储层 allowCrossEnvAdoption 等无法反向依赖 service 的判定使用。
func platformBindingEnvSetFromApps(app *model.Application) map[string]struct{} {
	set := map[string]struct{}{}
	if app.GitOps != nil && app.GitOps.EnvironmentID != "" {
		set[app.GitOps.EnvironmentID] = struct{}{}
	}
	return set
}
