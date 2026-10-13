package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/poller"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

const (
	// JenkinsCallbackPhaseStarted Jenkins Notification 插件的构建阶段
	jenkinsPhaseStarted   = "STARTED"
	jenkinsPhaseCompleted = "COMPLETED"
	jenkinsPhaseFinalized = "FINIALIZED"

	logSnapshotMaxBytes = 200 << 10
)

type PipelineService struct {
	apps      *repository.ApplicationRepository
	pipelines *repository.PipelineRepository
	// provider 构建引擎抽象：Jenkins / GitLab CI / Tekton 经适配器注入
	provider PipelineProvider
	// events 平台事件发布器（R27，可选）：构建终态事件写入 platform_events
	events *repository.PlatformEventRepository
	// gitlabRepos GitLab 仓库接入配置（可选）：读取应用源码仓分支/Tag 列表
	gitlabRepos *repository.GitLabRepoRepository

	pollInterval time.Duration
	pollTimeout  time.Duration

	// pollers 轮询生命周期管理（R10 收拢自 deployment/pipeline 两份复制实现）
	pollers *poller.Manager[string]
}

func NewPipelineService(
	apps *repository.ApplicationRepository,
	pipelines *repository.PipelineRepository,
	provider PipelineProvider,
) *PipelineService {
	return &PipelineService{
		apps:         apps,
		pipelines:    pipelines,
		provider:     provider,
		pollInterval: 5 * time.Second,
		pollTimeout:  30 * time.Minute,
		pollers:      poller.NewManager[string]("build"),
	}
}

// SetEvents 注入平台事件发布器（R27，可选）：未注入时跳过（部分测试场景）
func (s *PipelineService) SetEvents(e *repository.PlatformEventRepository) {
	s.events = e
}

type UpsertPipelineInput struct {
	JenkinsJob    string
	JenkinsParams model.ParamMap
	AutoTrigger   bool
}

// branchNamePattern 分支名白名单：仅字母/数字/点/下划线/斜杠/连字符。
// Git 分支名可含任意字符（空格、引号、分号、$(...) 等），直通 Jenkins 参数时
// 若 Jenkinsfile 以 shell 拼接分支即形成命令注入（RCE）；平台侧白名单先拒绝，
// 不依赖 Jenkins 侧引用规范
var branchNamePattern = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// BranchParamKeys 流水线参数中的分支名键：值一律走白名单校验（TAG 为构建 Tag 参数）
var BranchParamKeys = []string{"BRANCH", "GIT_BRANCH", "TAG"}

// validateBranchParams 校验参数中的分支名（存在且非空时），含非法字符返回 400
func validateBranchParams(params model.ParamMap) error {
	for _, key := range BranchParamKeys {
		v := strings.TrimSpace(params[key])
		if v == "" {
			continue
		}
		if !branchNamePattern.MatchString(v) {
			return errx.Validation("分支名包含非法字符（仅允许字母、数字与 . _ / -）: " + key)
		}
	}
	return nil
}

func (s *PipelineService) UpsertForApplication(ctx context.Context, applicationID string, in UpsertPipelineInput) (*model.Pipeline, bool, error) {
	app, err := s.apps.FindByID(ctx, applicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, false, errx.NotFound("应用不存在")
		}
		return nil, false, err
	}
	// 保存配置时前置校验分支参数：防止配置阶段即写入可注入的分支值
	if err := validateBranchParams(in.JenkinsParams); err != nil {
		return nil, false, err
	}
	job := strings.TrimSpace(in.JenkinsJob)
	if job == "" {
		return nil, false, errx.Validation("Jenkins Job 名不能为空")
	}
	params := in.JenkinsParams
	if params == nil {
		params = model.ParamMap{}
	}
	pipeline := &model.Pipeline{
		ApplicationID: app.ID,
		JenkinsJob:    job,
		JenkinsParams: params,
		AutoTrigger:   in.AutoTrigger,
	}
	created, err := s.pipelines.Upsert(ctx, pipeline)
	if err != nil {
		return nil, false, err
	}
	saved, err := s.pipelines.FindByApplicationID(ctx, app.ID)
	if err != nil {
		return nil, false, err
	}
	return saved, created, nil
}

func (s *PipelineService) GetForApplication(ctx context.Context, applicationID string) (*model.Pipeline, error) {
	if _, err := s.apps.FindByID(ctx, applicationID); err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	pipeline, err := s.pipelines.FindByApplicationID(ctx, applicationID)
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

// ListGitRefs 读取应用源码仓库的分支与 Tag 列表：
// 按仓库 host 匹配平台 GitLab 接入配置（系统设置 → GitLab 仓库），复用其 Token 调用 GitLab API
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
	if s.gitlabRepos == nil {
		return nil, errx.Validation("平台未配置 GitLab 仓库接入，无法读取分支/Tag 列表")
	}
	repos, err := s.gitlabRepos.List(ctx, "")
	if err != nil {
		return nil, err
	}
	host := gitRepoHost(app.GitRepo)
	var matched *model.GitLabRepo
	for i := range repos {
		if repos[i].Token == "" {
			continue
		}
		if gitRepoHost(repos[i].URL) == host {
			matched = &repos[i]
			break
		}
	}
	if matched == nil {
		return nil, errx.Validation("未找到该仓库所在 GitLab 实例的接入配置（系统设置 → GitLab 仓库），无法读取分支/Tag 列表")
	}
	projectID, err := gitlab.ParseProjectID(app.GitRepo)
	if err != nil {
		return nil, errx.Validation(err.Error())
	}
	client := gitlab.NewClient(matched.URL, matched.Token, gitlab.WithRetries(1))
	branches, err := client.ListBranches(ctx, projectID)
	if err != nil {
		return nil, errx.Validation("拉取分支列表失败: " + err.Error())
	}
	tags, err := client.ListTags(ctx, projectID)
	if err != nil {
		return nil, errx.Validation("拉取 Tag 列表失败: " + err.Error())
	}
	out := &GitRefs{
		Branches: make([]string, 0, len(branches)),
		Tags:     make([]string, 0, len(tags)),
	}
	for _, b := range branches {
		if b.Name != "" {
			out.Branches = append(out.Branches, b.Name)
		}
	}
	for _, t := range tags {
		if t.Name != "" {
			out.Tags = append(out.Tags, t.Name)
		}
	}
	return out, nil
}

// TriggerBuild 手动触发构建：参数覆盖流水线默认值，创建 pending 运行记录并异步跟踪
func (s *PipelineService) TriggerBuild(ctx context.Context, pipelineID string, paramOverrides model.ParamMap, triggeredBy string) (*model.PipelineRun, error) {
	pipeline, err := s.pipelines.FindByID(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineNotFound) {
			return nil, errx.NotFound("流水线不存在")
		}
		return nil, err
	}
	if triggeredBy == "" {
		triggeredBy = "unknown"
	}
	return s.startBuild(ctx, pipeline, paramOverrides, triggeredBy)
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

func (s *PipelineService) startBuild(ctx context.Context, pipeline *model.Pipeline, paramOverrides model.ParamMap, triggeredBy string) (*model.PipelineRun, error) {
	if _, err := s.apps.FindByID(ctx, pipeline.ApplicationID); err != nil {
		return nil, err
	}

	if s.provider == nil || !s.provider.Configured() {
		return nil, errx.ServiceUnavailable("构建引擎未配置，请先设置 JENKINS_URL / JENKINS_USERNAME / JENKINS_API_TOKEN")
	}
	merged := model.ParamMap{}
	for k, v := range pipeline.JenkinsParams {
		merged[k] = v
	}
	for k, v := range paramOverrides {
		if v != "" {
			merged[k] = v
		}
	}
	// 分支名白名单：手动触发参数覆盖、流水线配置与 Git Webhook 注入的分支
	// 统一在此校验（非法值在触发前拒绝，不落库不触发）
	if err := validateBranchParams(merged); err != nil {
		return nil, err
	}
	now := time.Now()
	run := &model.PipelineRun{
		PipelineID:  pipeline.ID,
		Status:      model.PipelineRunStatusPending,
		TriggeredBy: triggeredBy,
		Parameters:  merged,
		StartedAt:   &now,
	}
	// 先落库（pending）再触发 Jenkins：本地创建失败时 Jenkins 侧未被触发，
	// 不会产生「Jenkins 已构建但平台无记录」的构建孤儿；
	// 触发失败时记录已存在，走下方补偿路径收敛为 failed
	if err := s.pipelines.CreateRun(ctx, run); err != nil {
		return nil, err
	}
	buildID, err := s.provider.TriggerBuild(ctx, pipeline.JenkinsJob, merged)
	if err != nil {
		// 引擎触发失败：记录收敛 failed（终态时间与失败诊断同一次落库），
		// 不留孤儿 pending；构建号未知（buildID=nil），原因随后续日志接口可回看
		requestID := logger.RequestIDFrom(ctx)
		detail := buildTriggerFailureDetail(err, requestID)
		if _, ferr := s.finishRun(ctx, run.ID, model.PipelineRunStatusFailed, nil, detail); ferr != nil {
			logger.L.Error("标记构建触发失败状态时出错", zap.String("run", run.ID), zap.Error(ferr))
		}
		// 后台留痕：带 run_id 与脱敏摘要的失败日志
		logger.L.Error("流水线构建触发失败",
			zap.String("run", run.ID),
			zap.String("request_id", requestID),
			zap.String("category", detail.Category),
			zap.String("summary", detail.Summary),
			zap.Error(err),
		)
		var appErr *errx.AppError
		switch {
		case errors.Is(err, jenkins.ErrJobNotFound):
			appErr = errx.NotFound("Jenkins Job 不存在: " + pipeline.JenkinsJob)
		case errors.Is(err, jenkins.ErrUnauthorized):
			appErr = errx.Validation("Jenkins 认证或权限校验失败，请检查用户名、API Token 与 Job 权限")
		default:
			// 原因摘要来自 Jenkins 原文（已脱敏），可安全返回前端
			appErr = errx.ServiceUnavailable("触发构建失败: " + detail.Summary)
		}
		return nil, &PipelineTriggerError{RunID: run.ID, RequestID: requestID, Detail: detail, appErr: appErr}
	}
	// 回填 Jenkins 构建号（触发成功后才能获得）：状态保持 pending 仅补构建号
	if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusPending, &buildID, nil, nil); err != nil {
		logger.L.Warn("回填 Jenkins 构建号失败", zap.String("run", run.ID), zap.Error(err))
	}
	run.JenkinsBuildID = buildID
	// 关联对象随返回值透出（TriggerBuild 的调用方拿到完整 run，
	// 后续 refreshRun 等路径依赖 run.Pipeline.JobName）
	run.Pipeline = pipeline
	s.startPolling(run.ID)
	logger.L.Info("流水线构建已触发",
		zap.String("run", run.ID),
		zap.String("job", pipeline.JenkinsJob),
		zap.Int("build", buildID),
		zap.String("triggered_by", triggeredBy),
	)
	return run, nil
}

func (s *PipelineService) ListRuns(ctx context.Context, filter repository.PipelineRunListFilter) (*repository.PipelineRunListResult, error) {
	return s.pipelines.ListRuns(ctx, filter)
}

// RunLogsResult 增量日志结果；Next 为下次请求应携带的偏移。
// Diagnostics 为失败记录的诊断行：与 Jenkins 日志的字节偏移互不影响，前端单独渲染，
// 避免混入增量轮询造成重复或漏行
type RunLogsResult struct {
	Lines    []string `json:"lines"`
	Next     int      `json:"next"`
	Status   string   `json:"status"`
	Finished bool     `json:"finished"`
	// Diagnostics 失败诊断行（无构建号或拉取不到日志时的原因回看）
	Diagnostics []string `json:"diagnostics,omitempty"`
	// LogFetchError 拉取引擎日志失败的原因；明确显示而非伪装成“暂无日志”
	LogFetchError string `json:"log_fetch_error,omitempty"`
}

// GetRunStatus 返回运行记录；pending/running 时同步刷新一次 Jenkins 状态
func (s *PipelineService) GetRunStatus(ctx context.Context, runID string) (*model.PipelineRun, error) {
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, err
	}
	if run.Status == model.PipelineRunStatusPending || run.Status == model.PipelineRunStatusRunning {
		if s.refreshRun(ctx, run) {
			// 刷新可能已写入终态/构建号，重取以保证返回最新落库数据
			if fresh, err := s.pipelines.FindRunByID(ctx, runID); err == nil {
				run = fresh
			}
		}
	}
	return run, nil
}

// GetRunLogs 增量拉取构建日志：since 为上一次返回的偏移；终态记录回退读取日志快照
func (s *PipelineService) GetRunLogs(ctx context.Context, runID string, since int) (*RunLogsResult, error) {
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, err
	}
	result := &RunLogsResult{Lines: []string{}, Next: since, Status: run.Status}
	if run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning {
		result.Finished = true
	}
	// 失败记录附带诊断行：刷新、重启或 Jenkins 离线后仍可回看当时原因
	if run.FailureDetail != nil {
		jobName := ""
		if run.Pipeline != nil {
			jobName = run.Pipeline.JenkinsJob
		}
		result.Diagnostics = run.FailureDetail.FormatLines(run.ID, jobName)
	}
	// 终态且已有快照：直接切片返回，避免依赖 Jenkins 可用性
	if result.Finished && run.LogSnapshot != nil {
		snapshot := *run.LogSnapshot
		if since < 0 {
			since = 0
		}
		if since >= len(snapshot) {
			return result, nil
		}
		text := strings.TrimSuffix(snapshot[since:], "\n")
		if text != "" {
			result.Lines = strings.Split(text, "\n")
		}
		result.Next = len(snapshot)
		return result, nil
	}
	if s.provider == nil || !s.provider.Configured() || run.JenkinsBuildID == 0 {
		return result, nil
	}
	lines, next, err := s.provider.GetBuildLogs(ctx, run.Pipeline.JenkinsJob, run.JenkinsBuildID, since)
	if err != nil {
		// 拉取失败明确返回原因，不伪装成“暂无日志”
		logger.L.Warn("拉取构建日志失败", zap.String("run", run.ID), zap.Error(err))
		result.LogFetchError = jenkins.RedactSensitive(err.Error())
		return result, nil
	}
	result.Lines = lines
	result.Next = next
	return result, nil
}

// HandleJenkinsCallback 处理 Jenkins 构建回调（Notification 插件格式）：
// STARTED → running，COMPLETED/FINIALIZED → 终态并取消轮询。返回是否更新了记录。
func (s *PipelineService) HandleJenkinsCallback(ctx context.Context, jobName string, buildID int, phase string, status string) (bool, error) {
	run, err := s.pipelines.FindActiveRunByBuild(ctx, jobName, buildID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return false, nil
		}
		return false, err
	}
	switch strings.ToUpper(phase) {
	case jenkinsPhaseStarted:
		return s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusRunning, nil, nil, nil)
	case jenkinsPhaseCompleted, jenkinsPhaseFinalized:
		return s.finishRun(ctx, run.ID, normalizeBuildStatus(status), &buildID, nil)
	default:
		return false, nil
	}
}

// normalizeBuildStatus 将 Provider 归一化状态映射为平台运行记录终态：
// 回调/查询已处于终态收敛场景，除 success/aborted 外（含 FAILURE 与未知值）
// 一律保守判定为 failed（基础映射收拢于 NormalizeCIStatus）
func normalizeBuildStatus(status string) string {
	switch NormalizeCIStatus(status) {
	case model.PipelineRunStatusSuccess:
		return model.PipelineRunStatusSuccess
	case model.PipelineRunStatusAborted:
		return model.PipelineRunStatusAborted
	default:
		return model.PipelineRunStatusFailed
	}
}

// HandleCICallback 处理通用 CI Webhook 回调（GitLab CI / GitHub Actions / Tekton 等
// 构建完成后回调推进状态，与 Jenkins Notification 插件格式解耦）：
// 按 pipeline 定位最新进行中的运行记录并推进状态；image_tag 合并进运行参数，
// build_log 保存为日志快照（超长保留尾部）。返回是否处理了记录。
func (s *PipelineService) HandleCICallback(ctx context.Context, pipelineID string, status string, imageTag string, buildLog string) (bool, error) {
	run, err := s.pipelines.FindLatestActiveByPipeline(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return false, nil
		}
		return false, err
	}
	if imageTag != "" {
		if err := s.pipelines.MergeRunParams(ctx, run.ID, map[string]string{"IMAGE_TAG": imageTag}); err != nil {
			return false, err
		}
	}
	if buildLog != "" {
		if len(buildLog) > logSnapshotMaxBytes {
			buildLog = buildLog[len(buildLog)-logSnapshotMaxBytes:]
		}
		if err := s.pipelines.SaveRunLogSnapshot(ctx, run.ID, buildLog); err != nil {
			return false, err
		}
	}
	// 状态映射统一走 NormalizeCIStatus（Provider 大写与回调小写两套命名收拢）；
	// 未知状态维持 400 拒绝，不静默吞掉
	switch NormalizeCIStatus(status) {
	case model.PipelineRunStatusRunning:
		return s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusRunning, nil, nil, nil)
	case model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted:
		// buildID 为 nil：不触发 finishRun 内的引擎日志快照回拉（回调已自带日志）
		return s.finishRun(ctx, run.ID, status, nil, nil)
	default:
		return false, errx.Validation("不支持的构建状态: " + status)
	}
}

// refreshRun 同步刷新一次运行状态（轮询 /status 接口时调用）
func (s *PipelineService) refreshRun(ctx context.Context, run *model.PipelineRun) bool {
	if s.provider == nil || !s.provider.Configured() {
		return false
	}
	buildID := run.JenkinsBuildID
	if buildID == 0 {
		latest, _, err := s.provider.GetLastBuild(ctx, run.Pipeline.JenkinsJob)
		if err != nil || latest == 0 {
			return false
		}
		buildID = latest
	}
	status, err := s.provider.GetBuildStatus(ctx, run.Pipeline.JenkinsJob, buildID)
	if err != nil {
		return false
	}
	switch NormalizeCIStatus(status) {
	case model.PipelineRunStatusPending: // QUEUED：仅补全构建号，状态保持 pending
		if run.JenkinsBuildID == 0 && buildID != 0 {
			_, _ = s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusPending, &buildID, nil, nil)
			run.JenkinsBuildID = buildID
		}
		return true
	case model.PipelineRunStatusRunning:
		if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusRunning, &buildID, nil, nil); err != nil {
			return false
		}
		run.Status = model.PipelineRunStatusRunning
		run.JenkinsBuildID = buildID
		return true
	default: // 终态（SUCCESS/FAILURE/ABORTED 及未知值经 normalizeBuildStatus 保守收敛）
		updated, err := s.finishRun(ctx, run.ID, normalizeBuildStatus(status), &buildID, nil)
		if updated {
			run.Status = normalizeBuildStatus(status)
			run.JenkinsBuildID = buildID
		}
		return err == nil
	}
}

// finishRun 写入终态（带 pending/running 守卫）；detail 非空时与状态同一次更新落库；
// 成功写入时保存日志快照、取消轮询并发布构建终态事件（R27）
func (s *PipelineService) finishRun(ctx context.Context, runID string, status string, buildID *int, detail *model.FailureDetail) (bool, error) {
	now := time.Now()
	updated, err := s.pipelines.UpdateRunStatusIfActive(ctx, runID, status, buildID, &now, detail)
	if err != nil || !updated {
		return updated, err
	}
	// R13：构建终态打点（结果计数 + 耗时）；回查 started_at，查询失败只跳过耗时维度
	if run, rerr := s.pipelines.FindRunByID(ctx, runID); rerr == nil {
		metrics.ObservePipelineRunResult(status, run.StartedAt, now)
		s.publishRunFinished(ctx, run, status)
	}
	s.stopPolling(runID)
	if s.provider != nil && s.provider.Configured() && buildID != nil && *buildID > 0 {
		// 保存日志快照（截断到最大长度），供终态后回看
		goSafe("pipeline.logSnapshot", func() {
			snapCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			jobName := s.jobNameFor(runID)
			if jobName == "" {
				return
			}
			log, err := s.provider.GetBuildLog(snapCtx, jobName, *buildID)
			if err != nil {
				logger.L.Warn("拉取构建日志快照失败", zap.String("run", runID), zap.Error(err))
				return
			}
			if len(log) > logSnapshotMaxBytes {
				log = log[len(log)-logSnapshotMaxBytes:]
			}
			if err := s.pipelines.SaveRunLogSnapshot(snapCtx, runID, log); err != nil {
				logger.L.Warn("保存日志快照失败", zap.String("run", runID), zap.Error(err))
			}
		})
	}
	logger.L.Info("流水线构建结束", zap.String("run", runID), zap.String("status", status))
	return true, nil
}

// publishRunFinished 发布构建终态事件（R27）：pipeline.succeeded / pipeline.failed；
// 事件写失败仅记日志（分发订阅者的可靠性由事件总线重试保证）。
// payload 仅携带应用归属与应用 ID，供 Webhook/SSE 订阅者消费，不含密钥字段
func (s *PipelineService) publishRunFinished(ctx context.Context, run *model.PipelineRun, status string) {
	if s.events == nil {
		return
	}
	topic := model.TopicPipelineFailed
	if status == model.PipelineRunStatusSuccess {
		topic = model.TopicPipelineSucceeded
	}
	payload := model.JSONValue{
		"run_id":         run.ID,
		"application_id": run.Pipeline.ApplicationID,
		"status":         status,
	}
	pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.events.Publish(pubCtx, topic, model.AggregatePipeline, run.ID, payload); err != nil {
		logger.L.Warn("构建终态事件发布失败",
			zap.String("run", run.ID), zap.String("topic", topic), zap.Error(err))
	}
}

func (s *PipelineService) jobNameFor(runID string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil || run.Pipeline == nil {
		return ""
	}
	return run.Pipeline.JenkinsJob
}

// startPolling 异步轮询 Jenkins 构建状态；Jenkins Webhook 先行写入终态时会被取消
func (s *PipelineService) startPolling(runID string) {
	s.pollers.Start(runID, s.pollTimeout, func(ctx context.Context) error {
		// trace_id 透传至异步轮询：轮询内全部日志可按 run 维度检索
		ctx = logger.WithTraceID(ctx, "pipeline-run:"+runID)
		ticker := time.NewTicker(s.pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					// 注意：ctx 已超时，不能再用它做 DB 操作；以全新 context 写入终态
					finishCtx, finishCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer finishCancel()
					detail := &model.FailureDetail{
						Stage:      "轮询构建状态超时",
						Category:   "timeout",
						Summary:    "构建在跟踪时限内未达到终态",
						Suggestion: triggerSuggestions["timeout"],
						Source:     model.SourcePlatform,
						OccurredAt: time.Now(),
					}
					if _, err := s.finishRun(finishCtx, runID, model.PipelineRunStatusFailed, nil, detail); err != nil {
						logger.L.Error("标记构建轮询超时失败", zap.String("run", runID), zap.Error(err))
					}
					logger.WithCtx(ctx).Warn("流水线构建轮询超时", zap.String("run", runID))
				}
				return nil
			case <-ticker.C:
				run, err := s.pipelines.FindRunByID(ctx, runID)
				if err != nil {
					logger.WithCtx(ctx).Warn("查询流水线运行记录失败", zap.String("run", runID), zap.Error(err))
					continue
				}
				if run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning {
					return nil // 已被 Webhook 等写入终态
				}
				if s.refreshRun(ctx, run) && run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning {
					return nil // 达到终态（finishRun 内已取消轮询）
				}
			}
		}
	})
}

// RecoverActiveRuns 进程重启后的在途构建恢复：
// - Jenkins 已配置时重新拉起轮询（从当前状态收敛）
// - 未配置 Jenkins 或已超轮询超时：直接收敛为 failed，避免记录永久悬挂
func (s *PipelineService) RecoverActiveRuns(ctx context.Context) (recovered int, expired int, err error) {
	runs, err := s.pipelines.ListRunsByStatuses(ctx, []string{
		model.PipelineRunStatusPending,
		model.PipelineRunStatusRunning,
	})
	if err != nil {
		return 0, 0, err
	}
	for i := range runs {
		run := &runs[i]
		if s.provider == nil || !s.provider.Configured() || time.Now().After(run.CreatedAt.Add(s.pollTimeout)) {
			detail := &model.FailureDetail{
				Stage:      "恢复在途构建",
				Category:   "timeout",
				Summary:    "平台重启后超过跟踪时限仍未终态，已收敛为失败",
				Suggestion: triggerSuggestions["timeout"],
				Source:     model.SourcePlatform,
				OccurredAt: time.Now(),
			}
			if s.provider == nil || !s.provider.Configured() {
				detail.Category = "unconfigured"
				detail.Summary = "构建引擎未配置或已断开，无法继续跟踪构建"
				detail.Suggestion = "配置 Jenkins 连接后重新触发构建"
			}
			finishCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if _, err := s.finishRun(finishCtx, run.ID, model.PipelineRunStatusFailed, nil, detail); err != nil {
				logger.L.Warn("收敛在途构建失败", zap.String("run", run.ID), zap.Error(err))
			}
			cancel()
			expired++
			continue
		}
		s.startPolling(run.ID)
		recovered++
		logger.L.Info("恢复在途构建轮询", zap.String("run", run.ID), zap.String("job", s.jobNameFor(run.ID)))
	}
	return recovered, expired, nil
}

// HandleGitPush 由 Git Webhook 调用：按仓库 URL 匹配应用，触发开启 auto_trigger 的流水线。
// 返回成功创建的运行记录（无匹配时返回空切片）。
func (s *PipelineService) HandleGitPush(ctx context.Context, repoURLs []string, branch string) ([]*model.PipelineRun, error) {
	normalized := make([]string, 0, len(repoURLs))
	for _, u := range repoURLs {
		if n := NormalizeGitURL(u); n != "" {
			normalized = append(normalized, n)
		}
	}
	if len(normalized) == 0 {
		return []*model.PipelineRun{}, nil
	}
	apps, err := s.apps.ListAllApplications(ctx)
	if err != nil {
		return nil, err
	}
	matchedIDs := make([]string, 0, 1)
	for _, app := range apps {
		appNorm := NormalizeGitURL(app.GitRepo)
		for _, n := range normalized {
			if n != "" && n == appNorm {
				matchedIDs = append(matchedIDs, app.ID)
				break
			}
		}
	}
	if len(matchedIDs) == 0 {
		return []*model.PipelineRun{}, nil
	}
	pipelines, err := s.pipelines.FindAutoTriggerByApplicationIDs(ctx, matchedIDs)
	if err != nil {
		return nil, err
	}
	runs := make([]*model.PipelineRun, 0, len(pipelines))
	for i := range pipelines {
		params := model.ParamMap{}
		if branch != "" {
			params["GIT_BRANCH"] = branch
			params["BRANCH"] = branch
		}
		run, err := s.startBuild(ctx, &pipelines[i], params, "webhook")
		if err != nil {
			logger.L.Warn("Git Webhook 自动触发构建失败",
				zap.String("pipeline", pipelines[i].ID),
				zap.String("branch", branch),
				zap.Error(err),
			)
			continue
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// NormalizeGitURL 归一化 Git 仓库地址用于匹配：
// 去掉 .git 后缀、协议前缀与 git@ 前缀，scp 风格冒号转斜杠，统一小写。
func NormalizeGitURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, ".git")
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	s = strings.TrimPrefix(s, "git@")
	if i := strings.Index(s, ":"); i >= 0 {
		s = s[:i] + "/" + s[i+1:]
	}
	s = strings.TrimSuffix(s, "/")
	return strings.ToLower(s)
}

// stopPolling 取消指定运行记录的异步轮询
func (s *PipelineService) stopPolling(runID string) {
	s.pollers.Stop(runID)
}

// DrainPollers 优雅关停：取消全部在途构建轮询并等待 goroutine 退出（受 ctx 超时约束）。
// 语义见 poller.Manager.Drain；等待超时时放弃并告警（由重启恢复逻辑兜底）
func (s *PipelineService) DrainPollers(ctx context.Context) {
	s.pollers.Drain(ctx)
}
