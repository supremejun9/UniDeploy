package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"gorm.io/gorm"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

const (
	EnvOnboardStatusReady            = "ready"
	EnvOnboardStatusAlreadyBound     = "already_bound"
	EnvOnboardStatusTakeoverLocked   = "takeover_locked"
	EnvOnboardStatusExistingWorkload = "existing_workload"
)

// EnvironmentOnboardPreflight 应用接入新环境的前置探测结果：
// 统一校验接管锁、已有绑定与目标集群全命名空间的存量同名 Deployment，
// 把「新建接入」与「接管工作台反推收编」两条路径在入口处显式分流。
type EnvironmentOnboardPreflight struct {
	EnvironmentID       string                   `json:"environment_id"`
	EnvironmentName     string                   `json:"environment_name"`
	EnvType             string                   `json:"env_type,omitempty"`
	Status              string                   `json:"status"`
	Reason              string                   `json:"reason,omitempty"`
	BlockingEnvName     string                   `json:"blocking_env_name,omitempty"`
	ExistingDeployments []k8s.ExistingDeployment `json:"existing_deployments,omitempty"`
	Namespaces          []string                 `json:"namespaces"`
	SuggestedNamespace  string                   `json:"suggested_namespace,omitempty"`
	// AllowCreateNamespace 目标环境是否允许使用尚不存在的新命名空间（ArgoCD CreateNamespace=true）
	AllowCreateNamespace bool `json:"allow_create_namespace"`
	// ExistingWorkloads 目标集群各业务命名空间可原地收编（mode=adopt）的存量工作负载
	ExistingWorkloads []k8s.ExistingWorkloadCandidate `json:"existing_workloads"`
}

// BindEnvironmentInput 显式接入新环境：
// - gitops 环境：选择目标命名空间后初始化 apps/<env>/<app>/values.yaml 并登记 application_gitops_bindings
// - host 环境：无需命名空间与 GitOps 仓库，直接建立环境绑定并初始化 DAG 流水线
type BindEnvironmentInput struct {
	EnvironmentID string `json:"environment_id"`
	Namespace     string `json:"namespace"`
	// Mode init（默认：全新/克隆初始化）| adopt（原地收编存量工作负载）
	Mode string `json:"mode"`
	// CloneFromEnvID mode=init 时可选：从已接入环境克隆清单骨架
	CloneFromEnvID string `json:"clone_from_env_id"`
	// WorkloadKind 支持 Deployment（默认）| StatefulSet | CronJob
	WorkloadKind string `json:"workload_kind"`
	// WorkloadName / TargetContainer mode=adopt 时指定存量工作负载（支持与应用异名）与主容器
	WorkloadName     string `json:"workload_name"`
	TargetContainer  string `json:"target_container"`
	IncludeServices  bool   `json:"include_services"`
	IncludeIngresses bool   `json:"include_ingresses"`
	// mode=init 可选资源、服务端口与域名路由
	CPURequest    string `json:"cpu_request"`
	MemoryRequest string `json:"memory_request"`
	CPULimit      string `json:"cpu_limit"`
	MemoryLimit   string `json:"memory_limit"`
	ServicePort   int    `json:"service_port"`
	CreateService bool   `json:"create_service"`
	IngressHost   string `json:"ingress_host"`
	IngressClass  string `json:"ingress_class"`
	Replicas      int    `json:"replicas"`
}

const (
	BindModeInit  = "init"
	BindModeAdopt = "adopt"
)

// SetPipelines 注入流水线仓储（接入 Host 型环境时自动初始化 DAG 流水线）
func (s *ApplicationService) SetPipelines(r *repository.PipelineRepository) {
	s.pipelines = r
}

// LookupRegistryAuth 按 (appID, envID) 解析应用生效的私有镜像仓库认证信息，
// 供 SSH 主机部署执行器自动 docker login 使用。未绑定凭证时返回 nil, nil。
func (s *ApplicationService) LookupRegistryAuth(ctx context.Context, appID, envID string) (registryURL, username, password string, err error) {
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		return "", "", "", err
	}
	cfg, err := s.effectiveBuildConfig(ctx, app, envID)
	if err != nil {
		return "", "", "", err
	}
	if cfg.RegistryCredentialID == "" {
		return "", "", "", nil
	}
	cred, err := s.FindRegistryCredential(ctx, cfg.RegistryCredentialID)
	if err != nil || cred == nil {
		return "", "", "", err
	}
	if cred.Type == model.CredentialTypeHuaweiCloudSWR {
		region := strings.TrimSpace(cred.Region)
		if region == "" {
			return "", "", "", errx.Validation("华为云 SWR 凭证缺少 Region，无法派生登录地址")
		}
		user, pass := registry.SWRDockerLoginCredential(region, cred.Username, cred.Secret)
		return "swr." + strings.ToLower(region) + ".myhuaweicloud.com", user, pass, nil
	}
	regURL := strings.TrimSpace(cred.RegistryURL)
	if regURL == "" {
		regURL = strings.TrimSpace(cfg.RegistryURL)
	}
	return regURL, cred.Username, cred.Secret, nil
}

// hasExplicitEnvBinding 判断应用是否已显式绑定目标环境（不含 environment_id 为空的存量单文件全局绑定）
func (s *ApplicationService) hasExplicitEnvBinding(ctx context.Context, app *model.Application, envID string) (bool, error) {
	if s.gitopsBindings != nil {
		row, err := s.gitopsBindings.Find(ctx, app.ID, envID)
		if err != nil {
			return false, err
		}
		if row != nil {
			return true, nil
		}
	}
	return false, nil
}

func (s *ApplicationService) resolveActiveEnvForOnboard(ctx context.Context, envID string) (*model.Environment, error) {
	envID = strings.TrimSpace(envID)
	if _, err := uuid.Parse(envID); err != nil {
		return nil, errx.Validation("环境 ID 无效")
	}
	if s.envs == nil {
		return nil, errx.ServiceUnavailable("环境服务未配置")
	}
	env, err := s.envs.FindByID(ctx, envID)
	if errors.Is(err, model.ErrEnvironmentNotFound) || env == nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	if err != nil {
		return nil, err
	}
	if !env.IsActive {
		return nil, errx.Validation("目标环境已停用，无法接入")
	}
	return env, nil
}

func (s *ApplicationService) envDisplayName(ctx context.Context, envID string) string {
	if envID == "" || s.envs == nil {
		return envID
	}
	if env, err := s.envs.FindByID(ctx, envID); err == nil && env != nil && strings.TrimSpace(env.Name) != "" {
		return env.Name
	}
	return envID
}

func (s *ApplicationService) suggestOnboardNamespace(ctx context.Context, app *model.Application, namespaces []string) string {
	if slices.Contains(namespaces, app.Name) {
		return app.Name
	}
	if app.GitOps != nil && app.GitOps.Namespace != "" && slices.Contains(namespaces, app.GitOps.Namespace) {
		return app.GitOps.Namespace
	}
	if s.gitopsBindings != nil {
		if rows, err := s.gitopsBindings.ListByApp(ctx, app.ID); err == nil {
			for _, r := range rows {
				if r.Namespace != "" && slices.Contains(namespaces, r.Namespace) {
					return r.Namespace
				}
			}
		}
	}
	return ""
}

// PreflightEnvironmentOnboard 环境接入前置探测：
// 1. 接管进行中（registered）锁定（与接管工作台 PlatformCrossEnvLocked 同口径）；
// 2. 已显式绑定该环境直接返回 already_bound；
// 3. 跨全业务命名空间探测目标集群同名 Deployment，命中返回 existing_workload 引导走接管；
// 4. 集群无存量同名负载则返回可选命名空间列表，进入显式接入。
func (s *ApplicationService) PreflightEnvironmentOnboard(ctx context.Context, appID, envID string) (*EnvironmentOnboardPreflight, error) {
	env, err := s.resolveActiveEnvForOnboard(ctx, envID)
	if err != nil {
		return nil, err
	}
	app, err := s.apps.FindByID(ctx, appID)
	if errors.Is(err, model.ErrApplicationNotFound) || app == nil {
		return nil, errx.NotFound("应用不存在")
	}
	if err != nil {
		return nil, err
	}
	res := &EnvironmentOnboardPreflight{
		EnvironmentID:        env.ID,
		EnvironmentName:      env.Name,
		EnvType:              env.EnvType,
		AllowCreateNamespace: env.AllowCreateNamespace,
		Namespaces:           []string{},
		ExistingWorkloads:    []k8s.ExistingWorkloadCandidate{},
	}
	bound, err := s.hasExplicitEnvBinding(ctx, app, env.ID)
	if err != nil {
		return nil, err
	}
	if bound {
		res.Status = EnvOnboardStatusAlreadyBound
		if env.IsHost() {
			res.Reason = "该应用已接入该 Docker 主机环境，可直接配置构建与 DAG 流水线"
		} else {
			res.Reason = "该环境已完成 GitOps 绑定，可直接配置与发布"
		}
		return res, nil
	}
	if err := s.validateSameEnvTypeForOnboard(ctx, app, env); err != nil {
		return nil, err
	}
	// Host 型环境无 K8s 集群：跳过集群存量负载与命名空间探测，直接可接入
	if env.IsHost() {
		res.Status = EnvOnboardStatusReady
		return res, nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	existing, namespaces, err := s.probeClusterForOnboard(probeCtx, env, app.Name)
	if err != nil {
		return nil, err
	}
	existing = s.filterOtherEnvManagedDeployments(probeCtx, app, env.ID, "", existing)
	if len(namespaces) == 0 {
		if nss, nerr := k8s.ListNamespaces(probeCtx, []byte(env.K8sKubeconfig)); nerr == nil {
			namespaces = nss
		}
	}
	if candidates, cerr := k8s.ListClusterWorkloadCandidates(probeCtx, []byte(env.K8sKubeconfig)); cerr == nil {
		res.ExistingWorkloads = candidates
	}
	if namespaces != nil {
		res.Namespaces = namespaces
	}
	res.SuggestedNamespace = s.suggestOnboardNamespace(ctx, app, res.Namespaces)
	if len(existing) > 0 {
		res.Status = EnvOnboardStatusExistingWorkload
		res.ExistingDeployments = existing
		res.Reason = fmt.Sprintf("目标环境 %s 集群中已存在同名存量 Deployment，可选择「原地收编」（mode=adopt）首同步零重启纳管", env.Name)
		return res, nil
	}
	res.Status = EnvOnboardStatusReady
	return res, nil
}

func (s *ApplicationService) probeClusterForOnboard(ctx context.Context, env *model.Environment, appName string) ([]k8s.ExistingDeployment, []string, error) {
	if s.clientsets != nil {
		client, err := s.clientsets.Get(env.ID, []byte(env.K8sKubeconfig))
		if err != nil {
			return nil, nil, errx.ServiceUnavailableDetail("探测目标集群存量工作负载失败，请检查环境连接与 kubeconfig 配置: ", err)
		}
		existing, err := k8s.FindDeploymentsByNameWithClient(ctx, client, appName)
		if err != nil {
			return nil, nil, errx.ServiceUnavailableDetail("探测目标集群存量工作负载失败，请检查环境连接与 deployments 的 list 权限: ", err)
		}
		if len(existing) > 0 {
			return existing, nil, nil
		}
		namespaces, err := k8s.ListNamespacesWithClient(ctx, client)
		if err != nil {
			return nil, nil, errx.ServiceUnavailable("读取目标环境 K8s 名称空间失败，请检查环境连接与 namespaces 的 list 权限")
		}
		return nil, namespaces, nil
	}
	existing, err := k8s.FindDeploymentsByName(ctx, []byte(env.K8sKubeconfig), appName)
	if err != nil {
		return nil, nil, errx.ServiceUnavailableDetail("探测目标集群存量工作负载失败，请检查环境连接与 deployments 的 list 权限: ", err)
	}
	if len(existing) > 0 {
		return existing, nil, nil
	}
	namespaces, err := k8s.ListNamespaces(ctx, []byte(env.K8sKubeconfig))
	if err != nil {
		return nil, nil, errx.ServiceUnavailable("读取目标环境 K8s 名称空间失败，请检查环境连接与 namespaces 的 list 权限")
	}
	return nil, namespaces, nil
}

// filterOtherEnvManagedDeployments 排除本应用已在其他环境正式纳管且位于不同命名空间的 Deployment，
// 防止同集群按 Namespace 隔离多环境（如 dev/uat 共用集群）时误将其他环境的受管负载判为存量冲突。
func (s *ApplicationService) filterOtherEnvManagedDeployments(
	ctx context.Context,
	app *model.Application,
	targetEnvID, targetNamespace string,
	existing []k8s.ExistingDeployment,
) []k8s.ExistingDeployment {
	if len(existing) == 0 || s.gitopsBindings == nil || app == nil {
		return existing
	}
	bindings, err := s.gitopsBindings.ListByApp(ctx, app.ID)
	if err != nil || len(bindings) == 0 {
		return existing
	}
	otherManaged := make(map[string]struct{}, len(bindings))
	for _, b := range bindings {
		if b.EnvironmentID == "" || b.EnvironmentID == targetEnvID {
			continue
		}
		ns := strings.TrimSpace(b.Namespace)
		wn := strings.TrimSpace(b.EffectiveWorkloadName(app.Name))
		if ns != "" && wn != "" {
			otherManaged[ns+"/"+wn] = struct{}{}
		}
	}
	if len(otherManaged) == 0 {
		return existing
	}
	filtered := make([]k8s.ExistingDeployment, 0, len(existing))
	for _, d := range existing {
		if targetNamespace != "" && d.Namespace == targetNamespace {
			filtered = append(filtered, d)
			continue
		}
		if _, managedByOtherEnv := otherManaged[d.Namespace+"/"+d.Name]; managedByOtherEnv {
			continue
		}
		filtered = append(filtered, d)
	}
	return filtered
}

// BindEnvironment 显式接入新环境：复核无接管锁、无重复绑定、目标集群无存量同名负载、
// 目标命名空间存在后，初始化 apps/<env>/<app>/values.yaml 并登记按环境 GitOps 绑定行。
func (s *ApplicationService) BindEnvironment(ctx context.Context, appID string, in BindEnvironmentInput, operator string) (*model.GitOpsBinding, error) {
	envID := strings.TrimSpace(in.EnvironmentID)
	namespace := strings.TrimSpace(in.Namespace)
	if envID == "" {
		return nil, errx.Validation("请选择目标环境")
	}
	env, err := s.resolveActiveEnvForOnboard(ctx, envID)
	if err != nil {
		return nil, err
	}
	if !env.IsHost() && namespace == "" {
		return nil, errx.Validation("请选择目标环境与 K8s 名称空间")
	}
	if s.gitopsBindings == nil {
		return nil, errx.ServiceUnavailable("环境绑定仓储未装配")
	}
	if !env.IsHost() && s.gitlabs == nil {
		return nil, errx.ServiceUnavailable("GitLab 仓库服务未配置")
	}

	deadline := time.Now().Add(30 * time.Second)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	_, release, err := claimApplicationWrite(ctx, s.apps, appID, deadline, false)
	if err != nil {
		return nil, err
	}
	defer release()

	app, err := s.apps.FindByID(ctx, appID)
	if errors.Is(err, model.ErrApplicationNotFound) || app == nil {
		return nil, errx.NotFound("应用不存在")
	}
	if err != nil {
		return nil, err
	}
	bound, err := s.hasExplicitEnvBinding(ctx, app, env.ID)
	if err != nil {
		return nil, err
	}
	if bound {
		return nil, errx.Conflict("该环境已完成绑定，无需重复接入")
	}
	if err := s.validateSameEnvTypeForOnboard(ctx, app, env); err != nil {
		return nil, err
	}

	// Host 型环境：跳过 K8s 存量负载探测与 GitOps 仓库写入，登记轻量环境绑定并初始化标准 3 节点 DAG 流水线
	if env.IsHost() {
		row := &model.ApplicationGitOpsBinding{
			ApplicationID: app.ID,
			EnvironmentID: env.ID,
		}
		if err := s.gitopsBindings.Save(ctx, row); err != nil {
			return nil, err
		}
		if s.pipelines != nil {
			if _, perr := s.pipelines.FindByApplicationAndEnv(ctx, app.ID, env.ID); errors.Is(perr, model.ErrPipelineNotFound) {
				eid := env.ID
				p := &model.Pipeline{
					ApplicationID: app.ID,
					EnvironmentID: &eid,
					Provider:      model.PipelineProviderDAG,
				}
				if _, uerr := s.pipelines.Upsert(ctx, p); uerr != nil {
					logger.L.Warn("接入主机环境后初始化默认流水线失败", zap.String("app_id", app.ID), zap.String("env_id", env.ID), zap.Error(uerr))
				} else if p.ID != "" {
					var dbHandle *gorm.DB
					if s.apps != nil && s.apps.DB() != nil {
						dbHandle = s.apps.DB().WithContext(ctx)
					}
					nodes, nerr := buildInitialHostDAGNodes(dbHandle, p.ID, app, env, nil)
					if nerr != nil {
						logger.L.Warn("构建主机环境默认 DAG 节点失败", zap.String("app_id", app.ID), zap.String("env_id", env.ID), zap.Error(nerr))
					} else if len(nodes) > 0 {
						ptrs := make([]*model.PipelineNode, len(nodes))
						for i := range nodes {
							ptrs[i] = &nodes[i]
						}
						if rerr := s.pipelines.ReplaceNodes(ctx, p.ID, ptrs); rerr != nil {
							logger.L.Warn("写入主机环境默认 DAG 节点失败", zap.String("pipeline_id", p.ID), zap.Error(rerr))
						}
					}
				}
			}
		}
		s.notifyEnvCountsChanged()
		return row.ToBinding(), nil
	}

	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode == "" {
		mode = BindModeInit
	}
	if mode != BindModeInit && mode != BindModeAdopt {
		return nil, errx.Validation("mode 仅支持 init / adopt")
	}
	if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
		return nil, errx.Validation("名称空间不合法（须符合 RFC1123）: " + strings.Join(errs, "; "))
	}
	probeCtx, probeCancel := context.WithTimeout(ctx, 15*time.Second)
	defer probeCancel()
	var row *model.ApplicationGitOpsBinding
	if mode == BindModeAdopt {
		row, err = s.adoptEnvWorkload(probeCtx, app, env, in, operator)
		if err != nil {
			return nil, err
		}
	} else {
		existing, namespaces, err := s.probeClusterForOnboard(probeCtx, env, app.Name)
		if err != nil {
			return nil, err
		}
		existing = s.filterOtherEnvManagedDeployments(probeCtx, app, env.ID, namespace, existing)
		if len(existing) > 0 {
			return nil, errx.Conflict(fmt.Sprintf("目标环境 %s 集群中已存在同名存量 Deployment（%s/%s），请使用「原地收编」（mode=adopt）", env.Name, existing[0].Namespace, existing[0].Name))
		}
		if namespaces == nil {
			if nss, nerr := k8s.ListNamespaces(probeCtx, []byte(env.K8sKubeconfig)); nerr == nil {
				namespaces = nss
			}
		}
		if !slices.Contains(namespaces, namespace) && !env.AllowCreateNamespace {
			return nil, errx.Validation("所选名称空间不存在或正在删除，请刷新后重新选择（该环境未开启自动创建命名空间）")
		}
		row, err = s.initializeEnvGitOps(ctx, app, env, GreenfieldOptions{
			Namespace: namespace, Replicas: int32(in.Replicas),
			CPURequest: in.CPURequest, MemoryRequest: in.MemoryRequest, CPULimit: in.CPULimit, MemoryLimit: in.MemoryLimit,
			ServicePort: int32(in.ServicePort), CreateService: in.CreateService,
			IngressHost: in.IngressHost, IngressClass: in.IngressClass,
			CloneFromEnvID: in.CloneFromEnvID,
		}, operator)
		if err != nil {
			return nil, err
		}
		row.ApplicationID = app.ID
		if err := s.ensureBindingUnique(ctx, env, row); err != nil {
			return nil, err
		}
	}
	if err := s.gitopsBindings.Save(ctx, row); err != nil {
		return nil, err
	}
	s.initEnvBuildConfigFromDefaults(ctx, app, env)
	s.initEnvDefaultK8sPipeline(ctx, app, env)
	s.notifyEnvCountsChanged()
	return row.ToBinding(), nil
}

// initEnvDefaultK8sPipeline 为新接入的 K8s/GitOps 环境初始化标准 3 节点 DAG 流水线（已存在则不覆盖，失败仅告警）。
func (s *ApplicationService) initEnvDefaultK8sPipeline(ctx context.Context, app *model.Application, env *model.Environment) {
	if app == nil || env == nil || env.IsHost() || s.pipelines == nil {
		return
	}
	plRepo := s.pipelines
	if _, perr := plRepo.FindByApplicationAndEnv(ctx, app.ID, env.ID); !errors.Is(perr, model.ErrPipelineNotFound) {
		return
	}
	eid := env.ID
	p := &model.Pipeline{
		ApplicationID: app.ID,
		EnvironmentID: &eid,
		Provider:      model.PipelineProviderDAG,
	}
	if _, uerr := plRepo.Upsert(ctx, p); uerr != nil {
		logger.L.Warn("接入 K8s 环境后初始化默认流水线失败", zap.String("app_id", app.ID), zap.String("env_id", env.ID), zap.Error(uerr))
		return
	}
	if p.ID == "" {
		return
	}
	nodes := buildInitialK8sDAGNodes(p.ID, app, env)
	if len(nodes) == 0 {
		return
	}
	ptrs := make([]*model.PipelineNode, len(nodes))
	for i := range nodes {
		ptrs[i] = &nodes[i]
	}
	if rerr := plRepo.ReplaceNodes(ctx, p.ID, ptrs); rerr != nil {
		logger.L.Warn("写入 K8s 环境默认 DAG 节点失败", zap.String("pipeline_id", p.ID), zap.Error(rerr))
	}
}

// initEnvBuildConfigFromDefaults 接入新环境后按环境默认镜像凭证/项目初始化该环境构建配置（已存在则不覆盖，失败仅告警）。
func (s *ApplicationService) initEnvBuildConfigFromDefaults(ctx context.Context, app *model.Application, env *model.Environment) {
	if s.buildConfigs == nil || env == nil || strings.TrimSpace(env.DefaultRegistryCredentialID) == "" {
		return
	}
	if existing, err := s.buildConfigs.Find(ctx, app.ID, env.ID); err != nil || existing != nil {
		return
	}
	row := &model.ApplicationBuildConfig{
		ApplicationID: app.ID, EnvironmentID: env.ID,
		RegistryType: app.RegistryType, RegistryURL: app.RegistryURL,
		RegistryProject: strings.TrimSpace(env.DefaultRegistryProject), RegistryCredentialID: strings.TrimSpace(env.DefaultRegistryCredentialID),
		DockerfileSource: app.DockerfileSource, DockerfilePath: app.DockerfilePath,
		BuildTemplateID: app.BuildTemplateID, BuildTemplateVersion: app.BuildTemplateVersion,
		BuildTemplateParams: app.BuildTemplateParams, DockerfileInline: app.DockerfileInline,
	}
	if s.creds != nil {
		if cred, err := s.creds.FindByID(ctx, row.RegistryCredentialID); err == nil && cred != nil {
			row.RegistryType = cred.Type
			if derived := buildRegistryURLFromCredential(cred, row.RegistryProject); derived != "" {
				row.RegistryURL = derived
			}
		}
	}
	if row.DockerfileSource == "" {
		row.DockerfileSource = "repo"
	}
	if err := s.buildConfigs.Save(ctx, row); err != nil {
		logger.L.Warn("接入环境后初始化环境构建配置失败", zap.String("app_id", app.ID), zap.String("env_id", env.ID), zap.Error(err))
	}
}

// IsValidWorkloadKind 校验受管工作负载类型：支持 Deployment | StatefulSet | CronJob。
func IsValidWorkloadKind(kind string) bool {
	switch strings.TrimSpace(kind) {
	case "", model.WorkloadKindDeployment, model.WorkloadKindStatefulSet, model.WorkloadKindCronJob:
		return true
	default:
		return false
	}
}

// adoptEnvWorkload mode=adopt 原地收编：支持 Deployment / StatefulSet / CronJob（支持异名）及伴生 Service/Ingress，
// 生成零 spec.template 差异清单写入 envs/<env>/<app>/，创建 Kustomize ArgoCD Application。
func (s *ApplicationService) adoptEnvWorkload(ctx context.Context, app *model.Application, env *model.Environment, in BindEnvironmentInput, operator string) (*model.ApplicationGitOpsBinding, error) {
	if !IsValidWorkloadKind(in.WorkloadKind) {
		return nil, errx.Validation("workload_kind 仅支持 Deployment、StatefulSet 或 CronJob")
	}
	kind := strings.TrimSpace(in.WorkloadKind)
	if kind == "" {
		kind = model.WorkloadKindDeployment
	}
	if kind == model.WorkloadKindStatefulSet || kind == model.WorkloadKindCronJob {
		return s.adoptExtendedEnvWorkload(ctx, app, env, kind, in, operator)
	}
	namespace := strings.TrimSpace(in.Namespace)
	workload := strings.TrimSpace(in.WorkloadName)
	if workload == "" {
		workload = app.Name
	}
	insp, err := k8s.InspectDeploymentForAdopt(ctx, []byte(env.K8sKubeconfig), namespace, workload)
	if err != nil {
		return nil, errx.Validation(fmt.Sprintf("读取存量 Deployment %s/%s 失败: %v", namespace, workload, err))
	}
	if insp.HPAProbeError != nil {
		return nil, errx.ServiceUnavailableDetail("探测 HPA 失败（权限不足时拒绝收编，避免副本冲突）: ", insp.HPAProbeError)
	}
	if insp.ManagedByLabel {
		return nil, errx.Conflict(fmt.Sprintf("Deployment %s/%s 已被 ArgoCD 或其他平台纳管，不能原地收编", namespace, workload))
	}
	expectedArgoApp := kustomize.ArgoCDApplicationName(app.Name, env.Name)
	safeSvcs := insp.Services
	safeIngs := insp.Ingresses
	if in.IncludeServices || in.IncludeIngresses {
		svcSet := make(map[string]bool, len(insp.Services)+1)
		filteredSvcs := make([]*corev1.Service, 0, len(insp.Services))
		for _, svc := range insp.Services {
			if svc == nil {
				continue
			}
			svcSet[svc.Name] = true
			if in.IncludeServices {
				if reason := k8s.ExternalManagementConflict(svc.ObjectMeta, expectedArgoApp); reason != "" {
					return nil, errx.Conflict(fmt.Sprintf("伴生 Service %s/%s 无法导入：%s", svc.Namespace, svc.Name, reason))
				}
				filteredSvcs = append(filteredSvcs, svc)
			}
		}
		if len(svcSet) == 0 {
			svcSet[workload] = true
		}
		safeSvcs = filteredSvcs
		if in.IncludeIngresses {
			filteredIngs := make([]*networkingv1.Ingress, 0, len(insp.Ingresses))
			for _, ing := range insp.Ingresses {
				if ing == nil {
					continue
				}
				if reason := k8s.ExternalManagementConflict(ing.ObjectMeta, expectedArgoApp); reason != "" {
					return nil, errx.Conflict(fmt.Sprintf("伴生 Ingress %s/%s 无法导入：%s", ing.Namespace, ing.Name, reason))
				}
				if exclusive, others := k8s.IngressExclusiveToServices(ing, svcSet); !exclusive && len(others) > 0 {
					return nil, errx.Validation(fmt.Sprintf("伴生 Ingress %s/%s 为多服务共享网关（同时指向 %s），禁止单应用接管；请取消勾选「同步导入伴生 Ingress」后重试", ing.Namespace, ing.Name, strings.Join(others, "、")))
				}
				filteredIngs = append(filteredIngs, ing)
			}
			safeIngs = filteredIngs
		}
	}
	discovered := &takeover.DiscoveredDeployment{
		Deployment: insp.Deployment, Services: safeSvcs, Ingresses: safeIngs,
		Info: takeover.ScannedDeployment{Name: workload, Namespace: namespace, HPAManaged: insp.HPAManaged, HasHPA: insp.HPAManaged},
	}
	files, err := takeover.GenerateFilesWithOptions(discovered, takeover.BrownfieldFileOptions{
		AppID: app.ID, AppName: app.Name, EnvName: env.Name, Operator: operator, GeneratedAt: time.Now(),
		TargetContainer: strings.TrimSpace(in.TargetContainer), IncludeServices: in.IncludeServices, IncludeIngresses: in.IncludeIngresses,
	})
	if err != nil {
		return nil, errx.Validation("生成收编清单失败: " + err.Error())
	}
	if v, verr := validateTakeoverFiles(files, discovered); verr != nil {
		return nil, errx.Validation("收编清单校验失败: " + verr.Error())
	} else if v.Severity == takeover.SeverityMajor {
		return nil, errx.Conflict("收编清单与现网存在实质差异（会导致 Pod 重启），已拒绝: " + v.Diff)
	}
	repo, branch, err := resolveGitOpsRepoForEnv(ctx, s.gitlabs, env)
	if err != nil {
		return nil, errx.Conflict(err.Error())
	}
	row := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID, EnvironmentID: env.ID, Namespace: namespace,
		RepoURL: repo.URL, Revision: branch, KustomizePath: files.KustomizePath,
		WorkloadKind: model.WorkloadKindDeployment, WorkloadName: files.WorkloadName, TargetContainer: files.TargetContainer,
		Origin: model.GitOpsOriginImported, AutoSync: true, SelfHeal: true, HPAManaged: files.HPAManaged,
		IgnoreFields:      model.StringList(takeover.DefaultTakeoverUserIgnoreFields(insp.Deployment)),
		ArgoCDApplication: kustomize.ArgoCDApplicationName(app.Name, env.Name), Project: env.EffectiveArgoCDProject(),
	}
	if row.IgnoreFields == nil {
		row.IgnoreFields = model.StringList{}
	}
	if err := s.ensureBindingUnique(ctx, env, row); err != nil {
		return nil, err
	}
	writer, err := s.envTemplateWriter(repo, branch)
	if err != nil {
		return nil, err
	}
	if _, err := writer.Write(ctx, takeover.AppTemplateFiles{
		AppName: app.Name, EnvName: env.Name, WorkloadName: files.WorkloadName, Namespace: namespace, Operator: operator,
		Files: takeover.FilesFromTakeoverFiles(files), LocalFiles: files.LocalFiles,
	}, takeover.WriteOptions{}); err != nil {
		if errors.Is(err, takeover.ErrFileConflict) {
			return nil, errx.Conflict("GitOps 仓库已存在 " + files.KustomizePath + " 且内容不同，未覆盖: " + err.Error())
		}
		return nil, errx.ServiceUnavailableDetail("写入 GitOps 配置仓失败: ", err)
	}
	if strings.TrimSpace(env.ArgoCDURL) != "" {
		client, err := s.driftArgoClient(env)
		if err != nil {
			return nil, err
		}
		autoSync, selfHeal, allowNS := row.AutoSync, row.SelfHeal, env.AllowCreateNamespace
		manifest, err := argocd.RenderApplicationMap(argocd.ApplicationSpec{
			Kustomize: true, Name: row.ArgoCDApplication, Project: row.Project, SystemNamespace: "argocd",
			RepoURL: row.RepoURL, TargetRevision: row.Revision, Path: row.KustomizePath,
			DestinationServer: env.EffectiveArgoCDDestinationServer(), DestinationNamespace: namespace,
			AutoSync: &autoSync, SelfHeal: &selfHeal, AllowCreateNamespace: &allowNS, HPAManaged: row.HPAManaged,
			ApplicationID: app.ID, EnvironmentID: env.ID, EnvironmentName: env.Name,
			IgnoreDifferences: takeover.DefaultTakeoverIgnoreDifferences(insp.Deployment, row.HPAManaged),
		})
		if err != nil {
			return nil, err
		}
		exists, herr := client.HasApplication(ctx, row.ArgoCDApplication, row.Project)
		if herr != nil {
			return nil, errx.ServiceUnavailableDetail("查询 ArgoCD Application 失败: ", herr)
		}
		if exists {
			return nil, errx.Conflict("ArgoCD Application " + row.ArgoCDApplication + " 已存在，未覆盖")
		}
		if err := client.PostApplicationOnce(ctx, manifest); err != nil {
			return nil, errx.ServiceUnavailableDetail("创建 ArgoCD Application 失败: ", err)
		}
	}
	return row, nil
}

// adoptExtendedEnvWorkload 原地收编存量 StatefulSet / CronJob（首同步零差异写入 GitOps 仓并创建 ArgoCD Application）。
func (s *ApplicationService) adoptExtendedEnvWorkload(ctx context.Context, app *model.Application, env *model.Environment, kind string, in BindEnvironmentInput, operator string) (*model.ApplicationGitOpsBinding, error) {
	namespace := strings.TrimSpace(in.Namespace)
	workload := strings.TrimSpace(in.WorkloadName)
	if workload == "" {
		workload = app.Name
	}
	var client kubernetes.Interface
	var err error
	if s.clientsets != nil {
		client, err = s.clientsets.Get(env.ID, []byte(env.K8sKubeconfig))
	} else {
		client, err = k8s.ClientsetForKubeconfig([]byte(env.K8sKubeconfig))
	}
	if err != nil {
		return nil, errx.ServiceUnavailableDetail("连接目标 K8s 集群失败: ", err)
	}

	header := buildEnvHeaderMeta(env, namespace, app.Name, kind, workload)
	var (
		out         *kustomize.BrownfieldOutput
		hpaManaged  bool
		ignoreDiffs []map[string]any
	)
	switch kind {
	case model.WorkloadKindStatefulSet:
		liveSts, gerr := client.AppsV1().StatefulSets(namespace).Get(ctx, workload, metav1.GetOptions{})
		if gerr != nil {
			return nil, errx.Validation(fmt.Sprintf("读取存量 StatefulSet %s/%s 失败: %v", namespace, workload, gerr))
		}
		if k8s.HasManagedObjectLabel(liveSts.Labels) {
			return nil, errx.Conflict(fmt.Sprintf("StatefulSet %s/%s 已被 ArgoCD 或其他平台纳管，不能原地收编", namespace, workload))
		}
		if sens := k8s.DetectPlaintextSensitiveEnvs(liveSts.Spec.Template.Spec.Containers, liveSts.Spec.Template.Spec.InitContainers); len(sens) > 0 {
			return nil, errx.Validation("检测到明文敏感环境变量（请先改为 Secret 引用后再收编）: " + strings.Join(sens, ", "))
		}
		var hpaErr error
		hpaManaged, hpaErr = k8s.ProbeWorkloadHPAManaged(ctx, []byte(env.K8sKubeconfig), namespace, model.WorkloadKindStatefulSet, workload)
		if hpaErr != nil {
			return nil, errx.ServiceUnavailableDetail("探测 HPA 失败（权限不足时拒绝收编，避免副本冲突）: ", hpaErr)
		}
		var stsSvcs []*corev1.Service
		var stsIngs []*networkingv1.Ingress
		if in.IncludeServices || in.IncludeIngresses {
			svcs, ings := k8s.DiscoverWorkloadAccessEntries(ctx, client, namespace, workload, liveSts.Spec.Template.Labels)
			if in.IncludeServices {
				stsSvcs = svcs
			}
			if in.IncludeIngresses {
				stsIngs = ings
			}
		}
		out, err = kustomize.BuildBrownfieldStatefulSet(kustomize.BrownfieldStatefulSetInput{
			Header:          header,
			LiveStatefulSet: liveSts,
			Services:        stsSvcs,
			Ingresses:       stsIngs,
			TargetContainer: strings.TrimSpace(in.TargetContainer),
			HPAManaged:      hpaManaged,
		})
		ignoreDiffs = takeover.ChecksumIgnoreDifferencesForKind(liveSts.Spec.Template.Annotations, model.WorkloadKindStatefulSet)
	case model.WorkloadKindCronJob:
		liveCJ, gerr := client.BatchV1().CronJobs(namespace).Get(ctx, workload, metav1.GetOptions{})
		if gerr != nil {
			return nil, errx.Validation(fmt.Sprintf("读取存量 CronJob %s/%s 失败: %v", namespace, workload, gerr))
		}
		if k8s.HasManagedObjectLabel(liveCJ.Labels) {
			return nil, errx.Conflict(fmt.Sprintf("CronJob %s/%s 已被 ArgoCD 或其他平台纳管，不能原地收编", namespace, workload))
		}
		if sens := k8s.DetectPlaintextSensitiveEnvs(
			liveCJ.Spec.JobTemplate.Spec.Template.Spec.Containers,
			liveCJ.Spec.JobTemplate.Spec.Template.Spec.InitContainers,
		); len(sens) > 0 {
			return nil, errx.Validation("检测到明文敏感环境变量（请先改为 Secret 引用后再收编）: " + strings.Join(sens, ", "))
		}
		out, err = kustomize.BuildBrownfieldCronJob(kustomize.BrownfieldCronJobInput{
			Header:          header,
			LiveCronJob:     liveCJ,
			TargetContainer: strings.TrimSpace(in.TargetContainer),
		})
	default:
		return nil, errx.Validation("不支持的工作负载类型: " + kind)
	}
	if err != nil {
		return nil, errx.Validation(fmt.Sprintf("生成 %s 收编清单失败: %v", kind, err))
	}

	repo, branch, err := resolveGitOpsRepoForEnv(ctx, s.gitlabs, env)
	if err != nil {
		return nil, errx.Conflict(err.Error())
	}
	kustomizeDir := kustomize.EnvAppDir(env.Name, app.Name)
	row := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         namespace,
		RepoURL:           repo.URL,
		Revision:          branch,
		KustomizePath:     kustomizeDir,
		WorkloadKind:      kind,
		WorkloadName:      out.WorkloadName,
		TargetContainer:   out.TargetContainer,
		Origin:            model.GitOpsOriginImported,
		AutoSync:          true,
		SelfHeal:          true,
		HPAManaged:        hpaManaged,
		IgnoreFields:      model.StringList{},
		ArgoCDApplication: kustomize.ArgoCDApplicationName(app.Name, env.Name),
		Project:           env.EffectiveArgoCDProject(),
	}
	if err := s.ensureBindingUnique(ctx, env, row); err != nil {
		return nil, err
	}
	writer, err := s.envTemplateWriter(repo, branch)
	if err != nil {
		return nil, err
	}
	repoFiles := make(map[string]string, len(out.Files))
	for rel, content := range out.Files {
		repoFiles[kustomizeDir+"/"+rel] = content
	}
	if _, err := writer.Write(ctx, takeover.AppTemplateFiles{
		AppName: app.Name, EnvName: env.Name, WorkloadName: out.WorkloadName, Namespace: namespace, Operator: operator,
		Files: repoFiles, LocalFiles: out.Files,
	}, takeover.WriteOptions{}); err != nil {
		if errors.Is(err, takeover.ErrFileConflict) {
			return nil, errx.Conflict("GitOps 仓库已存在 " + kustomizeDir + " 且内容不同，未覆盖: " + err.Error())
		}
		return nil, errx.ServiceUnavailableDetail("写入 GitOps 配置仓失败: ", err)
	}
	if strings.TrimSpace(env.ArgoCDURL) != "" {
		argoClient, err := s.driftArgoClient(env)
		if err != nil {
			return nil, err
		}
		autoSync, selfHeal, allowNS := row.AutoSync, row.SelfHeal, env.AllowCreateNamespace
		manifest, err := argocd.RenderApplicationMap(argocd.ApplicationSpec{
			Kustomize: true, WorkloadKind: kind, Name: row.ArgoCDApplication, Project: row.Project, SystemNamespace: "argocd",
			RepoURL: row.RepoURL, TargetRevision: row.Revision, Path: row.KustomizePath,
			DestinationServer: env.EffectiveArgoCDDestinationServer(), DestinationNamespace: namespace,
			AutoSync: &autoSync, SelfHeal: &selfHeal, AllowCreateNamespace: &allowNS, HPAManaged: row.HPAManaged,
			ApplicationID: app.ID, EnvironmentID: env.ID, EnvironmentName: env.Name,
			IgnoreDifferences: ignoreDiffs,
		})
		if err != nil {
			return nil, err
		}
		exists, herr := argoClient.HasApplication(ctx, row.ArgoCDApplication, row.Project)
		if herr != nil {
			return nil, errx.ServiceUnavailableDetail("查询 ArgoCD Application 失败: ", herr)
		}
		if exists {
			return nil, errx.Conflict("ArgoCD Application " + row.ArgoCDApplication + " 已存在，未覆盖")
		}
		if err := argoClient.PostApplicationOnce(ctx, manifest); err != nil {
			return nil, errx.ServiceUnavailableDetail("创建 ArgoCD Application 失败: ", err)
		}
	}
	return row, nil
}

// envTemplateWriter 构造 GitOps 仓多文件原子写入器（与接管/部署共享仓库锁 repoURL#branch）。
func (s *ApplicationService) envTemplateWriter(repo *model.GitLabRepo, branch string) (*takeover.TemplateWriter, error) {
	projectID, err := gitlab.ParseProjectID(repo.URL)
	if err != nil {
		return nil, errx.Validation("GitOps 配置仓地址无效")
	}
	writer := takeover.NewTemplateWriter(gitlab.NewClient(repo.URL, repo.Token, gitlab.WithRetries(1)), projectID, branch)
	if s.gitOpsLocker != nil {
		writer.SetLocker(s.gitOpsLocker, repo.URL)
	}
	return writer, nil
}

// validateSameEnvTypeForOnboard 同应用多环境类型隔离：
// Docker 主机应用仅允许接入其他 Docker 主机环境，K8s 应用仅允许接入其他 K8s 环境，防止误混排。
func (s *ApplicationService) validateSameEnvTypeForOnboard(ctx context.Context, app *model.Application, targetEnv *model.Environment) error {
	if app == nil || targetEnv == nil || s.envs == nil {
		return nil
	}
	seenIDs := make(map[string]struct{})
	var existingIDs []string
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || id == targetEnv.ID {
			return
		}
		if _, ok := seenIDs[id]; ok {
			return
		}
		seenIDs[id] = struct{}{}
		existingIDs = append(existingIDs, id)
	}
	if s.gitopsBindings != nil {
		if rows, err := s.gitopsBindings.ListByApp(ctx, app.ID); err == nil {
			for _, r := range rows {
				addID(r.EnvironmentID)
			}
		}
	}
	for _, id := range existingIDs {
		existingEnv, err := s.envs.FindByID(ctx, id)
		if err != nil || existingEnv == nil {
			continue
		}
		if existingEnv.IsHost() != targetEnv.IsHost() {
			if existingEnv.IsHost() {
				return errx.Validation("当前应用为 Docker 主机应用，仅支持接入其他 Docker 主机环境")
			}
			return errx.Validation("当前应用为 K8s 应用，仅支持接入其他 K8s 集群环境")
		}
	}
	return nil
}
