package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// PodService 应用 Pod 运维（列表/日志/终端/网络测试），kubeconfig 取自环境配置
type PodService struct {
	apps *repository.ApplicationRepository
	envs *repository.EnvironmentRepository
	// applicationSvc 按环境解析 GitOps 绑定（跨环境毕业的环境在绑定表有独立行）；
	// 未装配时回退 applications.gitops 主绑定，单环境老应用行为不变
	applicationSvc *ApplicationService
	// prodOpsEnabled 生产环境 Pod 运维操作全局开关（默认禁用），
	// 与 handler 层前置检查形成双保险，防止绕过应用维度入口的调用路径
	prodOpsEnabled bool
}

func NewPodService(apps *repository.ApplicationRepository, envs *repository.EnvironmentRepository, prodOpsEnabled bool) *PodService {
	return &PodService{apps: apps, envs: envs, prodOpsEnabled: prodOpsEnabled}
}

// SetApplicationService 装配应用服务（main 装配点）
func (s *PodService) SetApplicationService(as *ApplicationService) { s.applicationSvc = as }

// envGitOpsBinding 解析指定环境的绑定（不含 takeover，接管由调用方优先判断）；
// 出错或无绑定时返回 nil，调用方回退标准路径
func (s *PodService) envGitOpsBinding(ctx context.Context, app *model.Application, envID string) *model.GitOpsBinding {
	if s.applicationSvc == nil || app == nil {
		return nil
	}
	b, err := s.applicationSvc.GitOpsBindingForEnv(ctx, app, envID)
	if err != nil {
		return nil
	}
	return b
}

func (s *PodService) workloadNameForEnv(ctx context.Context, app *model.Application, envID string) string {
	if app == nil {
		return ""
	}
	return effectiveWorkloadName(s.envGitOpsBinding(ctx, app, envID), app.Name)
}

func (s *PodService) workloadKindForEnv(ctx context.Context, app *model.Application, envID string) string {
	if b := s.envGitOpsBinding(ctx, app, envID); b != nil && strings.TrimSpace(b.WorkloadKind) != "" {
		return b.WorkloadKind
	}
	if app != nil && app.GitOps != nil && strings.TrimSpace(app.GitOps.WorkloadKind) != "" {
		return app.GitOps.WorkloadKind
	}
	return model.WorkloadKindDeployment
}

// guardProdExec 生产环境交互式 Pod 运维（终端/网络探测）开关拦截：
// 要求环境开启 allow_pod_exec 或全局开启 POD_PROD_OPERATIONS_ENABLED。
// 只读日志与事件已与该开关解绑，仅校验成员可见性与 PermPodsLogs。
func (s *PodService) guardProdExec(env *model.Environment) error {
	if env.IsProduction && !env.AllowPodExec && !s.prodOpsEnabled {
		return errx.Forbidden("生产环境 Pod 终端与网络探测未开启（可在环境设置开启 allow_pod_exec 或配置 POD_PROD_OPERATIONS_ENABLED=true）")
	}
	return nil
}

// PodSummary Pod 列表项（附环境名，用于前端按环境筛选）
type PodSummary struct {
	Name               string                 `json:"name"`
	Namespace          string                 `json:"namespace"`
	Environment        string                 `json:"environment"`
	Status             string                 `json:"status"`
	Reason             string                 `json:"reason,omitempty"`
	IP                 string                 `json:"ip,omitempty"`
	Node               string                 `json:"node"`
	Restarts           int32                  `json:"restarts"`
	CreatedAt          time.Time              `json:"created_at"`
	Containers         []k8s.ContainerSummary `json:"containers"`
	InitContainers     []k8s.ContainerSummary `json:"init_containers,omitempty"`
	CPUUsageMilli      *int64                 `json:"cpu_usage_milli,omitempty"`
	MemoryUsageBytes   *int64                 `json:"memory_usage_bytes,omitempty"`
	CPURequestMilli    *int64                 `json:"cpu_request_milli,omitempty"`
	MemoryRequestBytes *int64                 `json:"memory_request_bytes,omitempty"`
	CPULimitMilli      *int64                 `json:"cpu_limit_milli,omitempty"`
	MemoryLimitBytes   *int64                 `json:"memory_limit_bytes,omitempty"`
	CPUUsagePercent    *float64               `json:"cpu_usage_percent,omitempty"`
	MemoryUsagePercent *float64               `json:"memory_usage_percent,omitempty"`
}

// resolveEnv 按名称解析环境；envName 为空时回退到第一个启用环境
func (s *PodService) resolveEnv(ctx context.Context, envName string) (*model.Environment, error) {
	if envName != "" {
		env, err := s.envs.FindByName(ctx, envName)
		if err != nil {
			if errors.Is(err, model.ErrEnvironmentNotFound) {
				return nil, errx.NotFound("环境不存在: " + envName)
			}
			return nil, err
		}
		return env, nil
	}
	envs, err := s.envs.List(ctx, repository.EnvironmentListFilter{IsActive: boolPtr(true)})
	if err != nil {
		return nil, err
	}
	if len(envs) == 0 {
		return nil, errx.Validation("未配置任何启用的环境，无法查询运行时状态")
	}
	return &envs[0], nil
}

func boolPtr(v bool) *bool { return &v }

// ListForApplication 列出应用的 Pod：environment 为具体环境名或 all（遍历全部启用环境）
func (s *PodService) ListForApplication(ctx context.Context, appID string, environment string, status string) ([]PodSummary, error) {
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	environment = strings.TrimSpace(environment)
	if app.Takeover != nil {
		env, err := s.takeoverEnv(ctx, app)
		if err != nil {
			return nil, err
		}
		if environment != "" && environment != "all" && environment != env.Name {
			// 请求的是非接管环境（跨环境接管的毕业绑定环境页签等）：
			// 按部署位置聚合对应环境 Pod（失败静默跳过，与 GitOps 应用一致）。
			// 旧单环境路径在这里返回空，毕业环境页签的 Pods/对比卡拿不到集群实际（实际镜像 '-'）
			if err := s.apps.AttachDeploymentLocationsByID(ctx, app); err != nil {
				return nil, err
			}
			return s.podsForLocations(ctx, app, environment, status, "")
		}
		// 接管环境：读取失败保持响亮报错（集群不可达不能呈现为空成功）
		pods, err := k8s.ListWorkloadPods(ctx, []byte(env.K8sKubeconfig), app.Takeover.Namespace, s.workloadKindForEnv(ctx, app, env.ID), s.workloadNameForEnv(ctx, app, env.ID))
		if err != nil {
			return nil, errx.ServiceUnavailable("读取接管应用 Pod 失败，请检查绑定环境的 K8s 连接和工作负载读取权限")
		}
		out := summarizePods(pods, env.Name, status)
		// all/未指定环境：附加毕业绑定等其他部署位置（失败静默跳过），
		// 跨环境接管时毕业环境页签同样可见集群实际
		if environment == "" || environment == "all" {
			if err := s.apps.AttachDeploymentLocationsByID(ctx, app); err != nil {
				return nil, err
			}
			extra, err := s.podsForLocations(ctx, app, "", status, env.ID)
			if err == nil {
				out = append(out, extra...)
			}
		}
		return out, nil
	}
	// GitOps 应用按部署位置聚合：与列表/详情的位置装配同源（历史部署位置优先，
	// 无历史回退 GitOps 绑定），迁移环境后旧环境的残留 Pod 仍可见，
	// 不再只查当前绑定环境；旧式全局绑定（无环境且无历史）回退下方全启用环境遍历
	if app.GitOps != nil || (s.applicationSvc != nil && s.applicationSvc.gitopsBindings != nil) {
		if err := s.apps.AttachDeploymentLocationsByID(ctx, app); err != nil {
			return nil, err
		}
		if len(app.DeploymentLocations) > 0 {
			return s.podsForLocations(ctx, app, environment, status, "")
		}
	}
	var envs []model.Environment
	if environment != "" && environment != "all" {
		env, err := s.resolveEnv(ctx, environment)
		if err != nil {
			return nil, err
		}
		envs = []model.Environment{*env}
	} else {
		envs, err = s.envs.List(ctx, repository.EnvironmentListFilter{IsActive: boolPtr(true)})
		if err != nil {
			return nil, err
		}
		if len(envs) == 0 {
			return nil, errx.Validation("未配置任何启用的环境，无法查询运行时状态")
		}
	}
	out := make([]PodSummary, 0, 8)
	// 各环境并行查询（受 podsLocationConcurrency 限流，ctx 取消及时退出）：
	// 结果按环境顺序回填，输出顺序与串行版一致
	results := make([][]PodSummary, len(envs))
	sem := make(chan struct{}, podsLocationConcurrency)
	var wg sync.WaitGroup
	for i := range envs {
		wg.Add(1)
		go func(i int, env *model.Environment) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			results[i] = s.podsForEnv(ctx, app, env, status)
		}(i, &envs[i])
	}
	wg.Wait()
	for _, pods := range results {
		out = append(out, pods...)
	}
	return out, nil
}

// podsLocationConcurrency 按部署位置查询 Pod 的最大并发，与运行时状态聚合口径一致
const podsLocationConcurrency = 8

// podsForLocations 按部署位置聚合并行查询 Pod：每个位置用各自的环境集群与
// namespace（历史记录的 namespace 可能与当前绑定不同）；环境已删除或不可加载、
// 单集群查询失败都只跳过该位置，不阻断其余位置；全部位置失败时返回聚合错误，
// 避免前端把集群故障误显示为「无 Pod」
// skipEnvID 需要从聚合中剔除的环境（接管分支已响亮读取接管环境，附加其余位置时跳过避免重复）
func (s *PodService) podsForLocations(ctx context.Context, app *model.Application, environment, status, skipEnvID string) ([]PodSummary, error) {
	type target struct {
		env       *model.Environment
		namespace string
	}
	// 批量预加载涉及的环境，消除按位置循环 FindByID 的 N+1 查询
	envIDSet := make(map[string]struct{}, len(app.DeploymentLocations))
	envIDs := make([]string, 0, len(app.DeploymentLocations))
	for _, loc := range app.DeploymentLocations {
		if loc.EnvironmentID == skipEnvID {
			continue
		}
		if environment != "" && environment != "all" && environment != loc.EnvironmentName {
			continue
		}
		if _, seen := envIDSet[loc.EnvironmentID]; !seen {
			envIDSet[loc.EnvironmentID] = struct{}{}
			envIDs = append(envIDs, loc.EnvironmentID)
		}
	}
	envByID := make(map[string]*model.Environment, len(envIDs))
	if len(envIDs) > 0 {
		loaded, err := s.envs.FindByIDs(ctx, envIDs)
		if err == nil {
			for i := range loaded {
				envCopy := loaded[i]
				envByID[envCopy.ID] = &envCopy
			}
		}
	}
	targets := make([]target, 0, len(app.DeploymentLocations))
	for _, loc := range app.DeploymentLocations {
		if loc.EnvironmentID == skipEnvID {
			continue
		}
		if environment != "" && environment != "all" && environment != loc.EnvironmentName {
			continue
		}
		env, ok := envByID[loc.EnvironmentID]
		if !ok {
			continue
		}
		targets = append(targets, target{env: env, namespace: loc.Namespace})
	}
	results := make([][]PodSummary, len(targets))
	failures := make([]error, len(targets))
	// 按位置并发查询需要限流：位置数随应用部署历史增长，不限并发会同时打满多个集群
	sem := make(chan struct{}, podsLocationConcurrency)
	var wg sync.WaitGroup
	for i := range targets {
		wg.Add(1)
		go func(i int, tg target) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				failures[i] = ctx.Err()
				return
			}
			pods, err := k8s.ListWorkloadPods(ctx, []byte(tg.env.K8sKubeconfig), tg.namespace, s.workloadKindForEnv(ctx, app, tg.env.ID), s.workloadNameForEnv(ctx, app, tg.env.ID))
			if err != nil {
				failures[i] = fmt.Errorf("%s/%s: %w", tg.env.Name, tg.namespace, err)
				return
			}
			results[i] = summarizePods(pods, tg.env.Name, status)
		}(i, targets[i])
	}
	wg.Wait()
	// 部分位置成功时仍返回可用结果；全部失败必须返回错误，避免页面误显示「无 Pod」
	if len(targets) > 0 {
		var failed []error
		for _, err := range failures {
			if err != nil {
				failed = append(failed, err)
			}
		}
		if len(failed) == len(targets) {
			return nil, errx.ServiceUnavailable(fmt.Sprintf("全部 %d 个部署位置的 Pod 查询均失败: %v", len(targets), errors.Join(failed...)))
		}
	}
	out := make([]PodSummary, 0, 8)
	for _, pods := range results {
		out = append(out, pods...)
	}
	return out, nil
}

// podsForEnv 查询单个环境的 Pod：该环境有绑定（接管或 GitOps 绑定行）时按
// 绑定 namespace+名称过滤；普通应用按「应用-环境」工作负载标签圈定，标签无命中回退全 namespace 列表。
// 命名空间与 ArgoCD 名按 environmentId 解析——跨环境毕业的环境在绑定表有独立行，
// 不能再读 applications.gitops 主绑定（指向首毕业环境）。
func (s *PodService) podsForEnv(ctx context.Context, app *model.Application, env *model.Environment, status string) []PodSummary {
	namespace := app.DeploymentNamespace()
	argocdName := ArgoCDApplicationName(app.Name, env.Name)
	bound := false
	switch {
	case app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered && app.Takeover.EnvironmentID == env.ID:
		// 接管进行中：ArgoCD 名与 namespace 以 takeover binding 为准
		bound = true
		if app.Takeover.ArgoCDApplication != "" {
			argocdName = app.Takeover.ArgoCDApplication
		}
		if app.Takeover.Namespace != "" {
			namespace = app.Takeover.Namespace
		}
	default:
		if b := s.envGitOpsBinding(ctx, app, env.ID); b != nil {
			bound = true
			if b.ArgoCDApplication != "" {
				argocdName = b.ArgoCDApplication
			}
			if b.Namespace != "" {
				namespace = b.Namespace
			}
		}
	}
	if bound {
		pods, err := k8s.ListWorkloadPods(ctx, []byte(env.K8sKubeconfig), namespace, s.workloadKindForEnv(ctx, app, env.ID), s.workloadNameForEnv(ctx, app, env.ID))
		if err != nil {
			return nil
		}
		return summarizePods(pods, env.Name, status)
	}
	// 环境交付单元过滤：多环境可共享同一集群，按「应用-环境」的工作负载标签
	// （app=<ArgoCD 应用名>-demo，与部署 chart 约定一致）圈定各自的 Pod，避免同一
	// Pod 被多个环境重复上报、环境间互相串显；标签无命中时回退到未过滤列表，兼容非本平台 chart 约定的应用
	selector := "app=" + argocdName + "-demo"
	pods, err := k8s.ListPods(ctx, []byte(env.K8sKubeconfig), namespace, selector)
	if err != nil {
		// 单个集群不可达不阻断整体，前端可见对应环境无数据
		return nil
	}
	if len(pods) == 0 {
		if all, listErr := k8s.ListPods(ctx, []byte(env.K8sKubeconfig), namespace); listErr == nil {
			pods = all
		}
	}
	return summarizePods(pods, env.Name, status)
}

func summarizePods(pods []k8s.PodInfo, environment, status string) []PodSummary {
	out := make([]PodSummary, 0, len(pods))
	for _, pod := range pods {
		if status != "" && !strings.EqualFold(pod.Status, status) {
			continue
		}
		out = append(out, PodSummary{
			Name:               pod.Name,
			Namespace:          pod.Namespace,
			Environment:        environment,
			Status:             pod.Status,
			Reason:             pod.Reason,
			IP:                 pod.IP,
			Node:               pod.Node,
			Restarts:           pod.Restarts,
			CreatedAt:          pod.CreatedAt,
			Containers:         pod.Containers,
			InitContainers:     pod.InitContainers,
			CPUUsageMilli:      pod.CPUUsageMilli,
			MemoryUsageBytes:   pod.MemoryUsageBytes,
			CPURequestMilli:    pod.CPURequestMilli,
			MemoryRequestBytes: pod.MemoryRequestBytes,
			CPULimitMilli:      pod.CPULimitMilli,
			MemoryLimitBytes:   pod.MemoryLimitBytes,
			CPUUsagePercent:    pod.CPUUsagePercent,
			MemoryUsagePercent: pod.MemoryUsagePercent,
		})
	}
	return out
}

func (s *PodService) takeoverEnv(ctx context.Context, app *model.Application) (*model.Environment, error) {
	b := app.Takeover
	if b.Status != "registered" || b.EnvironmentID == "" || b.Namespace == "" {
		return nil, errx.Validation("接管绑定未生效，请检查登记状态、环境和命名空间")
	}
	env, err := s.envs.FindByID(ctx, b.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("接管应用绑定的环境不存在")
		}
		return nil, err
	}
	if !env.IsActive {
		return nil, errx.Validation("接管应用绑定的环境未启用")
	}
	return env, nil
}

// PodLogResult Pod 日志读取结果
type PodLogResult struct {
	Pod         string    `json:"pod"`
	Container   string    `json:"container"`
	Environment string    `json:"environment"`
	Namespace   string    `json:"namespace"`
	FetchedAt   time.Time `json:"fetched_at"`
	Log         string    `json:"log"`
}

// AppPodLog 应用维度读取 Pod 日志：校验应用运行位置和 Pod 归属，
// 支持 previous=true 获取上一次崩溃退出容器实例日志；生产环境只读日志已解绑 prodOpsEnabled。
func (s *PodService) AppPodLog(ctx context.Context, appID string, namespace string, pod string, container string, environment string, tailLines int64, sinceSeconds int64, previous bool) (*PodLogResult, error) {
	env, err := s.appScopedEnv(ctx, appID, namespace, environment)
	if err != nil {
		return nil, err
	}
	if err := s.requireApplicationPod(ctx, appID, env, namespace, pod); err != nil {
		return nil, err
	}
	return s.podLogInEnv(ctx, env, namespace, pod, container, tailLines, sinceSeconds, previous)
}

// podLogInEnv 在已解析的环境上读取日志
func (s *PodService) podLogInEnv(ctx context.Context, env *model.Environment, namespace string, pod string, container string, tailLines int64, sinceSeconds int64, previous bool) (*PodLogResult, error) {
	log, err := k8s.GetPodLogWithOptions(ctx, []byte(env.K8sKubeconfig), namespace, pod, container, tailLines, sinceSeconds, previous)
	if err != nil {
		if k8s.IsPodLogInvalid(err) {
			return nil, errx.Validation("Pod 日志读取失败：容器不存在或请求无效，请确认容器名")
		}
		return nil, err
	}
	return &PodLogResult{
		Pod:         pod,
		Container:   container,
		Environment: env.Name,
		Namespace:   namespace,
		FetchedAt:   time.Now(),
		Log:         log,
	}, nil
}

// AppPodEvents 应用维度读取 Pod 事件：校验应用运行位置与 Pod 归属后查询 K8s Events，
// 供日志弹窗的拉取失败诊断框展示 Kubelet 错误详情（生产只读诊断已解绑 prodOpsEnabled）
func (s *PodService) AppPodEvents(ctx context.Context, appID string, namespace string, pod string, environment string) ([]k8s.PodEvent, error) {
	env, err := s.appScopedEnv(ctx, appID, namespace, environment)
	if err != nil {
		return nil, err
	}
	if err := s.requireApplicationPod(ctx, appID, env, namespace, pod); err != nil {
		return nil, err
	}
	return k8s.ListPodEvents(ctx, []byte(env.K8sKubeconfig), namespace, pod)
}

// DeletePod 安全驱逐重建单实例 Pod：严格校验目标 Pod 归属该应用在该环境的 EffectiveWorkloadName(app.Name)
// （通过 Deployment Selector + OwnerReference ReplicaSet 链路双重核验，绝不允许误删同 Namespace 其他应用的 Pod）。
func (s *PodService) DeletePod(ctx context.Context, appID, envParam, namespace, podName string) error {
	podName = strings.TrimSpace(podName)
	if podName == "" {
		return errx.Validation("Pod 名称不能为空")
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return errx.NotFound("应用不存在")
		}
		return err
	}
	env, err := s.appScopedEnv(ctx, appID, namespace, envParam)
	if err != nil {
		return err
	}
	workloadKind := s.workloadKindForEnv(ctx, app, env.ID)
	workloadName := s.workloadNameForEnv(ctx, app, env.ID)
	if err := k8s.DeleteWorkloadPod(ctx, []byte(env.K8sKubeconfig), namespace, workloadKind, workloadName, podName); err != nil {
		if errors.Is(err, k8s.ErrPodNotOwnedByDeployment) {
			return errx.Forbidden("目标 Pod 不属于该应用的工作负载，禁止越权删除")
		}
		if apierrors.IsNotFound(err) {
			return errx.NotFound("Pod 不存在: " + podName)
		}
		return errx.ServiceUnavailableDetail("删除 Pod 失败: ", err)
	}
	return nil
}

// appScopedEnv 校验 Pod 的 namespace 归属并解析环境：
// 普通应用 namespace 必须等于 GitOps 部署名称空间（旧应用回退应用名）；接管应用必须等于绑定 namespace，
// 跨环境接管并存时仅接管环境走接管绑定，已毕业的 GitOps 环境按其环境绑定校验，
// 防止借应用入口越权访问其他命名空间
func (s *PodService) appScopedEnv(ctx context.Context, appID string, namespace string, environment string) (*model.Environment, error) {
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	want := app.DeploymentNamespace()
	requested := strings.TrimSpace(environment)
	var env *model.Environment
	if requested == "" && app.Takeover != nil {
		env, err = s.takeoverEnv(ctx, app)
		if err != nil {
			return nil, err
		}
		want = app.Takeover.Namespace
	} else {
		env, err = s.resolveEnv(ctx, requested)
		if err != nil {
			return nil, err
		}
		if isTakeoverEnv(app, env.ID) {
			env, err = s.takeoverEnv(ctx, app)
			if err != nil {
				return nil, err
			}
			want = app.Takeover.Namespace
		} else if b := s.envGitOpsBinding(ctx, app, env.ID); b != nil {
			// 跨环境毕业的环境在绑定表有独立 namespace，须按环境绑定校验，不能用主绑定 namespace
			if b.Namespace != "" {
				want = b.Namespace
			}
		} else if app.Takeover != nil {
			return nil, errx.Forbidden("Pod 环境与应用接管绑定不一致")
		}
	}
	if namespace != want {
		return nil, errx.Forbidden("Pod 不属于该应用（namespace 与应用部署位置不一致）")
	}
	return env, nil
}

func (s *PodService) requireApplicationPod(ctx context.Context, appID string, env *model.Environment, namespace, pod string) error {
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		return err
	}
	b := s.envGitOpsBinding(ctx, app, env.ID)
	if app.Takeover == nil && app.GitOps == nil && b == nil {
		_, err := s.resolveForPod(ctx, namespace, pod, env.Name)
		return err
	}
	workloadKind := s.workloadKindForEnv(ctx, app, env.ID)
	pods, err := k8s.ListWorkloadPods(ctx, []byte(env.K8sKubeconfig), namespace, workloadKind, effectiveWorkloadName(b, app.Name))
	if err != nil {
		return err
	}
	for _, p := range pods {
		if p.Name == pod {
			return nil
		}
	}
	return errx.NotFound("Pod 不属于该应用的工作负载")
}

// AppPodEnv 校验应用与 namespace 归属并返回环境对象（供 handler 做生产环境与 allow_pod_exec 条件授权）
func (s *PodService) AppPodEnv(ctx context.Context, appID string, namespace string, environment string) (*model.Environment, error) {
	return s.appScopedEnv(ctx, appID, namespace, environment)
}

// AppPodEnvName 校验应用与 namespace 归属并返回环境名与生产标记
// （供 handler 做生产环境的条件授权；生产判定以 is_production 标记为准）
func (s *PodService) AppPodEnvName(ctx context.Context, appID string, namespace string, environment string) (string, bool, error) {
	env, err := s.appScopedEnv(ctx, appID, namespace, environment)
	if err != nil {
		return "", false, err
	}
	return env.Name, env.IsProduction, nil
}

// resolveForPod 解析 Pod 所在环境并校验 Pod 存在于该环境的命名空间
func (s *PodService) resolveForPod(ctx context.Context, namespace string, pod string, environment string) (*model.Environment, error) {
	env, err := s.resolveEnv(ctx, environment)
	if err != nil {
		return nil, err
	}
	pods, err := k8s.ListPods(ctx, []byte(env.K8sKubeconfig), namespace)
	if err != nil {
		return nil, err
	}
	for _, p := range pods {
		if p.Name == pod {
			return env, nil
		}
	}
	return nil, errx.NotFound("Pod 不存在: " + pod + "（环境 " + env.Name + "，namespace " + namespace + "）")
}

// ExecTarget 终端会话的运行参数（由 handler 校验后调用）
type ExecTarget struct {
	Kubeconfig []byte
	Namespace  string
	Pod        string
	Container  string
	Shell      string
	EnvName    string
}

// ResolveAppExecTarget 应用维度解析 exec 目标：namespace 须与应用部署位置一致
// （普通应用为部署名称空间，接管应用为绑定 namespace），并校验 Pod 归属应用工作负载
func (s *PodService) ResolveAppExecTarget(ctx context.Context, appID string, namespace string, pod string, container string, environment string) (*ExecTarget, error) {
	env, err := s.appScopedEnv(ctx, appID, namespace, environment)
	if err != nil {
		return nil, err
	}
	if err := s.requireApplicationPod(ctx, appID, env, namespace, pod); err != nil {
		return nil, err
	}
	return s.execTarget(env, namespace, pod, container)
}

func (s *PodService) execTarget(env *model.Environment, namespace string, pod string, container string) (*ExecTarget, error) {
	if err := s.guardProdExec(env); err != nil {
		return nil, err
	}
	return &ExecTarget{
		Kubeconfig: []byte(env.K8sKubeconfig),
		Namespace:  namespace,
		Pod:        pod,
		Container:  container,
		Shell:      "/bin/sh",
		EnvName:    env.Name,
	}, nil
}

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// NetworkTestResult 网络测试结果
type NetworkTestResult struct {
	Success     bool   `json:"success"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	LatencyMs   int64  `json:"latency_ms"`
	Output      string `json:"output"`
	Error       string `json:"error,omitempty"`
	Environment string `json:"environment"`
	Pod         string `json:"pod"`
	Namespace   string `json:"namespace"`
}

// NetworkTest 从 Pod 内部测试到 目标地址:端口 的 TCP 连通性（nc，回退 bash /dev/tcp）
func (s *PodService) NetworkTest(ctx context.Context, namespace string, pod string, container string, environment string, host string, port int) (*NetworkTestResult, error) {
	host, err := validateNetworkTestTarget(host, port)
	if err != nil {
		return nil, err
	}
	env, err := s.resolveForPod(ctx, namespace, pod, environment)
	if err != nil {
		return nil, err
	}
	return s.networkTestInEnv(ctx, env, namespace, pod, container, host, port)
}

// AppNetworkTest 应用维度 Pod 网络测试：校验应用运行位置与 Pod 归属，
// 允许具备应用可见权的开发者在非生产环境执行网络探测；生产环境受 POD_PROD_OPERATIONS_ENABLED 保护
func (s *PodService) AppNetworkTest(ctx context.Context, appID string, namespace string, pod string, container string, environment string, host string, port int) (*NetworkTestResult, error) {
	host, err := validateNetworkTestTarget(host, port)
	if err != nil {
		return nil, err
	}
	env, err := s.appScopedEnv(ctx, appID, namespace, environment)
	if err != nil {
		return nil, err
	}
	if err := s.guardProdExec(env); err != nil {
		return nil, err
	}
	if err := s.requireApplicationPod(ctx, appID, env, namespace, pod); err != nil {
		return nil, err
	}
	return s.networkTestInEnv(ctx, env, namespace, pod, container, host, port)
}

func validateNetworkTestTarget(host string, port int) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" || !hostPattern.MatchString(host) {
		return "", errx.Validation("目标地址非法（仅支持 IP / 域名）")
	}
	if port < 1 || port > 65535 {
		return "", errx.Validation("端口必须在 1-65535 之间")
	}
	return host, nil
}

func (s *PodService) networkTestInEnv(ctx context.Context, env *model.Environment, namespace string, pod string, container string, host string, port int) (*NetworkTestResult, error) {
	if err := s.guardProdExec(env); err != nil {
		return nil, err
	}
	// 优先 nc，其次 bash /dev/tcp；均不可用时报错
	script := fmt.Sprintf(
		"if command -v nc >/dev/null 2>&1; then nc -zv -w 3 %[1]s %[2]d 2>&1; "+
			"elif command -v bash >/dev/null 2>&1; then timeout 3 bash -c 'exec 3<>/dev/tcp/%[1]s/%[2]d' 2>&1 && echo \"Connection to %[1]s port %[2]d succeeded\"; "+
			"else echo '容器内缺少 nc 与 bash，无法执行网络测试'; exit 127; fi",
		host, port,
	)
	start := time.Now()
	output, execErr := k8s.ExecCapture(ctx, []byte(env.K8sKubeconfig), namespace, pod, container,
		[]string{"/bin/sh", "-c", script}, 15*time.Second)
	elapsed := time.Since(start).Milliseconds()
	result := &NetworkTestResult{
		Success:     execErr == nil,
		Host:        host,
		Port:        port,
		LatencyMs:   elapsed,
		Output:      strings.TrimSpace(output),
		Environment: env.Name,
		Pod:         pod,
		Namespace:   namespace,
	}
	if execErr != nil {
		// exec 底层错误可能包含集群/组件细节，只记日志；诊断信息以命令输出（output）为准
		logger.L.Warn("Pod 网络测试执行失败",
			zap.String("namespace", namespace), zap.String("pod", pod), zap.Error(execErr))
		result.Error = "网络测试执行失败（详见输出信息）"
	}
	return result, nil
}
