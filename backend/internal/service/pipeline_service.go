package service

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/poller"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/storage"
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
	// deployHosts 部署主机仓库（可选，main 装配）：保存 ssh_deploy 节点时校验 host_ids 与环境边界
	deployHosts *repository.DeployHostRepository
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
	// reportStore 持久化安全报告对象存储（S3_BUCKET_ARTIFACTS，供 CodeQL SARIF 报告归档与流式下载）
	reportStore *storage.Client
	// audits 审计仓储（可选装配）：紧急豁免 enforcing 安全门禁等高敏动作独立留痕
	audits *repository.AuditRepository
}

// SetAudits 装配审计日志仓储
func (s *PipelineService) SetAudits(r *repository.AuditRepository) { s.audits = r }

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

// SetDeployHosts 注入部署主机仓库（main 装配）
func (s *PipelineService) SetDeployHosts(r *repository.DeployHostRepository) {
	s.deployHosts = r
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
	NativeConfig   model.ParamMap
	AutoTrigger    bool
	AutoTriggerTag bool
	TagFilter      string
	WatchPaths     []string
	// Variables 流水线全局变量（${VAR} 插值基底，触发参数优先级更高）；
	// nil 表示本次提交不携带变量（保留存量，向后兼容旧客户端），非 nil 全量覆盖
	Variables *model.ParamMap
}

// branchNamePattern 分支名白名单：仅字母/数字/点/下划线/斜杠/连字符。
// Git 分支名可含任意字符（空格、引号、分号、$(...) 等），直通 Jenkins 参数时
// 若 Jenkinsfile 以 shell 拼接分支即形成命令注入（RCE）；平台侧白名单先拒绝，
// 不依赖 Jenkins 侧引用规范
var branchNamePattern = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// BranchParamKeys 流水线参数中的分支名键：值一律走白名单校验（GIT_REF 为源码引用、TAG 为构建 Tag 参数）
var BranchParamKeys = []string{"BRANCH", "GIT_BRANCH", "GIT_REF", "TAG"}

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
	if _, err := uuid.Parse(applicationID); err != nil {
		return nil, false, errx.NotFound("应用不存在")
	}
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
		if _, err := uuid.Parse(envID); err != nil {
			return nil, false, errx.Validation("环境 ID 无效")
		}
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
	tagFilter := strings.TrimSpace(in.TagFilter)
	if len(tagFilter) > 128 {
		return nil, false, errx.Validation("tag_filter 长度不能超过 128 个字符")
	}
	var watchPaths model.StringList
	if in.WatchPaths != nil {
		cleaned := make([]string, 0, len(in.WatchPaths))
		seenPaths := make(map[string]struct{}, len(in.WatchPaths))
		for _, wp := range in.WatchPaths {
			p := strings.TrimSpace(wp)
			if p == "" {
				continue
			}
			if _, dup := seenPaths[p]; dup {
				continue
			}
			seenPaths[p] = struct{}{}
			cleaned = append(cleaned, p)
		}
		watchPaths = model.StringSliceToList(cleaned)
	} else {
		watchPaths = model.StringSliceToList(nil)
	}
	pipeline := &model.Pipeline{
		ApplicationID:  app.ID,
		EnvironmentID:  envIDPtr,
		JenkinsJob:     job,
		JenkinsParams:  params,
		Provider:       provider,
		NativeConfig:   nativeConfig,
		AutoTrigger:    in.AutoTrigger,
		AutoTriggerTag: in.AutoTriggerTag,
		TagFilter:      tagFilter,
		WatchPaths:     watchPaths,
		Variables:      pipelineVariables,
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

// SetReportStore 注入持久化安全扫描报告对象存储客户端（S3_BUCKET_ARTIFACTS）
func (s *PipelineService) SetReportStore(store *storage.Client) {
	s.reportStore = store
}

// OpenRunNodeSarif 打开指定运行节点归档的 CodeQL SARIF 2.1.0 报告流及下载文件名
func (s *PipelineService) OpenRunNodeSarif(ctx context.Context, nodeRunID string) (io.ReadCloser, int64, string, error) {
	if s.reportStore == nil || !s.reportStore.Enabled() {
		return nil, 0, "", errx.ServiceUnavailable("平台未启用制品对象存储，无法下载 SARIF 报告")
	}
	node, err := s.GetRunNode(ctx, nodeRunID)
	if err != nil {
		return nil, 0, "", err
	}
	key, _ := node.Outputs["SARIF_ARTIFACT_KEY"].(string)
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, 0, "", errx.NotFound("该节点未产出可下载的 SARIF 扫描报告")
	}
	if err := storage.ValidateObjectKey(key); err != nil {
		return nil, 0, "", errx.Validation("SARIF 报告对象引用非法")
	}
	reader, size, err := s.reportStore.GetObject(ctx, key)
	if err != nil {
		return nil, 0, "", errx.NotFound("SARIF 报告不存在或已被清理")
	}
	safeNode := regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(node.NodeName, "-")
	if safeNode == "" {
		safeNode = "codeql"
	}
	filename := safeNode + "-" + node.ID[:8] + ".sarif"
	return reader, size, filename, nil
}
