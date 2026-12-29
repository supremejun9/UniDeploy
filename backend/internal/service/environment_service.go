package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/sshclient"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

var envNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// probeHealthTimeout 单环境周期探活超时：K8s Discovery（5s×最多 3 次重试）与
// ArgoCD（15s HTTP 超时）串行执行，取两者最坏路径之和留余量，
// 避免单个环境网络挂死拖住整轮探活
const probeHealthTimeout = 45 * time.Second

// probeConcurrency 周期探活并发度（E5 发现 35）：串行探测时不可达环境耗满
// 单环境超时，30 环境一轮 15 min+ 远超 5 min 单轮预算，10 min 内只能探到
// 7 个、其余环境健康状态长期陈旧。有界并发后最坏 4 波 × 45 s ≈ 3 min，
// 整轮在预算内完成
const probeConcurrency = 8

type EnvironmentService struct {
	envs        *repository.EnvironmentRepository
	deploys     *repository.DeploymentRepository
	apps        *repository.ApplicationRepository
	users       *repository.UserRepository
	deployHosts *repository.DeployHostRepository
	// countsCache 环境列表 counts 装配缓存（List 专用，60s TTL）：环境列表页
	// 高频刷新时避免每次执行两个批量计数 SQL。查询失败不上抛缓存
	// （put 仅在计数成功后调用）
	countsCache *simpleTTLCache[*model.EnvironmentCounts]
}

// SetDeployHosts 注入部署主机仓储（Host 型环境探活用）
func (s *EnvironmentService) SetDeployHosts(r *repository.DeployHostRepository) {
	s.deployHosts = r
}

// InvalidateCountsCache 清空环境关联统计缓存（应用增删/换绑环境后调用，避免列表按钮滞后）
func (s *EnvironmentService) InvalidateCountsCache() {
	s.countsCache.clear()
}

func NewEnvironmentService(envs *repository.EnvironmentRepository, deploys *repository.DeploymentRepository, apps *repository.ApplicationRepository, users *repository.UserRepository) *EnvironmentService {
	return &EnvironmentService{envs: envs, deploys: deploys, apps: apps, users: users, countsCache: newSimpleTTLCache[*model.EnvironmentCounts](60*time.Second, 512)}
}

type CreateEnvironmentInput struct {
	Name                    string
	EnvType                 string
	HostTags                []string
	BuildEnvID              string
	K8sClusterURL           string
	KubeconfigB64           string
	ArgoCDURL               string
	ArgoCDToken             string
	ArgoCDDestinationServer string
	ArgoCDProject           string
	GitOpsRepoID            string
	GitOpsBranch            string
	RegistryURL             string
	IsActive                bool
	RequireApproval         bool
	DefaultApprovers        []string
	// ApprovalStepsConfig 多级审批链配置（R22，可空）：非空时覆盖单级 default_approvers
	ApprovalStepsConfig model.ApprovalStepConfigList
	// 回滚审批开关：默认 false（免审批回滚）
	RollbackRequireApproval bool
	// 生产环境标记：未显式传入时按非生产处理（不再按名称含 prod 推断，
	// 存量行已由迁移 0015 回填；旧脚本依赖推断的行为变更记 Warn 提示）
	IsProduction                *bool
	DefaultRegistryCredentialID string
	DefaultRegistryProject      string
	DefaultNamespace            string
	DefaultPipelineTemplateID   string
	SortOrder                   int
	PromoteFromEnvID            string
	AllowCreateNamespace        *bool
	AllowPodExec                bool
	IsFrozen                    bool
	FreezeReason                string
	AllowedDeployRoles          []string
	RequirePromotedArtifact     bool
	KubeconfigExpiresAt         *time.Time
	BuildkitMode                string
	BuildkitDaemonAddr          string
	AutoArchiveGitTag           bool
	ArchiveGitTagPrefix         string
	AutoSleepEnabled            bool
	AutoSleepCron               string
	AutoWakeCron                string
}

type UpdateEnvironmentInput struct {
	Name                        *string
	EnvType                     *string
	HostTags                    *[]string
	BuildEnvID                  *string
	K8sClusterURL               *string
	KubeconfigB64               *string
	ArgoCDURL                   *string
	ArgoCDToken                 *string
	ArgoCDDestinationServer     *string
	ArgoCDProject               *string
	GitOpsRepoID                *string
	GitOpsBranch                *string
	RegistryURL                 *string
	IsActive                    *bool
	RequireApproval             *bool
	DefaultApprovers            *[]string
	ApprovalStepsConfig         *model.ApprovalStepConfigList
	RollbackRequireApproval     *bool
	IsProduction                *bool
	DefaultRegistryCredentialID *string
	DefaultRegistryProject      *string
	DefaultNamespace            *string
	DefaultPipelineTemplateID   *string
	SortOrder                   *int
	PromoteFromEnvID            *string
	AllowCreateNamespace        *bool
	AllowPodExec                *bool
	IsFrozen                    *bool
	FreezeReason                *string
	AllowedDeployRoles          *[]string
	RequirePromotedArtifact     *bool
	KubeconfigExpiresAt         *time.Time
	ClearKubeconfigExpiresAt    bool
	BuildkitMode                *string
	BuildkitDaemonAddr          *string
	AutoArchiveGitTag           *bool
	ArchiveGitTagPrefix         *string
	AutoSleepEnabled            *bool
	AutoSleepCron               *string
	AutoWakeCron                *string
}

type ConnectionComponentResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Version string `json:"version,omitempty"`
}

type ConnectionTestResult struct {
	K8s    ConnectionComponentResult  `json:"k8s"`
	ArgoCD ConnectionComponentResult  `json:"argocd"`
	Hosts  *ConnectionComponentResult `json:"hosts,omitempty"`
}

func (s *EnvironmentService) Create(ctx context.Context, in CreateEnvironmentInput) (*model.Environment, error) {
	envType := strings.TrimSpace(in.EnvType)
	if envType == "" {
		envType = model.EnvTypeGitOps
	}
	if !model.IsValidEnvType(envType) {
		return nil, errx.Validation("环境类型仅支持 gitops 或 host")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errx.Validation("环境名称不能为空")
	}
	if !envNamePattern.MatchString(name) {
		return nil, errx.Validation("环境名称仅支持小写字母、数字与中划线（如 dev/test/staging/prod）")
	}

	var kubeconfig string
	var buildEnvID *string
	var promoteFromEnvID *string
	if bid := strings.TrimSpace(in.BuildEnvID); bid != "" {
		resolved, err := s.validateBuildEnvID(ctx, bid, "")
		if err != nil {
			return nil, err
		}
		buildEnvID = &resolved
	}
	if pid := strings.TrimSpace(in.PromoteFromEnvID); pid != "" {
		resolved, err := s.validatePromoteFromEnvID(ctx, pid, "")
		if err != nil {
			return nil, err
		}
		promoteFromEnvID = &resolved
	}
	destServer := strings.TrimSpace(in.ArgoCDDestinationServer)
	if destServer == "" {
		destServer = model.DefaultArgoCDDestinationServer
	}
	argoProject := strings.TrimSpace(in.ArgoCDProject)
	if argoProject == "" {
		argoProject = model.DefaultArgoCDProject
	}
	if envType == model.EnvTypeGitOps {
		if !crypto.Enabled() {
			return nil, errx.ServiceUnavailable("未配置 SECRET_ENCRYPT_KEY，无法保存环境密钥")
		}
		if err := validateURL("K8s 集群地址", in.K8sClusterURL); err != nil {
			return nil, err
		}
		if err := validateURL("ArgoCD 地址", in.ArgoCDURL); err != nil {
			return nil, err
		}
		if err := validateURL("ArgoCD 目标集群地址", destServer); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.ArgoCDToken) == "" {
			return nil, errx.Validation("ArgoCD Token 不能为空")
		}
		var err error
		kubeconfig, err = decodeKubeconfig(in.KubeconfigB64)
		if err != nil {
			return nil, err
		}
	}
	exists, err := s.envs.ExistsByName(ctx, name, "")
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errx.Conflict("环境名称已存在: " + name)
	}
	// 生产标记仅认显式字段（E-14）：名称含 prod 不再推断，避免与命名的
	// 松耦合导致门禁误判；名称疑似生产但未显式标记时记 Warn，提示旧脚本迁移
	isProduction := in.IsProduction != nil && *in.IsProduction
	if in.IsProduction == nil && strings.Contains(strings.ToLower(name), "prod") {
		logger.L.Warn("环境名含 prod 但未显式标记 is_production，按非生产创建",
			zap.String("environment", name))
	}
	allowCreateNS := true
	if in.AllowCreateNamespace != nil {
		allowCreateNS = *in.AllowCreateNamespace
	}
	bkMode, bkAddr, err := validateBuildkitConfig(in.BuildkitMode, in.BuildkitDaemonAddr)
	if err != nil {
		return nil, err
	}
	tagPrefix := strings.TrimSpace(in.ArchiveGitTagPrefix)
	if tagPrefix == "" {
		tagPrefix = "release-"
	}
	sleepCron := strings.TrimSpace(in.AutoSleepCron)
	wakeCron := strings.TrimSpace(in.AutoWakeCron)
	if err := validateEnvironmentAutoSleep(isProduction, in.AutoSleepEnabled, sleepCron, wakeCron); err != nil {
		return nil, err
	}
	env := &model.Environment{
		Name:                        name,
		EnvType:                     envType,
		HostTags:                    cleanHostTags(in.HostTags),
		BuildEnvID:                  buildEnvID,
		K8sClusterURL:               strings.TrimSpace(in.K8sClusterURL),
		K8sKubeconfig:               kubeconfig,
		ArgoCDURL:                   strings.TrimSpace(in.ArgoCDURL),
		ArgoCDToken:                 strings.TrimSpace(in.ArgoCDToken),
		ArgoCDDestinationServer:     destServer,
		ArgoCDProject:               argoProject,
		GitOpsRepoID:                strings.TrimSpace(in.GitOpsRepoID),
		GitOpsBranch:                strings.TrimSpace(in.GitOpsBranch),
		RegistryURL:                 strings.TrimSpace(in.RegistryURL),
		IsActive:                    in.IsActive,
		RequireApproval:             in.RequireApproval,
		DefaultApprovers:            cleanApprovers(in.DefaultApprovers),
		ApprovalStepsConfig:         in.ApprovalStepsConfig,
		RollbackRequireApproval:     in.RollbackRequireApproval,
		IsProduction:                isProduction,
		DefaultRegistryCredentialID: strings.TrimSpace(in.DefaultRegistryCredentialID),
		DefaultRegistryProject:      strings.TrimSpace(in.DefaultRegistryProject),
		DefaultNamespace:            strings.TrimSpace(in.DefaultNamespace),
		DefaultPipelineTemplateID:   strings.TrimSpace(in.DefaultPipelineTemplateID),
		SortOrder:                   in.SortOrder,
		PromoteFromEnvID:            promoteFromEnvID,
		AllowCreateNamespace:        allowCreateNS,
		AllowPodExec:                in.AllowPodExec,
		IsFrozen:                    in.IsFrozen,
		FreezeReason:                strings.TrimSpace(in.FreezeReason),
		AllowedDeployRoles:          cleanApprovers(in.AllowedDeployRoles),
		RequirePromotedArtifact:     in.RequirePromotedArtifact,
		KubeconfigExpiresAt:         in.KubeconfigExpiresAt,
		BuildkitMode:                bkMode,
		BuildkitDaemonAddr:          bkAddr,
		AutoArchiveGitTag:           in.AutoArchiveGitTag,
		ArchiveGitTagPrefix:         tagPrefix,
		AutoSleepEnabled:            in.AutoSleepEnabled,
		AutoSleepCron:               sleepCron,
		AutoWakeCron:                wakeCron,
	}
	if envType == model.EnvTypeHost {
		env.K8sClusterURL = ""
		env.K8sKubeconfig = ""
		env.ArgoCDURL = ""
		env.ArgoCDToken = ""
	}
	if err := in.ApprovalStepsConfig.Validate(); err != nil {
		return nil, errx.Validation("审批链配置不合法: " + err.Error())
	}
	if err := s.validateApprovers(ctx, env); err != nil {
		return nil, err
	}
	if err := s.envs.Create(ctx, env); err != nil {
		return nil, err
	}
	return env, nil
}

// List 环境列表：查询后批量装配关联统计（仅 service 层 List；probe/dashboard 走
// repository 层不受影响）。counts 为可选增量字段，装配失败不影响列表返回语义时仍上抛。
// counts 走 60s 进程级缓存：命中直接用，仅对 miss 子集回源两个批量计数
func (s *EnvironmentService) List(ctx context.Context, filter repository.EnvironmentListFilter) ([]model.Environment, error) {
	envs, err := s.envs.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	if len(envs) == 0 {
		return envs, nil
	}
	// hit/miss 分流：命中缓存直接装配，miss 集合保持批量查询
	miss := make([]string, 0, len(envs))
	for i := range envs {
		if cached, ok := s.countsCache.get(envs[i].ID); ok {
			envs[i].Counts = cached
		} else {
			miss = append(miss, envs[i].ID)
		}
	}
	if len(miss) == 0 {
		return envs, nil
	}
	deployStats, err := s.deploys.CountStatsByEnvironmentIDs(ctx, miss)
	if err != nil {
		return nil, err
	}
	takeoverCounts, err := s.apps.CountRegisteredTakeoverByEnvironmentIDs(ctx, miss)
	if err != nil {
		return nil, err
	}
	appCounts, err := s.apps.CountAssociatedByEnvironmentIDs(ctx, miss)
	if err != nil {
		return nil, err
	}
	for i := range envs {
		if envs[i].Counts != nil {
			continue // 已从缓存装配
		}
		st := deployStats[envs[i].ID]
		envs[i].Counts = &model.EnvironmentCounts{
			Applications:        appCounts[envs[i].ID],
			Deployments:         st.Total,
			ActiveDeployments:   st.Active,
			RegisteredTakeovers: takeoverCounts[envs[i].ID],
		}
		s.countsCache.put(envs[i].ID, envs[i].Counts)
	}
	return envs, nil
}

func (s *EnvironmentService) Update(ctx context.Context, id string, in UpdateEnvironmentInput) (*model.Environment, error) {
	env, err := s.envs.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("环境不存在")
		}
		return nil, err
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, errx.Validation("环境名称不能为空")
		}
		if !envNamePattern.MatchString(name) {
			return nil, errx.Validation("环境名称仅支持小写字母、数字与中划线")
		}
		if name != env.Name {
			if err := s.envs.CheckRenameAllowed(ctx, id); err != nil {
				return nil, err
			}
			exists, err := s.envs.ExistsByName(ctx, name, id)
			if err != nil {
				return nil, err
			}
			if exists {
				return nil, errx.Conflict("环境名称已存在: " + name)
			}
		}
		env.Name = name
	}
	if in.EnvType != nil {
		et := strings.TrimSpace(*in.EnvType)
		if et != "" && et != env.EnvType {
			return nil, errx.Validation("环境类型创建后不允许修改（如需变更请新建对应类型的环境）")
		}
	}
	if in.BuildEnvID != nil {
		bid := strings.TrimSpace(*in.BuildEnvID)
		if bid == "" {
			env.BuildEnvID = nil
		} else {
			resolved, verr := s.validateBuildEnvID(ctx, bid, env.ID)
			if verr != nil {
				return nil, verr
			}
			env.BuildEnvID = &resolved
		}
	}
	if in.PromoteFromEnvID != nil {
		pid := strings.TrimSpace(*in.PromoteFromEnvID)
		if pid == "" {
			env.PromoteFromEnvID = nil
		} else {
			resolved, verr := s.validatePromoteFromEnvID(ctx, pid, env.ID)
			if verr != nil {
				return nil, verr
			}
			env.PromoteFromEnvID = &resolved
		}
	}
	if env.IsHost() {
		if in.HostTags != nil {
			env.HostTags = cleanHostTags(*in.HostTags)
		}
	} else {
		if in.K8sClusterURL != nil {
			if err := validateURL("K8s 集群地址", *in.K8sClusterURL); err != nil {
				return nil, err
			}
			env.K8sClusterURL = strings.TrimSpace(*in.K8sClusterURL)
		}
		// 敏感字段：留空（或不传）则保持原值不变，非空则重新加密存储
		if in.KubeconfigB64 != nil && strings.TrimSpace(*in.KubeconfigB64) != "" {
			kubeconfig, err := decodeKubeconfig(*in.KubeconfigB64)
			if err != nil {
				return nil, err
			}
			env.K8sKubeconfig = kubeconfig
		}
		if in.ArgoCDURL != nil {
			if err := validateURL("ArgoCD 地址", *in.ArgoCDURL); err != nil {
				return nil, err
			}
			env.ArgoCDURL = strings.TrimSpace(*in.ArgoCDURL)
		}
		if in.ArgoCDToken != nil && strings.TrimSpace(*in.ArgoCDToken) != "" {
			env.ArgoCDToken = strings.TrimSpace(*in.ArgoCDToken)
		}
		if in.ArgoCDDestinationServer != nil {
			dest := strings.TrimSpace(*in.ArgoCDDestinationServer)
			if dest == "" {
				dest = model.DefaultArgoCDDestinationServer
			}
			if err := validateURL("ArgoCD 目标集群地址", dest); err != nil {
				return nil, err
			}
			env.ArgoCDDestinationServer = dest
		}
		if in.ArgoCDProject != nil {
			proj := strings.TrimSpace(*in.ArgoCDProject)
			if proj == "" {
				proj = model.DefaultArgoCDProject
			}
			env.ArgoCDProject = proj
		}
		if in.GitOpsRepoID != nil {
			env.GitOpsRepoID = strings.TrimSpace(*in.GitOpsRepoID)
		}
		if in.GitOpsBranch != nil {
			env.GitOpsBranch = strings.TrimSpace(*in.GitOpsBranch)
		}
	}
	if in.RegistryURL != nil {
		env.RegistryURL = strings.TrimSpace(*in.RegistryURL)
	}
	if in.IsActive != nil {
		env.IsActive = *in.IsActive
	}
	if in.RequireApproval != nil {
		env.RequireApproval = *in.RequireApproval
	}
	if in.DefaultApprovers != nil {
		env.DefaultApprovers = cleanApprovers(*in.DefaultApprovers)
	}
	if in.ApprovalStepsConfig != nil {
		if err := in.ApprovalStepsConfig.Validate(); err != nil {
			return nil, errx.Validation("审批链配置不合法: " + err.Error())
		}
		env.ApprovalStepsConfig = *in.ApprovalStepsConfig
	}
	if in.RollbackRequireApproval != nil {
		env.RollbackRequireApproval = *in.RollbackRequireApproval
	}
	if in.IsProduction != nil {
		env.IsProduction = *in.IsProduction
	}
	if in.DefaultRegistryCredentialID != nil {
		env.DefaultRegistryCredentialID = strings.TrimSpace(*in.DefaultRegistryCredentialID)
	}
	if in.DefaultRegistryProject != nil {
		env.DefaultRegistryProject = strings.TrimSpace(*in.DefaultRegistryProject)
	}
	if in.DefaultNamespace != nil {
		env.DefaultNamespace = strings.TrimSpace(*in.DefaultNamespace)
	}
	if in.DefaultPipelineTemplateID != nil {
		env.DefaultPipelineTemplateID = strings.TrimSpace(*in.DefaultPipelineTemplateID)
	}
	if in.SortOrder != nil {
		env.SortOrder = *in.SortOrder
	}
	if in.AllowCreateNamespace != nil {
		env.AllowCreateNamespace = *in.AllowCreateNamespace
	}
	if in.AllowPodExec != nil {
		env.AllowPodExec = *in.AllowPodExec
	}
	if in.IsFrozen != nil {
		env.IsFrozen = *in.IsFrozen
	}
	if in.FreezeReason != nil {
		env.FreezeReason = strings.TrimSpace(*in.FreezeReason)
	}
	if in.AllowedDeployRoles != nil {
		env.AllowedDeployRoles = cleanApprovers(*in.AllowedDeployRoles)
	}
	if in.RequirePromotedArtifact != nil {
		env.RequirePromotedArtifact = *in.RequirePromotedArtifact
	}
	if in.ClearKubeconfigExpiresAt {
		env.KubeconfigExpiresAt = nil
	} else if in.KubeconfigExpiresAt != nil {
		env.KubeconfigExpiresAt = in.KubeconfigExpiresAt
	}
	if in.BuildkitMode != nil || in.BuildkitDaemonAddr != nil {
		nextMode := env.BuildkitMode
		if in.BuildkitMode != nil {
			nextMode = *in.BuildkitMode
		}
		nextAddr := env.BuildkitDaemonAddr
		if in.BuildkitDaemonAddr != nil {
			nextAddr = *in.BuildkitDaemonAddr
		}
		bkMode, bkAddr, verr := validateBuildkitConfig(nextMode, nextAddr)
		if verr != nil {
			return nil, verr
		}
		env.BuildkitMode = bkMode
		env.BuildkitDaemonAddr = bkAddr
	}
	if in.AutoArchiveGitTag != nil {
		env.AutoArchiveGitTag = *in.AutoArchiveGitTag
	}
	if in.ArchiveGitTagPrefix != nil {
		pfx := strings.TrimSpace(*in.ArchiveGitTagPrefix)
		if pfx == "" {
			pfx = "release-"
		}
		env.ArchiveGitTagPrefix = pfx
	}
	if in.AutoSleepEnabled != nil {
		env.AutoSleepEnabled = *in.AutoSleepEnabled
	}
	if in.AutoSleepCron != nil {
		env.AutoSleepCron = strings.TrimSpace(*in.AutoSleepCron)
	}
	if in.AutoWakeCron != nil {
		env.AutoWakeCron = strings.TrimSpace(*in.AutoWakeCron)
	}
	if err := validateEnvironmentAutoSleep(env.IsProduction, env.AutoSleepEnabled, env.AutoSleepCron, env.AutoWakeCron); err != nil {
		return nil, err
	}
	if err := s.validateApprovers(ctx, env); err != nil {
		return nil, err
	}
	if err := s.envs.Update(ctx, env); err != nil {
		return nil, err
	}
	return env, nil
}

func validateBuildkitConfig(mode, daemonAddr string) (string, string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	addr := strings.TrimSpace(daemonAddr)
	if m == "" {
		m = model.BuildkitModeJob
	}
	if m != model.BuildkitModeJob && m != model.BuildkitModeDaemon {
		return "", "", errx.Validation("buildkit_mode 仅支持 job 或 daemon")
	}
	if m == model.BuildkitModeDaemon && addr == "" {
		return "", "", errx.Validation("buildkit_mode 为 daemon 时必须提供 buildkit_daemon_addr")
	}
	return m, addr, nil
}

func validateEnvironmentAutoSleep(isProduction, autoSleepEnabled bool, sleepCron, wakeCron string) error {
	if autoSleepEnabled && isProduction {
		return errx.Validation("生产环境禁止开启定时自动休眠（auto_sleep_enabled）")
	}
	if sleepCron != "" && len(strings.Fields(sleepCron)) != 5 {
		return errx.Validation("auto_sleep_cron 必须为标准 5 段 Cron 表达式（如 0 21 * * 1-5）")
	}
	if wakeCron != "" && len(strings.Fields(wakeCron)) != 5 {
		return errx.Validation("auto_wake_cron 必须为标准 5 段 Cron 表达式（如 30 8 * * 1-5）")
	}
	return nil
}

// validateApprovers 部署审批或回滚审批任一开启都必须有审批人，
// 否则回滚审批要到故障回滚时才报错。审批单按 username 匹配审批人
// （审批链步骤才用 user_id），default_approvers 存入用户 ID 会让审批
// 永远无法通过，保存时即拒绝
func (s *EnvironmentService) validateApprovers(ctx context.Context, env *model.Environment) error {
	if (env.RequireApproval || env.RollbackRequireApproval) &&
		len(env.DefaultApprovers) == 0 && len(env.ApprovalStepsConfig) == 0 {
		return errx.Validation("开启部署审批或回滚审批后必须配置默认审批人（default_approvers）或审批链（approval_steps_config）")
	}
	invalid := make([]string, 0, len(env.DefaultApprovers))
	for _, name := range env.DefaultApprovers {
		if model.IsValidRole(name) {
			continue
		}
		if _, err := s.users.FindByUsername(ctx, name); err != nil {
			invalid = append(invalid, name)
		}
	}
	if len(invalid) > 0 {
		return errx.Validation("审批人必须是存在的用户名或内置角色（admin/developer/ops），未识别: " + strings.Join(invalid, "、"))
	}
	// 审批链步骤同样校验（R22）：Roles 比对 actor.Role、UserIDs 按用户名比对
	// （前端即按用户名采集），拼错的用户名会让该步骤永远无法通过、部署只能
	// 等审批超时——保存时即拒绝
	for _, step := range env.ApprovalStepsConfig {
		invalidRoles := make([]string, 0, len(step.Roles))
		for _, role := range step.Roles {
			if !model.IsValidRole(role) {
				invalidRoles = append(invalidRoles, role)
			}
		}
		if len(invalidRoles) > 0 {
			return errx.Validation(fmt.Sprintf("第 %d 步的角色必须是内置角色（admin/developer/ops），未识别: %s", step.Order, strings.Join(invalidRoles, "、")))
		}
		invalidUsers := make([]string, 0, len(step.UserIDs))
		for _, name := range step.UserIDs {
			if _, err := s.users.FindByUsername(ctx, name); err != nil {
				invalidUsers = append(invalidUsers, name)
			}
		}
		if len(invalidUsers) > 0 {
			return errx.Validation(fmt.Sprintf("第 %d 步的指名审批人必须是存在的用户名，未识别: %s", step.Order, strings.Join(invalidUsers, "、")))
		}
	}
	return nil
}

// cleanApprovers 去除空白项并去重
func cleanApprovers(approvers []string) model.StringList {
	seen := make(map[string]struct{}, len(approvers))
	out := make(model.StringList, 0, len(approvers))
	for _, name := range approvers {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

func (s *EnvironmentService) Delete(ctx context.Context, id string) error {
	// 单事务锁定环境行并校验在途部署/接管应用/GitOps 绑定/关联流水线后再软删
	return s.envs.DeleteGuarded(ctx, id)
}

func (s *EnvironmentService) TestConnection(ctx context.Context, id string) (*ConnectionTestResult, error) {
	env, err := s.envs.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("环境不存在")
		}
		return nil, err
	}
	result, status := s.probeEnvironment(ctx, env)
	// 持久化连通结果，仪表盘与环境列表复用（集群健康以 K8s 连通性为准）
	now := time.Now()
	if err := s.envs.UpdateConnectionStatus(ctx, env.ID, status, &now); err != nil {
		return result, err
	}
	return result, nil
}

// probeEnvironment 对单个环境执行连通性探测：
// - gitops 环境：K8s Discovery + ArgoCD /api/v1/version
// - host 环境：探测该环境可见主机池的 SSH 连通性（并同步更新主机状态）
// 手动 test-connection 与后台周期探活共用同一逻辑，保证两者判定口径一致
func (s *EnvironmentService) probeEnvironment(ctx context.Context, env *model.Environment) (*ConnectionTestResult, string) {
	if env.IsHost() {
		return s.probeHostEnvironment(ctx, env)
	}
	result := &ConnectionTestResult{}
	if version, err := k8s.CheckConnectivity(ctx, []byte(env.K8sKubeconfig)); err != nil {
		result.K8s = ConnectionComponentResult{OK: false, Message: err.Error()}
	} else {
		result.K8s = ConnectionComponentResult{OK: true, Message: "连接成功", Version: version}
	}
	client := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
	if info, err := client.GetVersion(ctx); err != nil {
		result.ArgoCD = ConnectionComponentResult{OK: false, Message: err.Error()}
	} else {
		projName := env.EffectiveArgoCDProject()
		if proj, perr := client.GetProject(ctx, projName); perr != nil {
			if errors.Is(perr, argocd.ErrEndpointNotFound) && projName == model.DefaultArgoCDProject {
				result.ArgoCD = ConnectionComponentResult{OK: true, Message: "连接成功", Version: info.Version}
			} else {
				result.ArgoCD = ConnectionComponentResult{
					OK:      false,
					Message: fmt.Sprintf("ArgoCD AppProject %q 不存在或无访问权限: %v", projName, perr),
					Version: info.Version,
				}
			}
		} else if destErr := validateArgoProjectDestinations(proj, env); destErr != nil {
			result.ArgoCD = ConnectionComponentResult{
				OK:      false,
				Message: fmt.Sprintf("ArgoCD AppProject %q 目标权限校验未通过: %v", projName, destErr),
				Version: info.Version,
			}
		} else {
			result.ArgoCD = ConnectionComponentResult{
				OK:      true,
				Message: fmt.Sprintf("连接成功（Project: %s）", projName),
				Version: info.Version,
			}
		}
	}
	// 双组件都通才算 healthy：ArgoCD 挂了部署链路不可用，只看 K8s 会假绿
	status := "unhealthy"
	if result.K8s.OK && result.ArgoCD.OK {
		status = "healthy"
	}
	return result, status
}

func (s *EnvironmentService) probeHostEnvironment(ctx context.Context, env *model.Environment) (*ConnectionTestResult, string) {
	result := &ConnectionTestResult{
		K8s:    ConnectionComponentResult{OK: true, Message: "主机环境无需 K8s 集群"},
		ArgoCD: ConnectionComponentResult{OK: true, Message: "主机环境无需 ArgoCD"},
	}
	if s.deployHosts == nil {
		result.Hosts = &ConnectionComponentResult{OK: true, Message: "部署主机服务未启用"}
		return result, "unknown"
	}
	allHosts, err := s.deployHosts.List(ctx)
	if err != nil {
		result.Hosts = &ConnectionComponentResult{OK: false, Message: "读取部署主机失败: " + err.Error()}
		return result, "unhealthy"
	}
	matched := make([]model.DeployHost, 0, len(allHosts))
	for _, h := range allHosts {
		if h.MatchesEnvTags(env.HostTags) {
			matched = append(matched, h)
		}
	}
	if len(matched) == 0 {
		result.Hosts = &ConnectionComponentResult{OK: false, Message: "当前环境标签未匹配到任何部署主机"}
		return result, "unhealthy"
	}
	var (
		okCount atomic.Int64
		wg      sync.WaitGroup
		sem     = make(chan struct{}, 4)
	)
	for i := range matched {
		h := matched[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			_, probeErr := sshclient.Probe(ctx, deployHostSSHConfig(&h, env.IsProduction, 0))
			now := time.Now()
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			if probeErr == nil {
				okCount.Add(1)
				if uerr := s.deployHosts.UpdateConnectionStatus(writeCtx, h.ID, "healthy", &now); uerr != nil {
					logger.L.Warn("回写部署主机连通性状态失败", zap.String("host_id", h.ID), zap.Error(uerr))
				}
			} else {
				if uerr := s.deployHosts.UpdateConnectionStatus(writeCtx, h.ID, "unhealthy", &now); uerr != nil {
					logger.L.Warn("回写部署主机连通性状态失败", zap.String("host_id", h.ID), zap.Error(uerr))
				}
			}
			cancel()
		}()
	}
	wg.Wait()
	passed := int(okCount.Load())
	total := len(matched)
	if passed == total {
		result.Hosts = &ConnectionComponentResult{
			OK:      true,
			Message: fmt.Sprintf("全部 %d 台匹配主机连通正常", total),
		}
		return result, "healthy"
	}
	if passed > 0 {
		result.Hosts = &ConnectionComponentResult{
			OK:      false,
			Message: fmt.Sprintf("%d/%d 台匹配主机连通（部分主机不可达）", passed, total),
		}
		return result, "unhealthy"
	}
	result.Hosts = &ConnectionComponentResult{
		OK:      false,
		Message: fmt.Sprintf("全部 %d 台匹配主机均无法连接", total),
	}
	return result, "unhealthy"
}

func (s *EnvironmentService) validateBuildEnvID(ctx context.Context, buildEnvID string, selfID string) (string, error) {
	if _, err := uuid.Parse(buildEnvID); err != nil {
		return "", errx.Validation("构建集群环境 ID 无效")
	}
	if selfID != "" && buildEnvID == selfID {
		return "", errx.Validation("不能将自身指定为构建集群环境")
	}
	target, err := s.envs.FindByID(ctx, buildEnvID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return "", errx.Validation("所选构建集群环境不存在")
		}
		return "", err
	}
	if target.IsHost() {
		return "", errx.Validation("构建集群环境必须是 K8s/GitOps 类型环境")
	}
	return target.ID, nil
}

func (s *EnvironmentService) validatePromoteFromEnvID(ctx context.Context, promoteFromID string, selfID string) (string, error) {
	if _, err := uuid.Parse(promoteFromID); err != nil {
		return "", errx.Validation("上游晋升环境 ID 无效")
	}
	if selfID != "" && promoteFromID == selfID {
		return "", errx.Validation("不能将自身指定为上游晋升环境")
	}
	target, err := s.envs.FindByID(ctx, promoteFromID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return "", errx.Validation("所选上游晋升环境不存在")
		}
		return "", err
	}
	return target.ID, nil
}

// ProbeAllEnvironments 后台周期探活：对全部环境（含停用，仪表盘健康卡片同样展示停用环境）
// 以 probeConcurrency 有界并发探测并落库 last_connection_status / last_connection_at。
// 单环境失败只记日志不中断其余环境；成功不记日志——每 5 分钟一轮的成功日志只会淹没真正的告警
func (s *EnvironmentService) ProbeAllEnvironments(ctx context.Context) (probed int, err error) {
	envs, err := s.envs.List(ctx, repository.EnvironmentListFilter{})
	if err != nil {
		return 0, err
	}
	var (
		done atomic.Int64
		wg   sync.WaitGroup
		sem  = make(chan struct{}, probeConcurrency)
	)
	for i := range envs {
		env := &envs[i]
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return int(done.Load()), ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			probeCtx, cancel := context.WithTimeout(ctx, probeHealthTimeout)
			defer cancel()
			result, status := s.probeEnvironment(probeCtx, env)
			now := time.Now()
			// 写库使用脱离 probeCtx 超时约束的独立写超时，避免探测超时导致 unhealthy 状态写库因 context deadline exceeded 失败
			writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			updateErr := s.envs.UpdateConnectionStatus(writeCtx, env.ID, status, &now)
			writeCancel()
			if updateErr != nil {
				logger.L.Error("环境探活结果写入失败",
					zap.String("environment", env.Name), zap.Error(updateErr))
			}
			done.Add(1)
			if status != "healthy" {
				logger.L.Warn("环境探活失败",
					zap.String("environment", env.Name),
					zap.Bool("k8s_ok", result.K8s.OK),
					zap.String("k8s_error", result.K8s.Message),
					zap.Bool("argocd_ok", result.ArgoCD.OK),
					zap.String("argocd_error", result.ArgoCD.Message),
				)
			}
		}()
	}
	wg.Wait()
	return int(done.Load()), nil
}

func validateArgoProjectDestinations(proj map[string]any, env *model.Environment) error {
	if proj == nil || env == nil {
		return nil
	}
	spec, _ := proj["spec"].(map[string]any)
	if spec == nil {
		return nil
	}
	rawDests, ok := spec["destinations"].([]any)
	if !ok || len(rawDests) == 0 {
		return nil
	}
	wantServer := strings.TrimRight(strings.TrimSpace(env.EffectiveArgoCDDestinationServer()), "/")
	altServer := strings.TrimRight(strings.TrimSpace(env.K8sClusterURL), "/")
	wantNS := strings.TrimSpace(env.DefaultNamespace)

	serverPermitted := false
	nsPermitted := false
	bothPermitted := false

	for _, raw := range rawDests {
		d, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		srvRule, _ := d["server"].(string)
		srvRule = strings.TrimRight(strings.TrimSpace(srvRule), "/")
		nameRule, _ := d["name"].(string)
		nameRule = strings.TrimSpace(nameRule)
		nsRule, _ := d["namespace"].(string)
		nsRule = strings.TrimSpace(nsRule)

		srvOK := false
		if srvRule != "" {
			srvOK = matchArgoGlob(srvRule, wantServer) || (altServer != "" && matchArgoGlob(srvRule, altServer))
		} else if nameRule != "" {
			srvOK = nameRule == "*" || (wantServer == model.DefaultArgoCDDestinationServer && nameRule == "in-cluster")
		}

		nsOK := false
		if wantNS == "" {
			nsOK = nsRule == "" || !strings.HasPrefix(nsRule, "!")
		} else {
			nsOK = matchArgoGlob(nsRule, wantNS)
		}

		if srvOK {
			serverPermitted = true
		}
		if nsOK {
			nsPermitted = true
		}
		if srvOK && nsOK {
			bothPermitted = true
			break
		}
	}
	if bothPermitted {
		return nil
	}
	if !serverPermitted && !nsPermitted {
		return fmt.Errorf("spec.destinations 既未放行目标集群 Server (%s) 也未放行默认 Namespace (%s)", wantServer, wantNS)
	}
	if !serverPermitted {
		return fmt.Errorf("spec.destinations 未放行目标集群 Server (%s)", wantServer)
	}
	return fmt.Errorf("spec.destinations 未放行默认 Namespace (%s)", wantNS)
}

func matchArgoGlob(pattern, value string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	if strings.HasPrefix(pattern, "!") {
		return !matchArgoGlobPositive(strings.TrimPrefix(pattern, "!"), value)
	}
	return matchArgoGlobPositive(pattern, value)
}

func matchArgoGlobPositive(pattern, value string) bool {
	if pattern == "*" {
		return true
	}
	if !strings.Contains(pattern, "*") {
		return strings.EqualFold(pattern, value)
	}
	parts := strings.Split(strings.ToLower(pattern), "*")
	target := strings.ToLower(value)
	if !strings.HasPrefix(target, parts[0]) {
		return false
	}
	target = target[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(target, parts[i])
		if idx < 0 {
			return false
		}
		target = target[idx+len(parts[i]):]
	}
	return strings.HasSuffix(target, parts[len(parts)-1])
}

func validateURL(label string, value string) error {
	v := strings.TrimSpace(value)
	if v == "" {
		return errx.Validation(label + "不能为空")
	}
	if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
		return errx.Validation(label + "必须以 http:// 或 https:// 开头")
	}
	return nil
}

func decodeKubeconfig(input string) (string, error) {
	cleaned := strings.TrimSpace(input)
	if cleaned == "" {
		return "", errx.Validation("kubeconfig 不能为空")
	}
	var candidate string
	if strings.Contains(cleaned, "apiVersion:") {
		candidate = cleaned
	} else {
		compact := strings.NewReplacer("\n", "", "\r", "", " ", "", "\t", "").Replace(cleaned)
		if data, err := base64.StdEncoding.DecodeString(compact); err == nil {
			candidate = string(data)
		} else if data, err := base64.RawStdEncoding.DecodeString(compact); err == nil {
			candidate = string(data)
		} else {
			return "", errx.Validation("kubeconfig 必须为合法的 base64 内容（或直接粘贴 kubeconfig YAML）")
		}
	}
	// 入库即清洗（P0 安全封堵）：剥离 exec/tokenFile/证书文件路径等本地执行面，
	// 仅保留内联凭证；使用侧 k8s.RESTConfigFromCleanKubeconfig 再兜底一次
	sanitized, err := k8s.SanitizeKubeconfig([]byte(candidate))
	if err != nil {
		return "", errx.Validation("kubeconfig 无法解析: " + err.Error())
	}
	return string(sanitized), nil
}
