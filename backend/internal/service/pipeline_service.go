package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/poller"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

const (
	// JenkinsCallbackPhaseStarted Jenkins Notification 插件的构建阶段
	jenkinsPhaseStarted   = "STARTED"
	jenkinsPhaseCompleted = "COMPLETED"
	jenkinsPhaseFinalized = "FINIALIZED"

	logSnapshotMaxBytes = 200 << 10
)

// gitRefsCache 分支/Tag 列表短 TTL 缓存（simpleTTLCache 实例，45s TTL）：
// 触发构建页高频打开 TAG 下拉时避免每次直连 GitLab（分支+Tag 双请求，外部 API
// 通常数百毫秒起）
func newGitRefsCache() *simpleTTLCache[*GitRefs] {
	return newSimpleTTLCache[*GitRefs](45*time.Second, 512)
}

type PipelineService struct {
	apps      *repository.ApplicationRepository
	pipelines *repository.PipelineRepository
	// providers 构建引擎注册表：按 pipelines.provider 选路（"jenkins" / "native"），
	// PipelineService 内部不出现按引擎名的分支逻辑
	providers map[string]PipelineProvider
	// events 平台事件发布器（R27，可选）：构建终态事件写入 platform_events
	events *repository.PlatformEventRepository
	// gitlabRepos GitLab 仓库接入配置（可选）：读取应用源码仓分支/Tag 列表
	gitlabRepos *repository.GitLabRepoRepository
	// buildCreds 构建凭证库（可选，main 装配）：native 流水线保存时校验绑定凭证存在，
	// 与触发/执行期的凭证解析保持同一授权事实（撤权后重试在解析处拒绝）
	buildCreds *repository.BuildCredentialRepository
	// gitRefsCache 分支/Tag 列表缓存（ListGitRefs 专用）：get 命中返回共享指针，
	// 调用方只读，不得 append/修改（缓存内引用同一底层数组）
	gitRefsCache *simpleTTLCache[*GitRefs]
	// envs 环境仓库（可选，main 装配）：触发 DAG run 时将编排定义部署节点的
	// env_name 解析为环境 ID 落目标环境快照（migrations/0071）
	envs *repository.EnvironmentRepository
	// dagEngine DAG 调度引擎（可选，main 装配）：provider=dag 的运行由此接管
	dagEngine pipeline.Engine

	pollInterval time.Duration
	// pollTimeout 构建轮询预算（纳秒）：随构建超时热更新（构建超时 + 5 分钟
	// 宽限），避免平台轮询先于 Job 超时把仍在运行的构建误判为 failed
	pollTimeout atomic.Int64

	// pollers 轮询生命周期管理（R10 收拢自 deployment/pipeline 两份复制实现）
	pollers *poller.Manager[string]

	// replayWg 在途 DAG 恢复重放 goroutine 计数（RecoverActiveRuns 拉起）：
	// 失主排空等待归零，防止分区失主的旧重放与新 leader 恢复双拉起同一 run
	replayWg sync.WaitGroup
	// sshDeployDisabled S8 特性开关：为 true 时拒绝新建 ssh_deploy 节点（保留历史存量回看）
	sshDeployDisabled bool
}

func NewPipelineService(
	apps *repository.ApplicationRepository,
	pipelines *repository.PipelineRepository,
	provider PipelineProvider,
) *PipelineService {
	s := &PipelineService{
		apps:         apps,
		pipelines:    pipelines,
		providers:    make(map[string]PipelineProvider),
		pollInterval: 5 * time.Second,
		pollers:      poller.NewManager[string]("build"),
		gitRefsCache: newGitRefsCache(),
	}
	s.pollTimeout.Store(int64(30 * time.Minute))
	// 第三参数为默认引擎（现行部署形态单引擎，按其 ProviderName 注册；
	// 其余引擎经 RegisterProvider 在构造期注入）
	if provider != nil {
		s.RegisterProvider(provider)
	}
	return s
}

// SetBuildCredentials 注入构建凭证库（main 装配；setter 保持既有构造签名兼容）
func (s *PipelineService) SetBuildCredentials(r *repository.BuildCredentialRepository) {
	s.buildCreds = r
}

// SetSSHDeployEnabled 控制是否允许编排新建 ssh_deploy 节点（main 按 SSH_DEPLOY_ENABLED 装配）
func (s *PipelineService) SetSSHDeployEnabled(enabled bool) {
	s.sshDeployDisabled = !enabled
}

// SetBuildTimeoutMinutes 运行期热更新构建超时联动（平台设置保存路径）：
// 轮询预算 = 构建超时 + 5 分钟宽限，避免平台轮询先于 Job 超时把仍在运行的
// 构建误判为 failed；非正值忽略
func (s *PipelineService) SetBuildTimeoutMinutes(minutes int) {
	if minutes <= 0 {
		return
	}
	s.pollTimeout.Store(int64(time.Duration(minutes)*time.Minute + 5*time.Minute))
}

// validateBuildCredentials 保存期校验绑定的构建凭证存在（生产就绪第 12 项）：
// 与触发/执行期解析同一事实来源，缺失/已删直接拒绝，避免配置期写入注定失败的绑定
func (s *PipelineService) validateBuildCredentials(ctx context.Context, nativeConfig model.ParamMap) error {
	ids := splitIDs(strings.TrimSpace(nativeConfig["build_credential_ids"]))
	return s.validateBuildCredentialIDs(ctx, ids)
}

func (s *PipelineService) validateBuildCredentialIDs(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if s.buildCreds == nil {
		return errx.ServiceUnavailable("构建凭证库不可用，无法校验流水线绑定")
	}
	creds, err := s.buildCreds.FindByIDs(ctx, ids)
	if err != nil {
		return errx.ServiceUnavailable("读取构建凭证失败，请稍后重试")
	}
	if len(creds) != len(ids) {
		return errx.Validation("绑定的构建凭证不存在或已被删除: " + strings.Join(missingIDs(ids, creds), ", "))
	}
	return nil
}

// RegisterProvider 注册构建引擎（构造期注入；同名覆盖，最新注册生效）
func (s *PipelineService) RegisterProvider(p PipelineProvider) {
	if p == nil {
		return
	}
	s.providers[p.ProviderName()] = p
}

// BackfillBuildID Jenkins 队列解析后台回填构建号（批次 3.3）：
// 仅 pending 且无构建号时写入（UpdateRunStatusIfActive CAS 守卫防覆盖终态）；
// 独立 5s ctx，失败仅告警（轮询 GetLastBuild 仍可兜底）
func (s *PipelineService) BackfillBuildID(runID string, buildID int) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, runID, model.PipelineRunStatusPending, &buildID, nil, nil); err != nil {
		logger.L.Warn("后台回填构建号失败", zap.String("run", runID), zap.Int("build", buildID), zap.Error(err))
	}
}

// providerFor 按引擎名选路：空名兜底 jenkins（旧数据兼容）。
// 注册表仅有一个引擎时直接服务——单引擎部署形态下记录的引擎名与注册名
// 可能不一致（如测试注入的 fake）；多引擎注册后严格按名匹配，
// 未注册的非默认引擎（如 native）返回 nil 而不是静默换引擎，
// 由调用方给出该引擎对应的未就绪提示
func (s *PipelineService) providerFor(name string) PipelineProvider {
	if name == "" {
		name = model.PipelineProviderJenkins
	}
	if p, ok := s.providers[name]; ok {
		return p
	}
	if name == model.PipelineProviderJenkins && len(s.providers) == 1 {
		for _, p := range s.providers {
			return p
		}
	}
	return nil
}

// SetEvents 注入平台事件发布器（R27，可选）：未注入时跳过（部分测试场景）
func (s *PipelineService) SetEvents(e *repository.PlatformEventRepository) {
	s.events = e
	if e != nil {
		s.pipelines.SetEventSink(e)
	} else {
		s.pipelines.SetEventSink(nil)
	}
}

// SetDAGEngine 注入 DAG 调度引擎（main 装配）：provider=dag 的触发由此接管
func (s *PipelineService) SetDAGEngine(e pipeline.Engine) {
	s.dagEngine = e
}

type UpsertPipelineInput struct {
	// EnvironmentID 流水线归属环境（方案 A：按「应用 × 环境」独立隔离；空串兼容历史未选环境调用）
	EnvironmentID string
	// Provider 构建引擎选型：空视为 jenkins（向后兼容）
	Provider      string
	JenkinsJob    string
	JenkinsParams model.ParamMap
	// NativeConfig native 引擎私有配置（provider=jenkins 时忽略）
	NativeConfig model.ParamMap
	AutoTrigger  bool
	// Variables 流水线全局变量（${VAR} 插值基底，触发参数优先级更高）；
	// nil 表示本次提交不携带变量（保留存量，向后兼容旧客户端），非 nil 全量覆盖
	Variables *model.ParamMap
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
	provider := in.Provider
	if provider == "" {
		provider = model.PipelineProviderJenkins
	}
	if !model.IsValidPipelineProvider(provider) {
		return nil, false, errx.Validation("不支持的构建引擎: " + provider)
	}
	// 引擎按名分流仅在入口校验处：jenkins 依赖外部 Job 名，native 由平台自建
	job := strings.TrimSpace(in.JenkinsJob)
	if provider == model.PipelineProviderJenkins && job == "" {
		return nil, false, errx.Validation("Jenkins Job 名不能为空")
	}
	params := in.JenkinsParams
	if params == nil {
		params = model.ParamMap{}
	}
	nativeConfig := in.NativeConfig
	if nativeConfig == nil {
		nativeConfig = model.ParamMap{}
	}
	if provider == model.PipelineProviderNative {
		if err := s.validateBuildCredentials(ctx, nativeConfig); err != nil {
			return nil, false, err
		}
	}
	// 变量：nil 不动存量；非 nil 全量覆盖（空 key 拒绝，防配置期写入不可引用的哑变量）
	pipelineVariables := model.JSONMap(nil)
	if in.Variables != nil {
		pipelineVariables = model.JSONMap{}
		for k, v := range *in.Variables {
			key := strings.TrimSpace(k)
			if key == "" {
				return nil, false, errx.Validation("变量名不能为空")
			}
			pipelineVariables[key] = v
		}
	}
	envID := strings.TrimSpace(in.EnvironmentID)
	var envIDPtr *string
	if envID != "" {
		if s.envs != nil {
			if _, err := s.envs.FindByID(ctx, envID); err != nil {
				if errors.Is(err, model.ErrEnvironmentNotFound) {
					return nil, false, errx.NotFound("目标环境不存在")
				}
				return nil, false, err
			}
		}
		envIDPtr = &envID
	}
	pipeline := &model.Pipeline{
		ApplicationID: app.ID,
		EnvironmentID: envIDPtr,
		JenkinsJob:    job,
		JenkinsParams: params,
		Provider:      provider,
		NativeConfig:  nativeConfig,
		AutoTrigger:   in.AutoTrigger,
		Variables:     pipelineVariables,
	}
	created, err := s.pipelines.Upsert(ctx, pipeline)
	if err != nil {
		return nil, false, err
	}
	saved, err := s.pipelines.FindByApplicationAndEnv(ctx, app.ID, envID)
	if err != nil {
		return nil, false, err
	}
	return saved, created, nil
}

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

// providerUnavailableMessage 按引擎区分未就绪提示：native 流水线不应误报 Jenkins 环境变量
func providerUnavailableMessage(providerName string) string {
	if providerName == model.PipelineProviderNative {
		return "原生构建引擎未就绪，请确认集群访问凭证（in-cluster ServiceAccount 或 BUILDER_KUBECONFIG）已配置"
	}
	return "构建引擎未配置，请先设置 JENKINS_URL / JENKINS_USERNAME / JENKINS_API_TOKEN"
}

func (s *PipelineService) startBuild(ctx context.Context, pipeline *model.Pipeline, paramOverrides model.ParamMap, triggeredBy string) (*model.PipelineRun, error) {
	// 构建并发互斥：按流水线维度（应用 × 环境）互斥，不同环境的独立流水线互不阻塞
	if active, err := s.pipelines.FindLatestActiveByPipeline(ctx, pipeline.ID); err != nil && !errors.Is(err, model.ErrPipelineRunNotFound) {
		return nil, err
	} else if active != nil {
		return nil, errx.Conflict("该流水线已有进行中的构建/发布（" + active.Status + "），请等待其结束后再触发")
	}
	// DAG 编排流水线不走单构建引擎链路：落 run 后由调度引擎异步接管
	if pipeline.Provider == model.PipelineProviderDAG {
		return s.startDAGBuild(ctx, pipeline, paramOverrides, triggeredBy)
	}
	app, err := s.apps.FindByID(ctx, pipeline.ApplicationID)
	if err != nil {
		return nil, err
	}

	provider := s.providerFor(pipeline.Provider)
	if provider == nil || !provider.Configured() {
		return nil, errx.ServiceUnavailable(providerUnavailableMessage(pipeline.Provider))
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
		PipelineID:      pipeline.ID,
		ApplicationName: app.Name,
		Status:          model.PipelineRunStatusPending,
		Provider:        pipeline.Provider,
		TriggeredBy:     triggeredBy,
		Parameters:      merged,
		StartedAt:       &now,
	}
	// 先落库（pending）再触发引擎：本地创建失败时引擎侧未被触发，
	// 不会产生「引擎已构建但平台无记录」的构建孤儿；
	// 触发失败时记录已存在，走下方补偿路径收敛为 failed
	if err := s.pipelines.CreateRun(ctx, run); err != nil {
		// 在途互斥索引兜底：并发触发越过上方预检时被 0070 部分唯一索引拦截
		if errors.Is(err, model.ErrPipelineRunActiveConflict) {
			return nil, errx.Conflict("该应用已有进行中的构建/发布，请等待其结束后再触发")
		}
		return nil, err
	}
	result, err := provider.TriggerBuild(ctx, pipeline, run.ID, merged, "")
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
			// 原因摘要来自引擎原文（已脱敏），可安全返回前端
			appErr = errx.ServiceUnavailable("触发构建失败: " + detail.Summary)
		}
		return nil, &PipelineTriggerError{RunID: run.ID, RequestID: requestID, Detail: detail, appErr: appErr}
	}
	// 回填引擎侧构建标识（触发成功后才能获得）：状态保持 pending 仅补标识。
	// Jenkins 补构建号，native 补 external_ref（轮询/日志定位的生命线）
	if result.BuildID > 0 {
		if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusPending, &result.BuildID, nil, nil); err != nil {
			logger.L.Warn("回填构建号失败", zap.String("run", run.ID), zap.Error(err))
		}
		run.JenkinsBuildID = result.BuildID
	}
	if result.ExternalRef != "" {
		if err := s.pipelines.UpdateRunExternalRef(ctx, run.ID, result.ExternalRef); err != nil {
			logger.L.Warn("回填外部引用失败", zap.String("run", run.ID), zap.Error(err))
		}
		run.ExternalRef = result.ExternalRef
	}
	// 关联对象随返回值透出（TriggerBuild 的调用方拿到完整 run，
	// 后续 refreshRun 等路径依赖 run.Pipeline.JobName）
	run.Pipeline = pipeline
	s.startPolling(run.ID)
	logger.L.Info("流水线构建已触发",
		zap.String("run", run.ID),
		zap.String("provider", pipeline.Provider),
		zap.String("job", pipeline.JenkinsJob),
		zap.Int("build", result.BuildID),
		zap.String("external_ref", result.ExternalRef),
		zap.String("triggered_by", triggeredBy),
	)
	return run, nil
}

func (s *PipelineService) ListRuns(ctx context.Context, filter repository.PipelineRunListFilter) (*repository.PipelineRunListResult, error) {
	return s.pipelines.ListRuns(ctx, filter)
}

// resolveDeployEnvs 从编排定义解析目标环境 ID 集合：argocd_deploy 节点的 env_name
// 在触发时定死为环境 ID 快照（环境改名不影响历史 run 归属）。环境仓库未装配时
// 返回空（run 仍可经部署记录推导归属）；引用的环境不存在属编排错误，触发即拒绝
func (s *PipelineService) resolveDeployEnvs(ctx context.Context, defs []*model.PipelineNode) (model.StringList, error) {
	if s.envs == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	var ids model.StringList
	for _, def := range defs {
		if def.NodeType != model.NodeTypeArgoCDDeploy {
			continue
		}
		name, _ := def.Config["env_name"].(string)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		env, err := s.envs.FindByName(ctx, name)
		if err != nil {
			return nil, errx.Validation(fmt.Sprintf("部署节点 %q 引用的环境 %q 不存在，请修正编排后再触发", def.NodeName, name))
		}
		ids = append(ids, env.ID)
	}
	return ids, nil
}

// startDAGBuild DAG 流水线触发：仅落 run（pending）后交调度引擎异步接管
// （初始化 run_nodes 快照、拓扑并发调度、节点状态与日志落库、事件广播）。
// 触发前预检编排合法性（无节点/成环/幽灵依赖），引擎内 BuildGraph 二次兜底；
// 引擎与 HTTP 请求生命周期解耦：请求 ctx 随响应取消，Run 用脱离取消的派生 ctx
func (s *PipelineService) startDAGBuild(ctx context.Context, dag *model.Pipeline, paramOverrides model.ParamMap, triggeredBy string) (*model.PipelineRun, error) {
	if s.dagEngine == nil {
		return nil, errx.ServiceUnavailable("DAG 调度引擎未就绪")
	}
	app, err := s.apps.FindByID(ctx, dag.ApplicationID)
	if err != nil {
		return nil, err
	}
	defs, err := s.pipelines.FindNodesByPipeline(ctx, dag.ID)
	if err != nil {
		return nil, err
	}
	if len(defs) == 0 {
		return nil, errx.Validation("流水线尚未配置编排节点，无法触发")
	}
	if _, err := pipeline.BuildGraph(defs); err != nil {
		return nil, errx.Validation("流水线编排非法: " + err.Error())
	}
	// 目标环境快照：合并流水线自身绑定环境（0077）与编排 argocd_deploy 目标环境（0071）
	envIDs, err := s.resolveDeployEnvs(ctx, defs)
	if err != nil {
		return nil, err
	}
	if boundEnv := dag.EnvID(); boundEnv != "" {
		has := false
		for _, id := range envIDs {
			if id == boundEnv {
				has = true
				break
			}
		}
		if !has {
			envIDs = append([]string{boundEnv}, envIDs...)
		}
	}
	// 参数基底：pipeline.variables（转字符串）+ 触发参数覆盖
	merged := model.ParamMap{}
	for k, v := range dag.Variables {
		merged[k] = fmt.Sprintf("%v", v)
	}
	for k, v := range paramOverrides {
		if v != "" {
			merged[k] = v
		}
	}
	if err := validateBranchParams(merged); err != nil {
		return nil, err
	}
	now := time.Now()
	run := &model.PipelineRun{
		PipelineID:      dag.ID,
		ApplicationName: app.Name,
		Status:          model.PipelineRunStatusPending,
		Provider:        model.PipelineProviderDAG,
		TriggeredBy:     triggeredBy,
		Parameters:      merged,
		EnvironmentIDs:  envIDs,
		StartedAt:       &now,
	}
	if err := s.pipelines.CreateRun(ctx, run); err != nil {
		// 在途互斥索引兜底：并发触发越过 startBuild 预检时被 0070 部分唯一索引拦截
		if errors.Is(err, model.ErrPipelineRunActiveConflict) {
			return nil, errx.Conflict("该应用已有进行中的构建/发布，请等待其结束后再触发")
		}
		return nil, err
	}
	run.Pipeline = dag
	runID, perr := uuid.Parse(run.ID)
	if perr != nil {
		return nil, fmt.Errorf("运行记录 ID 非法: %s", run.ID)
	}
	safego.Go("pipeline.dag", func() {
		engineCtx := context.WithoutCancel(ctx)
		if err := s.dagEngine.Run(engineCtx, runID); err != nil {
			logger.L.Error("DAG 流水线执行失败", zap.String("run", run.ID), zap.Error(err))
		}
	})
	logger.L.Info("DAG 流水线已触发",
		zap.String("run", run.ID),
		zap.String("pipeline", dag.ID),
		zap.Int("nodes", len(defs)),
		zap.String("triggered_by", triggeredBy),
	)
	return run, nil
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
		appendLogSlice(result, *run.LogSnapshot, since)
		return result, nil
	}
	// DAG 运行：无外部引擎，日志即各节点日志按执行顺序聚合。
	// 聚合文本随节点日志原位追加而非前缀稳定（前序节点段变长会使后序段头
	// 整体后移），字节偏移增量协议不成立——运行中每次全量返回，由前端按
	// provider 替换渲染；终态后节点日志不再变化，走快照增量分支
	if run.Provider == model.PipelineProviderDAG {
		text, err := s.aggregateDAGRunLog(ctx, runID)
		if err != nil {
			return nil, err
		}
		result.Lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		result.Next = len(text)
		return result, nil
	}
	provider := s.providerFor(run.Provider)
	if provider == nil || !provider.Configured() {
		return result, nil
	}
	// 引擎侧定位符：native 为 external_ref，jenkins 回退 pipeline 的 Job 名
	locator := run.ExternalRef
	if locator == "" {
		locator = run.Pipeline.JenkinsJob
	}
	// 无任何引擎侧定位符时无法拉取：明确返回空结果而非报错
	if locator == "" || (run.JenkinsBuildID == 0 && run.ExternalRef == "") {
		return result, nil
	}
	lines, next, err := provider.GetBuildLogs(ctx, locator, run.JenkinsBuildID, since)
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
	// DAG 运行的状态推进由引擎租约独占，外部 CI 回调不允许越租约改写终态
	if run.Provider == model.PipelineProviderDAG {
		return false, errx.Validation("DAG 流水线不接受外部 CI 回调，状态由编排引擎推进")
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
	normalized := NormalizeCIStatus(status)
	switch normalized {
	case model.PipelineRunStatusRunning:
		return s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusRunning, nil, nil, nil)
	case model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted:
		// buildID 为 nil：不触发 finishRun 内的引擎日志快照回拉（回调已自带日志）
		return s.finishRun(ctx, run.ID, normalized, nil, nil)
	default:
		return false, errx.Validation("不支持的构建状态: " + status)
	}
}

// refreshRun 同步刷新一次运行状态（轮询 /status 接口时调用）
func (s *PipelineService) refreshRun(ctx context.Context, run *model.PipelineRun) bool {
	provider := s.providerFor(run.Provider)
	if provider == nil || !provider.Configured() {
		return false
	}
	buildID := run.JenkinsBuildID
	if buildID == 0 && run.ExternalRef == "" {
		// 仅 jenkins 语义：触发后未获得构建号时按 Job 最新构建兜底；
		// native 的定位符在 external_ref，不走该兜底
		latest, _, err := provider.GetLastBuild(ctx, run.Pipeline.JenkinsJob)
		if err != nil || latest == 0 {
			return false
		}
		// 先到先得（批次 3.3）：仅当库中仍无构建号时占位兜底值——后台 ResolveQueue
		// 已回填正确构建号时以库中值为准，兜底值弃用
		if ok, perr := s.pipelines.UpdateRunBuildIDIfEmpty(ctx, run.ID, latest); perr == nil && !ok {
			if fresh, ferr := s.pipelines.FindRunByID(ctx, run.ID); ferr == nil && fresh.JenkinsBuildID > 0 {
				buildID = fresh.JenkinsBuildID
				run.JenkinsBuildID = fresh.JenkinsBuildID
			}
		} else if perr == nil {
			buildID = latest
			run.JenkinsBuildID = latest
		}
		// 已知限制（残余错绑窗口）：兜底值占位先于后台解析完成、且记录随后由本路径
		// 推进 running 时，BackfillBuildID 的 pending CAS 不再命中，错绑保留——
		// 仅「同 Job 并发触发 × 排队 × 详情页轮询」同时发生才触发，此处不修
	}
	// 引擎侧定位符：native 为 external_ref，jenkins 为 pipeline 的 Job 名
	locator := run.ExternalRef
	if locator == "" {
		locator = run.Pipeline.JenkinsJob
	}
	status, err := provider.GetBuildStatus(ctx, locator, buildID)
	if err != nil {
		return false
	}
	switch NormalizeCIStatus(status) {
	case model.PipelineRunStatusPending: // QUEUED：仅补全构建号，状态保持 pending
		if run.JenkinsBuildID == 0 && buildID != 0 {
			// 空值守卫：库中已被后台回填时不覆盖（先到先得）
			_, _ = s.pipelines.UpdateRunBuildIDIfEmpty(ctx, run.ID, buildID)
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

// appendLogSlice 把 text 自 since 字节偏移起的增量按行写入 result（前缀稳定的
// 文本专用，如终态快照）：越界返回空增量；偏移落在 UTF-8 多字节字符中间时前跳
// 到字符起点，避免切割出乱码；result.Next 置为 len(text) 供下一轮增量
func appendLogSlice(result *RunLogsResult, text string, since int) {
	if since < 0 {
		since = 0
	}
	if since >= len(text) {
		return
	}
	for since < len(text) && !utf8.RuneStart(text[since]) {
		since++
	}
	part := strings.TrimSuffix(text[since:], "\n")
	if part != "" {
		result.Lines = strings.Split(part, "\n")
	}
	result.Next = len(text)
}

// aggregateDAGRunLog 聚合 DAG 运行的节点日志：按节点创建顺序拼接，
// 节点间以分段头分隔（无日志的节点保留占位行，保持执行顺序可读）
func (s *PipelineService) aggregateDAGRunLog(ctx context.Context, runID string) (string, error) {
	nodes, err := s.pipelines.FindRunNodesByRun(ctx, runID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for i := range nodes {
		n := nodes[i]
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(fmt.Sprintf("===== 节点 %s（%s）=====\n", n.NodeName, n.NodeType))
		if n.LogSnapshot != nil && *n.LogSnapshot != "" {
			b.WriteString(strings.TrimRight(*n.LogSnapshot, "\n"))
			b.WriteString("\n")
		} else {
			b.WriteString("（暂无日志）\n")
		}
	}
	return b.String(), nil
}

// finishRun 写入终态（带 pending/running 守卫）；detail 非空时与状态同一次更新落库；
// 成功写入时保存日志快照、取消轮询并发布构建终态事件（R27）
func (s *PipelineService) finishRun(ctx context.Context, runID string, status string, buildID *int, detail *model.FailureDetail) (bool, error) {
	now := time.Now()
	updated, err := s.pipelines.UpdateRunStatusIfActive(ctx, runID, status, buildID, &now, detail)
	if err != nil || !updated {
		return updated, err
	}
	// R13：构建终态打点（结果计数 + 耗时）；同一查询同时决定快照回拉目标：
	// native 按 external_ref、jenkins 按 Job 名 + 构建号
	if run, rerr := s.pipelines.FindRunByID(ctx, runID); rerr == nil {
		metrics.ObservePipelineRunResult(status, run.StartedAt, now)
		s.publishRunFinished(ctx, run, status)
		// DAG 运行：聚合节点日志为 run 级快照（终态后节点日志不再变化）
		if run.Provider == model.PipelineProviderDAG {
			goSafe("pipeline.dagLogSnapshot", func() {
				snapCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				log, err := s.aggregateDAGRunLog(snapCtx, runID)
				if err != nil {
					logger.L.Warn("聚合 DAG 节点日志失败", zap.String("run", runID), zap.Error(err))
					return
				}
				if len(log) > logSnapshotMaxBytes {
					log = log[len(log)-logSnapshotMaxBytes:]
				}
				if err := s.pipelines.SaveRunLogSnapshot(snapCtx, runID, log); err != nil {
					logger.L.Warn("保存日志快照失败", zap.String("run", runID), zap.Error(err))
				}
			})
			return updated, nil
		}
		if provider := s.providerFor(run.Provider); provider != nil && provider.Configured() {
			locator := run.ExternalRef
			if locator == "" && run.Pipeline != nil {
				locator = run.Pipeline.JenkinsJob
			}
			if locator != "" && (run.JenkinsBuildID > 0 || run.ExternalRef != "") {
				// 保存日志快照（截断到最大长度），供终态后回看
				goSafe("pipeline.logSnapshot", func() {
					snapCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					log, err := provider.GetBuildLog(snapCtx, locator, run.JenkinsBuildID)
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
		}
	}
	logger.L.Info("流水线构建结束", zap.String("run", runID), zap.String("status", status))
	return true, nil
}

// publishRunFinished 发布构建终态事件（R27）：pipeline.succeeded / pipeline.failed；
// 事件写失败仅记日志（分发订阅者的可靠性由事件总线重试保证）。
// payload 仅携带应用归属与应用 ID，供 Webhook/SSE 订阅者消费，不含密钥字段
func (s *PipelineService) publishRunFinished(ctx context.Context, run *model.PipelineRun, status string) {
	if s.events == nil || run.Provider == model.PipelineProviderDAG || run.Pipeline == nil || !model.IsTerminalPipelineStatus(status) {
		return
	}
	// 发现 38：终态事件按 run 判重——失租接管后原触发 goroutine 与接管重放
	// 都可能走到发布点，首个发布者定准绳，防双发
	for _, topic := range []string{model.TopicPipelineSucceeded, model.TopicPipelineFailed} {
		if n, err := s.events.CountByAggregate(ctx, topic, model.AggregatePipeline, run.ID); err == nil && n > 0 {
			return
		}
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

// locatorFor 运行记录的引擎侧定位符（日志与诊断展示用）：
// native 为 external_ref，jenkins 为 pipeline 的 Job 名；查询失败返回空串
func (s *PipelineService) locatorFor(runID string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		return ""
	}
	if run.ExternalRef != "" {
		return run.ExternalRef
	}
	if run.Pipeline == nil {
		return ""
	}
	return run.Pipeline.JenkinsJob
}

// startPolling 异步轮询 Jenkins 构建状态；Jenkins Webhook 先行写入终态时会被取消
func (s *PipelineService) startPolling(runID string) {
	s.pollers.Start(runID, time.Duration(s.pollTimeout.Load()), func(ctx context.Context) error {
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
// - dag 运行交 DAG 引擎重放恢复（engine.Run 支持 running 状态重入）；引擎未装配则收敛失败
// - Jenkins/Native 已配置时重新拉起轮询（从当前状态收敛）
// - 未配置引擎或已超轮询超时：直接收敛为 failed，避免记录永久悬挂
//
// ctx 约束扫描查询；replayCtx 承载重放 goroutine 生命周期——必须为 leader
// 任期派生 ctx（startLeaderTasks 传入），失主取消后引擎把在跑节点收敛 aborted，
// 新 leader 只恢复 pending/running，已终态 run 不再重放，避免双拉起双发 Job/通知。
// 用户请求路径的异步（TriggerBuild/RetryDAGRun）不受此约束，仍用 WithoutCancel
func (s *PipelineService) RecoverActiveRuns(ctx context.Context, replayCtx context.Context) (recovered int, expired int, err error) {
	runs, err := s.pipelines.ListRunsByStatuses(ctx, []string{
		model.PipelineRunStatusPending,
		model.PipelineRunStatusRunning,
	})
	if err != nil {
		return 0, 0, err
	}
	for i := range runs {
		run := &runs[i]
		if run.Provider == model.PipelineProviderDAG {
			if s.dagEngine == nil {
				s.expireRun(ctx, run, "DAG 调度引擎未装配，无法恢复运行，请重新触发构建", "unconfigured", "重启后端服务后重新触发构建")
				expired++
				continue
			}
			runID, parseErr := uuid.Parse(run.ID)
			if parseErr != nil {
				logger.L.Warn("恢复 DAG 运行失败：非法 run id", zap.String("run", run.ID), zap.Error(parseErr))
				expired++
				continue
			}
			s.startReplayDAGRun(replayCtx, runID)
			recovered++
			logger.L.Info("恢复 DAG 运行（引擎重放）", zap.String("run", run.ID))
			continue
		}
		provider := s.providerFor(run.Provider)
		if provider == nil || !provider.Configured() || time.Now().After(run.CreatedAt.Add(time.Duration(s.pollTimeout.Load()))) {
			summary := "平台重启后超过跟踪时限仍未终态，已收敛为失败"
			category := "timeout"
			suggestion := triggerSuggestions["timeout"]
			if provider == nil || !provider.Configured() {
				category = "unconfigured"
				summary = "构建引擎未配置或已断开，无法继续跟踪构建"
				suggestion = "配置 Jenkins 连接后重新触发构建"
			}
			s.expireRun(ctx, run, summary, category, suggestion)
			expired++
			continue
		}
		s.startPolling(run.ID)
		recovered++
		logger.L.Info("恢复在途构建轮询", zap.String("run", run.ID), zap.String("provider", run.Provider), zap.String("locator", s.locatorFor(run.ID)))
	}
	return recovered, expired, nil
}

// startReplayDAGRun 拉起 DAG 引擎恢复重放 goroutine：ctx 由调用方给定（leader
// 任期派生，失主取消），计入 replayWg 供失主排空等待。与触发路径（WithoutCancel）
// 区分：仅 leader 恢复重放需要绑定 leader 生命周期。引擎对 ctx 取消的语义为
// 在跑节点转 aborted、run 经 FinishRun（WithoutCancel）收敛 aborted 终态，
// aborted 支持断点续跑重试，与用户主动取消同语义
func (s *PipelineService) startReplayDAGRun(ctx context.Context, runID uuid.UUID) {
	s.replayWg.Add(1)
	safego.Go("pipeline.dagReplay", func() {
		defer s.replayWg.Done()
		if err := s.dagEngine.Run(ctx, runID); err != nil {
			logger.L.Error("DAG 流水线恢复重放失败", zap.String("run", runID.String()), zap.Error(err))
		}
	})
}

// DrainReplays 优雅关停：等待在途 DAG 恢复重放 goroutine 退出（重放 ctx 随
// leader ctx 取消，引擎收敛 aborted 终态后归零；受 ctx 超时约束，超时放弃告警，
// 未完成部分由新 leader 恢复兜底）
func (s *PipelineService) DrainReplays(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		s.replayWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		logger.L.Warn("等待 DAG 恢复重放退出超时", zap.Error(ctx.Err()))
	}
}

// expireRun 恢复阶段将悬挂运行收敛为 failed（供引擎未配置/超时/DAG 引擎缺失场景复用）
func (s *PipelineService) expireRun(ctx context.Context, run *model.PipelineRun, summary string, categoryAndSuggestion ...string) {
	category := "timeout"
	suggestion := triggerSuggestions["timeout"]
	if len(categoryAndSuggestion) == 2 {
		category, suggestion = categoryAndSuggestion[0], categoryAndSuggestion[1]
	}
	detail := &model.FailureDetail{
		Stage:      "恢复在途构建",
		Category:   category,
		Summary:    summary,
		Suggestion: suggestion,
		Source:     model.SourcePlatform,
		OccurredAt: time.Now(),
	}
	finishCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if _, err := s.finishRun(finishCtx, run.ID, model.PipelineRunStatusFailed, nil, detail); err != nil {
		logger.L.Warn("收敛在途构建失败", zap.String("run", run.ID), zap.Error(err))
	}
	cancel()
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
