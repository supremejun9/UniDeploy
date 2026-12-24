package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"gopkg.in/yaml.v3"
)

type ApplicationValues struct {
	DeploymentConfig      *model.ApplicationDeploymentConfig `json:"deployment_config"`
	DeploymentConfigError string                             `json:"deployment_config_error,omitempty"`
	RepoURL               string                             `json:"repo_url"`
	Branch                string                             `json:"branch"`
	ChartPath             string                             `json:"chart_path"`
	FilePath              string                             `json:"file_path"`
	Content               string                             `json:"content"`
	LastCommitID          string                             `json:"last_commit_id"`
	ReadOnlyReason        string                             `json:"read_only_reason,omitempty"`
	// EnvironmentID 按环境读取时的目标环境（application 维度读取为空）
	EnvironmentID string `json:"environment_id,omitempty"`
	// EnvNote 环境维度提示：存量单文件 values（EnvironmentID 为空的旧绑定）
	// 在所有环境共享同一文件时非空
	EnvNote string `json:"env_note,omitempty"`
}
type SaveApplicationValues struct {
	Content      string `json:"content"`
	LastCommitID string `json:"last_commit_id"`
	Message      string `json:"message"`
}

// Resolve the credential from the registered repository, never from request input.
func (s *ApplicationService) valuesTarget(ctx context.Context, id string) (*model.Application, *gitlab.Client, string, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, nil, "", errx.NotFound("应用不存在")
		}
		return nil, nil, "", err
	}
	if app.Takeover == nil {
		app.Takeover, err = s.defaultValuesBinding(ctx, app)
		if err != nil {
			return nil, nil, "", err
		}
	}
	b := app.Takeover
	if b.Status != model.TakeoverBindingStatusRegistered {
		return nil, nil, "", errx.Conflict("应用尚未绑定有效的部署模板")
	}
	if !valuesPathSupported(b.ValuesPath, app.Name) || !strings.HasPrefix(b.ChartPath, "templates/") || strings.Contains(strings.TrimPrefix(b.ChartPath, "templates/"), "/") || strings.Contains(b.ChartPath, "..") || b.Revision == "" {
		return nil, nil, "", errx.Conflict("部署模板绑定不完整或路径不受支持")
	}
	c, project, err := s.valuesClient(ctx, app)
	return app, c, project, err
}

// ValuesImageRepository 读取部署配置 values 主容器的镜像仓库（不含 tag），
// 供部署受理核对构建推送仓库与部署仓库一致
func (s *ApplicationService) ValuesImageRepository(ctx context.Context, appID string) (string, error) {
	bound, c, project, err := s.valuesTarget(ctx, appID)
	if err != nil {
		return "", err
	}
	return readValuesImageRepository(ctx, c, project, bound.Name, bound.Takeover)
}

// ValuesImageRepositoryForEnv 按目标环境读取部署配置 values 主容器的镜像仓库（不含 tag）：
// 跨环境多绑定应用必须按目标环境独立解析，避免回落到 applications.gitops 主绑定导致误拦。
// envID 为空或未装配环境仓储（轻量单测夹具）时退回应用级主绑定。
func (s *ApplicationService) ValuesImageRepositoryForEnv(ctx context.Context, appID, envID string) (string, error) {
	if strings.TrimSpace(envID) == "" || s.envs == nil {
		return s.ValuesImageRepository(ctx, appID)
	}
	t, err := s.valuesTargetForEnv(ctx, appID, envID)
	if err != nil {
		return "", err
	}
	return readValuesImageRepository(ctx, t.client, t.project, t.app.Name, t.binding)
}

func readValuesImageRepository(ctx context.Context, c *gitlab.Client, project, appName string, b *model.TakeoverBinding) (string, error) {
	f, err := c.GetFile(ctx, project, b.ValuesPath, b.Revision)
	if err != nil {
		return "", valuesGitError(err)
	}
	content, err := f.DecodedContent()
	if err != nil {
		return "", errx.Validation("values 文件无法解码")
	}
	_, _, image, err := primaryImageNode(content, appName, b.Namespace)
	if err != nil {
		return "", err
	}
	return imageRepository(image), nil
}

// valuesPathSupported 接受 apps/<name>/values.yaml（普通应用/存量接管）与
// apps/<env>/<name>/values.yaml（环境目录接管）两种形态，拒绝路径穿越与多余层级
func valuesPathSupported(path, appName string) bool {
	if path == "apps/"+appName+"/values.yaml" {
		return true
	}
	if strings.Contains(path, "..") {
		return false
	}
	rest := strings.TrimPrefix(path, "apps/")
	parts := strings.Split(rest, "/")
	return rest != path && len(parts) == 3 && parts[0] != "" && parts[1] == appName && parts[2] == "values.yaml"
}

// defaultValuesBinding 主绑定形态的便捷入口：以 applications.gitops 主绑定为基础
// 解析仓库操作目标（不改变应用类型或数据库中的 takeover 字段）
func (s *ApplicationService) defaultValuesBinding(ctx context.Context, app *model.Application) (*model.TakeoverBinding, error) {
	return s.defaultValuesBindingFor(ctx, app, app.GitOps)
}

// defaultValuesBindingFor 以调用方显式传入的绑定为基础解析仓库操作目标。
// 普通应用使用唯一的部署配置仓库；多个仓库时拒绝猜测写入目标。
func (s *ApplicationService) defaultValuesBindingFor(ctx context.Context, app *model.Application, b *model.GitOpsBinding) (*model.TakeoverBinding, error) {
	if b != nil {
		// 命名空间取传入绑定而非 app.DeploymentNamespace()（后者读主绑定，
		// 跨环境场景会拿到主绑定环境的命名空间）
		ns := b.Namespace
		if ns == "" {
			ns = app.Name
		}
		return &model.TakeoverBinding{Status: "registered", RepoURL: b.RepoURL, Revision: b.Revision, ChartPath: b.ChartPath, ValuesPath: b.ValuesPath, Namespace: ns, EnvironmentID: b.EnvironmentID}, nil
	}
	if s.gitlabs == nil {
		return nil, errx.ServiceUnavailable("GitLab 仓库服务未配置")
	}
	repos, err := s.gitlabs.List(ctx, model.GitLabRepoPurposeTemplate)
	if err != nil {
		return nil, err
	}
	if len(repos) != 1 {
		return nil, errx.Conflict("普通应用需要唯一的部署配置仓库，请在系统设置中配置")
	}
	return &model.TakeoverBinding{Status: "registered", RepoURL: repos[0].URL, Revision: repos[0].DefaultBranch, ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml", Namespace: app.Name}, nil
}

// envValuesTarget 环境维度 values 读写目标
type envValuesTarget struct {
	app     *model.Application
	env     *model.Environment
	binding *model.TakeoverBinding
	client  *gitlab.Client
	project string
	envNote string
}

// valuesTargetForEnv 解析指定环境的 values 读写目标：
//   - 绑定环境（接管绑定或 GitOps 绑定命中该环境）用绑定路径；
//   - 接管应用只能编辑其绑定环境；
//   - 存量单文件绑定（EnvironmentID 为空）在所有环境共享同一文件（EnvNote 提示）；
//   - 其余普通应用环境用环境目录规范路径 apps/<env>/<app>/values.yaml，
//     文件须已存在（由该环境首次部署初始化），不在此代建。
//
// 返回的 binding 是解析后的目标（app.Takeover 不被改写），审批门禁按目标环境判定。
func (s *ApplicationService) valuesTargetForEnv(ctx context.Context, id, envID string) (*envValuesTarget, error) {
	if s.envs == nil {
		return nil, errx.ServiceUnavailable("环境服务未配置")
	}
	// API 边界防护：environment_id 非 UUID 直接按环境不存在处理，避免透传底层解析错误
	if _, perr := uuid.Parse(envID); perr != nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if env == nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	// 按环境显式解析绑定（跨环境接管并存时，仅接管环境走 takeover，已毕业环境按绑定表/主绑定解析）；
	// 纯接管应用访问非接管环境仍明确拒绝
	var binding *model.TakeoverBinding
	if isTakeoverEnv(app, envID) {
		binding = app.Takeover
	} else {
		envBinding, berr := s.gitopsBindingForEnv(ctx, app, envID)
		if berr != nil {
			return nil, berr
		}
		if envBinding == nil && app.Takeover != nil {
			if app.Takeover.Status == model.TakeoverBindingStatusRegistered {
				return nil, errx.Conflict("接管应用只能编辑其绑定环境的部署配置")
			}
			return nil, errx.Conflict("该环境尚未接入部署模板，请先完成环境接入")
		}
		if envBinding == nil {
			envBinding = app.GitOps
		}
		b, derr := s.defaultValuesBindingFor(ctx, app, envBinding)
		if derr != nil {
			return nil, derr
		}
		binding = b
	}
	if binding.Status != model.TakeoverBindingStatusRegistered {
		return nil, errx.Conflict("应用尚未绑定有效的部署模板")
	}
	adopted := isTakeoverEnv(app, envID) && app.Takeover.Status == model.TakeoverBindingStatusRegistered
	note := ""
	switch {
	case adopted && binding.EnvironmentID != "" && binding.EnvironmentID != envID:
		return nil, errx.Conflict("接管应用只能编辑其绑定环境的部署配置")
	case binding.EnvironmentID == envID:
		// 绑定环境：绑定路径即目标
	case binding.EnvironmentID == "":
		// 存量单文件：所有环境共享同一文件，保持原路径不迁移
		note = "该应用为存量单文件 values，所有环境共享同一文件"
	default:
		envDir := "apps/" + env.Name + "/" + app.Name + "/values.yaml"
		if binding.ValuesPath != envDir {
			// 非绑定环境：切换到环境目录路径，文件须已存在（由部署初始化）
			probe := *app
			probe.Takeover = binding
			c, project, cerr := s.valuesClient(ctx, &probe)
			if cerr != nil {
				return nil, cerr
			}
			if _, ferr := c.GetFile(ctx, project, envDir, binding.Revision); ferr != nil {
				if errors.Is(ferr, gitlab.ErrNotFound) {
					return nil, errx.NotFound("环境 " + env.Name + " 尚无独立 values 文件（apps/" + env.Name + "/" + app.Name + "/values.yaml 不存在）：该文件在创建应用并绑定此环境时自动初始化；请先完成环境绑定，或由管理员在 GitOps 仓库创建该文件")
				}
				return nil, valuesGitError(ferr)
			}
			binding.ValuesPath = envDir
			binding.Namespace = app.Name
		}
	}
	if !valuesPathSupported(binding.ValuesPath, app.Name) || !strings.HasPrefix(binding.ChartPath, "templates/") || strings.Contains(strings.TrimPrefix(binding.ChartPath, "templates/"), "/") || strings.Contains(binding.ChartPath, "..") || binding.Revision == "" {
		return nil, errx.Conflict("部署模板绑定不完整或路径不受支持")
	}
	resolved := *app
	resolved.Takeover = binding
	c, project, err := s.valuesClient(ctx, &resolved)
	if err != nil {
		return nil, err
	}
	return &envValuesTarget{app: app, env: env, binding: binding, client: c, project: project, envNote: note}, nil
}

// valuesApprovalFlags 单次扫描应用相关环境（Takeover/GitOps 绑定 + 全部已部署环境），
// 返回「是否有环境开启审批」与「是否存在生产未开审批」。一次查询同时服务
// valuesRequireApproval / valuesHasProdUnapprovedEnv 两类判定，避免重复扫环境（N+1）。
func (s *ApplicationService) valuesApprovalFlags(ctx context.Context, app *model.Application) (bool, bool, error) {
	var envIDs []string
	if app.Takeover != nil && app.Takeover.EnvironmentID != "" {
		envIDs = append(envIDs, app.Takeover.EnvironmentID)
	}
	if app.GitOps != nil && app.GitOps.EnvironmentID != "" {
		envIDs = append(envIDs, app.GitOps.EnvironmentID)
	}
	// 跨环境毕业的环境在绑定表有独立行，一并纳入审批扫描（即使尚无部署记录）
	if s.gitopsBindings != nil {
		bindings, berr := s.gitopsBindings.ListByApp(ctx, app.ID)
		if berr != nil {
			return false, false, berr
		}
		for i := range bindings {
			if bindings[i].EnvironmentID != "" {
				envIDs = append(envIDs, bindings[i].EnvironmentID)
			}
		}
	}
	if s.deploys != nil {
		deployedEnvIDs, err := s.deploys.FindEnvironmentIDsByApplication(ctx, app.ID)
		if err != nil {
			return false, false, err
		}
		envIDs = append(envIDs, deployedEnvIDs...)
	}
	seen := make(map[string]struct{}, len(envIDs))
	requireApproval, hasProd := false, false
	for _, envID := range envIDs {
		if envID == "" {
			continue
		}
		if _, ok := seen[envID]; ok {
			continue
		}
		seen[envID] = struct{}{}
		if s.envs == nil {
			return false, false, errx.ServiceUnavailable("环境服务未配置")
		}
		env, err := s.envs.FindByID(ctx, envID)
		if err != nil {
			if errors.Is(err, model.ErrEnvironmentNotFound) {
				// 历史部署记录引用的环境可能已被软删除，跳过避免阻断在线查看/编辑
				continue
			}
			return false, false, err
		}
		if env == nil {
			continue
		}
		if env.RequireApproval {
			requireApproval = true
		}
		if env.IsProduction {
			hasProd = true
		}
		if requireApproval && hasProd {
			break
		}
	}
	return requireApproval, hasProd, nil
}

// valuesProdEditGate 生产环境 values 直写门禁：
// 生产环境一律禁止通过 UI 直接修改 GitOps values（无论是否开启审批流，
// 避免「未开审批让开审批、开了审批又以需审批拒绝」的矛盾提示，同时防止绕过发布授权直接改生产配置）。
// 非生产环境一律放行；handler 层的 requireManageable 已确保调用者具备应用管理权限
func valuesProdEditGate(env *model.Environment) error {
	if env == nil || !env.IsProduction {
		return nil
	}
	return errx.Forbidden(
		"生产环境禁止直接编辑 GitOps values，请通过标准部署或 Git MR 流程变更",
	)
}

func (s *ApplicationService) valuesClient(ctx context.Context, app *model.Application) (*gitlab.Client, string, error) {
	b := app.Takeover
	if b == nil || b.Status != "registered" {
		return nil, "", errx.Conflict("应用尚未绑定有效的部署模板")
	}
	if !valuesPathSupported(b.ValuesPath, app.Name) || !strings.HasPrefix(b.ChartPath, "templates/") || strings.Contains(strings.TrimPrefix(b.ChartPath, "templates/"), "/") || strings.Contains(b.ChartPath, "..") || b.Revision == "" {
		return nil, "", errx.Conflict("部署模板绑定不完整或路径不受支持")
	}
	if s.gitlabs == nil {
		return nil, "", errx.ServiceUnavailable("GitLab 仓库服务未配置")
	}
	repos, err := s.gitlabs.List(ctx, model.GitLabRepoPurposeTemplate)
	if err != nil {
		return nil, "", err
	}
	canonical := func(v string) string {
		return strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(v), "/"), ".git")
	}
	for _, r := range repos {
		if canonical(r.URL) == canonical(b.RepoURL) {
			project, err := gitlab.ParseProjectID(r.URL)
			if err != nil {
				return nil, "", errx.Validation("模板仓库地址无效")
			}
			return gitlab.NewClient(r.URL, r.Token, gitlab.WithRetries(1)), project, nil
		}
	}
	return nil, "", errx.Conflict("系统设置中没有匹配此应用的模板仓库及凭据")
}
func valuesGitError(err error) error {
	switch {
	case errors.Is(err, gitlab.ErrUnauthorized), errors.Is(err, gitlab.ErrForbidden):
		return errx.Forbidden("GitLab 凭据无效或没有访问权限，请检查系统设置及分支保护")
	case errors.Is(err, gitlab.ErrNotFound):
		return errx.NotFound("GitLab 仓库、分支或 values 文件不存在")
	case errors.Is(err, gitlab.ErrConflict):
		return errx.Conflict("GitLab 文件已发生变化，请重新加载后合并修改")
	default:
		return errx.ServiceUnavailable("GitLab 操作未完成，请检查连接；提交失败时请先重新加载确认结果")
	}
}
func (s *ApplicationService) GetValues(ctx context.Context, id, envID string) (*ApplicationValues, error) {
	var app *model.Application
	var b *model.TakeoverBinding
	var c *gitlab.Client
	var project string
	var err error
	var t *envValuesTarget
	envNote := ""
	if envID == "" {
		app, c, project, err = s.valuesTarget(ctx, id)
		if err != nil {
			return nil, err
		}
		b = app.Takeover
	} else {
		t, err = s.valuesTargetForEnv(ctx, id, envID)
		if err != nil {
			return nil, err
		}
		app, b, c, project, envNote = t.app, t.binding, t.client, t.project, t.envNote
	}
	f, err := c.GetFile(ctx, project, b.ValuesPath, b.Revision)
	if err != nil {
		return nil, valuesGitError(err)
	}
	content, err := f.DecodedContent()
	if err != nil {
		return nil, errx.Validation("GitLab 文件无法解码")
	}
	if len(content) > 1<<20 {
		return nil, errx.Validation("values 文件超过 1 MiB，暂不支持在线编辑")
	}
	out := &ApplicationValues{RepoURL: b.RepoURL, Branch: b.Revision, ChartPath: b.ChartPath, FilePath: b.ValuesPath, Content: content, LastCommitID: f.LastCommitID, EnvironmentID: envID, EnvNote: envNote}
	out.DeploymentConfig, err = readDeploymentConfig(content, app.Name, b.Namespace)
	if err != nil {
		// YAML 编辑器仍可用于修复不受结构化表单支持的字段。
		out.DeploymentConfigError = "副本及资源配置无法解析，请检查 values YAML"
	}
	// 门禁口径：应用级/存量共享文件扫全部相关环境；环境级绑定只看目标环境。
	// 单次扫描同时得到「是否要求审批」与「是否涉及生产环境」，避免重复查询（N+1）
	sharedBinding := envID == "" || (t != nil && t.binding.EnvironmentID == "")
	var requireApproval, hasProd bool
	if sharedBinding {
		requireApproval, hasProd, err = s.valuesApprovalFlags(ctx, app)
		if err != nil {
			return nil, err
		}
	} else if t != nil && t.env != nil {
		requireApproval = t.env.RequireApproval
		hasProd = t.env.IsProduction
	}
	// 生产环境优先提示禁止直写，与 SaveValues 门禁一致，避免 Catch-22 矛盾提示
	if hasProd {
		out.ReadOnlyReason = "生产环境禁止直接编辑 GitOps values，请通过标准部署或 Git MR 流程变更"
	} else if requireApproval {
		out.ReadOnlyReason = "该环境要求部署审批，当前不可直接编辑；请通过部署流程变更，或联系管理员调整环境的审批设置"
	}
	if _, err := c.GetBranch(ctx, project, b.Revision); err != nil {
		out.ReadOnlyReason = "当前引用不是可读取的分支，不能直接提交"
	}
	if f.LastCommitID == "" {
		out.ReadOnlyReason = "GitLab 未返回文件版本，不能安全提交"
	}
	return out, nil
}
func validateValues(content, name, namespace string) (map[string]any, error) {
	if len(content) == 0 || len(content) > 1<<20 {
		return nil, errx.Validation("values 内容不能为空或超过 1 MiB")
	}
	dec := yaml.NewDecoder(strings.NewReader(content))
	var values map[string]any
	if err := dec.Decode(&values); err != nil || len(values) == 0 {
		// yaml TypeError 自带行号与字段路径（如 "line 3: field replicas already set"），
		// 透传原始行号帮助定位；顶层错误再补应用名与修复建议
		if err != nil {
			return nil, errx.Validation(fmt.Sprintf(
				"应用 %s 的 values YAML 解析失败：%s；请检查缩进、字段拼写与重复键后重试", name, err.Error()))
		}
		return nil, errx.Validation(fmt.Sprintf(
			"应用 %s 的 values 必须是有效的 YAML 对象（非空文档、无重复键）", name))
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errx.Validation("values 只能包含一个 YAML 文档（多个 --- 分隔的文档不被接受）")
	}
	app, ok := values["app"].(map[string]any)
	if !ok || app["name"] != name || app["namespace"] != namespace {
		curName, curNS := any(nil), any(nil)
		if ok {
			curName, curNS = app["name"], app["namespace"]
		}
		return nil, errx.Validation(fmt.Sprintf(
			"应用 %s 的 values 不能修改 app.name 或 app.namespace：当前 app.name=%v、app.namespace=%v，必须与应用配置一致（name=%s、namespace=%s）",
			name, curName, curNS, name, namespace))
	}
	return values, nil
}
func (s *ApplicationService) SaveValues(ctx context.Context, id string, in SaveApplicationValues, operator, envID string) (string, error) {
	deadline := time.Now().Add(60 * time.Second)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	_, release, err := claimApplicationWrite(ctx, s.apps, id, deadline, false)
	if err != nil {
		return "", err
	}
	defer release()
	var app *model.Application
	var b *model.TakeoverBinding
	var c *gitlab.Client
	var project string
	var targetEnv *model.Environment
	var requireApproval, hasProd bool
	if envID == "" {
		app, c, project, err = s.valuesTarget(ctx, id)
		if err != nil {
			return "", err
		}
		b = app.Takeover
		if b != nil && b.EnvironmentID != "" && s.envs != nil {
			targetEnv, _ = s.envs.FindByID(ctx, b.EnvironmentID)
		}
		// B2 应用级/存量 values 也要走生产门禁：单次扫描同时得到审批与生产标记
		requireApproval, hasProd, err = s.valuesApprovalFlags(ctx, app)
		if err != nil {
			return "", err
		}
		if hasProd {
			return "", errx.Forbidden(
				"应用级 values 共享文件涉及生产环境，禁止直接编辑，请通过标准部署或 Git MR 流程变更",
			)
		}
	} else {
		var t *envValuesTarget
		t, err = s.valuesTargetForEnv(ctx, id, envID)
		if err != nil {
			return "", err
		}
		app, b, c, project, targetEnv = t.app, t.binding, t.client, t.project, t.env
		if t.binding.EnvironmentID == "" {
			// 存量单文件绑定（所有环境共享）：门禁扫全部部署环境
			requireApproval, hasProd, err = s.valuesApprovalFlags(ctx, app)
			if err != nil {
				return "", err
			}
			// 共享文件写一次即影响所有环境，涉及任一生产环境都必须拒绝；
			// 仅校验请求里的目标环境会让带非生产 environment_id 的请求绕过生产保护
			if hasProd {
				return "", errx.Forbidden(
					"存量共享 values 文件涉及生产环境，禁止直接编辑，请通过标准部署或 Git MR 流程变更",
				)
			}
		} else {
			requireApproval = t.env.RequireApproval
		}
		// B2 生产环境禁止直写：避免绕过发布授权直接改生产 GitOps
		if err := valuesProdEditGate(t.env); err != nil {
			return "", err
		}
	}
	if requireApproval {
		return "", errx.Forbidden("该环境要求审批，不能通过直接提交绕过部署审批")
	}
	checkEnvID := envID
	if checkEnvID == "" && b != nil && b.EnvironmentID != "" {
		checkEnvID = b.EnvironmentID
	}
	if b != nil && b.EnvironmentID == "" {
		checkEnvID = ""
	}
	if err := s.ensureNoActiveDeployment(ctx, app.ID, checkEnvID, "直接保存部署配置"); err != nil {
		return "", err
	}
	commit, err := saveValuesTarget(ctx, app, b, c, project, in, operator, s.gitOpsLocker)
	if err != nil {
		return "", err
	}
	// 提交成功后用已知内容即时刷新快照，并触发 ArgoCD 硬刷新 + 失效漂移缓存
	// （快照为应用级展示回退，多环境各自编辑时以最后一次保存为准）
	s.storeDeploymentConfigSnapshot(ctx, app, b.Namespace, in.Content)
	s.refreshArgoAppForBinding(ctx, targetEnv, app, b)
	return commit, nil
}

// saveValuesTarget 校验并提交 values（在线编辑语义）。慢校验（chart 全量下载 +
// Helm 渲染）在锁外执行——基于不可变 CommitID 快照，与提交的文件版本解耦；
// 仓库锁（已装配时）只覆盖轻量的版本比对与提交，锁持有时长恒定，同仓库的
// 其他 GitOps 写入（其他应用部署、接管三件套）在提交窗口串行化。
// 乐观锁冲突（GitLab 400）时报错让用户重新加载——用户内容基于旧快照，
// 自动重试等价于覆盖他人改动，禁止。
//
// 已知窗口：LastCommitID 未变仅证明 values 文件本身未变；chart 侧并发变更
// （如接管写入更新 templates/）不经过该锁，渲染校验极端情况下基于旧 chart。
// 提交的 values 不会损坏，ArgoCD 同步时会暴露渲染差异，可人工纠正。
func saveValuesTarget(ctx context.Context, app *model.Application, b *model.TakeoverBinding, c *gitlab.Client, project string, in SaveApplicationValues, operator string, locker gitops.Locker) (string, error) {
	// 锁外慢校验：结构校验 + 版本预检 + chart 下载渲染（chart 快照来自
	// f0.CommitID，不可变；锁内重读以 LastCommitID 未变保证 values 文件未变，
	// 从而 f0.CommitID 快照仍是用户所见版本的渲染依据）
	values, err := validateValues(in.Content, app.Name, b.Namespace)
	if err != nil {
		return "", err
	}
	if in.LastCommitID == "" || len(in.Message) > 500 {
		return "", errx.Validation("缺少文件版本或提交说明超过 500 字")
	}
	f0, err := confirmValuesRevision(ctx, c, project, b.ValuesPath, b.Revision, in.LastCommitID)
	if err != nil {
		return "", err
	}
	old, err := f0.DecodedContent()
	if err != nil {
		return "", errx.Validation("原文件无法解码")
	}
	if old == in.Content {
		return "", errx.Validation("values 没有变化，无需提交")
	}
	if err := validateRenderedDeployment(ctx, app, b, c, project, values, f0.CommitID); err != nil {
		return "", err
	}

	lockCtx, release, err := lockGitOpsRepo(ctx, locker, b.RepoURL)
	if err != nil {
		return "", err
	}
	defer release()

	// 锁内操作限时：预算兜底 + Redis 租约自动续租（续租丢失 lockCtx 立即取消），
	// 防止 GitLab 半挂起时继续无互斥提交
	opCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()

	// 锁内重读确认版本未被并发修改（平台外写入者兜底）；分支可提交性检查
	//（tag/detached SHA 不可直接提交）随后原子提交
	if _, err := c.GetBranch(opCtx, project, b.Revision); err != nil {
		return "", valuesGitError(err)
	}
	if _, err := confirmValuesRevision(opCtx, c, project, b.ValuesPath, b.Revision, in.LastCommitID); err != nil {
		return "", err
	}
	msg := strings.TrimSpace(in.Message)
	if msg == "" {
		msg = "Update " + app.Name + " values"
	}
	msg += "\n\nUpdated via UniDeploy by " + operator
	commit, err := c.CommitFiles(opCtx, project, b.Revision, msg, []gitlab.CommitAction{{Action: "update", FilePath: b.ValuesPath, Content: in.Content, LastCommitID: in.LastCommitID}})
	if err != nil {
		return "", valuesGitError(err)
	}
	return commit, nil
}

// CommitImageTag 镜像变更 Git 双写（D1 一期）：部署/回滚把 image.tag 写入 ArgoCD
// Helm 参数后，把同一 tag 提交到 values 文件，使 Git 与 live spec 的镜像期望一致
// ——按 Git 重建即得当前版本，ArgoCD 不再对 image 持续漂移。仅改主容器镜像的
// tag（分离结构改 tag 字段、整串镜像改 tag 段），注释与其余结构原样保留；
// tag 已是目标值时 no-op。提交走仓库锁 + last_commit_id 乐观锁，与在线编辑、
// 接管三件套写入互斥；冲突/失败由调用方按 best-effort 处理（部署不回滚）。
// 刻意不做 valuesRequireApproval 门禁：本方法只被已通过授权/审批的部署链路调用，
// 写入内容与已受理的部署完全一致，不构成审批绕过
func (s *ApplicationService) CommitImageTag(ctx context.Context, appID string, target model.DeploymentTarget, imageTag, operator, deploymentID string, beforeCommit func(context.Context) error) (bool, error) {
	changed, _, err := s.CommitImageTagWithSHA(ctx, appID, target, imageTag, operator, deploymentID, beforeCommit)
	return changed, err
}

// CommitImageTagWithSHA 与 CommitImageTag 等价，额外返回本次写入（或已命中无变更）的 GitOps Commit SHA
func (s *ApplicationService) CommitImageTagWithSHA(ctx context.Context, appID string, target model.DeploymentTarget, imageTag, operator, deploymentID string, beforeCommit func(context.Context) error) (bool, string, error) {
	if target.ValuesPath == "" {
		return false, "", nil
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		return false, "", err
	}
	app.Takeover = &model.TakeoverBinding{Status: model.TakeoverBindingStatusRegistered, RepoURL: target.RepoURL,
		Revision: target.Revision, ChartPath: target.Path, ValuesPath: target.ValuesPath, Namespace: target.Namespace}
	c, project, err := s.valuesClient(ctx, app)
	if err != nil {
		return false, "", err
	}
	b := app.Takeover
	lockCtx, release, err := lockGitOpsRepo(ctx, s.gitOpsLocker, b.RepoURL)
	if err != nil {
		return false, "", err
	}
	defer release()
	opCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()
	// 仅改主容器 image.tag 属于可安全重算的幂等变更：遇到外部平台并发修改导致的
	// last_commit_id 乐观锁冲突（gitlab.ErrBadRequest），最多重读-重算-提交 3 次，
	// 避免并发提交直接打断正常发布。
	const maxImageCommitRetries = 3
	var lastErr error
	for attempt := 0; attempt < maxImageCommitRetries; attempt++ {
		f, err := c.GetFile(opCtx, project, b.ValuesPath, b.Revision)
		if err != nil {
			return false, "", valuesGitError(err)
		}
		content, err := f.DecodedContent()
		if err != nil {
			return false, "", errx.Validation("values 文件无法解码")
		}
		updated, changed, err := applyImageTag(content, app.Name, b.Namespace, imageTag)
		if err != nil {
			return false, "", err
		}
		if !changed {
			return false, strings.TrimSpace(f.LastCommitID), nil
		}
		if beforeCommit != nil {
			if err := beforeCommit(opCtx); err != nil {
				return false, "", err
			}
		}
		msg := "deploy " + app.Name + ": image tag -> " + imageTag + "\n\nUpdated via UniDeploy deployment " + deploymentID + " by " + operator
		sha, err := c.CommitFiles(opCtx, project, b.Revision, msg, []gitlab.CommitAction{{Action: "update", FilePath: b.ValuesPath, Content: updated, LastCommitID: f.LastCommitID}})
		if err == nil {
			return true, strings.TrimSpace(sha), nil
		}
		lastErr = err
		if !errors.Is(err, gitlab.ErrBadRequest) {
			return false, "", valuesGitError(err)
		}
	}
	return false, "", valuesGitError(lastErr)
}

// CommitValuesFromCommit 基于历史部署对应的 Git Commit SHA 还原整份 values.yaml 配置快照
// （同时校验文件合法性与目标 imageTag 一致，避免还原损坏或错版本配置）
func (s *ApplicationService) CommitValuesFromCommit(ctx context.Context, appID string, target model.DeploymentTarget, sourceCommitSHA, imageTag, operator, deploymentID string) (bool, string, error) {
	if target.ValuesPath == "" || strings.TrimSpace(sourceCommitSHA) == "" {
		return s.CommitImageTagWithSHA(ctx, appID, target, imageTag, operator, deploymentID, nil)
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		return false, "", err
	}
	app.Takeover = &model.TakeoverBinding{Status: model.TakeoverBindingStatusRegistered, RepoURL: target.RepoURL,
		Revision: target.Revision, ChartPath: target.Path, ValuesPath: target.ValuesPath, Namespace: target.Namespace}
	c, project, err := s.valuesClient(ctx, app)
	if err != nil {
		return false, "", err
	}
	b := app.Takeover
	lockCtx, release, err := lockGitOpsRepo(ctx, s.gitOpsLocker, b.RepoURL)
	if err != nil {
		return false, "", err
	}
	defer release()
	opCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()

	// 读取历史 commit 时刻的 values.yaml 快照并校验结构与目标镜像版本
	histFile, err := c.GetFile(opCtx, project, b.ValuesPath, strings.TrimSpace(sourceCommitSHA))
	if err != nil {
		return false, "", valuesGitError(err)
	}
	histContent, err := histFile.DecodedContent()
	if err != nil {
		return false, "", errx.Validation("历史 Commit 的 values 文件无法解码")
	}
	if _, err := validateValues(histContent, app.Name, b.Namespace); err != nil {
		return false, "", err
	}
	// 确保还原内容中的主容器 tag 仍与目标回滚版本一致
	restored, _, err := applyImageTag(histContent, app.Name, b.Namespace, imageTag)
	if err != nil {
		return false, "", err
	}

	shortSHA := strings.TrimSpace(sourceCommitSHA)
	if len(shortSHA) > 8 {
		shortSHA = shortSHA[:8]
	}
	msg := "rollback " + app.Name + ": restore values from " + shortSHA + " (tag " + imageTag + ")\n\nRestored via UniDeploy deployment " + deploymentID + " by " + operator
	const maxRestoreRetries = 3
	var lastErr error
	for attempt := 0; attempt < maxRestoreRetries; attempt++ {
		curFile, err := c.GetFile(opCtx, project, b.ValuesPath, b.Revision)
		if err != nil {
			return false, "", valuesGitError(err)
		}
		curContent, err := curFile.DecodedContent()
		if err != nil {
			return false, "", errx.Validation("当前 values 文件无法解码")
		}
		if strings.TrimSpace(curContent) == strings.TrimSpace(restored) {
			return false, strings.TrimSpace(curFile.LastCommitID), nil
		}
		sha, err := c.CommitFiles(opCtx, project, b.Revision, msg, []gitlab.CommitAction{{Action: "update", FilePath: b.ValuesPath, Content: restored, LastCommitID: curFile.LastCommitID}})
		if err == nil {
			return true, strings.TrimSpace(sha), nil
		}
		lastErr = err
		if !errors.Is(err, gitlab.ErrBadRequest) {
			return false, "", valuesGitError(err)
		}
	}
	return false, "", valuesGitError(lastErr)
}

// ensureNoActiveDeployment 校验目标应用（或应用×环境）无在途发布（pending/running/approved），
// 防止发版滚动窗口内在线改 values 或漂移回填把尚未滚动完的旧镜像写回 Git 顶掉新发布。
func (s *ApplicationService) ensureNoActiveDeployment(ctx context.Context, appID, envID, actionLabel string) error {
	if s.deploys == nil || appID == "" {
		return nil
	}
	var active *model.DeploymentRecord
	var err error
	if strings.TrimSpace(envID) != "" {
		active, err = s.deploys.FindActiveByAppAndEnv(ctx, appID, strings.TrimSpace(envID))
	} else {
		active, err = s.deploys.FindActiveByApplication(ctx, appID)
	}
	if err != nil {
		return err
	}
	if active != nil {
		return errx.Conflict(fmt.Sprintf(
			"该应用当前有进行中的发布任务（状态：%s），为防止覆盖正在滚动的新版本配置，暂不允许%s；请等待发布收敛或先中止该发布",
			active.Status, actionLabel,
		))
	}
	return nil
}

// ResolveImageDigest 尽力查询指定应用+环境中目标 Tag 对应的镜像 Digest（sha256:...）。
// 仅用于溯源记录与晋升校验，查询超时或仓库不可达时静默返回空串，不阻断正常发布。
func (s *ApplicationService) ResolveImageDigest(ctx context.Context, appID, envID, imageTag string) string {
	tag := strings.TrimSpace(imageTag)
	if tag == "" || s.registry == nil {
		return ""
	}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tags, err := s.ListImageTags(qctx, appID, envID, 50)
	if err != nil {
		return ""
	}
	for _, t := range tags {
		if t.Tag == tag {
			return strings.TrimSpace(t.Digest)
		}
	}
	return ""
}

// ImageTagCheckResult 跨环境晋升前的目标仓库镜像存在性预检结果。
type ImageTagCheckResult struct {
	TargetRepo string
	SourceRepo string
	Checked    bool
	Exists     bool
}

// VerifyImageTagForEnv 校验指定镜像 Tag 是否存在于目标环境的镜像仓库中（用于跨环境晋升防错）。
// 优先读取目标环境 GitOps values.yaml 声明的实际拉取仓库，无 values 绑定时回退目标环境构建配置；
// 仅在明确查证仓库或 Tag 不存在时返回 Checked=true, Exists=false，网络抖动/未配置凭据时不误拦。
func (s *ApplicationService) VerifyImageTagForEnv(ctx context.Context, appID, sourceEnvID, targetEnvID, imageTag string) ImageTagCheckResult {
	tag := strings.TrimSpace(imageTag)
	if tag == "" || (s.creds == nil && s.registry == nil) {
		return ImageTagCheckResult{}
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		return ImageTagCheckResult{}
	}
	targetRepo, _ := s.ValuesImageRepositoryForEnv(ctx, appID, targetEnvID)
	sourceRepo, _ := s.ValuesImageRepositoryForEnv(ctx, appID, sourceEnvID)
	result := ImageTagCheckResult{
		TargetRepo: targetRepo,
		SourceRepo: sourceRepo,
	}

	client, repoPath, displayRepo := s.resolveEnvImageClient(ctx, app, sourceEnvID, targetEnvID, targetRepo)
	if client == nil || repoPath == "" {
		return result
	}
	if result.TargetRepo == "" && displayRepo != "" {
		result.TargetRepo = displayRepo
	}

	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if checker, ok := client.(registry.TagExistenceChecker); ok {
		exists, checkErr := checker.TagExists(qctx, repoPath, tag)
		if checkErr == nil {
			result.Checked = true
			result.Exists = exists
			return result
		}
		if errors.Is(checkErr, registry.ErrRepositoryNotFound) {
			result.Checked = true
			result.Exists = false
			return result
		}
		logger.WithCtx(ctx).Warn("晋升前镜像精确校验跳过（仓库暂不可达或认证失败）",
			zap.String("app", appID), zap.String("target_env", targetEnvID),
			zap.String("repo", repoPath), zap.String("tag", tag), zap.Error(checkErr))
		return result
	}

	const probeLimit = 100
	tags, listErr := client.ListTags(qctx, repoPath, probeLimit)
	if errors.Is(listErr, registry.ErrRepositoryNotFound) {
		result.Checked = true
		result.Exists = false
		return result
	}
	if listErr != nil {
		logger.WithCtx(ctx).Warn("晋升前镜像列表校验跳过（仓库暂不可达或认证失败）",
			zap.String("app", appID), zap.String("target_env", targetEnvID),
			zap.String("repo", repoPath), zap.String("tag", tag), zap.Error(listErr))
		return result
	}
	for _, t := range tags {
		if t.Tag == tag {
			result.Checked = true
			result.Exists = true
			return result
		}
	}
	if len(tags) < probeLimit {
		result.Checked = true
		result.Exists = false
	}
	return result
}

func (s *ApplicationService) resolveEnvImageClient(ctx context.Context, app *model.Application, sourceEnvID, targetEnvID, targetRepo string) (registry.Client, string, string) {
	targetCfg, _ := s.effectiveBuildConfig(ctx, app, targetEnvID)
	sourceCfg, _ := s.effectiveBuildConfig(ctx, app, sourceEnvID)
	var targetCredID, sourceCredID string
	if targetCfg != nil {
		targetCredID = targetCfg.RegistryCredentialID
	}
	if sourceCfg != nil {
		sourceCredID = sourceCfg.RegistryCredentialID
	}

	if strings.TrimSpace(targetRepo) != "" {
		host, repoPath := normalizedImageLocation(targetRepo)
		if s.creds != nil {
			for _, credID := range []string{targetCredID, sourceCredID} {
				if credID == "" {
					continue
				}
				cred, err := s.creds.FindByID(ctx, credID)
				if err == nil && credentialRegistryHost(*cred) == host {
					if c, _, cerr := registry.ClientForCredential(registry.CredentialParams{
						Type:        cred.Type,
						RegistryURL: cred.RegistryURL,
						Username:    cred.Username,
						Secret:      cred.Secret,
						Region:      cred.Region,
						ProjectID:   cred.ProjectID,
					}); cerr == nil {
						return c, repoPath, targetRepo
					}
				}
			}
			if creds, err := s.creds.List(ctx); err == nil {
				var matched []model.RegistryCredential
				for i := range creds {
					if credentialRegistryHost(creds[i]) == host {
						matched = append(matched, creds[i])
					}
				}
				var chosen *model.RegistryCredential
				if len(matched) == 1 {
					chosen = &matched[0]
				} else if len(matched) > 1 {
					for i := range matched {
						_, pfx := registry.SplitBaseAndPrefix(matched[i].RegistryURL)
						if pfx != "" && (repoPath == pfx || strings.HasPrefix(repoPath, pfx+"/")) {
							chosen = &matched[i]
							break
						}
					}
				}
				if chosen != nil {
					if c, _, cerr := registry.ClientForCredential(registry.CredentialParams{
						Type:        chosen.Type,
						RegistryURL: chosen.RegistryURL,
						Username:    chosen.Username,
						Secret:      chosen.Secret,
						Region:      chosen.Region,
						ProjectID:   chosen.ProjectID,
					}); cerr == nil {
						return c, repoPath, targetRepo
					}
				}
			}
		}
		if s.registry != nil {
			for _, cfg := range []*model.ApplicationBuildConfig{targetCfg, sourceCfg} {
				if cfg != nil && cfg.RegistryType != "" && credentialRegistryHost(model.RegistryCredential{Type: cfg.RegistryType, RegistryURL: cfg.RegistryURL}) == host {
					if c, _, cerr := s.registry.ClientFor(cfg.RegistryType, cfg.RegistryURL); cerr == nil {
						return c, repoPath, targetRepo
					}
				}
			}
		}
		if host == "docker.io" {
			return registry.NewDockerHubClient("", ""), repoPath, targetRepo
		}
		return nil, "", targetRepo
	}

	// 无 GitOps values 仓库声明时，按目标环境构建配置解析
	if targetCfg != nil && targetCfg.RegistryCredentialID != "" && s.creds != nil {
		if cred, err := s.creds.FindByID(ctx, targetCfg.RegistryCredentialID); err == nil {
			regURL, urlErr := applicationRegistryURL(targetCfg.RegistryURL, cred.RegistryURL)
			if urlErr == nil {
				if c, pfx, cerr := registry.ClientForCredential(registry.CredentialParams{
					Type:        cred.Type,
					RegistryURL: regURL,
					Username:    cred.Username,
					Secret:      cred.Secret,
					Region:      cred.Region,
					ProjectID:   cred.ProjectID,
				}); cerr == nil {
					rp := registry.JoinRepo(pfx, app.Name)
					h := credentialRegistryHost(*cred)
					display := rp
					if h != "" {
						display = h + "/" + rp
					}
					return c, rp, display
				}
			}
		}
	}
	if targetCfg != nil && targetCfg.RegistryType != "" && s.registry != nil {
		if c, pfx, cerr := s.registry.ClientFor(targetCfg.RegistryType, targetCfg.RegistryURL); cerr == nil {
			rp := registry.JoinRepo(pfx, app.Name)
			h := credentialRegistryHost(model.RegistryCredential{Type: targetCfg.RegistryType, RegistryURL: targetCfg.RegistryURL})
			display := rp
			if h != "" {
				display = h + "/" + rp
			}
			return c, rp, display
		}
	}
	return nil, "", ""
}

// applyImageTag 原地修改 values 主容器镜像的 tag（YAML Node 往返，注释与键序
// 保留）：image.repository/tag 分离结构改写/追加 tag 字段；容器整串 image 标量
// 以现值仓库地址 + 新 tag 重写（兼容带 digest 的引用）。tag 已一致返回 changed=false
func applyImageTag(content, name, namespace, tag string) (string, bool, error) {
	if !imageTagPattern.MatchString(tag) {
		return "", false, errx.Validation("镜像版本不合法")
	}
	doc, node, current, err := primaryImageNode(content, name, namespace)
	if err != nil {
		return "", false, err
	}
	if yamlField(node, "repository") != nil {
		// repository/tag 分离结构：node 即 image 映射
		if t := yamlField(node, "tag"); t != nil {
			if t.Value == tag {
				return content, false, nil
			}
			t.Value = tag
		} else {
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tag"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: tag})
		}
	} else {
		// 整串镜像：node 是主容器映射，image 为标量；若顶层同时存在同源 image.repository/tag，同步更新顶层 tag 防止双处漂移
		img := yamlField(node, "image")
		repo := imageRepository(current)
		if repo == "" {
			return "", false, errx.Validation("values 镜像地址无效")
		}
		updated := repo + ":" + tag
		containerChanged := img.Value != updated
		if containerChanged {
			img.Value = updated
		}
		topChanged := false
		if len(doc.Content) > 0 {
			if topImg := yamlField(doc.Content[0], "image"); topImg != nil && topImg.Kind == yaml.MappingNode {
				if topRepo := yamlField(topImg, "repository"); topRepo != nil && topRepo.Value != "" && sameImageRepository(topRepo.Value, repo) {
					if topTag := yamlField(topImg, "tag"); topTag != nil && topTag.Kind == yaml.ScalarNode && topTag.Value != tag {
						topTag.Value = tag
						topChanged = true
					}
				}
			}
		}
		if !containerChanged && !topChanged {
			return content, false, nil
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", false, errx.Validation("values 无法序列化")
	}
	if err := enc.Close(); err != nil {
		return "", false, errx.Validation("values 无法序列化")
	}
	return buf.String(), true, nil
}

// confirmValuesRevision 读取 values 文件并确认版本与期望一致（两阶段共用，
// 错误语义单点定义）：GitLab 读取失败按语义映射；CommitID 缺失或 LastCommitID
// 不匹配返回 Conflict 提示用户重新加载
func confirmValuesRevision(ctx context.Context, c *gitlab.Client, project, path, revision, expect string) (*gitlab.File, error) {
	f, err := c.GetFile(ctx, project, path, revision)
	if err != nil {
		return nil, valuesGitError(err)
	}
	if f.CommitID == "" {
		return nil, errx.Conflict("无法确定 GitLab 仓库版本，未提交")
	}
	if f.LastCommitID != expect {
		return nil, errx.Conflict("values 已被他人更新，请先重新加载并合并修改")
	}
	return f, nil
}

// lockGitOpsRepo service 层仓库锁包装：锁超时映射为明确文案，其余失败保留
// errx 包装；locker 未装配（测试/单进程场景）时返回空释放函数。
// locker 实现 gitops.LeaseLocker（Redis 锁）时走自动续租租约，续租丢失立即取消
// 返回的 lockCtx，调用方据此派生锁内操作 ctx 以停止提交；仅实现 Locker 的替身
// 按原 Lock 语义兜底。
func lockGitOpsRepo(ctx context.Context, locker gitops.Locker, repoURL string) (context.Context, func(), error) {
	if locker == nil {
		return ctx, func() {}, nil
	}
	lockKey := gitops.LockKey(repoURL)
	if ll, ok := locker.(gitops.LeaseLocker); ok {
		lease, err := ll.Acquire(ctx, lockKey)
		if err != nil {
			if errors.Is(err, gitops.ErrLockTimeout) {
				return nil, nil, errx.ServiceUnavailable("等待配置仓库锁超时，请稍后重试")
			}
			return nil, nil, errx.ServiceUnavailable("等待配置仓库锁失败，请稍后重试")
		}
		lockCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			select {
			case <-lease.Lost():
				cancel()
			case <-done:
			}
		}()
		var once sync.Once
		release := func() {
			once.Do(func() {
				cancel()
				close(done)
				lease.Release()
			})
		}
		return lockCtx, release, nil
	}
	release, err := locker.Lock(ctx, lockKey)
	if err != nil {
		if errors.Is(err, gitops.ErrLockTimeout) {
			return nil, nil, errx.ServiceUnavailable("等待配置仓库锁超时，请稍后重试")
		}
		return nil, nil, errx.ServiceUnavailable("等待配置仓库锁失败，请稍后重试")
	}
	return ctx, release, nil
}

// validateRenderedDeployment 用不可变 CommitID 的 chart 快照渲染校验用户提交的
// values（重操作：全量下载 chart + Helm 引擎渲染，禁止在仓库锁内执行）。
// 绑定显式传入：毕业应用 Takeover 已清空，取 app.Takeover 会丢失环境绑定
func validateRenderedDeployment(ctx context.Context, app *model.Application, b *model.TakeoverBinding, c *gitlab.Client, project string, values map[string]any, chartRef string) error {
	source, err := takeover.NewRemoteChartSource(&gitlabChartFetcher{client: c, projectID: project, branch: chartRef})
	if err != nil {
		return err
	}
	defer source.Close()
	dir, err := source.ChartDir(ctx, strings.TrimPrefix(b.ChartPath, "templates/"))
	if err != nil {
		return errx.ServiceUnavailable("无法读取 Chart，未提交")
	}
	rendered, err := takeover.RenderChart(dir, values, app.Name, b.Namespace)
	if err != nil {
		return errx.Validation("values 未通过 Helm 渲染校验，请检查字段类型及模板约束")
	}
	deployment, err := takeover.ExtractRenderedDeployment(rendered, app.Name)
	if err != nil {
		return errx.Validation("渲染结果缺少绑定的 Deployment，未提交")
	}
	meta, _ := deployment["metadata"].(map[string]any)
	if ns, _ := meta["namespace"].(string); ns != "" && ns != b.Namespace {
		return errx.Validation("不能修改 Deployment 命名空间")
	}
	return nil
}
