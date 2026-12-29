package service

import (
	"context"
	"errors"
	"fmt"
	"k8s.io/apimachinery/pkg/util/validation"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"gorm.io/gorm"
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
	// memberGate 应用成员归属闸（SetMemberGate 装配）：漂移回填/归因的归属校验
	memberGate *ApplicationMemberService
	argo       ArgoCDClientFactory
	// gitOpsLocker GitOps 并发锁（可选装配）：values 编辑与初始化写入的
	// 读-提交串行化。多副本部署必须装配 Redis 锁（gitops.NewLocker），
	// 单副本可装配进程内 Mutex；未装配时仅靠 last_commit_id 乐观锁兜底
	gitOpsLocker gitops.Locker
	// pullSecretRefresher 换绑镜像凭证后的拉取 Secret 刷新回调（可选装配）：
	// 由部署服务实现，尽力刷新该应用各环境的 unideploy-regcred-<app> Secret
	pullSecretRefresher func(context.Context, *model.Application)
	// buildTemplates 构建模板仓储（可选装配）：template 模式保存与构建渲染校验；
	// 未装配时 template 模式保存报错（防静默放行）
	buildTemplates *repository.BuildTemplateRepository
	// takeovers 接管仓储（可选装配）：毕业（归属转移）单事务落库；
	// 未装配时毕业入口报错（防静默放行）
	takeovers *repository.TakeoverRepository
	// buildConfigs 按环境构建配置仓储（可选装配）：镜像仓库/Dockerfile 按 (应用×环境)
	// 隔离；未装配时读取回退应用级初始值，保存报错（防静默放行）
	buildConfigs *repository.ApplicationBuildConfigRepository
	// gitopsBindings 按环境 GitOps 绑定仓储（可选装配）：部署源按 (应用×环境) 多行，
	// 根治跨环境毕业「无格子转正」；未装配时解析回退 applications.gitops 主绑定（兼容旧路径）
	gitopsBindings *repository.ApplicationGitOpsBindingRepository
	// projectGroups 项目/业务组仓储（可选装配）：用于创建/更新校验 project_id 合法性
	projectGroups *repository.ProjectGroupRepository
	// perms 权限解析服务（可选装配）：应用×环境操作权限矩阵与写路径门禁
	perms *PermissionService
	// configChanges 配置变更单受理器（DeploymentService 实现，main 装配）
	configChanges ConfigChangeSubmitter
	// pipelines 流水线仓储（可选装配）：接入环境时自动初始化该环境的 DAG 流水线
	pipelines *repository.PipelineRepository
	// secrets 加密业务 Secret 仓储（可选装配）：单环境解绑时同步软删该环境业务 Secret
	secrets *repository.ApplicationSecretRepository
	// audits 审计仓储（可选装配）：实时清理动作留痕；未装配时仅记日志不落审计表
	audits     *repository.AuditRepository
	tableCache sync.Map
	// events 平台事件总线（可选装配）：毕业发布 takeover.graduated 审计留痕
	events *repository.PlatformEventRepository
	// snapshotRefreshMu/Running 部署配置快照异步补齐的 single-flight（4.2）：
	// 同一应用并发触发只保留一个在跑，防列表请求风暴打爆 GitLab
	snapshotRefreshMu      sync.Mutex
	snapshotRefreshRunning map[string]struct{}
	// clientsets 按 env.ID 缓存的 K8s clientset（环境接入预检/绑定复用）
	clientsets *k8s.ClientsetCache
	// onEnvCountsChanged 应用增删/绑定环境后的环境统计缓存失效回调（可选）
	onEnvCountsChanged func()
	// onDriftChanged GitOps 写入（回填/编辑 values/免管字段）后的漂移缓存失效回调（可选）
	onDriftChanged func(envID string)
}

// SetOnEnvCountsChanged 装配环境关联统计缓存失效回调（main 装配点）
func (s *ApplicationService) SetOnEnvCountsChanged(f func()) { s.onEnvCountsChanged = f }

// SetOnDriftChanged 装配漂移缓存失效回调（main 装配点）
func (s *ApplicationService) SetOnDriftChanged(f func(envID string)) { s.onDriftChanged = f }

func (s *ApplicationService) notifyEnvCountsChanged() {
	if s.onEnvCountsChanged != nil {
		s.onEnvCountsChanged()
	}
}

func (s *ApplicationService) notifyDriftChanged(envID string) {
	if s.onDriftChanged != nil {
		s.onDriftChanged(envID)
	}
}

// refreshArgoAppForBinding Git/免管字段写成功后尽力触发 ArgoCD 硬刷新（refresh=hard）
// 并失效仪表盘漂移缓存，避免等待 ArgoCD 默认 3 分钟轮询与 60s 仪表盘缓存。
// 刷新失败仅记告警，不回滚已落地的 Git 提交或 ArgoCD 写入。
func (s *ApplicationService) refreshArgoAppForBinding(ctx context.Context, env *model.Environment, app *model.Application, b *model.TakeoverBinding) {
	envID := ""
	if env != nil {
		envID = env.ID
	}
	defer s.notifyDriftChanged(envID)
	if env == nil || strings.TrimSpace(env.ArgoCDURL) == "" || app == nil {
		return
	}
	argoName := ""
	argoProject := env.EffectiveArgoCDProject()
	if b != nil {
		argoName = strings.TrimSpace(b.ArgoCDApplication)
		if strings.TrimSpace(b.Project) != "" {
			argoProject = strings.TrimSpace(b.Project)
		}
	}
	if argoName == "" {
		argoName = ArgoCDApplicationName(app.Name, env.Name)
	}
	client, err := s.driftArgoClient(env)
	if err != nil || client == nil {
		return
	}
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := client.RefreshApplicationInProject(refreshCtx, argoName, argoProject); err != nil {
		logger.WithCtx(ctx).Warn("触发 ArgoCD 硬刷新失败（等待定时轮询收敛）",
			zap.String("application", app.Name),
			zap.String("argocd_app", argoName),
			zap.String("environment", env.Name),
			zap.Error(err))
	}
}

// refreshArgoAppForGitOpsBinding 绑定行形态的硬刷新入口
func (s *ApplicationService) refreshArgoAppForGitOpsBinding(ctx context.Context, env *model.Environment, app *model.Application, b *model.ApplicationGitOpsBinding) {
	var tb *model.TakeoverBinding
	if b != nil {
		tb = &model.TakeoverBinding{ArgoCDApplication: b.ArgoCDApplication, Project: b.Project}
	}
	s.refreshArgoAppForBinding(ctx, env, app, tb)
}

// SetPullSecretRefresher 装配换绑凭证后的拉取 Secret 刷新回调（main 装配点）
func (s *ApplicationService) SetPullSecretRefresher(f func(context.Context, *model.Application)) {
	s.pullSecretRefresher = f
}

// SetAudits 装配审计仓储（main 装配点）：实时清理动作审计留痕
func (s *ApplicationService) SetAudits(r *repository.AuditRepository) { s.audits = r }

// SetGitOpsLocker 装配 GitOps 并发锁（main 装配点）。多副本部署必须启用
// Redis 锁：REDIS_ADDR 未配置时锁退化为单副本语义，跨副本并发写入不受保护。
func (s *ApplicationService) SetGitOpsLocker(l gitops.Locker) { s.gitOpsLocker = l }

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
	return &ApplicationService{apps: apps, registry: registryMgr, creds: creds, envs: envs, deploys: deploys, members: members, argo: argo, tagCache: newImageTagCache(), runtimeCache: newRuntimeStateCache(), clientsets: k8s.NewClientsetCache()}
}

func (s *ApplicationService) hasTable(tx *gorm.DB, modelPtr any, name string) bool {
	if v, ok := s.tableCache.Load(name); ok {
		return v.(bool)
	}
	exists := tx.Migrator().HasTable(modelPtr)
	s.tableCache.Store(name, exists)
	return exists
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

// SetMemberGate 装配应用成员归属闸（main.go 装配）：漂移回填/归因按
// 环境名+ArgoCD 应用名寻址，必须经成员归属判定才能触达 values 通道
func (s *ApplicationService) SetMemberGate(g *ApplicationMemberService) {
	s.memberGate = g
}

// SetProjectGroupRepository 装配项目/业务组仓储（main.go 装配）
func (s *ApplicationService) SetProjectGroupRepository(r *repository.ProjectGroupRepository) {
	s.projectGroups = r
}

// SetPermissionService 装配权限解析服务（main.go 装配）
func (s *ApplicationService) SetPermissionService(p *PermissionService) {
	s.perms = p
}

// SetSecretRepository 装配业务 Secret 仓储（供单环境解绑时同步软删孤儿 Secret）。
func (s *ApplicationService) SetSecretRepository(r *repository.ApplicationSecretRepository) {
	s.secrets = r
}

type CreateApplicationInput struct {
	EnvironmentID        string
	Namespace            string
	Name                 string
	GitRepo              string
	DockerfilePath       string
	DockerfileSource     string
	BuildTemplateID      string
	BuildTemplateVersion int
	BuildTemplateParams  map[string]string
	DockerfileInline     string
	DefaultReplicas      int
	CPULimit             string
	MemoryLimit          string
	CPURequest           string
	MemoryRequest        string
	ServicePort          int
	CreateService        bool
	IngressHost          string
	IngressClass         string
	RegistryType         string
	RegistryURL          string
	RegistryProject      string
	RegistryCredentialID string
	ProjectID            *string
	HostDeployConfig     *HostDeployInit
}

// HostDeployInit 非 K8s 主机应用创建时一步带入的编译镜像与部署目标配置
type HostDeployInit struct {
	BaseImage        string   `json:"base_image,omitempty"`
	RuntimeBaseImage string   `json:"runtime_base_image,omitempty"`
	HostIDs          []string `json:"host_ids,omitempty"`
	Transport        string   `json:"transport,omitempty"`
	DeployMode       string   `json:"deploy_mode,omitempty"`
	ContainerName    string   `json:"container_name,omitempty"`
	Ports            string   `json:"ports,omitempty"`
	RestartPolicy    string   `json:"restart_policy,omitempty"`
	Network          string   `json:"network,omitempty"`
	Volumes          string   `json:"volumes,omitempty"`
	EnvVars          string   `json:"env_vars,omitempty"`
	ComposeSource    string   `json:"compose_source,omitempty"`
	ComposeContent   string   `json:"compose_content,omitempty"`
	ComposePath      string   `json:"compose_path,omitempty"`
	ProjectName      string   `json:"project_name,omitempty"`
	ServiceName      string   `json:"service_name,omitempty"`
}

type UpdateApplicationInput struct {
	Name            *string
	GitRepo         *string
	ProjectID       *string
	ClearProjectID  bool
	DefaultReplicas *int
	CPURequest      *string
	MemoryRequest   *string
	CPULimit        *string
	MemoryLimit     *string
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
	if app.RegistryCredentialID == "" {
		return errx.Validation("选择了镜像项目但未选择镜像凭证，请先选择凭证")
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
	var targetEnv *model.Environment
	if in.EnvironmentID != "" && s.envs != nil {
		foundEnv, eerr := s.envs.FindByID(ctx, in.EnvironmentID)
		if eerr != nil {
			if errors.Is(eerr, model.ErrEnvironmentNotFound) {
				return nil, errx.Validation("所选环境不存在或已删除")
			}
			return nil, eerr
		}
		if !foundEnv.IsActive {
			return nil, errx.Validation("所选环境未启用")
		}
		targetEnv = foundEnv
	}
	isHostEnv := targetEnv != nil && targetEnv.IsHost()
	// S16：继承目标环境预设的默认命名空间、镜像凭证与项目，减少研发重复填写基础设施参数
	if targetEnv != nil {
		if !isHostEnv && in.Namespace == "" && strings.TrimSpace(targetEnv.DefaultNamespace) != "" {
			in.Namespace = strings.TrimSpace(targetEnv.DefaultNamespace)
		}
		if strings.TrimSpace(in.RegistryCredentialID) == "" && strings.TrimSpace(targetEnv.DefaultRegistryCredentialID) != "" {
			defaultCredID := strings.TrimSpace(targetEnv.DefaultRegistryCredentialID)
			if s.creds != nil {
				if cred, cerr := s.creds.FindByID(ctx, defaultCredID); cerr == nil && cred != nil {
					if strings.TrimSpace(in.RegistryType) == "" || strings.TrimSpace(in.RegistryType) == cred.Type {
						in.RegistryCredentialID = defaultCredID
						in.RegistryType = cred.Type
					}
				}
			} else {
				in.RegistryCredentialID = defaultCredID
			}
		}
		if strings.TrimSpace(in.RegistryProject) == "" && strings.TrimSpace(targetEnv.DefaultRegistryProject) != "" {
			in.RegistryProject = strings.TrimSpace(targetEnv.DefaultRegistryProject)
		}
	}
	// Keep older API clients compatible; gitops environments must send environment_id + namespace together.
	if !isHostEnv && (in.EnvironmentID != "" || in.Namespace != "") {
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
			// 环境允许自动创建命名空间时接受尚不存在的合法 RFC1123 名称（由 ArgoCD CreateNamespace=true 创建）
			if targetEnv == nil || !targetEnv.AllowCreateNamespace {
				return nil, errx.Validation("所选名称空间不存在或正在删除，请刷新后重新选择")
			}
			if errs := validation.IsDNS1123Label(in.Namespace); len(errs) > 0 {
				return nil, errx.Validation("名称空间不合法（须符合 RFC1123）: " + strings.Join(errs, "; "))
			}
		}
	}
	var projectID *string
	if in.ProjectID != nil {
		pid := strings.TrimSpace(*in.ProjectID)
		if pid != "" {
			resolvedPID, perr := s.validateProjectGroupID(ctx, pid)
			if perr != nil {
				return nil, perr
			}
			projectID = &resolvedPID
		}
	}
	app := &model.Application{
		Name:                 in.Name,
		GitRepo:              in.GitRepo,
		ProjectID:            projectID,
		DockerfilePath:       in.DockerfilePath,
		DockerfileSource:     strings.TrimSpace(in.DockerfileSource),
		BuildTemplateID:      strings.TrimSpace(in.BuildTemplateID),
		BuildTemplateVersion: in.BuildTemplateVersion,
		BuildTemplateParams:  in.BuildTemplateParams,
		DockerfileInline:     in.DockerfileInline,
		DefaultReplicas:      in.DefaultReplicas,
		CPURequest:           strings.TrimSpace(in.CPURequest),
		MemoryRequest:        strings.TrimSpace(in.MemoryRequest),
		CPULimit:             strings.TrimSpace(in.CPULimit),
		MemoryLimit:          strings.TrimSpace(in.MemoryLimit),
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
	// 先在开启数据库事务前完成外部 GitLab I/O（15s 预算），避免慢网络请求长时间占用 Postgres 连接与行锁
	app.ID = model.NewUUID()
	var preparedBinding *model.ApplicationGitOpsBinding
	if !isHostEnv && s.gitlabs != nil && targetEnv != nil {
		initCtx, initCancel := context.WithTimeout(ctx, 15*time.Second)
		row, initErr := s.initializeEnvGitOps(initCtx, app, targetEnv, GreenfieldOptions{
			Namespace: in.Namespace, CPURequest: in.CPURequest, MemoryRequest: in.MemoryRequest,
			CPULimit: in.CPULimit, MemoryLimit: in.MemoryLimit,
			ServicePort: int32(in.ServicePort), CreateService: in.CreateService,
			IngressHost: in.IngressHost, IngressClass: in.IngressClass,
		}, operator)
		initCancel()
		if initErr != nil {
			return nil, initErr
		}
		row.ApplicationID = app.ID
		if s.gitopsBindings != nil {
			if err := s.ensureBindingUnique(ctx, targetEnv, row); err != nil {
				return nil, err
			}
		}
		preparedBinding = row
	}
	if err := s.apps.CreateWithOwner(ctx, app, operatorID, func(tx *gorm.DB) error {
		// Host 型环境（非 K8s Docker 主机发布）：跳过 GitOps 仓库初始化，登记轻量环境绑定，
		// 并一步初始化标准 3 节点 DAG 流水线（git_clone → buildkit → ssh_deploy），创建完即可直接发版
		if isHostEnv {
			binding := &model.ApplicationGitOpsBinding{
				ApplicationID: app.ID,
				EnvironmentID: targetEnv.ID,
			}
			if err := tx.Create(binding).Error; err != nil {
				return err
			}
			eid := targetEnv.ID
			p := &model.Pipeline{
				ApplicationID: app.ID,
				EnvironmentID: &eid,
				Provider:      model.PipelineProviderDAG,
			}
			if err := tx.Create(p).Error; err != nil {
				return err
			}
			nodes, err := buildInitialHostDAGNodes(tx, p.ID, app, targetEnv, in.HostDeployConfig)
			if err != nil {
				return err
			}
			for i := range nodes {
				if err := tx.Create(&nodes[i]).Error; err != nil {
					return err
				}
			}
			return nil
		}
		if s.gitlabs == nil {
			return nil
		}
		if preparedBinding != nil && s.gitopsBindings != nil {
			preparedBinding.ApplicationID = app.ID
			if err := s.gitopsBindings.UpsertTx(ctx, tx, preparedBinding); err != nil {
				return err
			}
		}
		// S16：同步初始化 K8s 标准 3 节点 DAG 流水线（git_clone → buildkit → argocd_deploy），
		// 仅在目标环境明确且流水线表可用时写入，做到「创建完即可从代码一键构建发布」
		if targetEnv != nil && s.hasTable(tx, &model.Pipeline{}, "pipelines") && s.hasTable(tx, &model.PipelineNode{}, "pipeline_nodes") {
			eid := targetEnv.ID
			p := &model.Pipeline{
				ApplicationID: app.ID,
				EnvironmentID: &eid,
				Provider:      model.PipelineProviderDAG,
			}
			if err := tx.Create(p).Error; err != nil {
				return err
			}
			nodes := buildInitialK8sDAGNodes(p.ID, app, targetEnv)
			for i := range nodes {
				if err := tx.Create(&nodes[i]).Error; err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	s.notifyEnvCountsChanged()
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
	// 多环境绑定：详情按（应用×环境）返回全部 GitOps 绑定，前端按当前页签选择；
	// 读失败 fail closed，避免页面把“读取失败”误显示为“本环境无绑定”
	if s.gitopsBindings != nil {
		rows, err := s.gitopsBindings.ListByApp(ctx, app.ID)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			bindings := make([]*model.GitOpsBinding, 0, len(rows))
			for i := range rows {
				bindings = append(bindings, rows[i].ToBinding())
			}
			app.GitOpsBindings = bindings
		}
	}
	// 详情接口与列表接口对齐：装配部署位置（普通应用部署记录/接管应用 binding）与所属项目组名
	if err := s.apps.AttachDeploymentLocationsByID(ctx, app); err != nil {
		return nil, err
	}
	if err := s.apps.AttachProjectNameByID(ctx, app); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s.loadDeploymentConfig(ctx, app)
	return app, nil
}

// ApplicationListOptions 列表装配选项：with_runtime 开启运行状态装配（含全局健康计数），
// with_matrix 开启多环境版本矩阵装配，status 进一步按健康状态过滤（healthy / unhealthy / sleeping）
type ApplicationListOptions struct {
	WithRuntime bool
	WithMatrix  bool
	Status      string
}

func (s *ApplicationService) List(ctx context.Context, filter repository.ApplicationListFilter, opts ApplicationListOptions) (*repository.ApplicationListResult, error) {
	if !opts.WithRuntime {
		result, err := s.apps.List(ctx, filter)
		if err != nil {
			return nil, err
		}
		s.loadDeploymentConfigs(ctx, result.Items)
		if lerr := s.apps.AttachLatestDeployments(ctx, result.Items); lerr != nil {
			logger.WithCtx(ctx).Warn("装配应用最近发布摘要失败", zap.Error(lerr))
		}
		if opts.WithMatrix {
			if merr := s.attachEnvVersionMatrix(ctx, result.Items); merr != nil {
				logger.WithCtx(ctx).Warn("装配应用多环境版本矩阵失败", zap.Error(merr))
			}
		}
		return result, nil
	}
	if opts.Status != "" && opts.Status != model.RuntimeHealthy && opts.Status != model.RuntimeUnhealthy && opts.Status != model.RuntimeSleeping {
		return nil, errx.Validation("status 仅支持 healthy / unhealthy / sleeping")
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
	pageItems := filtered[start:end]
	if lerr := s.apps.AttachLatestDeployments(ctx, pageItems); lerr != nil {
		logger.WithCtx(ctx).Warn("装配应用最近发布摘要失败", zap.Error(lerr))
	}
	if opts.WithMatrix {
		if merr := s.attachEnvVersionMatrix(ctx, pageItems); merr != nil {
			logger.WithCtx(ctx).Warn("装配应用多环境版本矩阵失败", zap.Error(merr))
		}
	}
	return &repository.ApplicationListResult{
		Items:        pageItems,
		Total:        int64(len(filtered)),
		Page:         page,
		PageSize:     pageSize,
		StatusCounts: counts,
	}, nil
}

// ListDeploymentLocationOptions 应用部署位置筛选选项（应用管理下拉数据源）；
// environmentID 非空时命名空间选项只取该环境的部署位置（首页环境→命名空间级联）
func (s *ApplicationService) ListDeploymentLocationOptions(ctx context.Context, memberUserID string, memberIsAdmin bool, environmentID string) (*repository.DeploymentLocationOptions, error) {
	return s.apps.ListDeploymentLocationOptions(ctx, memberUserID, memberIsAdmin, environmentID)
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
	if in.DefaultReplicas != nil || in.CPURequest != nil || in.MemoryRequest != nil || in.CPULimit != nil || in.MemoryLimit != nil {
		return nil, errx.Validation("副本数和资源限制请通过部署配置表单修改并同步到 Git YAML")
	}
	const saveBudget = 20 * time.Second
	deadline := time.Now().Add(saveBudget)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	until, release, err := claimApplicationWrite(ctx, s.apps, id, deadline, false)
	if err != nil {
		return nil, err
	}
	defer release()
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	hasGitOpsBinding := app.GitOps != nil || len(app.GitOpsBindings) > 0
	if !hasGitOpsBinding && s.gitopsBindings != nil {
		if rows, berr := s.gitopsBindings.ListByApp(ctx, app.ID); berr == nil && len(rows) > 0 {
			hasGitOpsBinding = true
		}
	}
	if hasGitOpsBinding && in.Name != nil && strings.TrimSpace(*in.Name) != app.Name {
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
		// GitOps 托管（含存量导入纯镜像）应用允许无源码仓库：部署走镜像 Tag，源码构建在缺仓库时由构建入口明确报错
		if gitRepo == "" && !hasGitOpsBinding {
			return nil, errx.Validation("Git 仓库地址不能为空")
		}
		app.GitRepo = gitRepo
	}
	if in.ClearProjectID {
		app.ProjectID = nil
	} else if in.ProjectID != nil {
		pid := strings.TrimSpace(*in.ProjectID)
		if pid == "" {
			app.ProjectID = nil
		} else {
			resolvedPID, perr := s.validateProjectGroupID(ctx, pid)
			if perr != nil {
				return nil, perr
			}
			app.ProjectID = &resolvedPID
		}
	}
	// 镜像仓库与 Dockerfile 已按环境隔离（build-config），应用级字段仅作创建初始值
	if err := s.apps.Update(ctx, app, until); err != nil {
		return nil, err
	}
	_ = s.apps.AttachProjectNameByID(ctx, app)
	s.loadDeploymentConfig(ctx, app)
	return app, nil
}

// ListImageTags 从应用的镜像仓库拉取 Tag 列表，按推送时间倒序，默认最多 50 个；
// envID 非空时按该环境的构建配置定位仓库（回退应用级初始值）
func (s *ApplicationService) ListImageTags(ctx context.Context, id, envID string, limit int) ([]registry.TagInfo, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	// 指定环境时必须真实存在：非法/未知环境不再静默回退应用级配置
	if strings.TrimSpace(envID) != "" {
		if _, err := s.requireEnvForBuildConfig(ctx, envID); err != nil {
			return nil, err
		}
	}
	cfg, err := s.effectiveBuildConfig(ctx, app, envID)
	if err != nil {
		return nil, err
	}
	probe := *app
	probe.RegistryType = cfg.RegistryType
	probe.RegistryURL = cfg.RegistryURL
	probe.RegistryProject = cfg.RegistryProject
	probe.RegistryCredentialID = cfg.RegistryCredentialID
	// 绑定环境优先按 GitOps 清单主容器实际镜像仓库拉取远端 Tag（不可达时回退构建配置）
	var envClient registry.Client
	var envRepo string
	targetEnvID := strings.TrimSpace(envID)
	if targetEnvID == "" && s.gitopsBindings != nil {
		if rows, berr := s.gitopsBindings.ListByApp(ctx, app.ID); berr == nil && len(rows) == 1 {
			targetEnvID = rows[0].EnvironmentID
		}
	}
	if targetEnvID != "" && s.gitopsBindings != nil {
		if row, berr := s.gitopsBindings.Find(ctx, app.ID, targetEnvID); berr == nil && row != nil {
			if c, r, cerr := s.envImageClient(ctx, app, targetEnvID); cerr == nil && c != nil && r != "" {
				envClient, envRepo = c, r
			}
		}
	}
	if probe.RegistryType == "" && envClient == nil {
		return nil, errx.Validation("应用未配置镜像仓库类型，请先在环境构建配置中设置 registry_type")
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
	if envClient != nil {
		client, prefix = envClient, envRepo
		clientKey = "env|" + envID + "|" + envRepo
	} else if probe.RegistryCredentialID != "" {
		cred, credErr := s.creds.FindByID(ctx, probe.RegistryCredentialID)
		if credErr != nil {
			if errors.Is(credErr, model.ErrCredentialNotFound) {
				return nil, errx.Validation("应用关联的镜像凭证不存在，请重新选择")
			}
			return nil, credErr
		}
		registryURL, urlErr := applicationRegistryURL(probe.RegistryURL, cred.RegistryURL)
		if urlErr != nil {
			return nil, urlErr
		}
		client, prefix, err = registry.ClientForCredential(registry.CredentialParams{
			Type:                  cred.Type,
			RegistryURL:           registryURL,
			Username:              cred.Username,
			Secret:                cred.Secret,
			Region:                cred.Region,
			ProjectID:             cred.ProjectID,
			InsecureSkipTLSVerify: cred.InsecureSkipTLSVerify,
		})
		clientKey = "cred|" + cred.ID
	} else {
		client, prefix, err = s.registry.ClientFor(probe.RegistryType, probe.RegistryURL)
		clientKey = "global|" + probe.RegistryType + "|" + probe.RegistryURL
	}
	if err != nil {
		return nil, errx.Validation(err.Error())
	}
	repo := registry.JoinRepo(prefix, probe.Name)
	if envClient != nil {
		repo = prefix
	}
	cacheKey := probe.ID + "|" + envID + "|" + clientKey + "|" + repo + "|" + strconv.Itoa(limit)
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
	// CleanupArgoEnvIDs / CleanupGitEnvIDs 可选实时清理：勾选 CleanupGitEnvIDs 的环境强制先摘除 ArgoCD 应用再删 Git 目录
	CleanupArgoEnvIDs []string
	CleanupGitEnvIDs  []string
	// CleanupConfirmed 防误删确认：必须等于应用名
	CleanupConfirmed string
	// DestroyWorkload / ConfirmName 可选：仅管理员显式传入 DestroyWorkload=true 且 ConfirmName==app.Name 时级联销毁集群资源
	DestroyWorkload bool
	ConfirmName     string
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
		if len(in.CleanupArgoEnvIDs) > 0 || len(in.CleanupGitEnvIDs) > 0 {
			if err := s.deleteWithLiveCleanup(ctx, id, in); err != nil {
				return err
			}
			s.notifyEnvCountsChanged()
			return nil
		}
		if err := s.apps.Delete(ctx, id); err != nil {
			return err
		}
		s.notifyEnvCountsChanged()
		return nil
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
	s.notifyEnvCountsChanged()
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

// ---- 实时可选清理：自建 GitOps 应用删除时按当前绑定同步清理 ArgoCD 应用与 GitOps 目录 ----
// 11-24 曾暂停无清单的自动清理（接管对齐期间平台库与真实 ArgoCD 对象存在错位风险）；
// 本路径恢复该能力但加三重闸：管理员或运维 + 输入应用名确认 + 删除前逐字段校验 ArgoCD
// 对象与平台绑定一致（repoURL/path/project/valueFiles/destination 不一致一律保留）。

// canLiveCleanupUser 实时清理允许管理员与运维角色（含多角色并集）执行
func canLiveCleanupUser(u middleware.CurrentUser) bool {
	return u.IsAdmin() || u.HasRole(model.RoleOps)
}

type LiveCleanupTarget struct {
	EnvironmentID   string `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	ArgoApp         string `json:"argo_app"`
	Project         string `json:"project"`
	Namespace       string `json:"namespace"`
	RepoURL         string `json:"repo_url"`
	KustomizePath   string `json:"kustomize_path,omitempty"`
	ValuesDir       string `json:"values_dir"`
	ValuesPath      string `json:"values_path"`
	Revision        string `json:"revision"`
}

type LiveCleanupPreview struct {
	Targets []LiveCleanupTarget `json:"targets"`
	// Blocked 非空表示该应用不可选实时清理（接管/历史清单应用走原清单核验收尾）
	Blocked string `json:"blocked,omitempty"`
}

// LiveCleanupTargets 预览当前可实时清理的目标（不访问 ArgoCD，纯绑定推导）
func (s *ApplicationService) LiveCleanupTargets(ctx context.Context, id string) (*LiveCleanupPreview, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if len(app.DeletionPlan) != 0 || app.DeletionPlan != nil {
		return &LiveCleanupPreview{Targets: []LiveCleanupTarget{}, Blocked: "历史清单应用请走原清单核验收尾"}, nil
	}
	targets, err := s.liveCleanupTargets(ctx, app)
	if err != nil {
		return nil, err
	}
	return &LiveCleanupPreview{Targets: targets}, nil
}

func managedEnvAppDirFromBinding(b *model.GitOpsBinding, envName, appName string) (string, bool) {
	if b == nil {
		return "", false
	}
	for _, candidate := range []string{
		strings.TrimSpace(b.KustomizePath),
		strings.TrimSpace(b.ValuesPath),
		path.Dir(strings.TrimSpace(b.ValuesPath)),
	} {
		if candidate != "" && candidate != "." && kustomize.IsManagedEnvAppDir(candidate, envName, appName) {
			return path.Clean(strings.Trim(candidate, "/")), true
		}
	}
	return "", false
}

// liveCleanupTargets 从按环境绑定行（及兼容主绑定）推导可清理的受管 envs/<env>/<app> 目标
func (s *ApplicationService) liveCleanupTargets(ctx context.Context, app *model.Application) ([]LiveCleanupTarget, error) {
	bindings := make([]*model.GitOpsBinding, 0, 4)
	if s.gitopsBindings != nil {
		rows, err := s.gitopsBindings.ListByApp(ctx, app.ID)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			bindings = append(bindings, rows[i].ToBinding())
		}
	}
	if app.GitOps != nil && strings.TrimSpace(app.GitOps.EnvironmentID) != "" {
		bindings = append(bindings, app.GitOps)
	}
	seen := map[string]bool{}
	targets := make([]LiveCleanupTarget, 0, len(bindings))
	for _, b := range bindings {
		envID := strings.TrimSpace(b.EnvironmentID)
		if envID == "" || seen[envID] {
			continue
		}
		seen[envID] = true
		env, err := s.envs.FindByID(ctx, envID)
		if err != nil || env == nil || !env.IsActive || env.IsHost() {
			continue
		}
		dir, ok := managedEnvAppDirFromBinding(b, env.Name, app.Name)
		if !ok || strings.TrimSpace(b.RepoURL) == "" || strings.TrimSpace(b.Revision) == "" {
			continue
		}
		name := strings.TrimSpace(b.ArgoCDApplication)
		if name == "" {
			name = ArgoCDApplicationName(app.Name, env.Name)
		}
		project := strings.TrimSpace(b.Project)
		if project == "" {
			project = env.EffectiveArgoCDProject()
		}
		ns := strings.TrimSpace(b.Namespace)
		if ns == "" {
			ns = app.Name
		}
		targets = append(targets, LiveCleanupTarget{
			EnvironmentID:   envID,
			EnvironmentName: env.Name,
			ArgoApp:         name,
			Project:         project,
			Namespace:       ns,
			RepoURL:         b.RepoURL,
			KustomizePath:   dir,
			ValuesDir:       dir,
			ValuesPath:      path.Join(dir, "kustomization.yaml"),
			Revision:        b.Revision,
		})
	}
	return targets, nil
}

// deleteWithLiveCleanup 在触碰任何外部系统（ArgoCD/GitLab）前先占位并校验应用空闲
// （无在途部署、流水线运行、外部写或接管绑定），随后按序清理 ArgoCD/Git 并原子完成软删
func (s *ApplicationService) deleteWithLiveCleanup(ctx context.Context, id string, in DeleteApplicationInput) error {
	if !canLiveCleanupUser(in.User) {
		return errx.Forbidden("实时清理仅管理员或运维可用；可仅删除平台记录")
	}
	opCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	deadline, _ := opCtx.Deadline()
	until := deadline.Add(appWriteReleaseGrace).Truncate(time.Microsecond)
	if err := s.apps.ClaimLiveCleanup(opCtx, id, until); err != nil {
		return err
	}
	finished := false
	defer func() {
		if finished {
			return
		}
		releaseCtx, releaseCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer releaseCancel()
		if err := s.apps.ReleaseExternalWrite(releaseCtx, id, until); err != nil {
			logger.WithCtx(releaseCtx).Warn("释放应用实时清理租约失败", zap.String("application_id", id), zap.Error(err))
		}
	}()
	if err := s.cleanupLiveTargets(opCtx, id, in); err != nil {
		return err
	}
	if err := s.apps.FinishLiveCleanupDelete(opCtx, id, until); err != nil {
		return err
	}
	finished = true
	return nil
}

// cleanupLiveTargets 执行勾选环境的实时清理；严格执行 §1.3 #6 红线：
// 任何勾选清理 Git 目录（CleanupGitEnvIDs）的环境必须先摘除 ArgoCD Application 并确认 CR 已消失（404），
// 绝不允许在 ArgoCD 仍存活时删除 GitLab envs/<env>/<app>/ 触发 Prune 误杀线上业务！
func (s *ApplicationService) cleanupLiveTargets(ctx context.Context, id string, in DeleteApplicationInput) error {
	if !canLiveCleanupUser(in.User) {
		return errx.Forbidden("实时清理仅管理员或运维可用；可仅删除平台记录")
	}
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return errx.NotFound("应用不存在")
		}
		return err
	}
	confirmedName := strings.TrimSpace(in.CleanupConfirmed)
	if confirmedName == "" {
		confirmedName = strings.TrimSpace(in.ConfirmName)
	}
	if confirmedName != app.Name {
		return errx.Validation("请输入应用名确认实时清理")
	}
	cascade := false
	if in.DestroyWorkload {
		if !in.User.IsAdmin() {
			return errx.Forbidden("仅管理员可执行销毁集群工作负载的级联删除")
		}
		destroyConfirm := strings.TrimSpace(in.ConfirmName)
		if destroyConfirm == "" {
			destroyConfirm = strings.TrimSpace(in.CleanupConfirmed)
		}
		if destroyConfirm != app.Name {
			return errx.Validation("级联销毁集群工作负载须输入完整应用名确认: " + app.Name)
		}
		cascade = true
	}
	if len(app.DeletionPlan) != 0 || app.DeletionPlan != nil {
		return errx.Conflict("历史清单应用请走原清单核验收尾，不能实时清理")
	}
	targets, err := s.liveCleanupTargets(ctx, app)
	if err != nil {
		return err
	}
	selected := make([]LiveCleanupTarget, 0, len(in.CleanupArgoEnvIDs)+len(in.CleanupGitEnvIDs))
	byEnv := make(map[string]LiveCleanupTarget, len(targets))
	for _, t := range targets {
		byEnv[t.EnvironmentID] = t
	}
	wantArgo := make(map[string]bool, len(in.CleanupArgoEnvIDs)+len(in.CleanupGitEnvIDs))
	for _, envID := range in.CleanupArgoEnvIDs {
		if _, ok := byEnv[envID]; !ok {
			return errx.Conflict("勾选的环境没有可选清理目标")
		}
		if wantArgo[envID] {
			continue
		}
		wantArgo[envID] = true
		selected = append(selected, byEnv[envID])
	}
	wantGit := make(map[string]bool, len(in.CleanupGitEnvIDs))
	for _, envID := range in.CleanupGitEnvIDs {
		if _, ok := byEnv[envID]; !ok {
			return errx.Conflict("勾选的环境没有可选清理目标")
		}
		if wantGit[envID] {
			continue
		}
		wantGit[envID] = true
		// §1.3 #6 安全红线：删 Git 目录前强制先摘除该环境 ArgoCD Application
		if !wantArgo[envID] {
			wantArgo[envID] = true
			selected = append(selected, byEnv[envID])
		}
	}
	if len(selected) == 0 {
		return errx.Validation("请勾选要清理的环境")
	}

	audit, err := newLiveCleanupAudit(ctx, in.User, model.AuditApplicationLiveCleanup, "application", id, in.Reason, in.IP)
	if err != nil {
		return err
	}
	opCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	// 第一阶段：遵循「① 先删除 ArgoCD Application（默认 cascade=false 非级联）并确认 404 不存在 → ② 再清理 GitLab envs/<env>/<app>/ 全部文件」
	// 防止先删 Git 目录触发在途 ArgoCD Prune 级联销毁集群运行负载。
	deletedArgo := make([]string, 0, len(selected))
	waitBudget := 10 * time.Second
	if cascade {
		waitBudget = 30 * time.Second
	}
	for _, t := range selected {
		if !wantArgo[t.EnvironmentID] {
			continue
		}
		env, err := s.envs.FindByID(opCtx, t.EnvironmentID)
		if err != nil || env == nil {
			return errx.Conflict("目标环境不可用，应用未删除：" + t.EnvironmentName)
		}
		if strings.TrimSpace(env.ArgoCDURL) == "" || s.argo == nil {
			continue
		}
		client := s.argo(env)
		live, err := client.GetApplicationInProject(opCtx, t.ArgoApp, t.Project)
		if errors.Is(err, argocd.ErrApplicationAbsent) || errors.Is(err, argocd.ErrApplicationNotFound) {
			deletedArgo = append(deletedArgo, t.ArgoApp)
			continue
		} else if err != nil {
			return errx.Conflict("ArgoCD 应用读取失败，应用未删除：" + t.ArgoApp + "：" + err.Error())
		}
		if _, err := validateLiveCleanupManifest(live, t, app.Name); err != nil {
			return err
		}
		if err := client.DeleteApplicationWithCascade(opCtx, t.ArgoApp, t.Project, cascade); err != nil {
			return errx.Conflict("ArgoCD 应用删除失败，应用未删除：" + t.ArgoApp + "：" + err.Error())
		}
		if err := confirmLiveCleanupArgoAbsentWait(opCtx, client, t.ArgoApp, t.Project, waitBudget); err != nil {
			return err
		}
		deletedArgo = append(deletedArgo, t.ArgoApp)
	}

	// 第二阶段：GitOps 目录（envs/<env>/<app>/），按仓库+分支加锁串行化提交；仅勾选「删 Git 目录」的环境，
	// 保留文件时同名应用重建可直接复用（initializeEnvGitOps 校验通过不覆盖）
	deletedFiles := make([]string, 0, 8)
	byRepo := map[string][]LiveCleanupTarget{}
	for _, t := range selected {
		if !wantGit[t.EnvironmentID] {
			continue
		}
		byRepo[gitopsLockTarget(t.RepoURL, t.Revision)] = append(byRepo[gitopsLockTarget(t.RepoURL, t.Revision)], t)
	}
	for lockKey, group := range byRepo {
		files, err := s.cleanupLiveRepoFiles(opCtx, app, lockKey, group, in.User.Username)
		if err != nil {
			return err
		}
		deletedFiles = append(deletedFiles, files...)
	}

	// 审计：两阶段动作与涉及对象留痕（幂等重试时含已清理项）
	if s.audits != nil {
		audit.Detail = model.JSONValue{"reason": strings.TrimSpace(in.Reason),
			"cleanup_argo_envs": in.CleanupArgoEnvIDs, "cleanup_git_envs": in.CleanupGitEnvIDs,
			"argo_apps": deletedArgo, "values_files": deletedFiles}
		audit.ActorUsername, audit.ActorRole = in.User.Username, in.User.Role
		if err := s.audits.Create(opCtx, audit); err != nil {
			logger.WithCtx(ctx).Warn("实时清理审计写入失败", zap.String("application_id", id), zap.Error(err))
		}
	}
	return nil
}

func confirmLiveCleanupArgoAbsent(ctx context.Context, client *argocd.Client, name, project string) error {
	return confirmLiveCleanupArgoAbsentWait(ctx, client, name, project, 10*time.Second)
}

func confirmLiveCleanupArgoAbsentWait(ctx context.Context, client *argocd.Client, name, project string, maxWait time.Duration) error {
	if maxWait <= 0 {
		maxWait = 10 * time.Second
	}
	deadline := time.Now().Add(maxWait)
	interval := 150 * time.Millisecond
	for {
		_, err := client.GetApplicationInProject(ctx, name, project)
		if errors.Is(err, argocd.ErrApplicationAbsent) || errors.Is(err, argocd.ErrApplicationNotFound) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return errx.Conflict("无法确认 ArgoCD 应用已删除，已中止 GitOps 目录清理以保护线上资源：" + name)
		}
		select {
		case <-ctx.Done():
			return errx.Conflict("等待确认 ArgoCD 应用删除超时，GitOps 目录未清理：" + name)
		case <-time.After(interval):
		}
		if interval < 500*time.Millisecond {
			interval += 100 * time.Millisecond
		}
	}
}

// cleanupLiveRepoFiles 持有 GitOps 仓库分布式/进程锁后删除该仓库下勾选环境的 envs/<env>/<app>/ 全部文件
func (s *ApplicationService) cleanupLiveRepoFiles(ctx context.Context, app *model.Application, lockKey string, group []LiveCleanupTarget, operator string) ([]string, error) {
	client, projectID, err := s.gitopsClientForRepo(ctx, group[0].RepoURL)
	if err != nil {
		return nil, err
	}
	lockCtx, release, err := lockGitOpsRepo(ctx, s.gitOpsLocker, lockKey)
	if err != nil {
		return nil, err
	}
	defer release()
	gitCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()

	deletedFiles := make([]string, 0, 8)
	for _, t := range group {
		if !kustomize.IsManagedEnvAppDir(t.ValuesDir, t.EnvironmentName, app.Name) {
			return nil, errx.Conflict("GitOps 目录不是标准受管目录，拒绝清理：" + t.ValuesDir)
		}
		blobPaths, err := listEnvAppDirBlobs(gitCtx, client, projectID, t.ValuesDir, t.Revision)
		if err != nil {
			if errors.Is(err, gitlab.ErrNotFound) {
				continue
			}
			return nil, errx.Conflict("GitOps 目录读取失败，应用未删除：" + t.ValuesDir + "：" + err.Error())
		}
		if len(blobPaths) == 0 {
			continue
		}
		actions := make([]gitlab.CommitAction, 0, len(blobPaths))
		for _, p := range blobPaths {
			actions = append(actions, gitlab.CommitAction{Action: "delete", FilePath: p})
		}
		msg := kustomize.FormatCommitMessage("cleanup", t.EnvironmentName, app.Name, "remove kustomize manifests on application delete", operator)
		if _, err := client.CommitFiles(gitCtx, projectID, t.Revision, msg, actions); err != nil {
			return nil, errx.Conflict("GitOps 目录删除失败，应用未删除：" + t.ValuesDir + "：" + err.Error())
		}
		deletedFiles = append(deletedFiles, blobPaths...)
	}
	return deletedFiles, nil
}

// validateLiveCleanupManifest 校验 ArgoCD Application 清单的 project、UID、repoURL、namespace
// 以及受管 Kustomize 目录 source.path（必须通过 kustomize.IsManagedEnvAppDir 精确命中 envs/<env>/<app>）
func validateLiveCleanupManifest(live map[string]any, t LiveCleanupTarget, appName string) (string, error) {
	meta, _ := live["metadata"].(map[string]any)
	if name, _ := meta["name"].(string); name != "" && name != t.ArgoApp {
		return "", errx.Conflict("ArgoCD 应用与平台绑定不一致，已保留：" + t.ArgoApp)
	}
	spec, _ := live["spec"].(map[string]any)
	if sources, _ := spec["sources"].([]any); len(sources) > 0 {
		return "", errx.Conflict("ArgoCD 应用与平台绑定不一致，已保留：" + t.ArgoApp)
	}
	source, _ := spec["source"].(map[string]any)
	dest, _ := spec["destination"].(map[string]any)
	repoURL, _ := source["repoURL"].(string)
	srcPath, _ := source["path"].(string)
	project, _ := live["project"].(string)
	if project == "" {
		project, _ = spec["project"].(string)
	}
	ns, _ := dest["namespace"].(string)
	if canonicalRepoURL(repoURL) != canonicalRepoURL(t.RepoURL) ||
		!kustomize.IsManagedEnvAppDir(srcPath, t.EnvironmentName, appName) ||
		path.Clean(strings.Trim(srcPath, "/")) != t.ValuesDir ||
		project != t.Project || ns != t.Namespace {
		return "", errx.Conflict("ArgoCD 应用与平台绑定不一致，已保留：" + t.ArgoApp)
	}
	uid, _ := meta["uid"].(string)
	if uid == "" {
		return "", errx.Conflict("ArgoCD 应用缺少可核验的 UID，已保留：" + t.ArgoApp)
	}
	return uid, nil
}
