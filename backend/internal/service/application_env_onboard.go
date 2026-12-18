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
	"github.com/unideploy/unideploy/pkg/errx"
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
	Status              string                   `json:"status"`
	Reason              string                   `json:"reason,omitempty"`
	BlockingEnvName     string                   `json:"blocking_env_name,omitempty"`
	ExistingDeployments []k8s.ExistingDeployment `json:"existing_deployments,omitempty"`
	Namespaces          []string                 `json:"namespaces,omitempty"`
	SuggestedNamespace  string                   `json:"suggested_namespace,omitempty"`
}

// BindEnvironmentInput 显式接入新环境：选择目标命名空间后初始化该环境的
// apps/<env>/<app>/values.yaml 并登记 application_gitops_bindings。
type BindEnvironmentInput struct {
	EnvironmentID string `json:"environment_id"`
	Namespace     string `json:"namespace"`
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
		res.Reason = "该环境已完成 GitOps 绑定，可直接配置与发布"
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
	if envID == "" || namespace == "" {
		return nil, errx.Validation("请选择目标环境与 K8s 名称空间")
	}
	env, err := s.resolveActiveEnvForOnboard(ctx, envID)
	if err != nil {
		return nil, err
	}
	if s.gitopsBindings == nil {
		return nil, errx.ServiceUnavailable("环境绑定仓储未装配")
	}
	if s.gitlabs == nil {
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
		return nil, errx.Conflict("该环境已完成 GitOps 绑定，无需重复接入")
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
	return created, nil
}
