package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func (s *PipelineService) GetForApplication(ctx context.Context, applicationID string) (*model.Pipeline, error) {
	return s.GetForApplicationEnv(ctx, applicationID, "")
}

func (s *PipelineService) GetForApplicationEnv(ctx context.Context, applicationID, environmentID string) (*model.Pipeline, error) {
	if _, err := s.apps.FindByID(ctx, applicationID); err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	pipeline, err := s.pipelines.FindByApplicationAndEnv(ctx, applicationID, environmentID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("该应用尚未配置流水线")
		}
		return nil, err
	}
	return pipeline, nil
}

func (s *PipelineService) ListPipelines(ctx context.Context) ([]model.Pipeline, error) {
	return s.pipelines.ListPipelines(ctx)
}

// SetGitLabRepos 注入 GitLab 仓库接入配置（可选）：读取应用源码仓分支/Tag 列表
func (s *PipelineService) SetGitLabRepos(r *repository.GitLabRepoRepository) { s.gitlabRepos = r }

func (s *PipelineService) SetEnvironments(r *repository.EnvironmentRepository) { s.envs = r }

// GitRefs 应用源码仓库的分支与 Tag 列表（触发构建的 TAG 下拉数据源）
type GitRefs struct {
	Branches []string `json:"branches"`
	Tags     []string `json:"tags"`
}

// gitRepoHost 提取 Git 仓库地址的 host（小写）：复用 NormalizeGitURL（首段即 host，
// 兼容 scheme:// 与 git@host:path 两种形态）
func gitRepoHost(raw string) string {
	norm := NormalizeGitURL(raw)
	if i := strings.Index(norm, "/"); i > 0 {
		return norm[:i]
	}
	return norm
}

func gitRepoBaseURL(raw, host string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "http://") {
		return "http://" + host
	}
	return "https://" + host
}

// ListGitRefs 读取应用源码仓库的分支与 Tag 列表（S2 凭证中心收敛）：
// 按仓库 host 优先匹配构建凭证库（type=git_token），未命中平滑回退存量 GitLab 仓库（purpose=clone），
// 复用其 Token 走 git 协议 info/refs 协商列举（只读克隆 Token 无 REST API 权限）
func (s *PipelineService) ListGitRefs(ctx context.Context, applicationID string) (*GitRefs, error) {
	app, err := s.apps.FindByID(ctx, applicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if strings.TrimSpace(app.GitRepo) == "" {
		return nil, errx.Validation("应用未配置源码 Git 仓库地址")
	}
	if s.buildCreds == nil && s.gitlabRepos == nil {
		return nil, errx.Validation("平台未配置 Git 凭证接入，无法读取分支/Tag 列表")
	}
	host := gitRepoHost(app.GitRepo)
	var baseURL, token string
	if s.buildCreds != nil && host != "" {
		cred, err := s.buildCreds.FindGitTokenByHost(ctx, host)
		if err != nil {
			return nil, err
		}
		if cred != nil && strings.TrimSpace(cred.Secret) != "" {
			baseURL = gitRepoBaseURL(app.GitRepo, host)
			token = cred.Secret
		}
	}
	if token == "" && s.gitlabRepos != nil {
		repos, err := s.gitlabRepos.List(ctx, model.GitLabRepoPurposeClone)
		if err != nil {
			return nil, err
		}
		for i := range repos {
			if repos[i].Token == "" {
				continue
			}
			if gitRepoHost(repos[i].URL) == host {
				baseURL = repos[i].URL
				token = repos[i].Token
				break
			}
		}
	}
	if token == "" {
		return nil, errx.Validation("未找到该仓库所在 Git 实例的访问令牌（请在「系统设置 → 构建凭证」新增 Git Token 并填写对应 Host，也兼容存量 GitLab 代码克隆凭证），无法读取分支/Tag 列表")
	}
	projectID, err := gitlab.ParseProjectID(app.GitRepo)
	if err != nil {
		return nil, errx.Validation(err.Error())
	}
	// 缓存命中直接返回（批次 3.3）：键含 Git 实例标识与 projectID，
	// 同应用换凭证的低频场景可接受 45s 陈旧
	cacheKey := app.ID + "|" + baseURL + "|" + projectID
	if cached, ok := s.gitRefsCache.get(cacheKey); ok {
		return cached, nil
	}
	client := gitlab.NewClient(baseURL, token, gitlab.WithRetries(1))
	// git 协议 info/refs 列举（与构建克隆同鉴权链路）：只读克隆 Token 调 REST branches/tags 会 403
	branchNames, tagNames, err := client.ListRefs(ctx, projectID)
	if err != nil {
		return nil, errx.Validation("拉取分支/Tag 列表失败: " + err.Error())
	}
	out := &GitRefs{Branches: branchNames, Tags: tagNames}
	s.gitRefsCache.put(cacheKey, out)
	return out, nil
}

// ListGitRefsForPipeline 按流水线 ID 返回其应用源码仓的分支与 Tag：
// DAG 编排编辑器只持有 pipelineId，经此转发复用 ListGitRefs 全链路
// （GitLab 接入匹配、host 校验与错误文案完全一致）
func (s *PipelineService) ListGitRefsForPipeline(ctx context.Context, pipelineID string) (*GitRefs, error) {
	pipeline, err := s.pipelines.FindByID(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("流水线不存在")
		}
		return nil, err
	}
	return s.ListGitRefs(ctx, pipeline.ApplicationID)
}

// TriggerBuild 手动触发构建（内部/兼容入口，无特权身份，无法豁免 enforcing 安全门禁）
func (s *PipelineService) TriggerBuild(ctx context.Context, pipelineID string, paramOverrides model.ParamMap, triggeredBy string) (*model.PipelineRun, error) {
	pl, err := s.pipelines.FindByID(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("流水线不存在")
		}
		return nil, err
	}
	if triggeredBy == "" {
		triggeredBy = "unknown"
	}
	return s.startBuild(ctx, pl, paramOverrides, triggeredBy)
}

// TriggerBuildForUser 带调用方身份与来源 IP 的手动触发构建入口（校验 enforcing 安全门禁豁免权限并写审计）
func (s *PipelineService) TriggerBuildForUser(ctx context.Context, pipelineID string, paramOverrides model.ParamMap, user middleware.CurrentUser, ip string) (*model.PipelineRun, error) {
	pl, err := s.pipelines.FindByID(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("流水线不存在")
		}
		return nil, err
	}
	return s.startBuildForUser(ctx, pl, paramOverrides, user, ip)
}

// PipelineTriggerError 触发失败专用错误：携带 run_id 与脱敏原因摘要，
// 供触发接口组装安全的失败响应（前端凭 run_id 直接打开对应失败记录，
// 无需从列表猜“最新一条”）。Unwrap 透出 AppError 以复用统一错误码。
type PipelineTriggerError struct {
	RunID     string
	RequestID string
	Detail    *model.FailureDetail
	appErr    *errx.AppError
}

func (e *PipelineTriggerError) Error() string { return e.appErr.Error() }

func (e *PipelineTriggerError) Unwrap() error { return e.appErr }

// triggerSuggestions 按错误类别给出处理建议
var triggerSuggestions = map[string]string{
	"params":    "检查任务参数；Jenkins 任务要求参数化构建时，需使用参数化构建接口提交",
	"auth":      "检查 Jenkins 用户名与 API Token 配置",
	"forbidden": "确认 Jenkins 账号对该任务有构建权限",
	"not_found": "确认流水线配置的 Jenkins Job 名是否正确",
	"server":    "稍后重试；持续失败时检查 Jenkins 服务状态",
	"network":   "检查 Jenkins 地址与网络连通性",
	"timeout":   "检查 Jenkins 任务执行状态",
}

// buildTriggerFailureDetail 从引擎触发错误提取失败诊断：
// TriggerError 携带的摘要来自 Jenkins 原文（来源标记 jenkins），其余为平台推断。
// 全部字段经脱敏，可安全落库与展示
func buildTriggerFailureDetail(err error, requestID string) *model.FailureDetail {
	detail := &model.FailureDetail{
		Stage:      "提交构建请求，尚未获得构建号",
		Category:   jenkins.CategoryNetwork,
		Summary:    "无法连接构建引擎",
		Suggestion: triggerSuggestions[jenkins.CategoryNetwork],
		Source:     model.SourcePlatform,
		RequestID:  requestID,
		OccurredAt: time.Now(),
	}
	var terr *jenkins.TriggerError
	if !errors.As(err, &terr) {
		detail.Evidence = jenkins.RedactSensitive(err.Error())
		return detail
	}
	detail.Category = terr.Category
	detail.Summary = terr.Summary
	detail.Evidence = terr.Summary
	detail.UpstreamStatus = terr.StatusCode
	detail.Method = terr.Method
	detail.Path = terr.Path
	detail.Source = terr.Source
	detail.Truncated = terr.Truncated
	detail.Suggestion = triggerSuggestions[terr.Category]
	if detail.Suggestion == "" {
		detail.Suggestion = "查看 Jenkins 返回详情或联系管理员"
	}
	return detail
}

// providerUnavailableMessage 按引擎区分未就绪提示：native 流水线不应误报 Jenkins 环境变量
func providerUnavailableMessage(providerName string) string {
	if providerName == model.PipelineProviderNative {
		return "原生构建引擎未就绪，请确认集群访问凭证（in-cluster ServiceAccount 或 BUILDER_KUBECONFIG）已配置"
	}
	return "构建引擎未配置，请先设置 JENKINS_URL / JENKINS_USERNAME / JENKINS_API_TOKEN"
}
