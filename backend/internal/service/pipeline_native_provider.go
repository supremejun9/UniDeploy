package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/redact"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

const (
	defaultQuotaWaitTimeout  = 4 * time.Minute
	defaultQuotaPollInterval = 5 * time.Second
	quotaQueueLogMessage     = "构建池配额已满，排队等待空闲槽位..."
)

// NativeProviderConfig Native 引擎的可调参数（config.Build 映射，保持 service 与 config 解耦）
type NativeProviderConfig struct {
	BuildkitImage string
	GitCloneImage string
	// BuildkitdToml buildkitd 守护进程配置整段注入（registry http/mirror），空则默认
	BuildkitdToml  string
	TimeoutMinutes int
	// ResourceProfile 默认构建资源档位（small / medium / large，空默认 medium）
	ResourceProfile string
	// CacheEnabled 默认是否启用远端层缓存（nil 保持默认 true 以兼容零值构造）
	CacheEnabled *bool
	// BuildkitMode / BuildkitDaemonAddr 平台级默认 BuildKit 执行模式与常驻守护池地址
	BuildkitMode       string
	BuildkitDaemonAddr string
}

// NativeProvider 内建构建引擎适配器：在平台所在集群的 unideploy-builds
// 命名空间创建 K8s Job（init 拉代码 + BuildKit 构建推送），实现 PipelineProvider。
// 约定：job 参数即 run.ExternalRef（K8s Job 名）；MVP 仅支持已接入 GitLab 的
// 源码仓（host 匹配平台 GitLab 接入配置注入克隆凭证），其余仓库触发前拒绝
type NativeProvider struct {
	client *native.Client
	// resolver 按环境解析构建集群（不同环境不同集群）；nil 时全部走默认集群客户端
	resolver *native.Resolver
	apps     *repository.ApplicationRepository
	creds    *repository.RegistryCredentialRepository
	// gitlabRepos GitLab 接入配置：按仓库 host 匹配注入克隆 Token
	gitlabRepos *repository.GitLabRepoRepository
	// buildCreds Native 构建凭证库：流水线 build_credential_ids 的解析来源
	// （nil 时绑定凭证的流水线触发前拒绝，其余流水线不受影响）
	buildCreds *repository.BuildCredentialRepository
	// buildTemplates 平台托管 Dockerfile 模板库：template 模式构建期渲染来源
	// （nil 时 template 应用触发前拒绝，repo/inline 应用不受影响）
	buildTemplates *repository.BuildTemplateRepository
	// buildConfigs 按环境构建配置仓储（可选装配）：镜像仓库/Dockerfile 按 (应用×环境) 解析，
	// 无行回退应用级初始值；nil 时全部走应用级字段
	buildConfigs              *repository.ApplicationBuildConfigRepository
	envs                      *repository.EnvironmentRepository
	buildkitImage             string
	gitCloneImage             string
	buildkitdToml             string
	resourceProfile           string
	cacheEnabled              bool
	defaultBuildkitMode       string
	defaultBuildkitDaemonAddr string
	quotaWaitTimeout          time.Duration
	quotaPollInterval         time.Duration
	// timeoutMinutes 构建 Job 超时（分钟）：平台设置可运行期热更新，
	// 仅影响热更新之后触发的新构建 Job
	timeoutMinutes atomic.Int32

	// schedMu/schedLines 调度进展行的 job 维度记忆：进展行只追加不替换
	// （日志读取按字节偏移增量，替换前缀会导致偏移错位切割 UTF-8 字符）。
	// 进程内存态，重启丢失仅损失少量进展行；终态时随钩子清理
	schedMu    sync.Mutex
	schedLines map[string][]string
}

// 编译期接口满足性检查
var _ PipelineProvider = (*NativeProvider)(nil)

func NewNativeProvider(
	client *native.Client,
	apps *repository.ApplicationRepository,
	creds *repository.RegistryCredentialRepository,
	gitlabRepos *repository.GitLabRepoRepository,
	cfg NativeProviderConfig,
) *NativeProvider {
	cacheEnabled := true
	if cfg.CacheEnabled != nil {
		cacheEnabled = *cfg.CacheEnabled
	}
	profile := strings.ToLower(strings.TrimSpace(cfg.ResourceProfile))
	if profile == "" {
		profile = native.BuildProfileMedium
	}
	p := &NativeProvider{
		client:                    client,
		apps:                      apps,
		creds:                     creds,
		gitlabRepos:               gitlabRepos,
		buildkitImage:             cfg.BuildkitImage,
		gitCloneImage:             cfg.GitCloneImage,
		buildkitdToml:             cfg.BuildkitdToml,
		resourceProfile:           profile,
		cacheEnabled:              cacheEnabled,
		defaultBuildkitMode:       strings.ToLower(strings.TrimSpace(cfg.BuildkitMode)),
		defaultBuildkitDaemonAddr: strings.TrimSpace(cfg.BuildkitDaemonAddr),
		quotaWaitTimeout:          defaultQuotaWaitTimeout,
		quotaPollInterval:         defaultQuotaPollInterval,
		schedLines:                make(map[string][]string),
	}
	p.timeoutMinutes.Store(int32(cfg.TimeoutMinutes))
	return p
}

// SetQuotaBackoff 覆盖构建池 ResourceQuota 满额排队窗口与重试间隔（供单测快速验证）。
func (p *NativeProvider) SetQuotaBackoff(waitTimeout, pollInterval time.Duration) {
	if waitTimeout >= 0 {
		p.quotaWaitTimeout = waitTimeout
	}
	if pollInterval > 0 {
		p.quotaPollInterval = pollInterval
	}
}

// UpdateTimeoutMinutes 运行期热更新构建超时（平台设置保存路径）：仅影响
// 之后触发的新构建 Job；0 表示不设置 Job 级超时
func (p *NativeProvider) UpdateTimeoutMinutes(minutes int) {
	p.timeoutMinutes.Store(int32(minutes))
}

// SetBuildCredentials 注入构建凭证库（main 装配；setter 保持既有构造签名兼容）
func (p *NativeProvider) SetBuildCredentials(r *repository.BuildCredentialRepository) {
	p.buildCreds = r
}

// SetBuildTemplates 注入构建模板库（main 装配；template 模式构建期渲染用）
func (p *NativeProvider) SetBuildTemplates(r *repository.BuildTemplateRepository) {
	p.buildTemplates = r
}

// SetBuildConfigRepo 注入按环境构建配置仓储（main 装配）。
// 未注入时保持历史行为：镜像仓库/Dockerfile 全走应用级字段
func (p *NativeProvider) SetBuildConfigRepo(r *repository.ApplicationBuildConfigRepository) {
	p.buildConfigs = r
}

// SetEnvironmentRepo 注入环境仓储，用于镜像凭证/项目为空时回退环境默认镜像仓库配置。
func (p *NativeProvider) SetEnvironmentRepo(r *repository.EnvironmentRepository) {
	p.envs = r
}

func (p *NativeProvider) findEnv(ctx context.Context, envID string) *model.Environment {
	envID = strings.TrimSpace(envID)
	if envID == "" {
		return nil
	}
	if p.envs != nil {
		if env, err := p.envs.FindByID(ctx, envID); err == nil {
			return env
		}
		return nil
	}
	if p.apps != nil && p.apps.DB() != nil {
		var env model.Environment
		if err := p.apps.DB().WithContext(ctx).First(&env, "id = ?", envID).Error; err == nil {
			return &env
		}
	}
	return nil
}

// SetClusterResolver 注入按环境解析构建集群的解析器（main 装配）。
// 未注入时保持历史行为：所有构建资源都走默认集群客户端
func (p *NativeProvider) SetClusterResolver(r *native.Resolver) {
	p.resolver = r
}

func (p *NativeProvider) ProviderName() string { return model.PipelineProviderNative }

// Configured 引擎是否可用：默认集群凭证就绪，或已启用按环境解析
// （环境集群凭证在触发时报可行动错误，不在这里预检）
func (p *NativeProvider) Configured() bool {
	if _, err := p.client.Clientset(); err == nil {
		return true
	}
	return p.resolver != nil
}

// clusterClient 按环境 ID 取构建集群客户端；未注入解析器时恒默认集群
func (p *NativeProvider) clusterClient(ctx context.Context, envID string) (*native.Client, error) {
	if p.resolver == nil {
		return p.client, nil
	}
	return p.resolver.ClientForEnvID(ctx, envID)
}

// resolveRef 按资源引用（ExternalRef）取集群客户端与纯 Job 名；
// 历史纯 Job 名引用落默认集群（其资源当年也确实建在默认集群）
func (p *NativeProvider) resolveRef(ctx context.Context, locator string) (*native.Client, string, error) {
	if p.resolver == nil {
		return p.client, locator, nil
	}
	return p.resolver.Client(ctx, locator)
}

// BuildEnvID 流水线的构建集群环境绑定：优先取流水线自身绑定的 environment_id（方案 A），
// 未绑定时回退应用 GitOps/接管绑定环境（缺省空串=默认集群）。
// 供 DAG 执行器与 provider 共用同一推导，保证 Job 创建、取消、日志走同一集群
func (p *NativeProvider) BuildEnvID(ctx context.Context, pipeline *model.Pipeline) (string, error) {
	if envID := pipeline.EnvID(); envID != "" {
		return envID, nil
	}
	app, err := p.apps.FindByID(ctx, pipeline.ApplicationID)
	if err != nil {
		return "", errx.NotFound("应用不存在")
	}
	return p.resolveAppBuildEnvID(ctx, app), nil
}

func (p *NativeProvider) resolveAppBuildEnvID(ctx context.Context, app *model.Application) string {
	if id := appBuildEnvID(app); id != "" {
		return id
	}
	if p.apps != nil && p.apps.DB() != nil && app != nil {
		var row model.ApplicationGitOpsBinding
		if berr := p.apps.DB().WithContext(ctx).
			Where("application_id = ? AND environment_id IS NOT NULL", app.ID).
			Order("created_at ASC").
			First(&row).Error; berr == nil {
			return strings.TrimSpace(row.EnvironmentID)
		}
	}
	return ""
}

// appBuildEnvID 从应用绑定读取构建集群环境 ID：普通应用取 GitOps 绑定，
// 接管应用取 Takeover 绑定；两者皆无（存量未选环境）返回空串走默认集群
func appBuildEnvID(app *model.Application) string {
	if app.GitOps != nil && strings.TrimSpace(app.GitOps.EnvironmentID) != "" {
		return strings.TrimSpace(app.GitOps.EnvironmentID)
	}
	if app.Takeover != nil {
		return strings.TrimSpace(app.Takeover.EnvironmentID)
	}
	return ""
}

// TriggerBuild 创建构建凭证 Secret×2~3 与构建 Job，返回 Job 名作为外部引用。
// 失败路径回收已建资源，避免留下带凭证的孤儿 Secret。
// sourceArchiveURL 非空走 upstream 模式：不建 Git 凭证 Secret，
// init 容器改为下载上游工作区压缩包（见 native.BuildInput.SourceArchiveURL）
func (p *NativeProvider) TriggerBuild(ctx context.Context, pipeline *model.Pipeline, runID string, params map[string]string, sourceArchiveURL string) (*TriggerResult, error) {
	input, err := p.buildInput(ctx, pipeline, runID, params, sourceArchiveURL)
	if err != nil {
		return nil, err
	}
	return p.submitBuild(ctx, input, nil)
}

func (p *NativeProvider) TriggerDAGBuild(ctx context.Context, pipeline *model.Pipeline, nodeRunID string, params map[string]string, sourceArchiveURL string, reserve func(string) (string, error)) (*TriggerResult, error) {
	return p.TriggerDAGBuildWithLog(ctx, pipeline, nodeRunID, params, sourceArchiveURL, reserve, nil)
}

func (p *NativeProvider) TriggerDAGBuildWithLog(ctx context.Context, pipeline *model.Pipeline, nodeRunID string, params map[string]string, sourceArchiveURL string, reserve func(string) (string, error), onLog func(string)) (*TriggerResult, error) {
	input, err := p.buildInput(ctx, pipeline, nodeRunID, params, sourceArchiveURL)
	if err != nil {
		return nil, err
	}
	input.spec.ImageRef, err = reserve(input.spec.ImageRef)
	if err != nil {
		return nil, fmt.Errorf("预留构建镜像引用失败: %w", err)
	}
	return p.submitBuild(ctx, input, onLog)
}

func isQuotaExceededError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "exceeded quota") {
		return true
	}
	if k8serrors.IsForbidden(err) && (strings.Contains(msg, "quota") || strings.Contains(msg, "resourcequota")) {
		return true
	}
	return false
}

func (p *NativeProvider) createJobWithQuotaBackoff(ctx context.Context, client *native.Client, job *batchv1.Job, onLog func(string)) error {
	err := client.CreateJob(ctx, job)
	if err == nil || !isQuotaExceededError(err) {
		return err
	}
	waitWindow := p.quotaWaitTimeout
	if waitWindow <= 0 {
		return err
	}
	pollEvery := p.quotaPollInterval
	if pollEvery <= 0 {
		pollEvery = defaultQuotaPollInterval
	}

	p.appendScheduleLine(job.Name, "[构建调度] "+quotaQueueLogMessage+"\n")
	if onLog != nil {
		onLog(quotaQueueLogMessage)
	}
	logger.L.Warn("构建池配额已满，进入排队退避重试",
		zap.String("job", job.Name),
		zap.Duration("queue_window", waitWindow),
		zap.Error(err),
	)

	deadline := time.Now().Add(waitWindow)
	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()
	lastErr := err
	for {
		if time.Now().After(deadline) {
			p.forgetScheduleProgress(job.Name)
			return fmt.Errorf("等待构建池空闲槽位超时（%s）: %w", waitWindow, lastErr)
		}
		select {
		case <-ctx.Done():
			p.forgetScheduleProgress(job.Name)
			return ctx.Err()
		case <-ticker.C:
			createErr := client.CreateJob(ctx, job)
			if createErr == nil {
				return nil
			}
			lastErr = createErr
			if !isQuotaExceededError(createErr) {
				p.forgetScheduleProgress(job.Name)
				return createErr
			}
			if time.Now().After(deadline) {
				p.forgetScheduleProgress(job.Name)
				return fmt.Errorf("等待构建池空闲槽位超时（%s）: %w", waitWindow, lastErr)
			}
		}
	}
}

func (p *NativeProvider) submitBuild(ctx context.Context, input *nativeBuild, onLog func(string)) (*TriggerResult, error) {
	client, err := p.clusterClient(ctx, input.envID)
	if err != nil {
		return nil, errx.ServiceUnavailable("构建集群凭证未就绪: " + err.Error())
	}
	if input.gitSecret != nil {
		if err := client.CreateSecret(ctx, input.gitSecret); err != nil {
			return nil, errx.ServiceUnavailable("创建 Git 凭证 Secret 失败: " + err.Error())
		}
	}
	if err := client.CreateSecret(ctx, input.registrySecret); err != nil {
		p.cleanupSecrets(client, input.runID)
		return nil, errx.ServiceUnavailable("创建镜像仓库凭证 Secret 失败: " + err.Error())
	}
	if input.dependencySecret != nil {
		if err := client.CreateSecret(ctx, input.dependencySecret); err != nil {
			p.cleanupSecrets(client, input.runID)
			return nil, errx.ServiceUnavailable("创建依赖库凭证 Secret 失败: " + err.Error())
		}
	}
	job, err := native.BuildJobSpec(input.spec)
	if err != nil {
		p.cleanupSecrets(client, input.runID)
		return nil, errx.ServiceUnavailable("渲染构建 Job 失败: " + err.Error())
	}
	if err := p.createJobWithQuotaBackoff(ctx, client, job, onLog); err != nil {
		p.cleanupSecrets(client, input.runID)
		return nil, errx.ServiceUnavailable("创建构建 Job 失败: " + err.Error())
	}
	// Secret 级联回收（Job TTL/删除时由 K8s GC 清理）：尽力而为，失败不阻断构建，
	// 显式清理（终态/取消）仍是主路径
	if err := client.AttachJobOwner(ctx, job.Name, input.spec.GitSecretName, input.spec.RegistrySecretName, input.spec.DependencySecretName); err != nil {
		logger.L.Warn("设置构建凭证 Secret 级联回收失败", zap.String("job", job.Name), zap.Error(err))
	}
	return &TriggerResult{ExternalRef: native.Locator(input.envID, job.Name), ImageRef: input.spec.ImageRef, DockerfileSnapshot: input.dockerfileSnapshot}, nil
}

// nativeBuild 汇集一次构建的全部渲染输入
type nativeBuild struct {
	runID string
	// envID 构建集群环境绑定（空串=默认集群）；进 ExternalRef 前缀供取消/状态/日志回源
	envID string
	spec  native.BuildInput
	// gitSecret/registrySecret 必建：克隆与推送凭证
	gitSecret      *corev1.Secret
	registrySecret *corev1.Secret
	// dependencySecret 可选：私有依赖库凭证（未绑定构建凭证时为 nil，向后兼容）
	dependencySecret *corev1.Secret
	// dockerfileSnapshot 平台托管 Dockerfile 快照 JSON（repo 模式为空）
	dockerfileSnapshot string
}

// dockerfileBuildSnapshot 平台托管 Dockerfile 的构建留痕：模板 ID+版本锁定
// 「这次构建用的哪版模板」，参数与内容 hash 供审计复现
type dockerfileBuildSnapshot struct {
	Source          string            `json:"source"`
	TemplateID      string            `json:"template_id,omitempty"`
	TemplateName    string            `json:"template_name,omitempty"`
	TemplateVersion int               `json:"template_version,omitempty"`
	Params          map[string]string `json:"params,omitempty"`
	ContentSHA256   string            `json:"content_sha256"`
}

func dockerfileSnapshotJSON(s dockerfileBuildSnapshot) string {
	b, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(b)
}

func contentSHA256(content string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
}

// buildInput 从应用、凭证与参数推导构建输入；任何缺失前置拒绝（不产生半成品资源）。
// sourceArchiveURL 非空（upstream 模式）时跳过 Git 仓库解析与凭证——
// 源码来自上游节点产物，仅镜像仓库凭证与构建参数仍按原链路推导
func (p *NativeProvider) buildInput(ctx context.Context, pipeline *model.Pipeline, runID string, params map[string]string, sourceArchiveURL string) (*nativeBuild, error) {
	app, err := p.apps.FindByID(ctx, pipeline.ApplicationID)
	if err != nil {
		return nil, errx.NotFound("应用不存在")
	}
	// 构建配置按环境解析：流水线所属环境优先，其次应用主绑定环境，无独立配置行回退应用级初始值
	envID := pipeline.EnvID()
	if envID == "" {
		envID = p.resolveAppBuildEnvID(ctx, app)
	}
	buildCfg := appLevelBuildConfig(app)
	if p.buildConfigs != nil && envID != "" {
		row, cerr := p.buildConfigs.Find(ctx, app.ID, envID)
		if cerr != nil {
			return nil, cerr
		}
		if row != nil {
			copied := *row
			buildCfg = &copied
		}
	}
	if envID != "" && (strings.TrimSpace(buildCfg.RegistryCredentialID) == "" || strings.TrimSpace(buildCfg.RegistryProject) == "") {
		if env := p.findEnv(ctx, envID); env != nil {
			if strings.TrimSpace(buildCfg.RegistryCredentialID) == "" && strings.TrimSpace(env.DefaultRegistryCredentialID) != "" {
				buildCfg.RegistryCredentialID = strings.TrimSpace(env.DefaultRegistryCredentialID)
			}
			if strings.TrimSpace(buildCfg.RegistryProject) == "" && strings.TrimSpace(env.DefaultRegistryProject) != "" {
				buildCfg.RegistryProject = strings.TrimSpace(env.DefaultRegistryProject)
			}
		}
	}
	var gitURL string
	var gitSecretSpec *corev1.Secret
	if sourceArchiveURL == "" {
		if strings.TrimSpace(app.GitRepo) == "" {
			return nil, errx.Validation("应用未配置源码 Git 仓库地址，无法执行 Native 构建")
		}
		// MVP 边界：仅支持已接入 GitLab 的仓库（按 host 匹配平台 GitLab 接入配置）
		gitToken, err := p.resolveGitToken(ctx, app.GitRepo)
		if err != nil {
			return nil, err
		}
		gitURL, err = rewriteGitURL(app.GitRepo, gitToken)
		if err != nil {
			return nil, errx.Validation("Git 仓库地址无法解析: " + err.Error())
		}
	}
	if buildCfg.RegistryCredentialID == "" {
		return nil, errx.Validation("应用未配置镜像仓库凭证，无法执行 Native 构建")
	}
	cred, err := p.creds.FindByID(ctx, buildCfg.RegistryCredentialID)
	if err != nil {
		return nil, errx.Validation("镜像仓库凭证不存在或已删除")
	}
	if strings.TrimSpace(buildCfg.RegistryURL) == "" && strings.TrimSpace(cred.RegistryURL) != "" {
		buildCfg.RegistryURL = strings.TrimSpace(cred.RegistryURL)
	}
	if strings.TrimSpace(buildCfg.RegistryType) == "" && strings.TrimSpace(cred.Type) != "" {
		buildCfg.RegistryType = strings.TrimSpace(cred.Type)
	}
	registryHost := registryURLHost(buildCfg.RegistryURL)
	if registryHost == "" {
		return nil, errx.Validation("应用未配置镜像仓库地址（registry_url），无法推送构建产物")
	}
	// 项目名：registry_project 显式配置优先；为空时从 registry_url 路径段推导
	// （如 https://host/dist → dist），避免根命名空间引用被 Harbor 拒绝
	project := strings.TrimSpace(buildCfg.RegistryProject)
	if project == "" {
		project = registryURLProject(buildCfg.RegistryURL)
	}
	tag := strings.TrimSpace(params["TAG"])
	if tag == "" {
		tag = "latest"
	}
	gitRef := strings.TrimSpace(params["GIT_REF"])
	if gitRef == "" {
		gitRef = strings.TrimSpace(params["TAG"])
	}
	if gitRef == "" {
		gitRef = strings.TrimSpace(params["BRANCH"])
	}
	// Dockerfile 来源三选一：repo 走仓库内路径（流水线级覆盖优先）；
	// template/inline 由平台托管内容经 BuildInput.DockerfileInline 注入
	dockerfilePath := pipeline.NativeConfig["dockerfile_path"]
	if strings.TrimSpace(dockerfilePath) == "" {
		dockerfilePath = buildCfg.DockerfilePath
	}
	var dockerfileInline string
	var templateArgs map[string]string
	var snapshotJSON string
	switch buildCfg.DockerfileSource {
	case model.DockerfileSourceTemplate:
		if p.buildTemplates == nil {
			return nil, errx.Validation("应用使用平台构建模板，但模板库未装配")
		}
		tmpl, err := resolveBuildTemplate(ctx, p.buildTemplates, buildCfg.BuildTemplateID, buildCfg.BuildTemplateVersion)
		if err != nil {
			if errors.Is(err, model.ErrBuildTemplateVersionNotFound) {
				return nil, errx.Validation("应用绑定的构建模板版本不存在，请在应用配置中重新选择版本")
			}
			if errors.Is(err, model.ErrBuildTemplateNotFound) {
				return nil, errx.Validation("应用绑定的构建模板不存在或已删除，请在应用配置中重新选择")
			}
			return nil, err
		}
		args, err := ResolveTemplateParams(tmpl, buildCfg.BuildTemplateParams)
		if err != nil {
			return nil, errx.Validation("模板参数校验失败: " + err.Error())
		}
		dockerfileInline = tmpl.Content
		templateArgs = args
		dockerfilePath = ""
		snapshotJSON = dockerfileSnapshotJSON(dockerfileBuildSnapshot{
			Source:          model.DockerfileSourceTemplate,
			TemplateID:      tmpl.ID,
			TemplateName:    tmpl.Name,
			TemplateVersion: tmpl.Version,
			Params:          args,
			ContentSHA256:   contentSHA256(tmpl.Content),
		})
	case model.DockerfileSourceInline:
		if strings.TrimSpace(buildCfg.DockerfileInline) == "" {
			return nil, errx.Validation("应用配置了自定义 Dockerfile 但内容为空")
		}
		dockerfileInline = buildCfg.DockerfileInline
		dockerfilePath = ""
		args, err := ResolveInlineParams(buildCfg.DockerfileInline, buildCfg.InlineParams)
		if err != nil {
			return nil, errx.Validation("自定义 Dockerfile 参数校验失败: " + err.Error())
		}
		templateArgs = args
		snapshotJSON = dockerfileSnapshotJSON(dockerfileBuildSnapshot{
			Source:        model.DockerfileSourceInline,
			ContentSHA256: contentSHA256(buildCfg.DockerfileInline),
			Params:        args,
		})
	}
	jobName := native.DeriveJobName(runID, time.Now())
	timeoutSeconds := int64(0)
	if m := p.timeoutMinutes.Load(); m > 0 {
		timeoutSeconds = int64(m) * 60
	}
	// 私有依赖库凭证：流水线绑定 build_credential_ids 时按类型渲染 Secret 与挂载清单
	depSecretName, depMounts, depData, err := p.resolveDependencyCredentials(ctx, pipeline, jobName)
	if err != nil {
		return nil, err
	}
	var depSecret *corev1.Secret
	if depSecretName != "" {
		depSecret = dependencySecret(depSecretName, pipeline, runID, depData)
	}
	var buildkitMode, buildkitDaemonAddr string
	if p.resolver != nil {
		buildkitMode, buildkitDaemonAddr = p.resolver.ResolveBuildkitOptions(ctx, envID)
	}
	if (buildkitMode == "" || strings.EqualFold(buildkitMode, native.BuildkitModeJob)) && buildkitDaemonAddr == "" {
		if p.defaultBuildkitMode != "" {
			buildkitMode = p.defaultBuildkitMode
		}
		if p.defaultBuildkitDaemonAddr != "" {
			buildkitDaemonAddr = p.defaultBuildkitDaemonAddr
		}
	} else if strings.EqualFold(buildkitMode, native.BuildkitModeDaemon) && buildkitDaemonAddr == "" && p.defaultBuildkitDaemonAddr != "" {
		buildkitDaemonAddr = p.defaultBuildkitDaemonAddr
	}

	resourceProfile := p.resourceProfile
	if rawProfile := strings.ToLower(strings.TrimSpace(pipeline.NativeConfig["resource_profile"])); rawProfile != "" {
		resourceProfile = rawProfile
	}
	if _, err := native.ResolveBuildResources(resourceProfile); err != nil {
		return nil, errx.Validation(err.Error())
	}

	disableCache := !p.cacheEnabled
	if rawDisable, ok := pipeline.NativeConfig["disable_cache"]; ok && strings.TrimSpace(rawDisable) != "" {
		parsedDisable, perr := strconv.ParseBool(strings.TrimSpace(rawDisable))
		if perr != nil {
			return nil, errx.Validation("disable_cache 配置非法（须为 true 或 false）: " + rawDisable)
		}
		disableCache = parsedDisable
	}

	nodeSelector, err := parseNodeSelectorParam(pipeline.NativeConfig["node_selector"])
	if err != nil {
		return nil, err
	}

	spec := native.BuildInput{
		JobName:              jobName,
		RunID:                runID,
		PipelineID:           pipeline.ID,
		GitSecretName:        "",
		SourceArchiveURL:     sourceArchiveURL,
		GitRef:               gitRef,
		GitCloneImage:        p.gitCloneImage,
		RegistrySecretName:   native.SecretName(jobName, "reg"),
		BuildkitImage:        p.buildkitImage,
		BuildkitdToml:        p.buildkitdToml,
		BuildkitMode:         buildkitMode,
		BuildkitDaemonAddr:   buildkitDaemonAddr,
		ImageRef:             imageReference(registryHost, project, app, sanitizeImageTag(tag)),
		RegistryType:         strings.TrimSpace(buildCfg.RegistryType),
		DisableCache:         disableCache,
		ResourceProfile:      resourceProfile,
		NodeSelector:         nodeSelector,
		DockerfilePath:       dockerfilePath,
		DockerfileInline:     dockerfileInline,
		BuildArgs:            templateArgs,
		ContextDir:           pipeline.NativeConfig["context_dir"],
		BaseImage:            strings.TrimSpace(pipeline.NativeConfig["base_image"]),
		RuntimeBaseImage:     strings.TrimSpace(pipeline.NativeConfig["runtime_base_image"]),
		DependencySecretName: depSecretName,
		DependencyMounts:     depMounts,
		TimeoutSeconds:       timeoutSeconds,
	}
	if sourceArchiveURL == "" {
		spec.GitSecretName = native.SecretName(jobName, "git")
		gitSecretSpec = gitSecret(spec.GitSecretName, pipeline, runID, gitURL)
	}
	// SWR docker 登录凭证按官方规则从 AK/SK 派生（裸 AK/SK 推送认证 401）
	regUser, regPass := cred.Username, cred.Secret
	if cred.Type == model.CredentialTypeHuaweiCloudSWR {
		regUser, regPass = registry.SWRDockerLoginCredential(cred.Region, cred.Username, cred.Secret)
	}
	return &nativeBuild{
		runID:              runID,
		envID:              envID,
		spec:               spec,
		gitSecret:          gitSecretSpec,
		registrySecret:     registrySecret(spec.RegistrySecretName, pipeline, runID, registryHost, regUser, regPass),
		dependencySecret:   depSecret,
		dockerfileSnapshot: snapshotJSON,
	}, nil
}

// resolveDependencyCredentials 解析流水线绑定的构建凭证：查库（缺失/已删即拒绝）、
// 同类型唯一、按类型生成 Secret Data 与挂载清单。未绑定返回零值（向后兼容）。
// 凭证明文只进 Secret Data，不落日志
func (p *NativeProvider) resolveDependencyCredentials(ctx context.Context, pipeline *model.Pipeline, jobName string) (string, []native.DependencyMount, map[string][]byte, error) {
	raw := strings.TrimSpace(pipeline.NativeConfig["build_credential_ids"])
	if raw == "" {
		return "", nil, nil, nil
	}
	if p.buildCreds == nil {
		return "", nil, nil, errx.Validation("流水线绑定了构建凭证，但平台构建凭证库不可用")
	}
	ids := splitIDs(raw)
	creds, err := p.buildCreds.FindByIDs(ctx, ids)
	if err != nil {
		return "", nil, nil, errx.ServiceUnavailable("读取构建凭证失败，请稍后重试")
	}
	if len(creds) != len(ids) {
		missing := missingIDs(ids, creds)
		return "", nil, nil, errx.Validation("绑定的构建凭证不存在或已被删除: " + strings.Join(missing, ", "))
	}
	data, mounts, err := dependencySpecs(creds)
	if err != nil {
		return "", nil, nil, err
	}
	return native.SecretName(jobName, "deps"), mounts, data, nil
}

// splitIDs 逗号分隔的凭证 ID 串 → 去空去重的有序列表
func splitIDs(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		id := strings.TrimSpace(part)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// missingIDs 请求清单中未被查出的凭证 ID（错误信息指名道姓，便于配置排障）
func missingIDs(ids []string, creds []model.BuildCredential) []string {
	found := make(map[string]struct{}, len(creds))
	for _, c := range creds {
		found[c.ID] = struct{}{}
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := found[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

// resolveGitToken 按仓库 host 匹配平台 Git 克隆令牌（S2 凭证中心收敛）：
// 1. 优先命中构建凭证库（系统设置 → 构建凭证，type=git_token, host=仓库 host）；
// 2. 未命中时平滑回退存量 GitLab 仓库（purpose=clone），兼容存量 UAT/生产配置零中断；
// 3. 均未配置则拒绝（模板仓 Token 不参与源码克隆）
func (p *NativeProvider) resolveGitToken(ctx context.Context, gitRepo string) (string, error) {
	if p.buildCreds == nil && p.gitlabRepos == nil {
		return "", errx.Validation("平台未配置 Git 凭证接入，构建暂不支持该仓库")
	}
	host := gitRepoHost(gitRepo)
	if p.buildCreds != nil && host != "" {
		cred, err := p.buildCreds.FindGitTokenByHost(ctx, host)
		if err != nil {
			return "", errx.ServiceUnavailable("读取构建凭证失败，请稍后重试")
		}
		if cred != nil && strings.TrimSpace(cred.Secret) != "" {
			return cred.Secret, nil
		}
	}
	if p.gitlabRepos != nil {
		repos, err := p.gitlabRepos.List(ctx, model.GitLabRepoPurposeClone)
		if err != nil {
			return "", errx.ServiceUnavailable("读取代码克隆凭证失败，请稍后重试")
		}
		for i := range repos {
			if repos[i].Token == "" {
				continue
			}
			if gitRepoHost(repos[i].URL) == host {
				return repos[i].Token, nil
			}
		}
	}
	return "", errx.Validation("未找到该仓库所在 Git 实例的访问令牌（请在「系统设置 → 构建凭证」新增 Git Token 并填写对应 Host，也兼容存量 GitLab 代码克隆凭证），构建暂不支持该仓库")
}

// rewriteGitURL 将仓库地址改写为带克隆凭证的 HTTP/HTTPS URL（凭证只进 Secret 不进日志）；
// 显式配置为 http:// 的内网 GitLab 保留 http 协议，其余形态默认升级为 https。
func rewriteGitURL(raw, token string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("仓库地址为空")
	}
	if strings.HasPrefix(raw, "git@") {
		// scp 风格 git@host:path → https://host/path
		raw = "https://" + strings.Replace(strings.TrimPrefix(raw, "git@"), ":", "/", 1)
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("缺少主机名: %s", raw)
	}
	if !strings.EqualFold(parsed.Scheme, "http") {
		parsed.Scheme = "https"
	} else {
		parsed.Scheme = "http"
	}
	parsed.User = url.UserPassword("oauth2", token)
	return parsed.String(), nil
}

// registryURLHost 提取镜像仓库地址的 host（去 scheme 与路径）
func registryURLHost(registryURL string) string {
	s := strings.TrimSpace(registryURL)
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// registryURLProject registry_url 的路径段推导 Harbor 项目名
// （https://host/dist → dist）；无路径段返回空串
func registryURLProject(registryURL string) string {
	s := strings.TrimSpace(registryURL)
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[i+1:]
	} else {
		return ""
	}
	s = strings.Trim(s, "/")
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// imageReference 拼接完整镜像引用：host/project/app:tag（project 可为空）。
// sanitizeImageTag 清洗镜像 tag 为合法字符集（[a-zA-Z0-9_.-]，非法字符折叠 '-'），
// 空/清洗后为空回退 latest；触发参数 TAG 直接成为产物 tag，必须经此过滤
func sanitizeImageTag(tag string) string {
	tag = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		default:
			return '-'
		}
	}, strings.TrimSpace(tag))
	tag = strings.Trim(tag, "-.")
	if tag == "" {
		return "latest"
	}
	return tag
}

// project 传入为空时回退应用显式配置的 registry_project。
// 应用名清洗为合法镜像段（小写 + [a-z0-9._-]），非法字符折叠为 '-'；
// tag 须先经 sanitizeImageTag 清洗（触发参数 TAG 直接成为产物 tag）
func imageReference(registryHost, project string, app *model.Application, tag string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return '-'
		}
	}, app.Name)
	name = strings.Trim(name, "-")
	if name == "" {
		name = "app"
	}
	if project != "" {
		return fmt.Sprintf("%s/%s/%s:%s", registryHost, project, name, tag)
	}
	return fmt.Sprintf("%s/%s:%s", registryHost, name, tag)
}

// gitSecret 克隆凭证 Secret：GIT_URL 已含 token 重写，经 envFrom 注入 init 容器
func gitSecret(name string, pipeline *model.Pipeline, runID, gitURL string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: native.BuildResourceLabels(pipeline.ID, runID),
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"GIT_URL": []byte(gitURL), // client-go 序列化时自动 base64
		},
	}
}

// registrySecret Harbor 凭证 Secret（dockerconfigjson），挂载给 buildkitd 推送认证
func registrySecret(name string, pipeline *model.Pipeline, runID, registryHost, username, password string) *corev1.Secret {
	auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	config, err := json.Marshal(map[string]any{
		"auths": map[string]any{
			registryHost: map[string]any{
				"username": username,
				"password": password,
				"auth":     auth,
			},
		},
	})
	if err != nil {
		// map 序列化不可失败；防御性兜底为空 auths，推送时明确报认证错误而非崩溃
		config = []byte(`{"auths":{}}`)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: native.BuildResourceLabels(pipeline.ID, runID),
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{
			".dockerconfigjson": config, // client-go 序列化时自动 base64
		},
	}
}

// dependencyMountFor 构建凭证类型 → (Secret key, 容器内挂载路径)。
// 路径位于 /home/user/ 下：特权模式镜像内置用户仍为 uid 1000，
// Maven/NPM/Git 按该 home 读取配置
func dependencyMountFor(credType string) (string, string, bool) {
	switch credType {
	case model.BuildCredentialTypeMavenSettings:
		return "settings.xml", "/home/user/.m2/settings.xml", true
	case model.BuildCredentialTypeNpmrc:
		return ".npmrc", "/home/user/.npmrc", true
	case model.BuildCredentialTypeGitToken:
		return ".gitconfig", "/home/user/.gitconfig", true
	}
	return "", "", false
}

// dependencySpecs 凭证列表 → (Secret Data, 挂载清单)。同类型凭证只允许绑定一份
// （同名 key 会互相覆盖）；git_token 凭证拼接 insteadOf 重写规则
func dependencySpecs(creds []model.BuildCredential) (map[string][]byte, []native.DependencyMount, error) {
	if len(creds) == 0 {
		return nil, nil, nil
	}
	data := make(map[string][]byte, len(creds))
	mounts := make([]native.DependencyMount, 0, len(creds))
	for i := range creds {
		cred := &creds[i]
		key, mountPath, ok := dependencyMountFor(cred.Type)
		if !ok {
			return nil, nil, errx.Validation("未知构建凭证类型: " + cred.Type)
		}
		if _, dup := data[key]; dup {
			return nil, nil, errx.Validation("同类型构建凭证只能绑定一份（" + cred.Type + "），请检查流水线配置")
		}
		switch cred.Type {
		case model.BuildCredentialTypeGitToken:
			// 渲染端防御：先规范化（存量数据可能带 scheme/尾斜杠）再校验，
			// 含换行/方括号等结构字符的 Host 裸拼进 .gitconfig 会被 git 解析为
			// 注入指令，跳过该凭证不生成 insteadOf 规则
			host := normalizeGitHost(cred.Host)
			if !model.IsValidGitHost(host) {
				logger.L.Warn("跳过非法 Host 的 Git 令牌凭证（insteadOf 重写未生成）",
					zap.String("credential_id", cred.ID))
				continue
			}
			data[key] = []byte(gitconfigContent(cred.Secret, host))
		default:
			data[key] = []byte(cred.Secret)
		}
		mounts = append(mounts, native.DependencyMount{Key: key, MountPath: mountPath})
	}
	return data, mounts, nil
}

// normalizeGitHost 规范化 git 私仓 host：小写、去 scheme 与尾斜杠。
// 构建工具拉取的 URL host 惯例为小写，insteadOf 是前缀匹配，
// 大小写不一致会导致规则失配
func normalizeGitHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
	return strings.TrimSuffix(host, "/")
}

// gitconfigContent 将 Git 令牌拼接为 .gitconfig insteadOf 重写规则：
// 构建容器内访问 https://<host>/ 自动改写为带凭证 URL（go mod / git clone 私仓拉取）；
// 令牌经 url.URL 转义，不落日志。host 须先经 normalizeGitHost 规范化
// 并通过 model.IsValidGitHost 白名单（渲染端由 dependencySpecs 保证）
func gitconfigContent(token, host string) string {
	credURL := (&url.URL{Scheme: "https", User: url.UserPassword("oauth2", token), Host: host, Path: "/"}).String()
	return fmt.Sprintf("[url %q]\n\tinsteadOf = https://%s/\n", credURL, host)
}

// dependencySecret 依赖库凭证 Secret（Opaque，key 即挂载 SubPath），
// 打 run 标签：与 git/reg Secret 同路径回收（DeleteSecretsByRun）
func dependencySecret(name string, pipeline *model.Pipeline, runID string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: native.BuildResourceLabels(pipeline.ID, runID),
		},
		Type: corev1.SecretTypeOpaque,
		Data: data, // client-go 序列化时自动 base64
	}
}

// cleanupSecrets 回收本次构建的凭证 Secret（触发失败/终态路径，幂等且容错）
func (p *NativeProvider) cleanupSecrets(client *native.Client, runID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := client.DeleteSecretsByRun(ctx, runID); err != nil {
		logger.L.Warn("回收构建凭证 Secret 失败", zap.String("run", runID), zap.Error(err))
	}
}

// CancelBuild 删除已提交的构建 Job（DAG 取消路径）：调用方 ctx 已被取消，
// 删除走独立短超时 ctx；Job 可能尚未创建成功，DeleteJob 幂等容 NotFound。
// locator 为 run/节点 ExternalRef（可能带环境前缀），按其回源构建集群。
// 失败仅记日志不报错——节点终态归 aborted，Job 残留由 TTL 兜底回收
func (p *NativeProvider) CancelBuild(ctx context.Context, locator string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	client, jobName, err := p.resolveRef(cctx, locator)
	if err != nil {
		logger.L.Warn("取消构建解析集群失败", zap.String("ref", locator), zap.Error(err))
		return
	}
	jobDeleted := true
	if err := client.DeleteJob(cctx, jobName, metav1.DeletePropagationBackground); err != nil {
		jobDeleted = false
		logger.L.Warn("取消构建删除 Job 失败（等待 TTL 兜底回收）", zap.String("job", jobName), zap.Error(err))
	}
	// 凭证 Secret 无 TTL 与 OwnerReferences，即使 DeleteJob 失败，取消路径也必须继续按名补删
	// （reg/git/deps 全部由 Job 名派生，NotFound 幂等）
	if err := client.DeleteJobSecrets(cctx, jobName, "reg", "git", "deps"); err != nil {
		logger.L.Warn("取消构建回收凭证 Secret 失败", zap.String("job", jobName), zap.Error(err))
	}
	if jobDeleted {
		logger.L.Info("取消构建已删除 Job", zap.String("job", jobName))
	}
}

// ResolveGitURL 解析流水线绑定应用的克隆地址（含 token 重写）。
// DAG git_clone 节点与 native 构建同源：仓库唯一来源是应用配置 app.GitRepo，
// 仅支持平台已接入 GitLab 的仓库（按 host 匹配 token）。与 buildInput 的
// 解析段刻意保持同链路（resolveGitToken + rewriteGitURL），不共用代码段——
// native 构建的 source=git 路径保持绝对不动
func (p *NativeProvider) ResolveGitURL(ctx context.Context, pipeline *model.Pipeline) (string, error) {
	app, err := p.apps.FindByID(ctx, pipeline.ApplicationID)
	if err != nil {
		return "", errx.NotFound("应用不存在")
	}
	if strings.TrimSpace(app.GitRepo) == "" {
		return "", errx.Validation("应用未配置源码 Git 仓库地址，无法执行源码克隆")
	}
	gitToken, err := p.resolveGitToken(ctx, app.GitRepo)
	if err != nil {
		return "", err
	}
	gitURL, err := rewriteGitURL(app.GitRepo, gitToken)
	if err != nil {
		return "", errx.Validation("Git 仓库地址无法解析: " + err.Error())
	}
	return gitURL, nil
}

// GitCloneImage 暴露配置的克隆镜像（git_clone 节点 Job 与 native 构建同源）
func (p *NativeProvider) GitCloneImage() string {
	if p.gitCloneImage != "" {
		return p.gitCloneImage
	}
	return native.DefaultGitCloneImage
}

// GetBuildStatus 查询 Job 状态并归一化为标准状态；到达终态时异步回收凭证 Secret
// （Job 自带 TTL 自清理，Secret 必须由平台回收）。locator 可带环境前缀，按其回源集群
func (p *NativeProvider) GetBuildStatus(ctx context.Context, locator string, buildID int) (string, error) {
	client, jobName, err := p.resolveRef(ctx, locator)
	if err != nil {
		return "", err
	}
	job, err := client.GetJob(ctx, jobName)
	if err != nil {
		return "", err
	}
	status := native.MapJobStatus(job)
	switch status {
	case native.BuildStatusSuccess, native.BuildStatusFailure, native.BuildStatusAborted:
		if runID := job.Labels[native.LabelRunID]; runID != "" {
			safego.Go("native.cleanup", func() { p.cleanupSecrets(client, runID) })
		}
		p.forgetScheduleProgress(jobName)
	}
	return status, nil
}

// GetBuildLogs 增量拉取构建日志：git-clone 与 buildkit 两容器日志按顺序拼接，
// since 为字节偏移（与 Jenkins 路径的增量语义一致）
func (p *NativeProvider) GetBuildLogs(ctx context.Context, locator string, buildID int, since int) ([]string, int, error) {
	text, err := p.buildLogText(ctx, locator)
	if err != nil {
		return nil, since, err
	}
	if since < 0 {
		since = 0
	}
	if since >= len(text) {
		return []string{}, len(text), nil
	}
	// 字节偏移落在 UTF-8 多字节字符中间时前跳到字符起点，避免切割出乱码
	for since < len(text) && !utf8.RuneStart(text[since]) {
		since++
	}
	trimmed := strings.TrimSuffix(text[since:], "\n")
	lines := []string{}
	if trimmed != "" {
		lines = strings.Split(trimmed, "\n")
	}
	return lines, len(text), nil
}

// GetBuildLog 全量构建日志（终态快照用，截断由调用方负责）
func (p *NativeProvider) GetBuildLog(ctx context.Context, locator string, buildID int) (string, error) {
	return p.buildLogText(ctx, locator)
}

// GetLastBuild native 引擎无数字构建号语义：external_ref 触发时即回填，
// 轮询路径不会调用该兜底；返回空实现保持接口完备
func (p *NativeProvider) GetLastBuild(ctx context.Context, job string) (int, int64, error) {
	return 0, 0, nil
}

// buildLogText 拼接构建 Pod 两容器日志；两容器均无日志（Init 拉镜像等调度期）
// 输出调度进展行，避免轮询与终态快照视角的"暂无日志"黑洞。
// 进展行作为文本前缀只追加不替换，保证字节偏移增量语义成立
func (p *NativeProvider) buildLogText(ctx context.Context, locator string) (string, error) {
	client, jobName, err := p.resolveRef(ctx, locator)
	if err != nil {
		return "", err
	}
	pod, err := client.JobPod(ctx, jobName)
	if err != nil {
		return "", err
	}
	if pod == nil {
		return redact.Text(p.recordedScheduleLines(jobName)), nil
	}
	// 容器日志读取失败（未启动/回收中）按空串处理，不阻断另一段
	initLog, _ := client.ContainerLog(ctx, pod.Name, "git-clone")
	mainLog, _ := client.ContainerLog(ctx, pod.Name, "buildkit")
	// 容器原始日志含脚本误打的凭据，先脱敏再返回：偏移语义基于脱敏后长度，
	// 同一前缀每次脱敏结果恒定，增量轮询的字节偏移保持一致
	return redact.Text(p.scheduleProgress(jobName, pod) + initLog + mainLog), nil
}

func (p *NativeProvider) appendScheduleLine(jobName, line string) {
	if line == "" {
		return
	}
	p.schedMu.Lock()
	defer p.schedMu.Unlock()
	lines := p.schedLines[jobName]
	if len(lines) == 0 || lines[len(lines)-1] != line {
		lines = append(lines, line)
		p.schedLines[jobName] = lines
	}
}

func (p *NativeProvider) recordedScheduleLines(jobName string) string {
	p.schedMu.Lock()
	defer p.schedMu.Unlock()
	return strings.Join(p.schedLines[jobName], "")
}

func parseNodeSelectorParam(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "{") {
		var parsed map[string]string
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			return nil, errx.Validation("node_selector JSON 格式非法: " + err.Error())
		}
		if len(parsed) == 0 {
			return nil, nil
		}
		out := make(map[string]string, len(parsed))
		keys := make([]string, 0, len(parsed))
		for k := range parsed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ck := strings.TrimSpace(k)
			if ck == "" {
				return nil, errx.Validation("node_selector 标签键不能为空")
			}
			out[ck] = strings.TrimSpace(parsed[k])
		}
		return out, nil
	}
	parts := strings.Split(raw, ",")
	out := make(map[string]string, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, errx.Validation("node_selector 格式非法（应为 JSON 对象或 k1=v1,k2=v2）: " + part)
		}
		out[k] = strings.TrimSpace(v)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// scheduleProgress 由 Pod 状态推导调度进展行并按 job 记忆：状态变化时追加新行，
// 稳定状态不重复输出；容器日志出现后推导返回空串、累积前缀保持不变
func (p *NativeProvider) scheduleProgress(jobName string, pod *corev1.Pod) string {
	line := deriveScheduleLine(pod)
	p.schedMu.Lock()
	defer p.schedMu.Unlock()
	lines := p.schedLines[jobName]
	if line != "" && (len(lines) == 0 || lines[len(lines)-1] != line) {
		lines = append(lines, line)
		p.schedLines[jobName] = lines
	}
	return strings.Join(lines, "")
}

// forgetScheduleProgress 构建终态后清理该 Job 的进展行记忆（GetBuildStatus 钩子）
func (p *NativeProvider) forgetScheduleProgress(jobName string) {
	p.schedMu.Lock()
	defer p.schedMu.Unlock()
	delete(p.schedLines, jobName)
}

// deriveScheduleLine 当前 Pod 状态对应的进展行：空串表示无需进展行
// （init 容器已运行/终止，日志本身即将或已经产生）
func deriveScheduleLine(pod *corev1.Pod) string {
	if n := len(pod.Status.InitContainerStatuses); n > 0 {
		last := pod.Status.InitContainerStatuses[n-1]
		if last.State.Running != nil || last.State.Terminated != nil {
			return ""
		}
		if last.State.Waiting != nil && last.State.Waiting.Reason != "" {
			return fmt.Sprintf("[构建调度] Init 容器启动中（%s）：通常在拉取 git-clone 镜像，首次拉取较慢\n", last.State.Waiting.Reason)
		}
	}
	switch pod.Status.Phase {
	case corev1.PodPending:
		return "[构建调度] Pod 调度中（Pending）：等待节点资源或拉取镜像\n"
	case corev1.PodRunning:
		return "[构建调度] Pod 已启动：等待构建容器输出日志\n"
	default:
		return ""
	}
}
