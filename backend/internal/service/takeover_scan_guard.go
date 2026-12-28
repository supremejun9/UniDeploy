package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
)

func (s *TakeoverService) Preview(ctx context.Context, envID string, appNames []string, operator string) ([]takeover.PreviewItem, error) {
	discovered, err := s.scan(ctx, envID)
	if err != nil {
		return nil, err
	}
	selected, err := resolveTakeoverTargets(discovered, appNames)
	if err != nil {
		return nil, err
	}
	if err := s.rejectPlatformOccupied(ctx, envID, selected); err != nil {
		return nil, err
	}
	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "unknown"
	}
	envName, err := s.envNameByID(ctx, envID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	previews := make([]takeover.PreviewItem, 0, appNamesCount(appNames))
	for i := range selected {
		d := &selected[i]
		files, err := takeover.GenerateFiles(d, envName, operator, now)
		if err != nil {
			return nil, fmt.Errorf("反推 %s/%s 失败: %w", d.Info.Namespace, d.Info.Name, err)
		}
		item := takeover.PreviewItem{
			App:                   d.Info.Name,
			WorkloadName:          files.WorkloadName,
			Namespace:             d.Info.Namespace,
			KustomizePath:         files.KustomizePath,
			TargetContainer:       files.TargetContainer,
			Containers:            d.Info.Containers,
			PlaintextSensitiveEnv: d.Info.PlaintextSensitiveEnv,
			HPAManaged:            files.HPAManaged,
			DeploymentYAML:        files.DeploymentYAML,
			KustomizationYAML:     files.KustomizationYAML,
			Files:                 files.LocalFiles,
			RenderedYAML:          files.RenderedYAML,
			ValuesYAML:            files.KustomizationYAML,
		}
		validation, err := validateTakeoverFiles(files, d)
		if err != nil {
			return nil, fmt.Errorf("渲染验证 %s/%s 失败: %w", d.Info.Namespace, d.Info.Name, err)
		}
		item.RenderConsistent = &validation.Consistent
		item.Severity = validation.Severity
		item.Diff = validation.Diff
		item.DiffDetails = validation.Details
		previews = append(previews, item)
	}
	// 请求了不存在的 Deployment 时给出明确错误，避免静默少预览
	if err := ensureRequestedResolved(selected, appNames); err != nil {
		return nil, err
	}
	return previews, nil
}

// validateTakeoverFiles 以 krusty 内存渲染结果与现网 live Deployment 对比（v2.0 Kustomize 零差异校验）
func validateTakeoverFiles(files *takeover.TakeoverFiles, d *takeover.DiscoveredDeployment) (*takeover.ValidationResult, error) {
	return takeover.ValidateKustomizeRendering(files.RenderedYAML, files.WorkloadName, d.Deployment)
}

func appNamesCount(names []string) int { return len(names) }

// Requests use namespace/name. Legacy names remain accepted only when unique.
// ensureRequestedResolved 校验每个请求 key 都解析到了扫描结果（兜底防静默少预览）。
// 匹配规则与 resolveTakeoverTargets 一致（纯名或 namespace/name）：严格按纯名相等
// 会把带前缀的合法请求误报为「不存在」（页面以 ns/name 传参时必现 500）
func ensureRequestedResolved(selected []takeover.DiscoveredDeployment, requested []string) error {
	for _, key := range requested {
		found := false
		for i := range selected {
			if key == selected[i].Info.Name ||
				key == selected[i].Info.Namespace+"/"+selected[i].Info.Name {
				found = true
				break
			}
		}
		if !found {
			return errx.Validation(fmt.Sprintf("Deployment %s 不存在", key))
		}
	}
	return nil
}

func resolveTakeoverTargets(all []takeover.DiscoveredDeployment, requested []string) ([]takeover.DiscoveredDeployment, error) {
	if len(requested) == 0 {
		return nil, errx.Validation("请选择 Deployment")
	}
	out := make([]takeover.DiscoveredDeployment, 0, len(requested))
	seen := map[string]bool{}
	for _, key := range requested {
		var matches []takeover.DiscoveredDeployment
		for _, d := range all {
			if key == d.Info.Namespace+"/"+d.Info.Name || (!strings.Contains(key, "/") && key == d.Info.Name) {
				matches = append(matches, d)
			}
		}
		if len(matches) != 1 {
			return nil, errx.Validation(fmt.Sprintf("Deployment %s 不存在或名称不唯一，请使用命名空间/名称", key))
		}
		d := matches[0]
		canonical := d.Info.Namespace + "/" + d.Info.Name
		if seen[canonical] {
			return nil, errx.Validation("重复选择 Deployment " + canonical)
		}
		seen[canonical] = true
		out = append(out, d)
	}
	return out, nil
}

// annotatePlatformManaged 用平台应用记录标注扫描结果。
// 占用判定按「同名且同环境」：同名应用仅在管理当前扫描环境时视为占用（PlatformManaged）；
// 其他环境同名按跨环境接管语义标注——接管中暂锁（PlatformCrossEnvLocked，进行中绑定
// 全局唯一）或可挂靠为新增环境（PlatformCrossEnvAvailable，已毕业/历史回滚）。
// bindingEnvs 传入绑定表登记的环境集合（主绑定 + 按环境绑定行），跨环境毕业的环境
// 在此集合内时同样视为已管理（避免被误标为可挂靠新增环境）
func annotatePlatformManaged(items []takeover.ScannedDeployment, apps []model.Application, envNames map[string]string, scanEnvID string, bindingEnvs map[string]map[string]struct{}) {
	byName := make(map[string]model.Application, len(apps))
	for _, a := range apps {
		byName[a.Name] = a
	}
	for i := range items {
		app, ok := byName[items[i].Name]
		if !ok {
			continue
		}
		switch {
		case app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered && app.Takeover.EnvironmentID == scanEnvID:
			items[i].PlatformManaged = true
			items[i].PlatformBindingStatus = model.TakeoverBindingStatusRegistered
			items[i].PlatformManagedEnv = envNames[app.Takeover.EnvironmentID]
		case (app.GitOps != nil && app.GitOps.EnvironmentID == scanEnvID) || hasBindingEnv(bindingEnvs, app.ID, scanEnvID):
			items[i].PlatformManaged = true
			items[i].PlatformManagedEnv = envNames[scanEnvID]
		case app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered:
			items[i].PlatformManaged = true
			items[i].PlatformBindingStatus = model.TakeoverBindingStatusRegistered
			items[i].PlatformManagedEnv = envNames[app.Takeover.EnvironmentID]
			items[i].PlatformCrossEnvLocked = true
		default:
			if app.GitOps == nil && app.Takeover == nil && len(bindingEnvs[app.ID]) == 0 {
				// 普通应用且无任何绑定：无法确认同名 Deployment 归属环境，保守占用（原行为）
				items[i].PlatformManaged = true
				continue
			}
			if app.Takeover != nil && app.Takeover.EnvironmentID == scanEnvID {
				// 本环境历史接管记录（已回滚）→ 占用
				items[i].PlatformManaged = true
				items[i].PlatformBindingStatus = model.TakeoverBindingStatusRolledBack
				continue
			}
			// 其他环境已毕业、已通过「接入环境」绑定或存在历史回滚记录 → 可接管为新增环境
			items[i].PlatformCrossEnvAvailable = true
			if app.GitOps != nil {
				items[i].PlatformManagedEnv = envNames[app.GitOps.EnvironmentID]
			} else if len(bindingEnvs[app.ID]) > 0 {
				items[i].PlatformManagedEnv = firstBindingEnvName(bindingEnvs[app.ID], envNames)
			} else if app.Takeover != nil {
				items[i].PlatformBindingStatus = model.TakeoverBindingStatusRolledBack
				items[i].PlatformManagedEnv = envNames[app.Takeover.EnvironmentID]
			}
		}
	}
}

func firstBindingEnvName(envs map[string]struct{}, envNames map[string]string) string {
	if len(envs) == 0 {
		return ""
	}
	names := make([]string, 0, len(envs))
	for id := range envs {
		if name := envNames[id]; name != "" {
			names = append(names, name)
		} else if id != "" {
			names = append(names, id)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}

// rejectPlatformManaged 预览/执行前置校验：仅拦截占用与暂锁场景，跨环境可挂靠放行。
// 占用=同名应用管理当前扫描环境（主绑定或绑定表登记行）；暂锁=他环境接管中（进行中绑定全局唯一）。
// 文案按绑定状态判定，不用 PlatformManagedEnv 空串判据（环境缺失的 registered 会误判）
func rejectPlatformManaged(items []takeover.ScannedDeployment, apps []model.Application, scanEnvID string, envNames map[string]string, bindingEnvs map[string]map[string]struct{}) error {
	byName := make(map[string]model.Application, len(apps))
	for _, a := range apps {
		byName[a.Name] = a
	}
	envName := func(envID string) string {
		if name := envNames[envID]; name != "" {
			return name
		}
		return envID
	}
	for _, d := range items {
		app, ok := byName[d.Name]
		if !ok {
			continue
		}
		if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered && app.Takeover.EnvironmentID == scanEnvID {
			if d.PlatformManagedEnv != "" {
				return errx.Conflict(fmt.Sprintf("%s 已被本平台接管（环境 %s），不能重复接管", d.Name, d.PlatformManagedEnv))
			}
			return errx.Conflict(fmt.Sprintf("%s 已被本平台接管，不能重复接管", d.Name))
		}
		if (app.GitOps != nil && app.GitOps.EnvironmentID == scanEnvID) || hasBindingEnv(bindingEnvs, app.ID, scanEnvID) {
			return errx.Conflict(fmt.Sprintf("%s 已被本平台应用管理（环境 %s），不能重复接管", d.Name, envName(scanEnvID)))
		}
		if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered {
			return errx.Conflict(fmt.Sprintf("%s 正在其他环境接管中（环境 %s），待其毕业或回滚后才能接管本环境", d.Name, envName(app.Takeover.EnvironmentID)))
		}
		if app.Takeover != nil && app.Takeover.EnvironmentID == scanEnvID {
			return errx.Conflict(fmt.Sprintf("%s 存在本环境历史接管记录（已回滚），请先在应用管理删除该应用后重试", d.Name))
		}
		if app.GitOps == nil && app.Takeover == nil && len(bindingEnvs[app.ID]) == 0 {
			return errx.Conflict(fmt.Sprintf("%s 已被本平台普通应用占用，请先在应用管理处理同名应用后重试", d.Name))
		}
		// 其余情况：他环境已毕业 / 他环境历史回滚 → 跨环境挂靠放行
	}
	return nil
}

// rejectPlatformOccupied 执行/预览前按选中项查询平台占用（按扫描环境维度判定）
func (s *TakeoverService) rejectPlatformOccupied(ctx context.Context, envID string, selected []takeover.DiscoveredDeployment) error {
	if s.apps == nil || len(selected) == 0 {
		return nil
	}
	names := make([]string, 0, len(selected))
	for _, d := range selected {
		names = append(names, d.Info.Name)
	}
	apps, err := s.apps.FindActiveByNames(ctx, names)
	if err != nil {
		return err
	}
	infos := make([]takeover.ScannedDeployment, 0, len(selected))
	for _, d := range selected {
		infos = append(infos, d.Info)
	}
	bindingEnvs, bindingRows := s.loadBindings(ctx, apps)
	envNames := s.envNamesFor(ctx, apps, bindingRows)
	annotatePlatformManaged(infos, apps, envNames, envID, bindingEnvs)
	return rejectPlatformManaged(infos, apps, envID, envNames, bindingEnvs)
}

// envNamesFor 批量解析接管绑定（任意状态）与毕业绑定/按环境绑定行所在环境名
// （环境已删除/查询失败时不写入，保持空）。历史回滚（rolled_back）与绑定表行的
// 环境同样解析：前者供跨环境回滚标注 PlatformManagedEnv，后者供 platformArgoAppNames
// 派生 <appName>-<envName>（否则多环境绑定行的第 2/3 个环境被漏掉）
func (s *TakeoverService) envNamesFor(ctx context.Context, apps []model.Application, bindingRows []model.ApplicationGitOpsBinding) map[string]string {
	out := map[string]string{}
	resolve := func(envID string) {
		if envID == "" {
			return
		}
		if _, ok := out[envID]; ok {
			return
		}
		if env, err := s.envRepo.FindByID(ctx, envID); err == nil {
			out[envID] = env.Name
		}
	}
	for _, a := range apps {
		if a.Takeover != nil && a.Takeover.EnvironmentID != "" {
			resolve(a.Takeover.EnvironmentID)
		}
		if a.GitOps != nil {
			resolve(a.GitOps.EnvironmentID)
		}
	}
	for i := range bindingRows {
		resolve(bindingRows[i].EnvironmentID)
	}
	return out
}
