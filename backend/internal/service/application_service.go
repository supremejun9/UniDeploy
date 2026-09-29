package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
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

type ApplicationService struct {
	gitlabs  *repository.GitLabRepoRepository
	apps     *repository.ApplicationRepository
	registry *registry.Manager
	creds    *repository.RegistryCredentialRepository
	envs     *repository.EnvironmentRepository
	deploys  *repository.DeploymentRepository
	// members 应用成员归属表（R01）：应用创建者自动写入 owner；
	// 仅用于创建时的归属初始化，归属判定统一走 ApplicationMemberService
	members *repository.ApplicationMemberRepository
	// pipelines 流水线配置仓储（应用删除级联软删；未装配时跳过）
	pipelines *repository.PipelineRepository
	argo      ArgoCDClientFactory
}

// argo 为 nil 时（如单测场景）跳过副本数同步，仅更新数据库
func NewApplicationService(
	apps *repository.ApplicationRepository,
	registryMgr *registry.Manager,
	creds *repository.RegistryCredentialRepository,
	envs *repository.EnvironmentRepository,
	deploys *repository.DeploymentRepository,
	members *repository.ApplicationMemberRepository,
	argo ArgoCDClientFactory,
) *ApplicationService {
	return &ApplicationService{apps: apps, registry: registryMgr, creds: creds, envs: envs, deploys: deploys, members: members, argo: argo}
}

type CreateApplicationInput struct {
	Name                 string
	GitRepo              string
	DockerfilePath       string
	DefaultReplicas      int
	CPULimit             string
	MemoryLimit          string
	RegistryType         string
	RegistryURL          string
	RegistryCredentialID string
}

type UpdateApplicationInput struct {
	Name                 *string
	GitRepo              *string
	DockerfilePath       *string
	DefaultReplicas      *int
	CPULimit             *string
	MemoryLimit          *string
	RegistryType         *string
	RegistryURL          *string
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
	app := &model.Application{
		Name:                 in.Name,
		GitRepo:              in.GitRepo,
		DockerfilePath:       in.DockerfilePath,
		DefaultReplicas:      in.DefaultReplicas,
		CPULimit:             in.CPULimit,
		MemoryLimit:          in.MemoryLimit,
		RegistryType:         strings.TrimSpace(in.RegistryType),
		RegistryURL:          strings.TrimSpace(in.RegistryURL),
		RegistryCredentialID: strings.TrimSpace(in.RegistryCredentialID),
		CreatedBy:            operator,
	}
	if err := model.ValidateRegistryConfig(app.RegistryType, app.RegistryURL); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.validateCredentialLink(ctx, app.RegistryCredentialID, app.RegistryType); err != nil {
		return nil, err
	}
	if err := s.apps.Create(ctx, app); err != nil {
		return nil, err
	}
	// 创建者自动成为 owner（归属初始化；members 未装配属于装配错误，失败即返回）
	if err := s.members.Add(ctx, app.ID, operatorID, model.AppMemberRoleOwner); err != nil {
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
	return app, nil
}

func (s *ApplicationService) List(ctx context.Context, filter repository.ApplicationListFilter) (*repository.ApplicationListResult, error) {
	return s.apps.List(ctx, filter)
}

// ListDeploymentLocationOptions 应用部署位置筛选选项（应用管理下拉数据源）
func (s *ApplicationService) ListDeploymentLocationOptions(ctx context.Context, memberUserID string, memberIsAdmin bool) (*repository.DeploymentLocationOptions, error) {
	return s.apps.ListDeploymentLocationOptions(ctx, memberUserID, memberIsAdmin)
}

func (s *ApplicationService) Update(ctx context.Context, id string, in UpdateApplicationInput) (*model.Application, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if app.Takeover != nil {
		return nil, errx.Validation("接管应用暂不支持普通应用配置修改，请在 GitOps 仓库维护")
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
		if gitRepo == "" {
			return nil, errx.Validation("Git 仓库地址不能为空")
		}
		app.GitRepo = gitRepo
	}
	if in.DockerfilePath != nil {
		app.DockerfilePath = *in.DockerfilePath
	}
	replicasChanged := false
	if in.DefaultReplicas != nil {
		if *in.DefaultReplicas < 1 {
			return nil, errx.Validation("副本数必须大于等于 1")
		}
		replicasChanged = *in.DefaultReplicas != app.DefaultReplicas
		app.DefaultReplicas = *in.DefaultReplicas
	}
	if in.CPULimit != nil {
		app.CPULimit = *in.CPULimit
	}
	if in.MemoryLimit != nil {
		app.MemoryLimit = *in.MemoryLimit
	}
	if in.RegistryType != nil {
		app.RegistryType = strings.TrimSpace(*in.RegistryType)
	}
	if in.RegistryURL != nil {
		app.RegistryURL = strings.TrimSpace(*in.RegistryURL)
	}
	if in.RegistryCredentialID != nil {
		app.RegistryCredentialID = strings.TrimSpace(*in.RegistryCredentialID)
	}
	if err := model.ValidateRegistryConfig(app.RegistryType, app.RegistryURL); err != nil {
		return nil, errx.Validation(err.Error())
	}
	if err := s.validateCredentialLink(ctx, app.RegistryCredentialID, app.RegistryType); err != nil {
		return nil, err
	}
	if err := s.apps.Update(ctx, app); err != nil {
		return nil, err
	}
	// 副本数变化时异步同步到所有已部署环境：ArgoCD 更新失败仅记录日志，不影响已成功的应用更新
	if replicasChanged {
		appID, replicas := id, app.DefaultReplicas
		goSafe("application.syncReplicas", func() {
			if err := s.syncReplicasToAllEnvironments(appID, replicas); err != nil {
				logger.L.Error("副本数同步到环境失败",
					zap.String("application", app.Name),
					zap.Int("replicas", replicas),
					zap.Error(err),
				)
			}
		})
	}
	return app, nil
}

// syncReplicasToAllEnvironments 将新的副本数同步到该应用部署过的所有环境：
// 1. 从 deployment_records 去重查询已部署环境；2. 逐环境更新 ArgoCD Application 的
// Helm 参数 replicaCount 并触发同步，Pod 随之自动扩缩容。尚未部署任何环境时直接跳过
func (s *ApplicationService) syncReplicasToAllEnvironments(appID string, replicas int) error {
	if replicas < argocd.MinReplicas {
		replicas = argocd.MinReplicas
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			logger.L.Warn("同步副本数时应用已删除，跳过", zap.String("application", appID))
			return nil
		}
		return err
	}
	if s.argo == nil || s.envs == nil || s.deploys == nil {
		logger.L.Warn("缺少 ArgoCD 依赖，跳过副本数同步", zap.String("application", app.Name))
		return nil
	}
	envIDs, err := s.deploys.FindEnvironmentIDsByApplication(ctx, appID)
	if err != nil {
		return err
	}
	if len(envIDs) == 0 {
		logger.L.Info("应用尚未部署到任何环境，跳过副本数同步", zap.String("application", app.Name))
		return nil
	}
	var errs []error
	for _, envID := range envIDs {
		env, err := s.envs.FindByID(ctx, envID)
		if err != nil {
			if errors.Is(err, model.ErrEnvironmentNotFound) {
				continue // 环境已删除，跳过
			}
			errs = append(errs, err)
			continue
		}
		synced, err := s.syncReplicasToEnvironment(ctx, app.Name, env, replicas)
		if err != nil {
			logger.L.Error("副本数同步失败",
				zap.String("application", app.Name),
				zap.String("environment", env.Name),
				zap.Int("replicas", replicas),
				zap.Error(err),
			)
			errs = append(errs, fmt.Errorf("环境 %s: %w", env.Name, err))
			continue
		}
		if synced {
			logger.L.Info("副本数已同步到环境，Pod 正在扩缩容",
				zap.String("application", app.Name),
				zap.String("environment", env.Name),
				zap.Int("replicas", replicas),
			)
		}
	}
	return errors.Join(errs...)
}

// syncReplicasToEnvironment 更新单个环境 ArgoCD Application 的副本数参数并触发同步。
// 返回 false 表示该环境尚无 ArgoCD Application（未实际部署过），已跳过
func (s *ApplicationService) syncReplicasToEnvironment(ctx context.Context, appName string, env *model.Environment, replicas int) (bool, error) {
	client := s.argo(env)
	argoName := ArgoCDApplicationName(appName, env.Name)
	if err := client.UpdateHelmParameter(ctx, argoName, argocd.DefaultReplicaParamKey, strconv.Itoa(replicas)); err != nil {
		if errors.Is(err, argocd.ErrApplicationNotFound) {
			return false, nil
		}
		return false, err
	}
	// 立即触发同步，不等 ArgoCD 自动同步周期，保证副本数分钟内生效；
	// 触发失败不视为整体失败：参数已写入，auto-sync 仍会兜底
	if err := client.SyncApplication(ctx, argoName); err != nil {
		logger.L.Warn("触发 ArgoCD 同步失败（参数已更新，等待自动同步）",
			zap.String("application", appName),
			zap.String("argocd_app", argoName),
			zap.Error(err),
		)
	}
	return true, nil
}

func (s *ApplicationService) Delete(ctx context.Context, id string, in DeleteApplicationInput) error {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return errx.NotFound("应用不存在")
		}
		return err
	}
	if app.Takeover != nil {
		// registered：GitOps 资源(ArgoCD Application + 模板仓文件)仍然在管，
		// 直接删除会留下无主资源；正规退出路径是接管任务整批回滚
		if app.Takeover.Status == model.TakeoverBindingStatusRegistered {
			return errx.Conflict("接管应用由 GitOps 管理，请先通过接管任务整批回滚后再删除")
		}
		// rolled_back：ArgoCD 与模板仓文件已清理，删除记录以释放应用名（允许重新接管）
	}
	// 两段式第二段：勾选清理时先删各环境在管 ArgoCD Application；
	// 任一失败即中止，应用保持未删，用户处理后可重试
	if in.CleanupArgo {
		if err := s.cleanupArgoApplications(ctx, app); err != nil {
			return err
		}
	}
	if err := s.apps.Delete(ctx, id); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("应用不存在")
		}
		return err
	}
	// 级联软删关联配置（成员/流水线），避免孤儿记录
	_ = s.members.DeleteByApplication(ctx, id)
	if s.pipelines != nil {
		_ = s.pipelines.DeleteByApplication(ctx, id)
	}
	return nil
}

// cleanupArgoApplications 逐环境删除应用在管 ArgoCD Application（尽力逐个，任一失败即中止，
// 应用保持未删，用户可重试）；环境已软删/缺失的环境跳过，ArgoCD 404 视为已清理
func (s *ApplicationService) cleanupArgoApplications(ctx context.Context, app *model.Application) error {
	rows, err := s.deploys.ListArgoNamesByApplication(ctx, app.ID)
	if err != nil {
		return err
	}
	if len(rows) == 0 || s.argo == nil {
		return nil
	}
	envCache := map[string]*model.Environment{}
	for _, r := range rows {
		env, ok := envCache[r.EnvironmentID]
		if !ok {
			if e, err := s.envs.FindByID(ctx, r.EnvironmentID); err == nil {
				env = e
			}
			envCache[r.EnvironmentID] = env
		}
		if env == nil {
			continue
		}
		if err := s.argo(env).DeleteApplication(ctx, r.Name); err != nil && !errors.Is(err, argocd.ErrApplicationNotFound) {
			return errx.Conflict("清理 ArgoCD Application 失败（" + r.Name + "），应用未删除，请处理后重试: " + err.Error())
		}
	}
	return nil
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
	if app.RegistryType == "" {
		return nil, errx.Validation("应用未配置镜像仓库类型，请先在应用中设置 registry_type")
	}
	if limit <= 0 {
		limit = registry.DefaultTagLimit
	}
	var client registry.Client
	var prefix string
	// 优先使用应用关联的凭证；未关联时回退到全局仓库配置
	if app.RegistryCredentialID != "" {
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
	} else {
		client, prefix, err = s.registry.ClientFor(app.RegistryType, app.RegistryURL)
	}
	if err != nil {
		return nil, errx.Validation(err.Error())
	}
	repo := registry.JoinRepo(prefix, app.Name)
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

// SetPipelines 装配流水线仓储（应用删除级联软删；未装配时跳过）
func (s *ApplicationService) SetPipelines(r *repository.PipelineRepository) { s.pipelines = r }

// ManagedArgoApp 应用在管 ArgoCD Application（删除确认展示）
type ManagedArgoApp struct {
	Name            string `json:"name"`
	EnvironmentID   string `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
}

// DeleteApplicationInput 应用删除参数（两段式确认的第二段）
type DeleteApplicationInput struct {
	// CleanupArgo 同时删除该应用在各环境的在管 ArgoCD Application（集群工作负载保留）
	CleanupArgo bool `json:"cleanup_argo"`
}

// ManagedArgoApplications 列出应用在管 ArgoCD Application 清单（按部署记录聚合）
func (s *ApplicationService) ManagedArgoApplications(ctx context.Context, id string) ([]ManagedArgoApp, error) {
	if _, err := s.apps.FindByID(ctx, id); err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	rows, err := s.deploys.ListArgoNamesByApplication(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]ManagedArgoApp, 0, len(rows))
	for _, r := range rows {
		item := ManagedArgoApp{Name: r.Name, EnvironmentID: r.EnvironmentID}
		if env, err := s.envs.FindByID(ctx, r.EnvironmentID); err == nil {
			item.EnvironmentName = env.Name
		}
		out = append(out, item)
	}
	return out, nil
}
