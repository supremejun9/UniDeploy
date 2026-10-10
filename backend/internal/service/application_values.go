package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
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
	if b.ValuesPath != "apps/"+app.Name+"/values.yaml" || !strings.HasPrefix(b.ChartPath, "templates/") || strings.Contains(strings.TrimPrefix(b.ChartPath, "templates/"), "/") || strings.Contains(b.ChartPath, "..") || b.Revision == "" {
		return nil, nil, "", errx.Conflict("部署模板绑定不完整或路径不受支持")
	}
	c, project, err := s.valuesClient(ctx, app)
	return app, c, project, err
}

// 普通应用使用唯一的部署配置仓库；多个仓库时拒绝猜测写入目标。
// 绑定仅用于本次仓库操作，不改变应用类型或数据库中的 takeover 字段。
func (s *ApplicationService) defaultValuesBinding(ctx context.Context, app *model.Application) (*model.TakeoverBinding, error) {
	if app.GitOps != nil {
		b := app.GitOps
		return &model.TakeoverBinding{Status: "registered", RepoURL: b.RepoURL, Revision: b.Revision, ChartPath: b.ChartPath, ValuesPath: b.ValuesPath, Namespace: app.DeploymentNamespace(), EnvironmentID: b.EnvironmentID}, nil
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

func (s *ApplicationService) valuesRequireApproval(ctx context.Context, app *model.Application) (bool, error) {
	var envIDs []string
	if app.Takeover.EnvironmentID != "" {
		envIDs = []string{app.Takeover.EnvironmentID}
	}
	if s.deploys != nil && (app.Takeover.EnvironmentID == "" || app.GitOps != nil) {
		deployedEnvIDs, err := s.deploys.FindEnvironmentIDsByApplication(ctx, app.ID)
		if err != nil {
			return false, err
		}
		envIDs = append(envIDs, deployedEnvIDs...)
	}
	for _, envID := range envIDs {
		if s.envs == nil {
			return false, errx.ServiceUnavailable("环境服务未配置")
		}
		env, err := s.envs.FindByID(ctx, envID)
		if err != nil {
			return false, err
		}
		if env.RequireApproval {
			return true, nil
		}
	}
	return false, nil
}

func (s *ApplicationService) valuesClient(ctx context.Context, app *model.Application) (*gitlab.Client, string, error) {
	b := app.Takeover
	if b == nil || b.Status != "registered" {
		return nil, "", errx.Conflict("应用尚未绑定有效的部署模板")
	}
	if b.ValuesPath != "apps/"+app.Name+"/values.yaml" || !strings.HasPrefix(b.ChartPath, "templates/") || strings.Contains(strings.TrimPrefix(b.ChartPath, "templates/"), "/") || strings.Contains(b.ChartPath, "..") || b.Revision == "" {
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
func (s *ApplicationService) GetValues(ctx context.Context, id string) (*ApplicationValues, error) {
	app, c, project, err := s.valuesTarget(ctx, id)
	if err != nil {
		return nil, err
	}
	b := app.Takeover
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
	out := &ApplicationValues{RepoURL: b.RepoURL, Branch: b.Revision, ChartPath: b.ChartPath, FilePath: b.ValuesPath, Content: content, LastCommitID: f.LastCommitID}
	out.DeploymentConfig, err = readDeploymentConfig(content, app.Name, b.Namespace)
	if err != nil {
		// YAML 编辑器仍可用于修复不受结构化表单支持的字段。
		out.DeploymentConfigError = "副本及资源配置无法解析，请检查 values YAML"
	}
	requireApproval, err := s.valuesRequireApproval(ctx, app)
	if err != nil {
		return nil, err
	}
	if requireApproval {
		out.ReadOnlyReason = "该环境要求部署审批，请通过现有审批流程修改 GitOps 配置"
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
		return nil, errx.Validation("values 必须是有效的 YAML 对象，不能包含重复键")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errx.Validation("values 只能包含一个 YAML 文档")
	}
	app, ok := values["app"].(map[string]any)
	if !ok || app["name"] != name || app["namespace"] != namespace {
		return nil, errx.Validation("不能修改 app.name 或 app.namespace；它们必须与应用配置一致")
	}
	return values, nil
}
func (s *ApplicationService) SaveValues(ctx context.Context, id string, in SaveApplicationValues, operator string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	app, c, project, err := s.valuesTarget(ctx, id)
	if err != nil {
		return "", err
	}
	requireApproval, err := s.valuesRequireApproval(ctx, app)
	if err != nil {
		return "", err
	}
	if requireApproval {
		return "", errx.Forbidden("该环境要求审批，不能通过直接提交绕过部署审批")
	}
	return saveValuesTarget(ctx, app, c, project, in, operator)
}

func saveValuesTarget(ctx context.Context, app *model.Application, c *gitlab.Client, project string, in SaveApplicationValues, operator string) (string, error) {
	b := app.Takeover
	values, err := validateValues(in.Content, app.Name, b.Namespace)
	if err != nil {
		return "", err
	}
	if in.LastCommitID == "" || len(in.Message) > 500 {
		return "", errx.Validation("缺少文件版本或提交说明超过 500 字")
	}
	if _, err = c.GetBranch(ctx, project, b.Revision); err != nil {
		return "", valuesGitError(err)
	}
	f, err := c.GetFile(ctx, project, b.ValuesPath, b.Revision)
	if err != nil {
		return "", valuesGitError(err)
	}
	if f.CommitID == "" {
		return "", errx.Conflict("无法确定 GitLab 仓库版本，未提交")
	}
	if f.LastCommitID != in.LastCommitID {
		return "", errx.Conflict("values 已被他人更新，请先重新加载并合并修改")
	}
	old, err := f.DecodedContent()
	if err != nil {
		return "", errx.Validation("原文件无法解码")
	}
	if old == in.Content {
		return "", errx.Validation("values 没有变化，无需提交")
	}
	// Validate against the repository snapshot just read, preserving the user's YAML verbatim.
	source, err := takeover.NewRemoteChartSource(&gitlabChartFetcher{client: c, projectID: project, branch: f.CommitID})
	if err != nil {
		return "", err
	}
	defer source.Close()
	dir, err := source.ChartDir(ctx, strings.TrimPrefix(b.ChartPath, "templates/"))
	if err != nil {
		return "", errx.ServiceUnavailable("无法读取 Chart，未提交")
	}
	rendered, err := takeover.RenderChart(dir, values, app.Name, b.Namespace)
	if err != nil {
		return "", errx.Validation("values 未通过 Helm 渲染校验，请检查字段类型及模板约束")
	}
	deployment, err := takeover.ExtractRenderedDeployment(rendered, app.Name)
	if err != nil {
		return "", errx.Validation("渲染结果缺少绑定的 Deployment，未提交")
	}
	meta, _ := deployment["metadata"].(map[string]any)
	if ns, _ := meta["namespace"].(string); ns != "" && ns != b.Namespace {
		return "", errx.Validation("不能修改 Deployment 命名空间")
	}
	msg := strings.TrimSpace(in.Message)
	if msg == "" {
		msg = "Update " + app.Name + " values"
	}
	msg += "\n\nUpdated via UniDeploy by " + operator
	commit, err := c.CommitFiles(ctx, project, b.Revision, msg, []gitlab.CommitAction{{Action: "update", FilePath: b.ValuesPath, Content: in.Content, LastCommitID: in.LastCommitID}})
	if err != nil {
		return "", valuesGitError(err)
	}
	return commit, nil
}
