package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// MaxAppNameLength 应用名称长度上限（RFC1123 标签最长 63 字符）
const MaxAppNameLength = 63

// appNamePattern RFC1123 规范正则：小写字母/数字/中划线，以字母数字开头和结尾。
// 应用名直接用作 K8s Namespace 与 ArgoCD Application 名称的一部分，
// 非法名称会导致下游部署 API 拒绝、资源创建失败
var appNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ValidateAppName 校验应用名称符合 RFC1123 规范（可作 K8s Namespace / ArgoCD 应用名）
func ValidateAppName(name string) error {
	if name == "" {
		return errx.Validation("应用名称不能为空")
	}
	if len(name) > MaxAppNameLength {
		return errx.Validation(fmt.Sprintf("应用名称长度不能超过 %d 字符（RFC1123 上限）", MaxAppNameLength))
	}
	if !appNamePattern.MatchString(name) {
		return errx.Validation("应用名称须符合 RFC1123 规范：仅小写字母、数字与中划线（-），并以字母或数字开头和结尾")
	}
	return nil
}

// imageTagCache 镜像 Tag 列表短 TTL 缓存（simpleTTLCache 实例，30s TTL）：
// 部署表单/详情页高频刷新时避免每次直连镜像仓库（外部 registry 拉取通常数百毫秒起）
func newImageTagCache() *simpleTTLCache[[]registry.TagInfo] {
	return newSimpleTTLCache[[]registry.TagInfo](30*time.Second, 512)
}

type ApplicationService struct {
	gitlabs  *repository.GitLabRepoRepository
	apps     *repository.ApplicationRepository
	registry *registry.Manager
	creds    *repository.RegistryCredentialRepository
	envs     *repository.EnvironmentRepository
	deploys  *repository.DeploymentRepository
	// tagCache 镜像 Tag 列表缓存（ListImageTags 专用）
	tagCache *simpleTTLCache[[]registry.TagInfo]
	// runtimeCache 部署位置运行状态缓存（列表页 with_runtime 装配专用）
	runtimeCache *simpleTTLCache[deploymentState]
	// members 应用成员归属表（R01）：应用创建者自动写入 owner；
	// 仅用于创建时的归属初始化，归属判定统一走 ApplicationMemberService
	members *repository.ApplicationMemberRepository
	argo    ArgoCDClientFactory
	// gitOpsLocker GitOps 并发锁（可选装配）：values 编辑与初始化写入的
	// 读-提交串行化。多副本部署必须装配 Redis 锁（gitops.NewLocker），
	// 单副本可装配进程内 Mutex；未装配时仅靠 last_commit_id 乐观锁兜底
	gitOpsLocker gitops.Locker
	// gitOpsPolicy GitOps 写入器运行策略（重试上限 + 锁内操作预算）
	gitOpsPolicy gitops.WriterPolicy
	// pullSecretRefresher 换绑镜像凭证后的拉取 Secret 刷新回调（可选装配）：
	// 由部署服务实现，尽力刷新该应用各环境的 unideploy-regcred-<app> Secret
	pullSecretRefresher func(context.Context, *model.Application)
	// buildTemplates 构建模板仓储（可选装配）：template 模式保存与构建渲染校验；
	// 未装配时 template 模式保存报错（防静默放行）
	buildTemplates *repository.BuildTemplateRepository
	// takeovers 接管仓储（可选装配）：毕业（归属转移）单事务落库；
	// 未装配时毕业入口报错（防静默放行）
	takeovers *repository.TakeoverRepository
	// events 平台事件总线（可选装配）：毕业发布 takeover.graduated 审计留痕
	events *repository.PlatformEventRepository
	// snapshotRefreshMu/Running 部署配置快照异步补齐的 single-flight（4.2）：
	// 同一应用并发触发只保留一个在跑，防列表请求风暴打爆 GitLab
	snapshotRefreshMu      sync.Mutex
	snapshotRefreshRunning map[string]struct{}
}

// SetPullSecretRefresher 装配换绑凭证后的拉取 Secret 刷新回调（main 装配点）
func (s *ApplicationService) SetPullSecretRefresher(f func(context.Context, *model.Application)) {
	s.pullSecretRefresher = f
}

// SetGitOpsLocker 装配 GitOps 并发锁（main 装配点）。多副本部署必须启用
// Redis 锁：REDIS_ADDR 未配置时锁退化为单副本语义，跨副本并发写入不受保护。
func (s *ApplicationService) SetGitOpsLocker(l gitops.Locker) { s.gitOpsLocker = l }

// SetGitOpsWriterPolicy 装配 GitOps 写入器运行策略（GITOPS_RETRY_MAX 与锁 TTL 派生的预算）
func (s *ApplicationService) SetGitOpsWriterPolicy(p gitops.WriterPolicy) { s.gitOpsPolicy = p }

// GitOpsLocker 供部署流程复用同一把锁（同仓库所有写入互斥）
func (s *ApplicationService) GitOpsLocker() gitops.Locker { return s.gitOpsLocker }

// GitOpsWriterPolicy 部署流程构造写入器时使用（未装配时用包默认值）
func (s *ApplicationService) GitOpsWriterPolicy() gitops.WriterPolicy { return s.gitOpsPolicy }

// 默认副本与资源限制通过部署配置仓库读写。
func NewApplicationService(
	apps *repository.ApplicationRepository,
	registryMgr *registry.Manager,
	creds *repository.RegistryCredentialRepository,
	envs *repository.EnvironmentRepository,
	deploys *repository.DeploymentRepository,
	members *repository.ApplicationMemberRepository,
	argo ArgoCDClientFactory,
) *ApplicationService {
	return &ApplicationService{apps: apps, registry: registryMgr, creds: creds, envs: envs, deploys: deploys, members: members, argo: argo, tagCache: newImageTagCache(), runtimeCache: newRuntimeStateCache()}
}

// SetBuildTemplateRepository 装配构建模板仓储（main.go 可选装配）
func (s *ApplicationService) SetBuildTemplateRepository(templates *repository.BuildTemplateRepository) {
	s.buildTemplates = templates
}

// SetTakeoverRepository 装配接管仓储（main.go 可选装配，毕业落库依赖）
func (s *ApplicationService) SetTakeoverRepository(takeovers *repository.TakeoverRepository) {
	s.takeovers = takeovers
}

// SetPlatformEvents 装配平台事件总线（main.go 可选装配，毕业审计留痕依赖）
func (s *ApplicationService) SetPlatformEvents(events *repository.PlatformEventRepository) {
	s.events = events
}

type CreateApplicationInput struct {
	EnvironmentID        string
	Namespace            string
	Name                 string
	GitRepo              string
	DockerfilePath       string
	DockerfileSource     string
	BuildTemplateID      string
	BuildTemplateParams  map[string]string
	DockerfileInline     string
	DefaultReplicas      int
	CPULimit             string
	MemoryLimit          string
	RegistryType         string
	RegistryURL          string
	RegistryProject      string
	RegistryCredentialID string
}

type UpdateApplicationInput struct {
	Name                 *string
	GitRepo              *string
	DockerfilePath       *string
	DockerfileSource     *string
	BuildTemplateID      *string
	BuildTemplateParams  *map[string]string
	DockerfileInline     *string
	DefaultReplicas      *int
	CPULimit             *string
	MemoryLimit          *string
	RegistryType         *string
	RegistryURL          *string
	RegistryProject      *string
	RegistryCredentialID *string
}

// validateCredentialLink 校验应用关联的凭证存在且类型匹配
func (s *ApplicationService) validateCredentialLink(ctx context.Context, credentialID string, registryType string) error {
	if credentialID == "" {
		return nil
	}
	cred, err := s.creds.FindByID(ctx, credentialID)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return errx.Validation("关联的镜像凭证不存在")
		}
		return err
	}
	if registryType != "" && cred.Type != registryType {
		return errx.Validation("镜像凭证类型（" + cred.Type + "）与镜像仓库类型（" + registryType + "）不匹配")
	}
	return nil
}

// FindRegistryCredential 供部署链路读取应用绑定的镜像凭证（Secret 已解密）
func (s *ApplicationService) FindRegistryCredential(ctx context.Context, id string) (*model.RegistryCredential, error) {
	return s.creds.FindByID(ctx, id)
}

// applyRegistryProject 依据表单选择的项目/组织派生应用仓库地址：
//   - harbor：registry_url = 凭证仓库根地址 + / + 项目名（应用不再手输 Harbor 地址）
//   - huaweicloud_swr：registry_url = 组织名（SWR 无地址概念，组织即镜像路径首段）
//
// 未选项目时保留传入的 registry_url（兼容 Docker Hub 命名空间与 API 直连场景）。
func (s *ApplicationService) applyRegistryProject(ctx context.Context, app *model.Application) error {
	if app.RegistryProject == "" {
		return nil
	}
	cred, err := s.creds.FindByID(ctx, app.RegistryCredentialID)
	if err != nil {
		if errors.Is(err, model.ErrCredentialNotFound) {
			return errx.Validation("关联的镜像凭证不存在，请重新选择")
		}
		return err
	}
	switch app.RegistryType {
	case "harbor":
		base, _ := registry.SplitBaseAndPrefix(cred.RegistryURL)
		if base == "" {
			return errx.Validation("Harbor 凭证缺少仓库地址，请先在「系统设置 → 镜像凭证」补全")
		}
		app.RegistryURL = base + "/" + app.RegistryProject
	case "huaweicloud_swr":
		app.RegistryURL = app.RegistryProject
	}
	return nil
}

// Create 创建应用；operator 为操作人用户名（落 created_by），operatorID 为其用户 ID，
// 创建成功后自动写入 owner 成员记录（R01 归属初始化）
func (s *ApplicationService) Create(ctx context.Context, in CreateApplicationInput, operator string, operatorID string) (*model.Application, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.GitRepo = strings.TrimSpace(in.GitRepo)
	if in.Name == "" {
		return nil, errx.Validation("应用名称不能为空")
	}
	if err := ValidateAppName(in.Name); err != nil {
		return nil, err
	}
	if in.GitRepo == "" {
		return nil, errx.Validation("Git 仓库地址不能为空")
	}
	exists, err := s.apps.ExistsByName(ctx, in.Name, "")
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errx.Conflict("应用名称已存在: " + in.Name)
	}
	in.EnvironmentID = strings.TrimSpace(in.EnvironmentID)
	in.Namespace = strings.TrimSpace(in.Namespace)
	// Keep older API clients compatible; new clients must send the pair together.
	if in.EnvironmentID != "" || in.Namespace != "" {
		if in.EnvironmentID == "" || in.Namespace == "" {
			return nil, errx.Validation("请选择 K8s 环境和名称空间")
		}
		namespaces, err := listEnvironmentNamespaces(ctx, s.envs, in.EnvironmentID)
		if err != nil {
			return nil, err
		}
		found := false
		for _, namespace := range namespaces {
			if namespace == in.Namespace {
				found = true
				break
			}
		}
		if !found {
			return nil, errx.Validation("所选名称空间不存在或正在删除，请刷新后重新选择")
		}
	}
	app := &model.Application{
		Name:                 in.Name,
		GitRepo:              in.GitRepo,
		DockerfilePath:       in.DockerfilePath,
		DockerfileSource:     strings.TrimSpace(in.DockerfileSource),
		BuildTemplateID:      strings.TrimSpace(in.BuildTemplateID),
		BuildTemplateParams:  in.BuildTemplateParams,
		DockerfileInline:     in.DockerfileInline,
		DefaultReplicas:      in.DefaultReplicas,
		CPULimit:             in.CPULimit,
		MemoryLimit:          in.MemoryLimit,
		RegistryType:         strings.TrimSpace(in.RegistryType),
		RegistryURL:          strings.TrimSpace(in.RegistryURL),
		RegistryProject:      strings.TrimSpace(in.RegistryProject),
		RegistryCredentialID: strings.TrimSpace(in.RegistryCredentialID),
		CreatedBy:            operator,
	}
	if err := s.validateDockerfileSource(ctx, app); err != nil {
		return nil, err
	}
	if err := model.ValidateRegistryProject(app.RegistryType, app.RegistryProject); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.validateCredentialLink(ctx, app.RegistryCredentialID, app.RegistryType); err != nil {
		return nil, err
	}
	// 项目选择派生仓库地址（凭证地址 + 项目），派生后再校验 harbor 地址必填
	if err := s.applyRegistryProject(ctx, app); err != nil {
		return nil, err
	}
	if err := model.ValidateRegistryConfig(app.RegistryType, app.RegistryURL); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.apps.CreateWithOwner(ctx, app, operatorID, func() error {
		// The production service always has repositories configured; legacy isolated services may omit them.
		if s.gitlabs == nil {
			return nil
		}
		return s.initializeGitOps(ctx, app, in.EnvironmentID, in.Namespace)
	}); err != nil {
		return nil, err
	}
	return app, nil
}

func (s *ApplicationService) Get(ctx context.Context, id string) (*model.Application, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	// 详情接口与列表接口对齐：装配部署位置（普通应用部署记录/接管应用 binding）
	if err := s.apps.AttachDeploymentLocationsByID(ctx, app); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s.loadDeploymentConfig(ctx, app)
	return app, nil
}

// ApplicationListOptions 列表装配选项：with_runtime 开启运行状态装配（含全局健康计数），
// status 进一步按健康状态过滤（healthy / unhealthy，须与 with_runtime 同用）
type ApplicationListOptions struct {
	WithRuntime bool
	Status      string
}

func (s *ApplicationService) List(ctx context.Context, filter repository.ApplicationListFilter, opts ApplicationListOptions) (*repository.ApplicationListResult, error) {
	if !opts.WithRuntime {
		result, err := s.apps.List(ctx, filter)
		if err != nil {
			return nil, err
		}
		s.loadDeploymentConfigs(ctx, result.Items)
		return result, nil
	}
	if opts.Status != "" && opts.Status != model.RuntimeHealthy && opts.Status != model.RuntimeUnhealthy {
		return nil, errx.Validation("status 仅支持 healthy / unhealthy")
	}
	// 运行时路径：状态过滤与健康计数都需要全量集群状态，故拉全量后在内存分页。
	// 应用总量受 options 接口同款千级上限约束，仓储单页 clamp 100 分页拉取
	allFilter := filter
	allFilter.Page, allFilter.PageSize = 1, 100
	items := make([]model.Application, 0, allFilter.PageSize)
	var total int64
	for page := 1; page <= 20; page++ {
		allFilter.Page = page
		res, err := s.apps.List(ctx, allFilter)
		if err != nil {
			return nil, err
		}
		total = res.Total
		items = append(items, res.Items...)
		if int64(len(items)) >= total || len(res.Items) == 0 {
			break
		}
	}
	s.loadDeploymentConfigs(ctx, items)
	s.attachRuntimeStatuses(ctx, items)
	counts := &repository.ApplicationStatusCounts{Total: int64(len(items))}
	filtered := items[:0]
	for i := range items {
		st := model.RuntimeUnknown
		if items[i].RuntimeStatus != nil {
			st = items[i].RuntimeStatus.Status
		}
		switch st {
		case model.RuntimeHealthy:
			counts.Healthy++
		case model.RuntimeUnhealthy:
			counts.Unhealthy++
		}
		if opts.Status == "" || st == opts.Status {
			filtered = append(filtered, items[i])
		}
	}
	page := repository.ClampPage(filter.Page)
	pageSize := repository.ClampPageSize(filter.PageSize, 10, 100)
	start := (page - 1) * pageSize
	if start > len(filtered) {
		start = len(filtered)
	}
	end := min(start+pageSize, len(filtered))
	return &repository.ApplicationListResult{
		Items:        filtered[start:end],
		Total:        int64(len(filtered)),
		Page:         page,
		PageSize:     pageSize,
		StatusCounts: counts,
	}, nil
}

// ListDeploymentLocationOptions 应用部署位置筛选选项（应用管理下拉数据源）
func (s *ApplicationService) ListDeploymentLocationOptions(ctx context.Context, memberUserID string, memberIsAdmin bool) (*repository.DeploymentLocationOptions, error) {
	return s.apps.ListDeploymentLocationOptions(ctx, memberUserID, memberIsAdmin)
}

// ListOptions 应用下拉选项（批次 3.8）：权限过滤与列表接口一致
func (s *ApplicationService) ListOptions(ctx context.Context, memberUserID string, memberIsAdmin bool) ([]repository.ApplicationOption, error) {
	return s.apps.ListOptions(ctx, memberUserID, memberIsAdmin)
}

const appWriteReleaseGrace = 20 * time.Second

func claimApplicationWrite(ctx context.Context, apps *repository.ApplicationRepository, id string, deadline time.Time, allowActiveDeployment bool) (time.Time, func(), error) {
	until := deadline.Add(appWriteReleaseGrace).Truncate(time.Microsecond)
	if err := apps.ClaimExternalWrite(ctx, id, until, allowActiveDeployment); err != nil {
		return time.Time{}, nil, err
	}
	return until, func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := apps.ReleaseExternalWrite(releaseCtx, id, until); err != nil {
			logger.WithCtx(releaseCtx).Warn("释放应用写入领取失败", zap.String("application", id), zap.Error(err))
		}
	}, nil
}

func (s *ApplicationService) Update(ctx context.Context, id string, in UpdateApplicationInput) (*model.Application, error) {
	if in.DefaultReplicas != nil || in.CPULimit != nil || in.MemoryLimit != nil {
		return nil, errx.Validation("副本数和资源限制请通过部署配置表单修改并同步到 Git YAML")
	}
	const saveBudget = 20 * time.Second
	const refreshBudget = 2 * time.Minute
	deadline := time.Now().Add(saveBudget)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if in.RegistryCredentialID != nil && s.pullSecretRefresher != nil {
		deadline = deadline.Add(refreshBudget)
	}
	until, release, err := claimApplicationWrite(ctx, s.apps, id, deadline, false)
	if err != nil {
		return nil, err
	}
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if app.Takeover != nil && (in.Name != nil ||
		(in.GitRepo == nil && in.DockerfilePath == nil && in.DockerfileSource == nil && in.BuildTemplateID == nil && in.BuildTemplateParams == nil && in.DockerfileInline == nil &&
			in.RegistryType == nil && in.RegistryURL == nil && in.RegistryProject == nil && in.RegistryCredentialID == nil)) {
		return nil, errx.Validation("接管应用仅支持修改源码仓库、镜像仓库与 Dockerfile 配置")
	}
	if app.GitOps != nil && in.Name != nil && strings.TrimSpace(*in.Name) != app.Name {
		return nil, errx.Conflict("已初始化 GitOps 模板的应用不支持重命名")
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, errx.Validation("应用名称不能为空")
		}
		if err := ValidateAppName(name); err != nil {
			return nil, err
		}
		if name != app.Name {
			exists, err := s.apps.ExistsByName(ctx, name, id)
			if err != nil {
				return nil, err
			}
			if exists {
				return nil, errx.Conflict("应用名称已存在: " + name)
			}
		}
		app.Name = name
	}
	if in.GitRepo != nil {
		gitRepo := strings.TrimSpace(*in.GitRepo)
		// 接管与 GitOps 托管（含毕业后纯镜像）应用允许无源码仓库：
		// 部署走镜像 Tag，源码构建在缺仓库时由构建入口明确报错
		if gitRepo == "" && app.Takeover == nil && app.GitOps == nil {
			return nil, errx.Validation("Git 仓库地址不能为空")
		}
		app.GitRepo = gitRepo
	}
	if in.DockerfilePath != nil {
		app.DockerfilePath = *in.DockerfilePath
	}
	if in.DockerfileSource != nil {
		app.DockerfileSource = strings.TrimSpace(*in.DockerfileSource)
	}
	if in.BuildTemplateID != nil {
		app.BuildTemplateID = strings.TrimSpace(*in.BuildTemplateID)
	}
	if in.BuildTemplateParams != nil {
		app.BuildTemplateParams = *in.BuildTemplateParams
	}
	if in.DockerfileInline != nil {
		app.DockerfileInline = *in.DockerfileInline
	}
	if in.RegistryType != nil {
		app.RegistryType = strings.TrimSpace(*in.RegistryType)
	}
	if in.RegistryURL != nil {
		app.RegistryURL = strings.TrimSpace(*in.RegistryURL)
	}
	if in.RegistryProject != nil {
		app.RegistryProject = strings.TrimSpace(*in.RegistryProject)
	}
	// 换绑凭证检测：更新前快照旧值，保存成功后触发各环境拉取 Secret 刷新
	credentialChanged := in.RegistryCredentialID != nil && strings.TrimSpace(*in.RegistryCredentialID) != app.RegistryCredentialID
	if in.RegistryCredentialID != nil {
		app.RegistryCredentialID = strings.TrimSpace(*in.RegistryCredentialID)
	}
	if err := model.ValidateRegistryProject(app.RegistryType, app.RegistryProject); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.validateDockerfileSource(ctx, app); err != nil {
		return nil, err
	}
	if err := s.validateCredentialLink(ctx, app.RegistryCredentialID, app.RegistryType); err != nil {
		return nil, err
	}
	// 项目选择派生仓库地址（凭证地址 + 项目），派生后再校验 harbor 地址必填
	if err := s.applyRegistryProject(ctx, app); err != nil {
		return nil, err
	}
	if err := model.ValidateRegistryConfig(app.RegistryType, app.RegistryURL); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.apps.Update(ctx, app, until); err != nil {
		return nil, err
	}
	if refresh := s.pullSecretRefresher; credentialChanged && app.RegistryCredentialID != "" && refresh != nil {
		saved := *app
		refreshDeadline := time.Now().Add(refreshBudget)
		if deadline.Before(refreshDeadline) {
			refreshDeadline = deadline
		}
		transferred = true
		// 写入领取随后台刷新移交，不能在 HTTP 响应返回时释放。
		goSafe("refresh-registry-pull-secrets", func() {
			defer release()
			refreshCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), refreshDeadline)
			defer cancel()
			if refreshCtx.Err() == nil {
				refresh(refreshCtx, &saved)
			}
		})
	}
	s.loadDeploymentConfig(ctx, app)
	return app, nil
}

// ListImageTags 从应用的镜像仓库拉取 Tag 列表，按推送时间倒序，默认最多 50 个
func (s *ApplicationService) ListImageTags(ctx context.Context, id string, limit int) ([]registry.TagInfo, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if app.RegistryType == "" && app.Takeover == nil {
		return nil, errx.Validation("应用未配置镜像仓库类型，请先在应用中设置 registry_type")
	}
	if limit <= 0 {
		limit = registry.DefaultTagLimit
	}
	var client registry.Client
	var prefix string
	// clientKey 缓存键的后端标识：同一应用换绑凭证/全局仓库地址后，
	// 即使派生 repo 名相同（如组织名未变），也绝不复用旧后端的 Tag 列表
	var clientKey string
	// 优先使用应用关联的凭证；未关联时回退到全局仓库配置
	if app.Takeover != nil {
		client, prefix, err = s.takeoverImageClient(ctx, app)
		clientKey = "takeover|" + app.Takeover.RepoURL
	} else if app.RegistryCredentialID != "" {
		cred, credErr := s.creds.FindByID(ctx, app.RegistryCredentialID)
		if credErr != nil {
			if errors.Is(credErr, model.ErrCredentialNotFound) {
				return nil, errx.Validation("应用关联的镜像凭证不存在，请重新选择")
			}
			return nil, credErr
		}
		registryURL, urlErr := applicationRegistryURL(app.RegistryURL, cred.RegistryURL)
		if urlErr != nil {
			return nil, urlErr
		}
		client, prefix, err = registry.ClientForCredential(registry.CredentialParams{
			Type:        cred.Type,
			RegistryURL: registryURL,
			Username:    cred.Username,
			Secret:      cred.Secret,
			Region:      cred.Region,
			ProjectID:   cred.ProjectID,
		})
		clientKey = "cred|" + cred.ID
	} else {
		client, prefix, err = s.registry.ClientFor(app.RegistryType, app.RegistryURL)
		clientKey = "global|" + app.RegistryType + "|" + app.RegistryURL
	}
	if err != nil {
		return nil, errx.Validation(err.Error())
	}
	repo := registry.JoinRepo(prefix, app.Name)
	if app.Takeover != nil {
		repo = prefix
	}
	cacheKey := app.ID + "|" + clientKey + "|" + repo + "|" + strconv.Itoa(limit)
	if cached, ok := s.tagCache.get(cacheKey); ok {
		return cached, nil
	}
	tags, err := client.ListTags(ctx, repo, limit)
	if err != nil {
		switch {
		case errors.Is(err, registry.ErrUnauthorized):
			return nil, errx.Validation("镜像仓库认证失败，请检查仓库凭证配置")
		case errors.Is(err, registry.ErrRepositoryNotFound):
			return nil, errx.NotFound("镜像仓库不存在: " + repo)
		default:
			return nil, errx.InternalDetail("拉取镜像 Tag 失败: ", err)
		}
	}
	s.tagCache.put(cacheKey, tags)
	return tags, nil
}

// 应用决定项目路径，凭证提供认证；禁止将凭证发送给不同仓库。
func applicationRegistryURL(appURL, credentialURL string) (string, error) {
	appURL, credentialURL = strings.TrimSpace(appURL), strings.TrimSpace(credentialURL)
	if appURL == "" {
		return credentialURL, nil
	}
	appBase, _ := registry.SplitBaseAndPrefix(appURL)
	credentialBase, _ := registry.SplitBaseAndPrefix(credentialURL)
	if credentialBase != "" && !strings.EqualFold(appBase, credentialBase) {
		return "", errx.Validation("应用仓库地址与镜像凭证地址不一致，请选择对应仓库的凭证")
	}
	return appURL, nil
}

func (s *ApplicationService) SetGitLabRepositories(r *repository.GitLabRepoRepository) { s.gitlabs = r }

type ManagedArgoApp struct {
	Name            string `json:"name"`
	Project         string `json:"project"`
	EnvironmentID   string `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	State           string `json:"state,omitempty"`
}

type ApplicationDeletionPreview struct {
	Items           []ManagedArgoApp `json:"items"`
	Confirmation    string           `json:"confirmation"`
	InProgress      bool             `json:"in_progress"`
	CleanupGitFiles bool             `json:"cleanup_git_files"`
}

type DeleteApplicationInput struct {
	CleanupArgo  bool
	Confirmation string
	Reason       string
	User         middleware.CurrentUser
	IP           string
}

func (s *ApplicationService) ManagedArgoApplications(ctx context.Context, id string) (*ApplicationDeletionPreview, error) {
	plan, inProgress, err := s.apps.ApplicationDeletionPlan(ctx, id)
	if errors.Is(err, model.ErrApplicationNotFound) {
		return nil, errx.NotFound("应用不存在")
	}
	if err != nil {
		return nil, err
	}
	out := &ApplicationDeletionPreview{
		Items: make([]ManagedArgoApp, 0, len(plan)), InProgress: inProgress,
	}
	if inProgress && len(plan) != 0 {
		out.Confirmation = repository.DeletionPlanToken(id, plan)
	}
	for _, target := range plan {
		item := ManagedArgoApp{Name: target.Target.Name, Project: target.Target.Project, EnvironmentID: target.EnvironmentID, State: target.State}
		if env, err := s.envs.FindByID(ctx, item.EnvironmentID); err == nil {
			item.EnvironmentName = env.Name
		}
		out.Items = append(out.Items, item)
		if target.TakeoverItemID != "" && !out.CleanupGitFiles {
			out.CleanupGitFiles = true
			if s.takeovers != nil {
				original, err := s.takeovers.FindItemByID(ctx, target.TakeoverItemID)
				if err == nil && repository.TakeoverDeletionVerified(original, id, target) {
					out.CleanupGitFiles = false
				}
			}
		}
	}
	return out, nil
}

func (s *ApplicationService) Delete(ctx context.Context, id string, in DeleteApplicationInput) error {
	if !in.CleanupArgo {
		return s.apps.Delete(ctx, id)
	}
	if in.Confirmation == "" {
		return errx.Validation("请先读取并确认原 ArgoCD 清理清单")
	}
	audit, err := newLifecycleAudit(ctx, in.User, model.AuditApplicationResumeDelete, "application", id, in.Reason, in.IP)
	if err != nil {
		return err
	}
	opCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	deadline, _ := opCtx.Deadline()
	until := deadline.Add(10 * time.Second).Truncate(time.Microsecond)
	plan, err := s.apps.ClaimDeletion(opCtx, id, in.Confirmation, until, audit)
	if err != nil {
		return err
	}
	finished := false
	defer func() {
		if finished {
			return
		}
		releaseCtx, releaseCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer releaseCancel()
		if err := s.apps.ReleaseDeletion(releaseCtx, id, until); err != nil {
			logger.WithCtx(ctx).Error("释放应用删除领取失败", zap.String("application_id", id), zap.Error(err))
		}
	}()

	for _, item := range plan {
		client, err := s.deletionArgoClient(opCtx, item)
		if err != nil {
			return err
		}
		if err := verifyArgoAbsence(opCtx, client, item.Target.Name, item.Target.Project); err != nil {
			return err
		}
	}
	if err := s.apps.FinishDeletion(opCtx, id, in.Confirmation, until, audit); err != nil {
		return err
	}
	finished = true
	return nil
}

func (s *ApplicationService) deletionArgoClient(ctx context.Context, item model.ApplicationDeletionTarget) (*argocd.Client, error) {
	if s.argo == nil || s.envs == nil {
		return nil, errx.ServiceUnavailable("ArgoCD 服务未配置，应用未删除")
	}
	env, err := s.envs.FindByID(ctx, item.EnvironmentID)
	if err != nil || takeoverArgoURL(env.ArgoCDURL) != item.Target.ArgoURL ||
		(item.Target.ClusterURL != "" && env.K8sClusterURL != item.Target.ClusterURL) {
		return nil, errx.Conflict("原部署环境已不可用或目标已变化，应用未删除")
	}
	return s.argo(env), nil
}

func verifyArgoAbsence(ctx context.Context, client *argocd.Client, name, project string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Scoped 404 also covers a project move; unscoped 403 never proves absence.
	if _, err := client.GetApplicationInProject(ctx, name, project); errors.Is(err, argocd.ErrApplicationAbsent) {
		if _, err := client.GetApplicationInProject(ctx, name, ""); errors.Is(err, argocd.ErrApplicationAbsent) {
			return nil
		}
	}
	return errx.Conflict("无法确认原 ArgoCD 应用已不存在，将保留原清理记录：" + name)
}
