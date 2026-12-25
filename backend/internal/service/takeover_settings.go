package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
)

// 漂移治理配套：接管设置的差异免管（ignoreDifferences）。
// 用户在应用详情按应用显式配置 JSON Pointer 字段列表（默认空），平台合并
// checksum/* 注解免管后透传 ArgoCD Application spec.ignoreDifferences；
// 这些字段不再参与漂移检测（Rancher live-only 元数据等）。

// TakeoverIgnoreFieldsRequest 免管字段整体覆写请求（空列表 = 清空免管）
type TakeoverIgnoreFieldsRequest struct {
	EnvironmentID string   `json:"environment_id,omitempty"`
	Fields        []string `json:"fields"`
}

// GitOpsIgnoreFieldsResult 应用在指定环境的免管字段列表（直接以 ArgoCD 实时配置为真相源）
type GitOpsIgnoreFieldsResult struct {
	EnvironmentID     string   `json:"environment_id"`
	ArgoCDApplication string   `json:"argocd_application"`
	Fields            []string `json:"fields"`
	ChecksumFields    []string `json:"checksum_fields,omitempty"`
}

// resolveIgnoreFieldsTarget 解析应用在目标环境的 ArgoCD 目标（支持未毕业接管应用、
// 已毕业按环境绑定行、以及存量主绑定 app.GitOps，消除已毕业应用无法配免管字段的死胡同）。
func (s *ApplicationService) resolveIgnoreFieldsTarget(ctx context.Context, app *model.Application, envID string) (env *model.Environment, argoName, argoProject string, isTakeover bool, binding *model.TakeoverBinding, err error) {
	envID = strings.TrimSpace(envID)
	if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered &&
		(envID == "" || app.Takeover.EnvironmentID == envID) {
		env, err = s.envs.FindByID(ctx, app.Takeover.EnvironmentID)
		if err != nil {
			return nil, "", "", false, nil, err
		}
		if env == nil {
			return nil, "", "", false, nil, errx.NotFound("接管绑定的环境不存在")
		}
		project := strings.TrimSpace(app.Takeover.Project)
		if project == "" {
			project = env.Name
		}
		name := strings.TrimSpace(app.Takeover.ArgoCDApplication)
		if name == "" {
			name = ArgoCDApplicationName(app.Name, env.Name)
		}
		return env, name, project, true, app.Takeover, nil
	}
	if envID == "" && app.GitOps != nil {
		envID = app.GitOps.EnvironmentID
	}
	if envID == "" {
		return nil, "", "", false, nil, errx.Validation("请指定目标环境（environment_id）以配置免管字段")
	}
	env, err = s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, "", "", false, nil, errx.NotFound("目标环境不存在")
		}
		return nil, "", "", false, nil, err
	}
	if env == nil {
		return nil, "", "", false, nil, errx.NotFound("目标环境不存在")
	}
	gb, err := s.GitOpsBindingForEnv(ctx, app, env.ID)
	if err != nil {
		return nil, "", "", false, nil, err
	}
	if gb == nil {
		return nil, "", "", false, nil, errx.Validation("该应用在当前环境未配置 GitOps 绑定，无法配置免管字段")
	}
	argoName = strings.TrimSpace(gb.ArgoCDApplication)
	if argoName == "" {
		argoName = ArgoCDApplicationName(app.Name, env.Name)
	}
	argoProject = strings.TrimSpace(gb.Project)
	if argoProject == "" {
		argoProject = env.Name
	}
	tb := &model.TakeoverBinding{
		EnvironmentID:     env.ID,
		Namespace:         gb.Namespace,
		ArgoCDApplication: argoName,
		Project:           argoProject,
		RepoURL:           gb.RepoURL,
		Revision:          gb.Revision,
		ChartPath:         gb.ChartPath,
		ValuesPath:        gb.ValuesPath,
	}
	return env, argoName, argoProject, false, tb, nil
}

// GetGitOpsIgnoreFields 读取应用在指定环境的免管字段（实时读取 ArgoCD spec.ignoreDifferences，
// 区分用户自定义免管字段与自动保留的 checksum/* 注解免管字段）。
func (s *ApplicationService) GetGitOpsIgnoreFields(ctx context.Context, appID, envID string) (*GitOpsIgnoreFieldsResult, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, errx.Validation("应用 ID 必填")
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	env, argoName, argoProject, isTakeover, _, err := s.resolveIgnoreFieldsTarget(ctx, app, envID)
	if err != nil {
		return nil, err
	}
	client, err := s.driftArgoClient(env)
	if err != nil {
		return nil, err
	}
	var manifest map[string]any
	if argoProject != "" {
		manifest, err = client.GetApplicationInProject(ctx, argoName, argoProject)
	} else {
		manifest, err = client.GetApplication(ctx, argoName)
	}
	if err != nil {
		if isTakeover && app.Takeover != nil {
			fields := app.Takeover.IgnoreFields
			if fields == nil {
				fields = []string{}
			}
			return &GitOpsIgnoreFieldsResult{
				EnvironmentID:     env.ID,
				ArgoCDApplication: argoName,
				Fields:            fields,
			}, nil
		}
		if errors.Is(err, argocd.ErrApplicationNotFound) {
			return &GitOpsIgnoreFieldsResult{
				EnvironmentID:     env.ID,
				ArgoCDApplication: argoName,
				Fields:            []string{},
			}, nil
		}
		return nil, errx.ServiceUnavailableDetail("无法读取 ArgoCD 应用清单: ", err)
	}
	userFields, checksumFields := extractDeploymentIgnorePointers(manifest)
	return &GitOpsIgnoreFieldsResult{
		EnvironmentID:     env.ID,
		ArgoCDApplication: argoName,
		Fields:            userFields,
		ChecksumFields:    checksumFields,
	}, nil
}

// UpdateGitOpsIgnoreFields 更新任意 GitOps 绑定（含已毕业应用与接管中应用）的 ArgoCD ignoreDifferences：
// appendMode=true 表示在现有用户免管列表基础上追加去重（漂移抽屉一键加免管专用）；false 表示整体覆写。
func (s *ApplicationService) UpdateGitOpsIgnoreFields(ctx context.Context, appID, envID string, fields []string, appendMode bool) (*GitOpsIgnoreFieldsResult, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, errx.Validation("应用 ID 必填")
	}
	fields = normalizeIgnoreFields(fields)
	if err := takeover.ValidateIgnoreFields(fields); err != nil {
		return nil, errx.Validation(err.Error())
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	env, argoName, argoProject, isTakeover, binding, err := s.resolveIgnoreFieldsTarget(ctx, app, envID)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(60 * time.Second)
	_, release, err := claimApplicationWrite(ctx, s.apps, app.ID, deadline, false)
	if err != nil {
		return nil, err
	}
	defer release()

	client, err := s.driftArgoClient(env)
	if err != nil {
		return nil, err
	}
	var pushErr error
	var finalUserFields, finalChecksumFields []string
	for i := 0; i < 3; i++ {
		var manifest map[string]any
		if argoProject != "" {
			manifest, err = client.GetApplicationInProject(ctx, argoName, argoProject)
		} else {
			manifest, err = client.GetApplication(ctx, argoName)
		}
		if err != nil {
			if errors.Is(err, argocd.ErrApplicationNotFound) {
				return nil, errx.Conflict("ArgoCD 应用不存在或已被删除，请先核实应用归属")
			}
			return nil, errx.ServiceUnavailableDetail("无法读取 ArgoCD 应用清单: ", err)
		}
		targetFields := fields
		if appendMode {
			existingUser, _ := extractDeploymentIgnorePointers(manifest)
			targetFields = dedupStringSlice(append(existingUser, fields...))
			if err := takeover.ValidateIgnoreFields(targetFields); err != nil {
				return nil, errx.Validation(err.Error())
			}
		}
		beforeSpec := deepCloneAny(manifest["spec"])
		if err := takeover.MergeIgnoreDifferences(manifest, targetFields); err != nil {
			return nil, errx.Validation(err.Error())
		}
		if len(targetFields) > 0 {
			ensureRespectIgnoreDifferencesOption(manifest)
		}
		pushErr = client.PatchApplicationSpecInProject(ctx, argoName, argoProject, manifest, beforeSpec, manifest["spec"])
		if pushErr == nil || !errors.Is(pushErr, argocd.ErrConflict) {
			finalUserFields, finalChecksumFields = extractDeploymentIgnorePointers(manifest)
			break
		}
	}
	if pushErr != nil {
		return nil, errx.ServiceUnavailableDetail("写入 ArgoCD 应用清单失败: ", pushErr)
	}
	if s.gitopsBindings != nil {
		row, err := s.gitopsBindings.Find(ctx, app.ID, env.ID)
		if err != nil {
			return nil, err
		}
		if row != nil {
			row.IgnoreFields = model.StringList(finalUserFields)
			if err := s.gitopsBindings.Save(ctx, row); err != nil {
				return nil, err
			}
		}
	}
	_ = isTakeover
	s.refreshArgoAppForBinding(ctx, env, app, binding)
	return &GitOpsIgnoreFieldsResult{
		EnvironmentID:     env.ID,
		ArgoCDApplication: argoName,
		Fields:            finalUserFields,
		ChecksumFields:    finalChecksumFields,
	}, nil
}

// extractDeploymentIgnorePointers 从 ArgoCD Application manifest 提取 apps/Deployment 的免管指针，
// 拆分为用户自定义列表与自动保留的 checksum/* 列表。
func extractDeploymentIgnorePointers(manifest map[string]any) (userFields, checksumFields []string) {
	userFields = []string{}
	spec, _ := manifest["spec"].(map[string]any)
	if spec == nil {
		return userFields, nil
	}
	rawList, _ := spec["ignoreDifferences"].([]any)
	for _, raw := range rawList {
		entry, ok := raw.(map[string]any)
		if !ok || entry["group"] != "apps" || entry["kind"] != "Deployment" {
			continue
		}
		ptrs, _ := entry["jsonPointers"].([]any)
		for _, p := range ptrs {
			s, _ := p.(string)
			if s == "" {
				continue
			}
			if strings.HasPrefix(s, "/spec/template/metadata/annotations/checksum~1") {
				checksumFields = append(checksumFields, s)
			} else {
				userFields = append(userFields, s)
			}
		}
	}
	return dedupStringSlice(userFields), dedupStringSlice(checksumFields)
}

func dedupStringSlice(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// UpdateTakeoverIgnoreFields 更新接管应用的免管字段列表：
// 校验 → 应用写互斥 → 合并清单写 ArgoCD（行为生效）→ 落库（配置留痕，审计由路由层记录）。
// ArgoCD 写入失败时数据库不动，保证「配置了即已生效」
func (s *ApplicationService) UpdateTakeoverIgnoreFields(ctx context.Context, appID string, fields []string) (*model.TakeoverBinding, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, errx.Validation("应用 ID 必填")
	}
	fields = normalizeIgnoreFields(fields)
	if err := takeover.ValidateIgnoreFields(fields); err != nil {
		return nil, errx.Validation(err.Error())
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	b := app.Takeover
	if b == nil && s.gitopsBindings != nil {
		if rows, lerr := s.gitopsBindings.ListByApp(ctx, app.ID); lerr == nil {
			var picked *model.ApplicationGitOpsBinding
			for i := range rows {
				if rows[i].Origin == model.GitOpsOriginImported {
					picked = &rows[i]
					break
				}
			}
			if picked == nil && len(rows) == 1 && rows[0].EnvironmentID != "" && (rows[0].RepoURL != "" || rows[0].ArgoCDApplication != "" || rows[0].KustomizePath != "") {
				picked = &rows[0]
			}
			if picked != nil {
				b = &model.TakeoverBinding{
					Status:            model.TakeoverBindingStatusRegistered,
					EnvironmentID:     picked.EnvironmentID,
					Namespace:         picked.Namespace,
					ArgoCDApplication: picked.ArgoCDApplication,
					Project:           picked.Project,
					RepoURL:           picked.RepoURL,
					Revision:          picked.Revision,
					ChartPath:         picked.KustomizePath,
					ValuesPath:        picked.ValuesPath,
					IgnoreFields:      append([]string(nil), picked.IgnoreFields...),
				}
			}
		}
	}
	if b == nil || b.Status != model.TakeoverBindingStatusRegistered {
		return nil, errx.Validation("该应用不是已登记接管状态，不能配置免管字段")
	}
	env, err := s.envs.FindByID(ctx, b.EnvironmentID)
	if err != nil {
		return nil, err
	}
	if env == nil {
		return nil, errx.NotFound("接管绑定的环境不存在")
	}
	if b.ArgoCDApplication == "" {
		b.ArgoCDApplication = kustomize.ArgoCDApplicationName(app.Name, env.Name)
	}
	deadline := time.Now().Add(60 * time.Second)
	_, release, err := claimApplicationWrite(ctx, s.apps, app.ID, deadline, false)
	if err != nil {
		return nil, err
	}
	defer release()

	client, err := s.driftArgoClient(env)
	if err != nil {
		return nil, err
	}
	name := b.ArgoCDApplication
	// 读-合并-写带冲突重试：409 表示他人已先写入（resourceVersion 过期），
	// 重取最新清单再次合并；跨副本/外部修改靠重试收敛
	var pushErr error
	for i := 0; i < 3; i++ {
		// 项目域 Token 读应用必须带 project 参数，否则 ArgoCD 恒返 403
		// （且缺失应用也返 403 而非 404，ErrApplicationNotFound 分支会失效）
		var manifest map[string]any
		if b.Project != "" {
			manifest, err = client.GetApplicationInProject(ctx, name, b.Project)
		} else {
			manifest, err = client.GetApplication(ctx, name)
		}
		if err != nil {
			// ErrApplicationAbsent 包装了 ErrApplicationNotFound，errors.Is 两者均命中
			if errors.Is(err, argocd.ErrApplicationNotFound) {
				return nil, errx.Conflict("ArgoCD 接管应用不存在或已被删除，请先核实应用归属")
			}
			return nil, errx.ServiceUnavailableDetail("无法读取 ArgoCD 应用清单: ", err)
		}
		beforeSpec := deepCloneAny(manifest["spec"])
		if err := takeover.MergeIgnoreDifferences(manifest, fields); err != nil {
			return nil, errx.Validation(err.Error())
		}
		// 写入免管字段时同步确保 syncOptions 包含 RespectIgnoreDifferences=true，
		// 避免 ArgoCD 在 selfHeal/同步期间依然覆盖已免管字段
		if len(fields) > 0 {
			ensureRespectIgnoreDifferencesOption(manifest)
		}
		pushErr = client.PatchApplicationSpecInProject(ctx, name, b.Project, manifest, beforeSpec, manifest["spec"])
		if pushErr == nil || !errors.Is(pushErr, argocd.ErrConflict) {
			break
		}
	}
	if pushErr != nil {
		return nil, errx.ServiceUnavailableDetail("写入 ArgoCD 应用清单失败: ", pushErr)
	}
	if s.gitopsBindings != nil {
		if row, rerr := s.gitopsBindings.Find(ctx, app.ID, env.ID); rerr == nil && row != nil {
			row.IgnoreFields = model.StringList(fields)
			if serr := s.gitopsBindings.Save(ctx, row); serr != nil {
				return nil, serr
			}
		}
	}
	updated := *b
	updated.IgnoreFields = append([]string(nil), fields...)
	s.refreshArgoAppForBinding(ctx, env, app, &updated)
	return &updated, nil
}

// normalizeIgnoreFields 去空白、去空项；不排序去重（MergeIgnoreDifferences 统一处理）
func normalizeIgnoreFields(fields []string) []string {
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

func ensureRespectIgnoreDifferencesOption(manifest map[string]any) {
	spec, _ := manifest["spec"].(map[string]any)
	if spec == nil {
		return
	}
	policy, _ := spec["syncPolicy"].(map[string]any)
	if policy == nil {
		policy = map[string]any{}
		spec["syncPolicy"] = policy
	}
	opts, _ := policy["syncOptions"].([]any)
	for _, o := range opts {
		if s, _ := o.(string); s == "RespectIgnoreDifferences=true" {
			return
		}
	}
	policy["syncOptions"] = append(opts, "RespectIgnoreDifferences=true")
}

func deepCloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = deepCloneAny(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = deepCloneAny(val)
		}
		return out
	default:
		return v
	}
}
