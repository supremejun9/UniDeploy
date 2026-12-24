package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"gorm.io/gorm"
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
	Namespaces          []string                 `json:"namespaces,omitempty"`
	SuggestedNamespace  string                   `json:"suggested_namespace,omitempty"`
}

// BindEnvironmentInput 显式接入新环境：
// - gitops 环境：选择目标命名空间后初始化 apps/<env>/<app>/values.yaml 并登记 application_gitops_bindings
// - host 环境：无需命名空间与 GitOps 仓库，直接建立环境绑定并初始化 DAG 流水线
type BindEnvironmentInput struct {
	EnvironmentID string `json:"environment_id"`
	Namespace     string `json:"namespace"`
}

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
	regURL := strings.TrimSpace(cred.RegistryURL)
	if regURL == "" {
		regURL = strings.TrimSpace(cfg.RegistryURL)
	}
	return regURL, cred.Username, cred.Secret, nil
}

// hasExplicitEnvBinding 判断应用是否已显式绑定目标环境（不含 environment_id 为空的存量单文件全局绑定）
func (s *ApplicationService) hasExplicitEnvBinding(ctx context.Context, app *model.Application, envID string) (bool, error) {
	if app.GitOps != nil && app.GitOps.EnvironmentID == envID {
		return true, nil
	}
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

func suggestOnboardNamespace(app *model.Application, namespaces []string) string {
	if app.GitOps != nil && app.GitOps.Namespace != "" && slices.Contains(namespaces, app.GitOps.Namespace) {
		return app.GitOps.Namespace
	}
	if slices.Contains(namespaces, app.Name) {
		return app.Name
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
		EnvironmentID:   env.ID,
		EnvironmentName: env.Name,
		EnvType:         env.EnvType,
	}
	if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered {
		if app.Takeover.EnvironmentID == env.ID {
			res.Status = EnvOnboardStatusAlreadyBound
			res.Reason = "该环境当前已处于接管登记状态"
			return res, nil
		}
		blocking := s.envDisplayName(ctx, app.Takeover.EnvironmentID)
		res.Status = EnvOnboardStatusTakeoverLocked
		res.BlockingEnvName = blocking
		res.Reason = fmt.Sprintf("应用正在环境 %s 接管中，待其毕业或回滚后才能接入新环境", blocking)
		return res, nil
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

	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	existing, namespaces, err := s.probeClusterForOnboard(probeCtx, env, app.Name)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		res.Status = EnvOnboardStatusExistingWorkload
		res.ExistingDeployments = existing
		res.Reason = fmt.Sprintf("目标环境 %s 集群中已存在同名存量 Deployment，建议前往接管工作台反推配置并安全收编，避免直接部署覆盖现有工作负载", env.Name)
		return res, nil
	}
	res.Status = EnvOnboardStatusReady
	res.Namespaces = namespaces
	res.SuggestedNamespace = suggestOnboardNamespace(app, namespaces)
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
	if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered {
		if app.Takeover.EnvironmentID == env.ID {
			return nil, errx.Conflict("该环境当前已处于接管登记状态，无需重复接入")
		}
		blocking := s.envDisplayName(ctx, app.Takeover.EnvironmentID)
		return nil, errx.Conflict(fmt.Sprintf("应用正在环境 %s 接管中，待其毕业或回滚后才能接入新环境", blocking))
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

	probeCtx, probeCancel := context.WithTimeout(ctx, 10*time.Second)
	defer probeCancel()
	existing, namespaces, err := s.probeClusterForOnboard(probeCtx, env, app.Name)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return nil, errx.Conflict(fmt.Sprintf("目标环境 %s 集群中已存在同名存量 Deployment（%s/%s），请前往接管工作台反推收编", env.Name, existing[0].Namespace, existing[0].Name))
	}
	if !slices.Contains(namespaces, namespace) {
		return nil, errx.Validation("所选名称空间不存在或正在删除，请刷新后重新选择")
	}

	created, err := s.initializeEnvGitOps(ctx, app, env, env.ID, namespace, operator)
	if err != nil {
		return nil, err
	}
	row := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		Namespace:     created.Namespace,
		RepoURL:       created.RepoURL,
		Revision:      created.Revision,
		ChartPath:     created.ChartPath,
		ValuesPath:    created.ValuesPath,
	}
	if err := s.gitopsBindings.Save(ctx, row); err != nil {
		return nil, err
	}
	s.notifyEnvCountsChanged()
	return created, nil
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
	if app.GitOps != nil {
		addID(app.GitOps.EnvironmentID)
	}
	if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered {
		addID(app.Takeover.EnvironmentID)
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
