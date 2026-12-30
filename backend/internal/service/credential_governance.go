package service

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// CredentialReferenceItem 基础设施凭证被平台资源引用的明细项。
type CredentialReferenceItem struct {
	ResourceType    string `json:"resource_type"` // application | build_config | environment | gitops_binding | pipeline
	ResourceID      string `json:"resource_id"`
	ResourceName    string `json:"resource_name"`
	ApplicationID   string `json:"application_id,omitempty"`
	ApplicationName string `json:"application_name,omitempty"`
	EnvironmentID   string `json:"environment_id,omitempty"`
	EnvironmentName string `json:"environment_name,omitempty"`
	Detail          string `json:"detail,omitempty"`
}

// CredentialReferencesResult 凭证引用反查响应。
type CredentialReferencesResult struct {
	CredentialID string                    `json:"credential_id"`
	Total        int                       `json:"total"`
	Items        []CredentialReferenceItem `json:"items"`
}

// PullSecretRepushItem 单个（应用×环境）PullSecret 重推回执。
type PullSecretRepushItem struct {
	ApplicationID   string `json:"application_id"`
	ApplicationName string `json:"application_name"`
	EnvironmentID   string `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	Namespace       string `json:"namespace"`
	SecretName      string `json:"secret_name"`
	OK              bool   `json:"ok"`
	Error           string `json:"error,omitempty"`
}

// PullSecretRepushResult 镜像凭证批量重推集群 PullSecret 汇总回执。
type PullSecretRepushResult struct {
	CredentialID string                 `json:"credential_id"`
	Total        int                    `json:"total"`
	Succeeded    int                    `json:"succeeded"`
	Failed       int                    `json:"failed"`
	Items        []PullSecretRepushItem `json:"items"`
}

// PullSecretEnvPusher 单个（应用×环境）下发 PullSecret 回调（由 DeploymentService.PushPullSecretForAppEnv 实现）。
type PullSecretEnvPusher func(ctx context.Context, app *model.Application, env *model.Environment, namespace string) (string, error)

// ExpiringCredentialItem 即将到期或已过期的凭证/证书条目。
type ExpiringCredentialItem struct {
	Category      string    `json:"category"` // registry_credential | gitlab_repo | build_credential | environment_kubeconfig
	Kind          string    `json:"kind,omitempty"`
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	SubType       string    `json:"sub_type,omitempty"`
	Type          string    `json:"type,omitempty"`
	ExpiresAt     time.Time `json:"expires_at"`
	DaysRemaining int       `json:"days_remaining"`
	DaysLeft      int       `json:"days_left"`
	Expired       bool      `json:"expired"`
}

// ExpiringCredentialsResult 凭证到期预警汇总响应。
type ExpiringCredentialsResult struct {
	Days  int                      `json:"days"`
	Total int                      `json:"total"`
	Items []ExpiringCredentialItem `json:"items"`
}

// ListReferences 反查镜像仓库凭证被应用、按环境构建配置及环境默认配置引用的明细。
func (s *CredentialService) ListReferences(ctx context.Context, id string) (*CredentialReferencesResult, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("凭证不存在")
	}
	if _, err := s.creds.FindByID(ctx, id); err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return nil, errx.NotFound("凭证不存在")
		}
		return nil, err
	}
	items := make([]CredentialReferenceItem, 0)

	if s.apps != nil {
		apps, err := s.apps.ListByCredential(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, app := range apps {
			items = append(items, CredentialReferenceItem{
				ResourceType:    "application",
				ResourceID:      app.ID,
				ResourceName:    app.Name,
				ApplicationID:   app.ID,
				ApplicationName: app.Name,
				Detail:          app.RegistryURL,
			})
		}
	}
	if s.buildConfigs != nil {
		bcs, err := s.buildConfigs.ListByCredentialWithDetails(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, bc := range bcs {
			items = append(items, CredentialReferenceItem{
				ResourceType:    "build_config",
				ResourceID:      bc.ID,
				ResourceName:    bc.ApplicationName + " (" + bc.EnvironmentName + ")",
				ApplicationID:   bc.ApplicationID,
				ApplicationName: bc.ApplicationName,
				EnvironmentID:   bc.EnvironmentID,
				EnvironmentName: bc.EnvironmentName,
				Detail:          bc.RegistryURL,
			})
		}
	}
	if s.envs != nil {
		envs, err := s.envs.ListByDefaultCredential(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, env := range envs {
			items = append(items, CredentialReferenceItem{
				ResourceType:    "environment",
				ResourceID:      env.ID,
				ResourceName:    env.Name,
				EnvironmentID:   env.ID,
				EnvironmentName: env.Name,
				Detail:          "环境默认镜像凭证",
			})
		}
	}

	return &CredentialReferencesResult{
		CredentialID: id,
		Total:        len(items),
		Items:        items,
	}, nil
}

// RepushPullSecrets 查找所有引用该镜像凭证的应用及其 K8s 环境绑定，逐项刷新目标集群 unideploy-regcred-<appName> 并返回逐项回执。
func (s *CredentialService) RepushPullSecrets(ctx context.Context, id string) (*PullSecretRepushResult, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("凭证不存在")
	}
	if _, err := s.creds.FindByID(ctx, id); err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return nil, errx.NotFound("凭证不存在")
		}
		return nil, err
	}
	if s.pullSecretPusher == nil {
		return nil, errx.ServiceUnavailable("PullSecret 推送服务未装配")
	}

	// 1. 收集目标 (appID, envID) 集合
	appMap := make(map[string]*model.Application)
	type appEnvTargetKey struct {
		appID string
		envID string
		ns    string
	}
	seenTargets := make(map[string]appEnvTargetKey)

	// 1a. 应用级直接绑定此凭证 -> 覆盖其全部活跃 GitOps 绑定环境（若无环境级覆盖为其他凭证）
	var directAppIDs []string
	if s.apps != nil {
		apps, err := s.apps.ListByCredential(ctx, id)
		if err != nil {
			return nil, err
		}
		for i := range apps {
			app := apps[i]
			appMap[app.ID] = &app
			directAppIDs = append(directAppIDs, app.ID)
		}
	}
	if len(directAppIDs) > 0 && s.bindings != nil {
		rows, err := s.bindings.ListByAppIDs(ctx, directAppIDs)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			// 若该环境在 build_configs 中显式改绑了其他凭证，则跳过
			if s.buildConfigs != nil {
				if bc, berr := s.buildConfigs.Find(ctx, row.ApplicationID, row.EnvironmentID); berr == nil && bc != nil &&
					strings.TrimSpace(bc.RegistryCredentialID) != "" && bc.RegistryCredentialID != id {
					continue
				}
			}
			ns := strings.TrimSpace(row.Namespace)
			if ns == "" && appMap[row.ApplicationID] != nil {
				ns = appMap[row.ApplicationID].Name
			}
			key := row.ApplicationID + "|" + row.EnvironmentID
			seenTargets[key] = appEnvTargetKey{appID: row.ApplicationID, envID: row.EnvironmentID, ns: ns}
		}
	}

	// 1b. 按环境构建配置显式绑定此凭证 -> 命中对应的 (appID, envID)
	if s.buildConfigs != nil {
		bcs, err := s.buildConfigs.ListByCredentialWithDetails(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, bc := range bcs {
			if _, ok := appMap[bc.ApplicationID]; !ok && s.apps != nil {
				if app, aerr := s.apps.FindByID(ctx, bc.ApplicationID); aerr == nil && app != nil {
					appMap[app.ID] = app
				}
			}
			ns := bc.ApplicationName
			if s.bindings != nil {
				if row, berr := s.bindings.Find(ctx, bc.ApplicationID, bc.EnvironmentID); berr == nil && row != nil && strings.TrimSpace(row.Namespace) != "" {
					ns = strings.TrimSpace(row.Namespace)
				}
			}
			key := bc.ApplicationID + "|" + bc.EnvironmentID
			seenTargets[key] = appEnvTargetKey{appID: bc.ApplicationID, envID: bc.EnvironmentID, ns: ns}
		}
	}

	// 2. 批量加载关联环境
	envIDSet := make(map[string]struct{}, len(seenTargets))
	envIDs := make([]string, 0, len(seenTargets))
	for _, tgt := range seenTargets {
		if _, ok := envIDSet[tgt.envID]; !ok {
			envIDSet[tgt.envID] = struct{}{}
			envIDs = append(envIDs, tgt.envID)
		}
	}
	envMap := make(map[string]*model.Environment, len(envIDs))
	if s.envs != nil && len(envIDs) > 0 {
		envs, err := s.envs.FindByIDs(ctx, envIDs)
		if err != nil {
			return nil, err
		}
		for i := range envs {
			e := envs[i]
			envMap[e.ID] = &e
		}
	}

	// 3. 排序并逐项下发，记录回执
	ordered := make([]appEnvTargetKey, 0, len(seenTargets))
	for _, tgt := range seenTargets {
		ordered = append(ordered, tgt)
	}
	sort.Slice(ordered, func(i, j int) bool {
		ai, aj := appMap[ordered[i].appID], appMap[ordered[j].appID]
		ni, nj := ordered[i].appID, ordered[j].appID
		if ai != nil {
			ni = ai.Name
		}
		if aj != nil {
			nj = aj.Name
		}
		if ni != nj {
			return ni < nj
		}
		return ordered[i].envID < ordered[j].envID
	})

	result := &PullSecretRepushResult{
		CredentialID: id,
		Items:        make([]PullSecretRepushItem, 0, len(ordered)),
	}
	for _, tgt := range ordered {
		app := appMap[tgt.appID]
		env := envMap[tgt.envID]
		if app == nil || env == nil || !env.IsActive || env.IsHost() {
			continue
		}
		ns := strings.TrimSpace(tgt.ns)
		if ns == "" {
			ns = app.Name
		}
		secretName, err := s.pullSecretPusher(ctx, app, env, ns)
		if secretName == "" {
			secretName = registryPullSecretName(app.Name)
		}
		item := PullSecretRepushItem{
			ApplicationID:   app.ID,
			ApplicationName: app.Name,
			EnvironmentID:   env.ID,
			EnvironmentName: env.Name,
			Namespace:       ns,
			SecretName:      secretName,
			OK:              err == nil,
		}
		if err != nil {
			item.Error = err.Error()
			result.Failed++
		} else {
			result.Succeeded++
		}
		result.Items = append(result.Items, item)
	}
	result.Total = len(result.Items)
	return result, nil
}

// ListReferences 反查 GitLab 仓库配置被引用的全部应用/环境/绑定明细。
func (s *GitLabRepoService) ListReferences(ctx context.Context, id string) (*CredentialReferencesResult, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("仓库不存在")
	}
	repo, err := s.repos.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrGitLabRepoNotFound) {
			return nil, errx.NotFound("仓库不存在")
		}
		return nil, err
	}
	items := make([]CredentialReferenceItem, 0)
	if repo.Purpose == model.GitLabRepoPurposeTemplate {
		target := canonicalRepoURL(repo.URL)
		if s.bindings != nil {
			rows, err := s.bindings.ListActiveWithAppEnv(ctx)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if canonicalRepoURL(row.RepoURL) != target {
					continue
				}
				items = append(items, CredentialReferenceItem{
					ResourceType:    "gitops_binding",
					ResourceID:      row.BindingID,
					ResourceName:    row.ApplicationName + " (" + row.EnvironmentName + ")",
					ApplicationID:   row.ApplicationID,
					ApplicationName: row.ApplicationName,
					EnvironmentID:   row.EnvironmentID,
					EnvironmentName: row.EnvironmentName,
					Detail:          row.KustomizePath,
				})
			}
		}
		if s.envs != nil {
			envs, err := s.envs.ListByGitOpsRepoID(ctx, id)
			if err != nil {
				return nil, err
			}
			for _, env := range envs {
				items = append(items, CredentialReferenceItem{
					ResourceType:    "environment",
					ResourceID:      env.ID,
					ResourceName:    env.Name,
					EnvironmentID:   env.ID,
					EnvironmentName: env.Name,
					Detail:          "环境 GitOps 配置仓",
				})
			}
		}
	} else if s.apps != nil {
		host := gitRepoHost(repo.URL)
		apps, err := s.apps.ListGitRepoApps(ctx)
		if err != nil {
			return nil, err
		}
		for _, app := range apps {
			if gitRepoHost(app.GitRepo) == host {
				items = append(items, CredentialReferenceItem{
					ResourceType:    "application",
					ResourceID:      app.ID,
					ResourceName:    app.Name,
					ApplicationID:   app.ID,
					ApplicationName: app.Name,
					Detail:          app.GitRepo,
				})
			}
		}
	}
	return &CredentialReferencesResult{
		CredentialID: id,
		Total:        len(items),
		Items:        items,
	}, nil
}

// ListReferences 反查 Native 构建凭证被引用的流水线与 DAG buildkit 节点明细。
func (s *BuildCredentialService) ListReferences(ctx context.Context, id string) (*CredentialReferencesResult, error) {
	if _, err := s.findCredential(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.creds.ListBoundPipelinesWithDetails(ctx, id)
	if err != nil {
		return nil, err
	}
	items := make([]CredentialReferenceItem, 0, len(rows))
	for _, row := range rows {
		name := row.ApplicationName
		if row.EnvironmentName != "" {
			name += " (" + row.EnvironmentName + ")"
		}
		detail := "流水线全局构建凭证"
		if row.NodeName != "" {
			detail = "DAG 节点: " + row.NodeName
		}
		items = append(items, CredentialReferenceItem{
			ResourceType:    "pipeline",
			ResourceID:      row.PipelineID,
			ResourceName:    name,
			ApplicationID:   row.ApplicationID,
			ApplicationName: row.ApplicationName,
			EnvironmentID:   row.EnvironmentID,
			EnvironmentName: row.EnvironmentName,
			Detail:          detail,
		})
	}
	return &CredentialReferencesResult{
		CredentialID: id,
		Total:        len(items),
		Items:        items,
	}, nil
}

// SetExpiringCredentialRepos 注入 4 类凭证到期预警数据源仓储（main/wire.go 装配）。
func (s *SettingService) SetExpiringCredentialRepos(
	regCreds *repository.RegistryCredentialRepository,
	gitlabRepos *repository.GitLabRepoRepository,
	buildCreds *repository.BuildCredentialRepository,
	envs *repository.EnvironmentRepository,
) {
	s.regCreds = regCreds
	s.gitlabRepos = gitlabRepos
	s.buildCreds = buildCreds
	s.envs = envs
}

// ListExpiringCredentials 汇总未来 days 天内到期或已过期的全部基础设施凭证与环境 Kubeconfig。
func (s *SettingService) ListExpiringCredentials(ctx context.Context, days int) (*ExpiringCredentialsResult, error) {
	if days <= 0 {
		days = 7
	}
	if days > 365 {
		days = 365
	}
	now := time.Now()
	cutoff := now.Add(time.Duration(days) * 24 * time.Hour)
	items := make([]ExpiringCredentialItem, 0)

	appendItem := func(category, id, name, subType string, expiresAt *time.Time) {
		if expiresAt == nil {
			return
		}
		diff := expiresAt.Sub(now)
		expired := diff <= 0
		daysLeft := int(math.Ceil(diff.Hours() / 24.0))
		if expired {
			daysLeft = int(math.Floor(diff.Hours() / 24.0))
		}
		items = append(items, ExpiringCredentialItem{
			Category:      category,
			Kind:          category,
			ID:            id,
			Name:          name,
			SubType:       subType,
			Type:          subType,
			ExpiresAt:     *expiresAt,
			DaysRemaining: daysLeft,
			DaysLeft:      daysLeft,
			Expired:       expired,
		})
	}

	if s.regCreds != nil {
		rows, err := s.regCreds.ListExpiring(ctx, cutoff)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			appendItem("registry_credential", rows[i].ID, rows[i].Name, rows[i].Type, rows[i].ExpiresAt)
		}
	}
	if s.gitlabRepos != nil {
		rows, err := s.gitlabRepos.ListExpiring(ctx, cutoff)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			appendItem("gitlab_repo", rows[i].ID, rows[i].Name, rows[i].Purpose, rows[i].ExpiresAt)
		}
	}
	if s.buildCreds != nil {
		rows, err := s.buildCreds.ListExpiring(ctx, cutoff)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			appendItem("build_credential", rows[i].ID, rows[i].Name, rows[i].Type, rows[i].ExpiresAt)
		}
	}
	if s.envs != nil {
		rows, err := s.envs.ListExpiringKubeconfigs(ctx, cutoff)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			appendItem("environment_kubeconfig", rows[i].ID, rows[i].Name, rows[i].EnvType, rows[i].KubeconfigExpiresAt)
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if !items[i].ExpiresAt.Equal(items[j].ExpiresAt) {
			return items[i].ExpiresAt.Before(items[j].ExpiresAt)
		}
		return items[i].Name < items[j].Name
	})

	return &ExpiringCredentialsResult{
		Days:  days,
		Total: len(items),
		Items: items,
	}, nil
}
