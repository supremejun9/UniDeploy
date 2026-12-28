package kustomize

import (
	"fmt"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	sigsyaml "sigs.k8s.io/yaml"
)

// PatchTarget Kustomize patch target 选择器。
type PatchTarget struct {
	Group   string `json:"group,omitempty" yaml:"group,omitempty"`
	Version string `json:"version" yaml:"version"`
	Kind    string `json:"kind" yaml:"kind"`
	Name    string `json:"name" yaml:"name"`
}

// PatchEntry kustomization.yaml patches 列表项。
type PatchEntry struct {
	Target *PatchTarget `json:"target,omitempty" yaml:"target,omitempty"`
	Patch  string       `json:"patch,omitempty" yaml:"patch,omitempty"`
	Path   string       `json:"path,omitempty" yaml:"path,omitempty"`
}

// ConfigMapGeneratorArgs kustomization.yaml configMapGenerator 项（支持三期与手工维护保留）。
type ConfigMapGeneratorArgs struct {
	Name      string   `json:"name" yaml:"name"`
	Namespace string   `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Behavior  string   `json:"behavior,omitempty" yaml:"behavior,omitempty"`
	Files     []string `json:"files,omitempty" yaml:"files,omitempty"`
	Literals  []string `json:"literals,omitempty" yaml:"literals,omitempty"`
}

// KustomizationFile kustomization.yaml 结构化模型（严禁包含顶层 images 或 namespace）。
type KustomizationFile struct {
	APIVersion         string                   `json:"apiVersion" yaml:"apiVersion"`
	Kind               string                   `json:"kind" yaml:"kind"`
	Resources          []string                 `json:"resources" yaml:"resources"`
	ConfigMapGenerator []ConfigMapGeneratorArgs `json:"configMapGenerator,omitempty" yaml:"configMapGenerator,omitempty"`
	Patches            []PatchEntry             `json:"patches,omitempty" yaml:"patches,omitempty"`
}

// WorkloadGVK 动态映射 workloadKind 到 K8s Group/Version/Kind（预留 StatefulSet 与 CronJob）。
func WorkloadGVK(workloadKind string) (group, version, kind, apiVersion string) {
	switch strings.TrimSpace(workloadKind) {
	case "StatefulSet":
		return "apps", "v1", "StatefulSet", "apps/v1"
	case "CronJob":
		return "batch", "v1", "CronJob", "batch/v1"
	default:
		return "apps", "v1", "Deployment", "apps/v1"
	}
}

// EnvOverride 单条普通环境变量期望值。
type EnvOverride struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty"`
	Delete bool   `json:"delete,omitempty"`
}

// ProbeSpec 极简 HTTP/TCP 就绪探针配置。
type ProbeSpec struct {
	Enabled             bool   `json:"enabled"`
	Type                string `json:"type,omitempty"` // "http" (default) | "tcp"
	Path                string `json:"path,omitempty"`
	Port                int32  `json:"port,omitempty"`
	InitialDelaySeconds int32  `json:"initial_delay_seconds,omitempty"`
	PeriodSeconds       int32  `json:"period_seconds,omitempty"`
}

// ResourceQuotaPatch 容器成对资源配额（指针 nil=保持不变；指向空串 ""=显式置 null 删除基线限制）。
type ResourceQuotaPatch struct {
	CPURequest    *string `json:"cpu_request,omitempty"`
	MemoryRequest *string `json:"memory_request,omitempty"`
	CPULimit      *string `json:"cpu_limit,omitempty"`
	MemoryLimit   *string `json:"memory_limit,omitempty"`
}

// PatchUpdateRequest 高频运行配置 / 镜像发布 / 滚动重启更新请求。
type PatchUpdateRequest struct {
	Header          HeaderMeta
	WorkloadKind    string
	WorkloadName    string
	TargetContainer string
	HPAManaged      bool

	// Image 非 nil 时更新目标容器镜像（支持 repo:tag 或 repo:tag@sha256:...）
	Image *string
	// Replicas 非 nil 且 !HPAManaged 时更新副本数
	Replicas *int32
	// RestartedAt 非 nil 时更新或清除（空串清除）kubectl.kubernetes.io/restartedAt
	RestartedAt *string
	// PullSecretName 非 nil 时设置（空串代表不注入）imagePullSecrets
	PullSecretName *string
	// SecretRefs 非 nil 时设置目标容器 envFrom secretRef 列表
	SecretRefs *[]string
	// Resources 非 nil 时按字段更新/置空 requests 与 limits
	Resources *ResourceQuotaPatch
	// Envs 非 nil 时应用环境变量增改删（自动结合基线处理 valueFrom: null 与 $patch: delete）
	Envs []EnvOverride
	// ReplaceAllLiteralEnvs 为 true 时，基线/旧 patch 中未出现在 Envs 里的字面量 env 自动标记 $patch: delete（保留未覆盖的 valueFrom 引用）
	ReplaceAllLiteralEnvs bool
	// ReadinessProbe 非 nil 时更新或移除目标容器就绪探针
	ReadinessProbe *ProbeSpec
}

// GreenfieldInput 新建应用或无存量环境初始化参数。
type GreenfieldInput struct {
	Header          HeaderMeta
	WorkloadName    string
	TargetContainer string
	InitialImage    string
	Replicas        int32
	HPAManaged      bool
	PullSecretName  string
	CPURequest      string
	MemoryRequest   string
	CPULimit        string
	MemoryLimit     string
	ServicePort     int32
	CreateService   bool
	IngressHost     string
	IngressClass    string
	Envs            []EnvOverride
	ReadinessProbe  *ProbeSpec
}

// BrownfieldInput 存量运行负载导入参数（首同步零差异铁律）。
type BrownfieldInput struct {
	Header          HeaderMeta
	LiveDeployment  *appsv1.Deployment
	Services        []*corev1.Service
	Ingresses       []*networkingv1.Ingress
	TargetContainer string
	HPAManaged      bool
}

// BrownfieldOutput 存量导入生成的目录文件集合与元数据。
type BrownfieldOutput struct {
	Files                  map[string]string
	WorkloadName           string
	TargetContainer        string
	CurrentImage           string
	ChecksumIgnorePointers []string
	Rendered               *RenderResult
}

// CloneEnvInput 从已有环境克隆配置到新环境的参数。
type CloneEnvInput struct {
	Header             HeaderMeta
	TargetWorkloadName string
	TargetContainer    string
	TargetImage        string
	PullSecretName     string
	Replicas           *int32
	HPAManaged         bool
}

// DriftBackfillOptions 双层漂移回填参数。
type DriftBackfillOptions struct {
	Header          HeaderMeta
	TargetContainer string
	HPAManaged      bool
}

// EnvVarSummary 渲染后单条环境变量摘要（区分普通字面值与 Secret/ConfigMap 引用）。
type EnvVarSummary struct {
	Name    string `json:"name"`
	Value   string `json:"value,omitempty"`
	RefType string `json:"ref_type,omitempty"` // "", "secretKeyRef", "configMapKeyRef", "fieldRef", "resourceFieldRef"
	RefName string `json:"ref_name,omitempty"`
	RefKey  string `json:"ref_key,omitempty"`
}

// ContainerSummary 渲染后容器配额与镜像摘要。
type ContainerSummary struct {
	Name          string          `json:"name"`
	Image         string          `json:"image"`
	IsTarget      bool            `json:"is_target"`
	CPURequest    string          `json:"cpu_request,omitempty"`
	MemoryRequest string          `json:"memory_request,omitempty"`
	CPULimit      string          `json:"cpu_limit,omitempty"`
	MemoryLimit   string          `json:"memory_limit,omitempty"`
	Envs          []EnvVarSummary `json:"envs,omitempty"`
	SecretRefs    []string        `json:"secret_refs,omitempty"`
}

// ServicePortSummary 渲染后 Service 端口摘要。
type ServicePortSummary struct {
	ServiceName string `json:"service_name"`
	Type        string `json:"type"`
	Port        int32  `json:"port"`
	TargetPort  string `json:"target_port"`
	Protocol    string `json:"protocol"`
}

// IngressHostSummary 渲染后 Ingress 域名摘要。
type IngressHostSummary struct {
	IngressName string `json:"ingress_name"`
	Host        string `json:"host"`
	Path        string `json:"path"`
	TLS         bool   `json:"tls"`
}

// ManifestSummary 目录经 krusty 渲染后的结构化运行态摘要。
type ManifestSummary struct {
	WorkloadKind    string               `json:"workload_kind"`
	WorkloadName    string               `json:"workload_name"`
	Namespace       string               `json:"namespace"`
	TargetContainer string               `json:"target_container"`
	Image           string               `json:"image"`
	Replicas        int32                `json:"replicas"`
	HPAManaged      bool                 `json:"hpa_managed"`
	Schedule        string               `json:"schedule,omitempty"`
	RestartedAt     string               `json:"restarted_at,omitempty"`
	PullSecrets     []string             `json:"pull_secrets,omitempty"`
	Containers      []ContainerSummary   `json:"containers"`
	ReadinessProbe  *ProbeSpec           `json:"readiness_probe,omitempty"`
	Services        []ServicePortSummary `json:"services,omitempty"`
	Ingresses       []IngressHostSummary `json:"ingresses,omitempty"`
	RenderedYAML    string               `json:"rendered_yaml"`
}

// BuildGreenfieldManifests 为新建应用或无存量环境生成标准原生 K8s YAML + kustomization.yaml，并通过 krusty 试渲染门禁。
func BuildGreenfieldManifests(in GreenfieldInput) (map[string]string, *RenderResult, error) {
	workload := strings.TrimSpace(in.WorkloadName)
	if workload == "" {
		workload = strings.TrimSpace(in.Header.WorkloadName)
	}
	if workload == "" {
		workload = strings.TrimSpace(in.Header.AppName)
	}
	if workload == "" {
		return nil, nil, fmt.Errorf("workload name is required")
	}
	ns := strings.TrimSpace(in.Header.Namespace)
	if ns == "" {
		return nil, nil, fmt.Errorf("namespace is required")
	}
	targetContainer := strings.TrimSpace(in.TargetContainer)
	if targetContainer == "" {
		targetContainer = strings.TrimSpace(in.Header.AppName)
	}
	if targetContainer == "" {
		targetContainer = workload
	}
	img := strings.TrimSpace(in.InitialImage)
	if img == "" {
		img = "nginx:alpine"
	}
	replicas := in.Replicas
	if replicas <= 0 {
		replicas = 1
	}

	for _, e := range in.Envs {
		if !e.Delete {
			if err := ValidatePlaintextEnv(e.Name, e.Value); err != nil {
				return nil, nil, err
			}
		}
	}

	header := in.Header
	header.Namespace = ns
	header.WorkloadKind = "Deployment"
	header.WorkloadName = workload

	resReq := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{},
		Limits:   corev1.ResourceList{},
	}
	if err := setQuantity(resReq.Requests, corev1.ResourceCPU, in.CPURequest); err != nil {
		return nil, nil, fmt.Errorf("invalid cpu_request: %w", err)
	}
	if err := setQuantity(resReq.Requests, corev1.ResourceMemory, in.MemoryRequest); err != nil {
		return nil, nil, fmt.Errorf("invalid memory_request: %w", err)
	}
	if err := setQuantity(resReq.Limits, corev1.ResourceCPU, in.CPULimit); err != nil {
		return nil, nil, fmt.Errorf("invalid cpu_limit: %w", err)
	}
	if err := setQuantity(resReq.Limits, corev1.ResourceMemory, in.MemoryLimit); err != nil {
		return nil, nil, fmt.Errorf("invalid memory_limit: %w", err)
	}
	if len(resReq.Requests) == 0 {
		resReq.Requests = nil
	}
	if len(resReq.Limits) == 0 {
		resReq.Limits = nil
	}

	container := corev1.Container{
		Name:      targetContainer,
		Image:     img,
		Resources: resReq,
	}
	if in.ServicePort > 0 {
		container.Ports = []corev1.ContainerPort{{
			Name:          "http",
			ContainerPort: in.ServicePort,
			Protocol:      corev1.ProtocolTCP,
		}}
	}
	if in.ReadinessProbe != nil && in.ReadinessProbe.Enabled {
		container.ReadinessProbe = buildK8sProbe(in.ReadinessProbe, in.ServicePort)
	}

	labels := map[string]string{"app": workload}
	dep := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      workload,
			Namespace: ns,
			Labels:    map[string]string{"app": workload},
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": workload}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{container},
				},
			},
		},
	}
	if !in.HPAManaged {
		r := replicas
		dep.Spec.Replicas = &r
	}

	_, depYAML, _, err := SanitizeDeployment(dep, header)
	if err != nil {
		return nil, nil, err
	}

	files := map[string]string{
		"deployment.yaml": depYAML,
	}
	resources := []string{"deployment.yaml"}

	if in.CreateService && in.ServicePort > 0 {
		svc := &corev1.Service{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      workload,
				Namespace: ns,
				Labels:    map[string]string{"app": workload},
			},
			Spec: corev1.ServiceSpec{
				Type:     corev1.ServiceTypeClusterIP,
				Selector: map[string]string{"app": workload},
				Ports: []corev1.ServicePort{{
					Name:       "http",
					Port:       in.ServicePort,
					TargetPort: intstr.FromInt32(in.ServicePort),
					Protocol:   corev1.ProtocolTCP,
				}},
			},
		}
		_, svcYAML, err := SanitizeService(svc, header)
		if err != nil {
			return nil, nil, err
		}
		files["service.yaml"] = svcYAML
		resources = append(resources, "service.yaml")
	}

	if host := strings.TrimSpace(in.IngressHost); host != "" && in.ServicePort > 0 {
		pathType := networkingv1.PathTypePrefix
		ing := &networkingv1.Ingress{
			TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      workload,
				Namespace: ns,
				Labels:    map[string]string{"app": workload},
			},
			Spec: networkingv1.IngressSpec{
				Rules: []networkingv1.IngressRule{{
					Host: host,
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{{
								Path:     "/",
								PathType: &pathType,
								Backend: networkingv1.IngressBackend{
									Service: &networkingv1.IngressServiceBackend{
										Name: workload,
										Port: networkingv1.ServiceBackendPort{Number: in.ServicePort},
									},
								},
							}},
						},
					},
				}},
			},
		}
		if cls := strings.TrimSpace(in.IngressClass); cls != "" {
			ing.Spec.IngressClassName = &cls
		}
		_, ingYAML, err := SanitizeIngress(ing, header)
		if err != nil {
			return nil, nil, err
		}
		files["ingress.yaml"] = ingYAML
		resources = append(resources, "ingress.yaml")
	}

	// 初始化种子 kustomization.yaml 并走统一 Patch 构建器
	seedKust := KustomizationFile{
		APIVersion: "kustomize.config.k8s.io/v1beta1",
		Kind:       "Kustomization",
		Resources:  resources,
	}
	seedBytes, err := sigsyaml.Marshal(seedKust)
	if err != nil {
		return nil, nil, err
	}
	files["kustomization.yaml"] = RenderBanner(header) + string(seedBytes)

	patchReq := PatchUpdateRequest{
		Header:          header,
		WorkloadKind:    "Deployment",
		WorkloadName:    workload,
		TargetContainer: targetContainer,
		HPAManaged:      in.HPAManaged,
		Image:           &img,
		Envs:            in.Envs,
	}
	if !in.HPAManaged {
		r := replicas
		patchReq.Replicas = &r
	}
	if ps := strings.TrimSpace(in.PullSecretName); ps != "" {
		patchReq.PullSecretName = &ps
	}
	if in.CPURequest != "" || in.MemoryRequest != "" || in.CPULimit != "" || in.MemoryLimit != "" {
		rq := &ResourceQuotaPatch{}
		if in.CPURequest != "" {
			v := in.CPURequest
			rq.CPURequest = &v
		}
		if in.MemoryRequest != "" {
			v := in.MemoryRequest
			rq.MemoryRequest = &v
		}
		if in.CPULimit != "" {
			v := in.CPULimit
			rq.CPULimit = &v
		}
		if in.MemoryLimit != "" {
			v := in.MemoryLimit
			rq.MemoryLimit = &v
		}
		patchReq.Resources = rq
	}

	kustYAML, rendered, _, err := ApplyPatchUpdate(files, patchReq)
	if err != nil {
		return nil, nil, err
	}
	files["kustomization.yaml"] = kustYAML
	return files, rendered, nil
}

// BuildBrownfieldManifests 按「首同步零差异」铁律将现网运行负载转换为原生 deployment.yaml + kustomization.yaml：
//   - 绝不注入 restartedAt，绝不注入未绑定的 imagePullSecrets
//   - HPA 托管态自动省略 replicas 字段
//   - 强制执行 krusty 试渲染 + VerifyZeroPodTemplateDiff，任何 spec.template 漂移直接报错阻断
func BuildBrownfieldManifests(in BrownfieldInput) (*BrownfieldOutput, error) {
	if in.LiveDeployment == nil {
		return nil, fmt.Errorf("live deployment is nil")
	}
	if len(in.LiveDeployment.Spec.Template.Spec.Containers) == 0 {
		return nil, fmt.Errorf("deployment %s has no containers", in.LiveDeployment.Name)
	}

	targetContainer := strings.TrimSpace(in.TargetContainer)
	var matchedContainer *corev1.Container
	if targetContainer == "" {
		matchedContainer = &in.LiveDeployment.Spec.Template.Spec.Containers[0]
		targetContainer = matchedContainer.Name
	} else {
		for i := range in.LiveDeployment.Spec.Template.Spec.Containers {
			if in.LiveDeployment.Spec.Template.Spec.Containers[i].Name == targetContainer {
				matchedContainer = &in.LiveDeployment.Spec.Template.Spec.Containers[i]
				break
			}
		}
		if matchedContainer == nil {
			return nil, fmt.Errorf("target container %q not found in deployment %s", targetContainer, in.LiveDeployment.Name)
		}
	}

	header := in.Header
	if header.Namespace == "" {
		header.Namespace = in.LiveDeployment.Namespace
	}
	header.WorkloadKind = "Deployment"
	header.WorkloadName = in.LiveDeployment.Name

	_, depYAML, checksumIgnores, err := SanitizeDeployment(in.LiveDeployment, header)
	if err != nil {
		return nil, err
	}

	files := map[string]string{
		"deployment.yaml": depYAML,
	}
	resources := []string{"deployment.yaml"}

	for idx, svc := range in.Services {
		if svc == nil {
			continue
		}
		_, svcYAML, err := SanitizeService(svc, header)
		if err != nil {
			return nil, err
		}
		fname := "service.yaml"
		if len(in.Services) > 1 {
			fname = fmt.Sprintf("service-%s.yaml", svc.Name)
			if idx == 0 && svc.Name == in.LiveDeployment.Name {
				fname = "service.yaml"
			}
		}
		files[fname] = svcYAML
		resources = append(resources, fname)
	}

	for idx, ing := range in.Ingresses {
		if ing == nil {
			continue
		}
		_, ingYAML, err := SanitizeIngress(ing, header)
		if err != nil {
			return nil, err
		}
		fname := "ingress.yaml"
		if len(in.Ingresses) > 1 {
			fname = fmt.Sprintf("ingress-%s.yaml", ing.Name)
			if idx == 0 && ing.Name == in.LiveDeployment.Name {
				fname = "ingress.yaml"
			}
		}
		files[fname] = ingYAML
		resources = append(resources, fname)
	}

	// 构造首同步零差异 patch：仅锚定目标容器当前真实镜像与当前副本数（HPA 托管时省略 replicas），
	// 不注入 restartedAt、不注入未存在的新 imagePullSecrets、不篡改已有 resources/env。
	patchMap := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name": in.LiveDeployment.Name,
		},
	}
	specMap := map[string]any{
		"template": map[string]any{
			"spec": map[string]any{
				"containers": []any{
					buildBrownfieldContainerPatch(matchedContainer),
				},
			},
		},
	}
	if !in.HPAManaged && in.LiveDeployment.Spec.Replicas != nil {
		specMap["replicas"] = *in.LiveDeployment.Spec.Replicas
	}
	patchMap["spec"] = specMap

	patchBytes, err := sigsyaml.Marshal(patchMap)
	if err != nil {
		return nil, fmt.Errorf("marshal initial patch: %w", err)
	}

	kust := KustomizationFile{
		APIVersion: "kustomize.config.k8s.io/v1beta1",
		Kind:       "Kustomization",
		Resources:  resources,
		Patches: []PatchEntry{{
			Target: &PatchTarget{
				Group:   "apps",
				Version: "v1",
				Kind:    "Deployment",
				Name:    in.LiveDeployment.Name,
			},
			Patch: strings.TrimRight(string(patchBytes), "\n"),
		}},
	}
	kustBytes, err := sigsyaml.Marshal(kust)
	if err != nil {
		return nil, fmt.Errorf("marshal kustomization.yaml: %w", err)
	}
	files["kustomization.yaml"] = RenderBanner(header) + string(kustBytes)

	rendered, err := RenderInMemory(files, true)
	if err != nil {
		return nil, err
	}
	renderedDep := rendered.PrimaryDeployment(in.LiveDeployment.Name)
	if renderedDep == nil {
		return nil, fmt.Errorf("rendered manifests missing Deployment %s", in.LiveDeployment.Name)
	}
	zeroDiff, diffText, err := VerifyZeroPodTemplateDiff(in.LiveDeployment, renderedDep)
	if err != nil {
		return nil, err
	}
	if !zeroDiff {
		return nil, fmt.Errorf("存量导入首同步零差异校验未通过（存在触发 Pod 重启风险）：\n%s", diffText)
	}

	return &BrownfieldOutput{
		Files:                  files,
		WorkloadName:           in.LiveDeployment.Name,
		TargetContainer:        targetContainer,
		CurrentImage:           matchedContainer.Image,
		ChecksumIgnorePointers: checksumIgnores,
		Rendered:               rendered,
	}, nil
}

func buildBrownfieldContainerPatch(c *corev1.Container) map[string]any {
	m := map[string]any{
		"name":  c.Name,
		"image": c.Image,
	}
	res := map[string]any{}
	if len(c.Resources.Requests) > 0 {
		reqs := map[string]any{}
		if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			reqs["cpu"] = q.String()
		}
		if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			reqs["memory"] = q.String()
		}
		if len(reqs) > 0 {
			res["requests"] = reqs
		}
	}
	if len(c.Resources.Limits) > 0 {
		lims := map[string]any{}
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			lims["cpu"] = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			lims["memory"] = q.String()
		}
		if len(lims) > 0 {
			res["limits"] = lims
		}
	}
	if len(res) > 0 {
		m["resources"] = res
	}
	return m
}

// CloneEnvManifests 从已有环境的清单集合克隆并生成新环境的原生清单（替换 Namespace/Workload 名/横幅，剥离旧 restartedAt）。
func CloneEnvManifests(sourceFiles map[string]string, in CloneEnvInput) (map[string]string, *RenderResult, error) {
	srcRendered, err := RenderInMemory(sourceFiles, false)
	if err != nil {
		return nil, nil, fmt.Errorf("解析源环境清单失败: %w", err)
	}
	srcDep := srcRendered.PrimaryDeployment("")
	if srcDep == nil {
		return nil, nil, fmt.Errorf("源环境清单未包含 Deployment")
	}

	ns := strings.TrimSpace(in.Header.Namespace)
	if ns == "" {
		return nil, nil, fmt.Errorf("target namespace is required")
	}
	targetWorkload := strings.TrimSpace(in.TargetWorkloadName)
	if targetWorkload == "" {
		targetWorkload = strings.TrimSpace(in.Header.WorkloadName)
	}
	if targetWorkload == "" {
		targetWorkload = srcDep.Name
	}

	clonedDep := srcDep.DeepCopy()
	oldName := clonedDep.Name
	clonedDep.Name = targetWorkload
	clonedDep.Namespace = ns

	// 解析源环境 kustomization.yaml：提取 configMapGenerator、挂载方式与平台按环境注入的 secretRef。
	var srcKust KustomizationFile
	if rawKust := strings.TrimSpace(sourceFiles["kustomization.yaml"]); rawKust != "" {
		_ = sigsyaml.Unmarshal([]byte(rawKust), &srcKust)
	}
	srcMountPath, srcAsEnvFrom := extractConfigMountHints(&srcKust)
	patchedSecretRefs := extractPatchedSecretRefs(&srcKust)
	clonedGenerators, oldToNewCM, extraConfigFiles := cloneConfigMapGeneratorsForTarget(
		sourceFiles, &srcKust, oldName, targetWorkload, ns,
	)
	oldDefaultCM := defaultConfigMapName(oldName)

	// 1. 剥离已由源 kustomization 注入的托管 app-configs 卷/挂载（克隆后改由目标 kustomization 补丁声明，
	//    避免哈希 ConfigMap 名被固化进目标 deployment.yaml 导致跨命名空间 FailedMount）。
	// 2. 其他手写 configMapGenerator 引用还原为无哈希基名，供目标环境 krusty 重新生成目标命名空间哈希。
	if srcMountPath != "" || len(oldToNewCM) > 0 {
		filteredVols := make([]corev1.Volume, 0, len(clonedDep.Spec.Template.Spec.Volumes))
		for _, v := range clonedDep.Spec.Template.Spec.Volumes {
			if srcMountPath != "" && v.Name == configVolumeName {
				continue
			}
			if v.ConfigMap != nil {
				for oldCM, newCM := range oldToNewCM {
					if matchesGeneratedConfigMapName(v.ConfigMap.Name, oldCM) {
						v.ConfigMap.Name = newCM
						break
					}
				}
			}
			filteredVols = append(filteredVols, v)
		}
		clonedDep.Spec.Template.Spec.Volumes = filteredVols
	}

	// 清理各容器中的托管 app-configs volumeMount、跨环境平台 secretRef 与哈希化 configMapRef。
	cleanContainerRefs := func(containers []corev1.Container) {
		for i := range containers {
			if srcMountPath != "" && len(containers[i].VolumeMounts) > 0 {
				keptMounts := make([]corev1.VolumeMount, 0, len(containers[i].VolumeMounts))
				for _, vm := range containers[i].VolumeMounts {
					if vm.Name == configVolumeName {
						continue
					}
					keptMounts = append(keptMounts, vm)
				}
				containers[i].VolumeMounts = keptMounts
			}
			if len(containers[i].EnvFrom) > 0 {
				keptEnvFrom := make([]corev1.EnvFromSource, 0, len(containers[i].EnvFrom))
				for _, ef := range containers[i].EnvFrom {
					// 平台按环境加密的业务 Secret 严禁跨环境克隆，避免新环境缺少同名 Secret 导致 CreateContainerConfigError。
					if ef.SecretRef != nil && patchedSecretRefs[ef.SecretRef.Name] {
						continue
					}
					if ef.ConfigMapRef != nil {
						if srcAsEnvFrom && matchesGeneratedConfigMapName(ef.ConfigMapRef.Name, oldDefaultCM) {
							continue
						}
						for oldCM, newCM := range oldToNewCM {
							if matchesGeneratedConfigMapName(ef.ConfigMapRef.Name, oldCM) {
								ef.ConfigMapRef.Name = newCM
								break
							}
						}
					}
					keptEnvFrom = append(keptEnvFrom, ef)
				}
				containers[i].EnvFrom = keptEnvFrom
			}
		}
	}
	cleanContainerRefs(clonedDep.Spec.Template.Spec.Containers)
	cleanContainerRefs(clonedDep.Spec.Template.Spec.InitContainers)

	if clonedDep.Spec.Template.Annotations != nil {
		delete(clonedDep.Spec.Template.Annotations, "kubectl.kubernetes.io/restartedAt")
		if len(clonedDep.Spec.Template.Annotations) == 0 {
			clonedDep.Spec.Template.Annotations = nil
		}
	}
	if in.PullSecretName == "" {
		clonedDep.Spec.Template.Spec.ImagePullSecrets = nil
	} else {
		clonedDep.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: in.PullSecretName}}
	}
	if oldName != targetWorkload {
		if clonedDep.Labels != nil && clonedDep.Labels["app"] == oldName {
			clonedDep.Labels["app"] = targetWorkload
		}
		if clonedDep.Spec.Selector != nil && clonedDep.Spec.Selector.MatchLabels["app"] == oldName {
			clonedDep.Spec.Selector.MatchLabels["app"] = targetWorkload
		}
		if clonedDep.Spec.Template.Labels != nil && clonedDep.Spec.Template.Labels["app"] == oldName {
			clonedDep.Spec.Template.Labels["app"] = targetWorkload
		}
	}
	if in.HPAManaged {
		clonedDep.Spec.Replicas = nil
	} else if in.Replicas != nil {
		r := *in.Replicas
		clonedDep.Spec.Replicas = &r
	}

	targetContainer := strings.TrimSpace(in.TargetContainer)
	if targetContainer == "" && len(clonedDep.Spec.Template.Spec.Containers) > 0 {
		targetContainer = clonedDep.Spec.Template.Spec.Containers[0].Name
	}
	for i := range clonedDep.Spec.Template.Spec.Containers {
		if clonedDep.Spec.Template.Spec.Containers[i].Name == targetContainer && strings.TrimSpace(in.TargetImage) != "" {
			clonedDep.Spec.Template.Spec.Containers[i].Image = strings.TrimSpace(in.TargetImage)
		}
	}

	header := in.Header
	header.Namespace = ns
	header.WorkloadKind = "Deployment"
	header.WorkloadName = targetWorkload

	var clonedSvcs []*corev1.Service
	for _, svc := range srcRendered.Services {
		cp := svc.DeepCopy()
		if cp.Name == oldName {
			cp.Name = targetWorkload
		}
		cp.Namespace = ns
		if oldName != targetWorkload && cp.Spec.Selector["app"] == oldName {
			cp.Spec.Selector["app"] = targetWorkload
		}
		clonedSvcs = append(clonedSvcs, cp)
	}

	bfOut, err := BuildBrownfieldManifests(BrownfieldInput{
		Header:          header,
		LiveDeployment:  clonedDep,
		Services:        clonedSvcs,
		TargetContainer: targetContainer,
		HPAManaged:      in.HPAManaged,
	})
	if err != nil {
		return nil, nil, err
	}

	needsRerender := false
	for relPath, content := range extraConfigFiles {
		bfOut.Files[relPath] = content
		needsRerender = true
	}
	if len(clonedGenerators) > 0 {
		kust, err := parseOrInitKustomization(bfOut.Files)
		if err != nil {
			return nil, nil, err
		}
		kust.ConfigMapGenerator = clonedGenerators
		if srcMountPath != "" || srcAsEnvFrom {
			if err := applyConfigMountPatch(
				&kust, "apps", "v1", "Deployment", "apps/v1",
				targetWorkload, targetContainer, defaultConfigMapName(targetWorkload),
				srcMountPath, srcAsEnvFrom, false,
			); err != nil {
				return nil, nil, err
			}
		}
		newKustYAML, err := marshalKustomizationWithHeader(kust, header, "Deployment", targetWorkload, ns)
		if err != nil {
			return nil, nil, err
		}
		bfOut.Files["kustomization.yaml"] = newKustYAML
		needsRerender = true
	}

	if ps := strings.TrimSpace(in.PullSecretName); ps != "" {
		kustYAML, rendered, _, err := ApplyPatchUpdate(bfOut.Files, PatchUpdateRequest{
			Header:          header,
			WorkloadKind:    "Deployment",
			WorkloadName:    targetWorkload,
			TargetContainer: targetContainer,
			HPAManaged:      in.HPAManaged,
			PullSecretName:  &ps,
		})
		if err != nil {
			return nil, nil, err
		}
		bfOut.Files["kustomization.yaml"] = kustYAML
		return bfOut.Files, rendered, nil
	}
	if needsRerender {
		rendered, err := RenderInMemory(bfOut.Files, true)
		if err != nil {
			return nil, nil, fmt.Errorf("校验克隆目标环境清单渲染失败: %w", err)
		}
		return bfOut.Files, rendered, nil
	}
	return bfOut.Files, bfOut.Rendered, nil
}

// ApplyPatchUpdate 在保留基线 deployment.yaml 与 kustomization.yaml 其他配置的前提下，
// 安全更新主工作负载 Strategic Merge Patch，并在返回前执行 krusty 试渲染校验与最终渲染态 Unified Diff 计算。
func ApplyPatchUpdate(existingFiles map[string]string, req PatchUpdateRequest) (string, *RenderResult, string, error) {
	if len(existingFiles) == 0 {
		return "", nil, "", fmt.Errorf("existing manifest files are empty")
	}
	baseInfo, err := extractBaselineWorkload(existingFiles, req.WorkloadKind)
	if err != nil {
		return "", nil, "", err
	}

	beforeYAML := ""
	if prevRendered, err := RenderInMemory(existingFiles, false); err == nil {
		beforeYAML = prevRendered.YAML
	}

	workloadKind := strings.TrimSpace(req.WorkloadKind)
	if workloadKind == "" {
		workloadKind = baseInfo.Kind
	}
	group, version, kind, apiVersion := WorkloadGVK(workloadKind)

	workloadName := strings.TrimSpace(req.WorkloadName)
	if workloadName == "" {
		workloadName = baseInfo.Name
	}
	if workloadName == "" {
		return "", nil, "", fmt.Errorf("workload name is empty")
	}

	targetContainer := strings.TrimSpace(req.TargetContainer)
	var baseContainer *corev1.Container
	if len(baseInfo.Containers) == 0 {
		return "", nil, "", fmt.Errorf("baseline %s has no containers", kind)
	}
	if targetContainer == "" {
		baseContainer = &baseInfo.Containers[0]
		targetContainer = baseContainer.Name
	} else {
		for i := range baseInfo.Containers {
			if baseInfo.Containers[i].Name == targetContainer {
				baseContainer = &baseInfo.Containers[i]
				break
			}
		}
		if baseContainer == nil {
			return "", nil, "", fmt.Errorf("target container %q not found in baseline %s", targetContainer, baseInfo.FileName)
		}
	}

	// 明文敏感环境变量护栏（§1.3 铁律 8）
	for _, e := range req.Envs {
		if !e.Delete {
			if err := ValidatePlaintextEnv(e.Name, e.Value); err != nil {
				return "", nil, "", err
			}
		}
	}

	var kust KustomizationFile
	if kustRaw, exists := existingFiles["kustomization.yaml"]; exists && strings.TrimSpace(kustRaw) != "" {
		if err := ValidateKustomizationContract(kustRaw); err != nil {
			return "", nil, "", err
		}
		if err := sigsyaml.Unmarshal([]byte(kustRaw), &kust); err != nil {
			return "", nil, "", fmt.Errorf("parse kustomization.yaml: %w", err)
		}
	}
	if kust.APIVersion == "" {
		kust.APIVersion = "kustomize.config.k8s.io/v1beta1"
	}
	if kust.Kind == "" {
		kust.Kind = "Kustomization"
	}
	if len(kust.Resources) == 0 {
		kust.Resources = defaultResourceList(existingFiles)
	}

	// 查找已有的主工作负载 patch（保留其他自定义资源的非主负载 patches）
	existingIdx := -1
	var patchObj map[string]any
	for i, p := range kust.Patches {
		if p.Target != nil && p.Target.Kind == kind && (p.Target.Name == workloadName || p.Target.Name == "") && p.Patch != "" {
			existingIdx = i
			_ = sigsyaml.Unmarshal([]byte(p.Patch), &patchObj)
			break
		}
	}
	if patchObj == nil {
		patchObj = map[string]any{}
	}
	patchObj["apiVersion"] = apiVersion
	patchObj["kind"] = kind
	metaMap := ensureMap(patchObj, "metadata")
	metaMap["name"] = workloadName
	specMap := ensureMap(patchObj, "spec")

	// 1. 副本数与 HPA 免管规则（§1.3 铁律 7；CronJob 无 replicas 字段）
	if kind == "CronJob" {
		delete(specMap, "replicas")
	} else if req.HPAManaged {
		delete(specMap, "replicas")
	} else if req.Replicas != nil {
		specMap["replicas"] = *req.Replicas
	}

	var tplMap map[string]any
	if kind == "CronJob" {
		jobTpl := ensureMap(specMap, "jobTemplate")
		jobSpec := ensureMap(jobTpl, "spec")
		tplMap = ensureMap(jobSpec, "template")
	} else {
		tplMap = ensureMap(specMap, "template")
	}
	if req.RestartedAt != nil {
		ts := strings.TrimSpace(*req.RestartedAt)
		tplMeta := ensureMap(tplMap, "metadata")
		ann := ensureMap(tplMeta, "annotations")
		if ts == "" {
			delete(ann, "kubectl.kubernetes.io/restartedAt")
		} else {
			ann["kubectl.kubernetes.io/restartedAt"] = ts
		}
		cleanupEmptyNestedMaps(tplMeta, "annotations")
		cleanupEmptyNestedMaps(tplMap, "metadata")
	}

	tplSpec := ensureMap(tplMap, "spec")

	// 2. imagePullSecrets（仅在显式绑定时写入）
	if req.PullSecretName != nil {
		ps := strings.TrimSpace(*req.PullSecretName)
		if ps == "" {
			delete(tplSpec, "imagePullSecrets")
		} else {
			tplSpec["imagePullSecrets"] = []any{
				map[string]any{"name": ps},
			}
		}
	}

	// 3. 定位/创建目标主容器 patch map
	containerPatch := findOrCreateContainerPatch(tplSpec, targetContainer)
	if req.Image != nil {
		containerPatch["image"] = strings.TrimSpace(*req.Image)
	} else if _, hasImg := containerPatch["image"]; !hasImg && baseContainer.Image != "" {
		containerPatch["image"] = baseContainer.Image
	}

	// 4. 成对资源 requests & limits + 置空显式输出 null（§1.3 铁律 3 & §2 P0-4）
	if req.Resources != nil {
		if err := applyResourceQuotaPatch(containerPatch, baseContainer, req.Resources); err != nil {
			return "", nil, "", err
		}
	}

	// 5. envFrom secretRef 引用列表（Git 仅存引用名，绝不存明文；保留已有 configMapRef）
	if req.SecretRefs != nil {
		refs := *req.SecretRefs
		existingEnvFrom, _ := containerPatch["envFrom"].([]any)
		preserved := make([]any, 0, len(existingEnvFrom)+len(refs))
		for _, ef := range existingEnvFrom {
			if m, ok := ef.(map[string]any); ok {
				if _, isSec := m["secretRef"]; isSec {
					continue
				}
			}
			preserved = append(preserved, ef)
		}
		for _, ref := range refs {
			if name := strings.TrimSpace(ref); name != "" {
				preserved = append(preserved, map[string]any{
					"secretRef": map[string]any{"name": name},
				})
			}
		}
		if len(preserved) == 0 {
			delete(containerPatch, "envFrom")
		} else {
			containerPatch["envFrom"] = preserved
		}
	}

	// 6. 普通环境变量增改删（自动处理 valueFrom: null 互斥清除与基线 $patch: delete）
	if req.Envs != nil || req.ReplaceAllLiteralEnvs {
		applyEnvOverrides(containerPatch, baseContainer, req.Envs, req.ReplaceAllLiteralEnvs)
	}

	// 7. ReadinessProbe
	if req.ReadinessProbe != nil {
		if req.ReadinessProbe.Enabled {
			defaultPort := int32(8080)
			if len(baseContainer.Ports) > 0 && baseContainer.Ports[0].ContainerPort > 0 {
				defaultPort = baseContainer.Ports[0].ContainerPort
			}
			probe := buildK8sProbe(req.ReadinessProbe, defaultPort)
			var probeMap map[string]any
			rawProbe, err := sigsyaml.Marshal(probe)
			if err != nil {
				return "", nil, "", err
			}
			if err := sigsyaml.Unmarshal(rawProbe, &probeMap); err != nil {
				return "", nil, "", err
			}
			containerPatch["readinessProbe"] = probeMap
		} else if baseContainer.ReadinessProbe != nil {
			containerPatch["readinessProbe"] = nil
		} else {
			delete(containerPatch, "readinessProbe")
		}
	}

	patchBytes, err := sigsyaml.Marshal(patchObj)
	if err != nil {
		return "", nil, "", fmt.Errorf("marshal workload patch: %w", err)
	}
	entry := PatchEntry{
		Target: &PatchTarget{
			Group:   group,
			Version: version,
			Kind:    kind,
			Name:    workloadName,
		},
		Patch: strings.TrimRight(string(patchBytes), "\n"),
	}
	if existingIdx >= 0 {
		kust.Patches[existingIdx] = entry
	} else {
		kust.Patches = append(kust.Patches, entry)
	}

	kustBytes, err := sigsyaml.Marshal(kust)
	if err != nil {
		return "", nil, "", fmt.Errorf("marshal kustomization.yaml: %w", err)
	}
	header := req.Header
	if header.WorkloadKind == "" {
		header.WorkloadKind = kind
	}
	if header.WorkloadName == "" {
		header.WorkloadName = workloadName
	}
	if header.Namespace == "" {
		header.Namespace = baseInfo.Namespace
	}

	newKustYAML := string(kustBytes)
	if strings.TrimSpace(header.EnvName) != "" || strings.TrimSpace(header.AppName) != "" {
		newKustYAML = RenderBanner(header) + newKustYAML
	}

	candidateFiles := make(map[string]string, len(existingFiles))
	for k, v := range existingFiles {
		candidateFiles[k] = v
	}
	candidateFiles["kustomization.yaml"] = newKustYAML

	// 写入前强制 krusty 内存试渲染门禁（§1.3 铁律 5）
	rendered, err := RenderInMemory(candidateFiles, true)
	if err != nil {
		return "", nil, "", err
	}

	label := EnvAppDir(header.EnvName, header.AppName) + "/rendered.yaml"
	if header.EnvName == "" || header.AppName == "" {
		label = "rendered.yaml"
	}
	diff := UnifiedDiff(label, beforeYAML, label, rendered.YAML)
	return newKustYAML, rendered, diff, nil
}

// BackfillDriftManifests 执行「deployment.yaml + kustomization.yaml 双层协同漂移回填 + krusty 终态零差异校验」（§2 P0-1）。
// 彻底防止仅回填 deployment.yaml 后被 kustomization.yaml 旧 patch 反向覆盖继续 OutOfSync。
func BackfillDriftManifests(existingFiles map[string]string, live *appsv1.Deployment, opts DriftBackfillOptions) (map[string]string, *RenderResult, string, error) {
	if live == nil {
		return nil, nil, "", fmt.Errorf("live deployment is nil")
	}
	beforeYAML := ""
	if len(existingFiles) > 0 {
		if prev, err := RenderInMemory(existingFiles, false); err == nil {
			beforeYAML = prev.YAML
		}
	}

	header := opts.Header
	if header.Namespace == "" {
		header.Namespace = live.Namespace
	}
	header.WorkloadKind = "Deployment"
	header.WorkloadName = live.Name

	targetContainer := strings.TrimSpace(opts.TargetContainer)
	if targetContainer == "" && len(live.Spec.Template.Spec.Containers) > 0 {
		targetContainer = live.Spec.Template.Spec.Containers[0].Name
	}

	_, newDepYAML, _, err := SanitizeDeployment(live, header)
	if err != nil {
		return nil, nil, "", err
	}

	nextFiles := make(map[string]string, len(existingFiles)+2)
	for k, v := range existingFiles {
		nextFiles[k] = v
	}
	nextFiles["deployment.yaml"] = newDepYAML

	// 同步重建主负载 patch 与 live 完全对齐（保留 kustomization.yaml 中伴生 resources / configMapGenerator / 非主负载 patches）
	var kust KustomizationFile
	if rawKust, ok := existingFiles["kustomization.yaml"]; ok && strings.TrimSpace(rawKust) != "" {
		_ = sigsyaml.Unmarshal([]byte(rawKust), &kust)
	}
	if kust.APIVersion == "" {
		kust.APIVersion = "kustomize.config.k8s.io/v1beta1"
	}
	if kust.Kind == "" {
		kust.Kind = "Kustomization"
	}
	if len(kust.Resources) == 0 {
		kust.Resources = defaultResourceList(nextFiles)
	}

	var matchedContainer *corev1.Container
	for i := range live.Spec.Template.Spec.Containers {
		if live.Spec.Template.Spec.Containers[i].Name == targetContainer {
			matchedContainer = &live.Spec.Template.Spec.Containers[i]
			break
		}
	}
	if matchedContainer == nil && len(live.Spec.Template.Spec.Containers) > 0 {
		matchedContainer = &live.Spec.Template.Spec.Containers[0]
	}
	if matchedContainer == nil {
		return nil, nil, "", fmt.Errorf("live deployment %s has no containers", live.Name)
	}

	patchMap := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": live.Name},
	}
	specMap := map[string]any{
		"template": map[string]any{
			"spec": map[string]any{
				"containers": []any{buildBrownfieldContainerPatch(matchedContainer)},
			},
		},
	}
	if !opts.HPAManaged && live.Spec.Replicas != nil {
		specMap["replicas"] = *live.Spec.Replicas
	}
	if ts, ok := live.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]; ok && ts != "" {
		tplMap := specMap["template"].(map[string]any)
		tplMap["metadata"] = map[string]any{
			"annotations": map[string]any{"kubectl.kubernetes.io/restartedAt": ts},
		}
	}
	if len(live.Spec.Template.Spec.ImagePullSecrets) > 0 {
		arr := make([]any, 0, len(live.Spec.Template.Spec.ImagePullSecrets))
		for _, ps := range live.Spec.Template.Spec.ImagePullSecrets {
			if ps.Name != "" {
				arr = append(arr, map[string]any{"name": ps.Name})
			}
		}
		if len(arr) > 0 {
			specMap["template"].(map[string]any)["spec"].(map[string]any)["imagePullSecrets"] = arr
		}
	}
	patchMap["spec"] = specMap

	patchBytes, err := sigsyaml.Marshal(patchMap)
	if err != nil {
		return nil, nil, "", err
	}
	entry := PatchEntry{
		Target: &PatchTarget{Group: "apps", Version: "v1", Kind: "Deployment", Name: live.Name},
		Patch:  strings.TrimRight(string(patchBytes), "\n"),
	}
	replaced := false
	for i, p := range kust.Patches {
		if p.Target != nil && p.Target.Kind == "Deployment" && (p.Target.Name == live.Name || p.Target.Name == "") {
			kust.Patches[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		kust.Patches = append(kust.Patches, entry)
	}

	kustBytes, err := sigsyaml.Marshal(kust)
	if err != nil {
		return nil, nil, "", err
	}
	if strings.TrimSpace(header.EnvName) != "" || strings.TrimSpace(header.AppName) != "" {
		nextFiles["kustomization.yaml"] = RenderBanner(header) + string(kustBytes)
	} else {
		nextFiles["kustomization.yaml"] = string(kustBytes)
	}

	rendered, err := RenderInMemory(nextFiles, true)
	if err != nil {
		return nil, nil, "", err
	}
	renderedDep := rendered.PrimaryDeployment(live.Name)
	if renderedDep == nil {
		return nil, nil, "", fmt.Errorf("rendered manifests missing Deployment %s", live.Name)
	}
	zeroDiff, podDiff, err := VerifyZeroPodTemplateDiff(live, renderedDep)
	if err != nil {
		return nil, nil, "", err
	}
	if !zeroDiff {
		return nil, nil, "", fmt.Errorf("漂移双层回填终态校验未达零差异：\n%s", podDiff)
	}

	label := EnvAppDir(header.EnvName, header.AppName) + "/rendered.yaml"
	diff := UnifiedDiff(label, beforeYAML, label, rendered.YAML)
	return nextFiles, rendered, diff, nil
}

// InspectManifests 经 krusty 渲染目录并提取结构化运行配置摘要（供详情页、运行配置抽屉与跨环境比对直接消费）。
func InspectManifests(files map[string]string, workloadName, targetContainer string) (*ManifestSummary, error) {
	rendered, err := RenderInMemory(files, false)
	if err != nil {
		return nil, err
	}

	var (
		wKind      string
		wName      string
		wNS        string
		wTpl       corev1.PodTemplateSpec
		replicas   int32 = 1
		hpaManaged bool
		schedule   string
	)
	switch {
	case rendered.PrimaryDeployment(workloadName) != nil:
		dep := rendered.PrimaryDeployment(workloadName)
		wKind, wName, wNS, wTpl = "Deployment", dep.Name, dep.Namespace, dep.Spec.Template
		hpaManaged = dep.Spec.Replicas == nil
		if dep.Spec.Replicas != nil {
			replicas = *dep.Spec.Replicas
		}
	case rendered.PrimaryStatefulSet(workloadName) != nil:
		sts := rendered.PrimaryStatefulSet(workloadName)
		wKind, wName, wNS, wTpl = "StatefulSet", sts.Name, sts.Namespace, sts.Spec.Template
		hpaManaged = sts.Spec.Replicas == nil
		if sts.Spec.Replicas != nil {
			replicas = *sts.Spec.Replicas
		}
	case rendered.PrimaryCronJob(workloadName) != nil:
		cj := rendered.PrimaryCronJob(workloadName)
		wKind, wName, wNS, wTpl = "CronJob", cj.Name, cj.Namespace, cj.Spec.JobTemplate.Spec.Template
		replicas = 0
		hpaManaged = false
		schedule = cj.Spec.Schedule
	default:
		return nil, fmt.Errorf("渲染产物未找到目标工作负载（Deployment/StatefulSet/CronJob）")
	}

	tc := strings.TrimSpace(targetContainer)
	if tc == "" && len(wTpl.Spec.Containers) > 0 {
		tc = wTpl.Spec.Containers[0].Name
	}

	var pullSecrets []string
	for _, ps := range wTpl.Spec.ImagePullSecrets {
		if ps.Name != "" {
			pullSecrets = append(pullSecrets, ps.Name)
		}
	}

	var targetImage string
	var targetProbe *ProbeSpec
	containers := make([]ContainerSummary, 0, len(wTpl.Spec.Containers))
	for _, c := range wTpl.Spec.Containers {
		cs := ContainerSummary{
			Name:     c.Name,
			Image:    c.Image,
			IsTarget: c.Name == tc,
		}
		if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			cs.CPURequest = q.String()
		}
		if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			cs.MemoryRequest = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			cs.CPULimit = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			cs.MemoryLimit = q.String()
		}
		for _, ef := range c.EnvFrom {
			if ef.SecretRef != nil && ef.SecretRef.Name != "" {
				cs.SecretRefs = append(cs.SecretRefs, ef.SecretRef.Name)
			}
		}
		for _, e := range c.Env {
			es := EnvVarSummary{Name: e.Name, Value: e.Value}
			if e.ValueFrom != nil {
				switch {
				case e.ValueFrom.SecretKeyRef != nil:
					es.RefType = "secretKeyRef"
					es.RefName = e.ValueFrom.SecretKeyRef.Name
					es.RefKey = e.ValueFrom.SecretKeyRef.Key
				case e.ValueFrom.ConfigMapKeyRef != nil:
					es.RefType = "configMapKeyRef"
					es.RefName = e.ValueFrom.ConfigMapKeyRef.Name
					es.RefKey = e.ValueFrom.ConfigMapKeyRef.Key
				case e.ValueFrom.FieldRef != nil:
					es.RefType = "fieldRef"
					es.RefKey = e.ValueFrom.FieldRef.FieldPath
				case e.ValueFrom.ResourceFieldRef != nil:
					es.RefType = "resourceFieldRef"
					es.RefKey = e.ValueFrom.ResourceFieldRef.Resource
				}
			}
			cs.Envs = append(cs.Envs, es)
		}
		if c.Name == tc {
			targetImage = c.Image
			targetProbe = extractProbeSpec(c.ReadinessProbe)
		}
		containers = append(containers, cs)
	}

	var svcSummaries []ServicePortSummary
	for _, svc := range rendered.Services {
		t := string(svc.Spec.Type)
		if t == "" {
			t = string(corev1.ServiceTypeClusterIP)
		}
		for _, p := range svc.Spec.Ports {
			proto := string(p.Protocol)
			if proto == "" {
				proto = "TCP"
			}
			svcSummaries = append(svcSummaries, ServicePortSummary{
				ServiceName: svc.Name,
				Type:        t,
				Port:        p.Port,
				TargetPort:  p.TargetPort.String(),
				Protocol:    proto,
			})
		}
	}

	var ingSummaries []IngressHostSummary
	for _, ing := range rendered.Ingresses {
		tlsHosts := map[string]bool{}
		for _, t := range ing.Spec.TLS {
			for _, h := range t.Hosts {
				tlsHosts[h] = true
			}
		}
		for _, r := range ing.Spec.Rules {
			if r.HTTP == nil {
				ingSummaries = append(ingSummaries, IngressHostSummary{
					IngressName: ing.Name,
					Host:        r.Host,
					Path:        "/",
					TLS:         tlsHosts[r.Host],
				})
				continue
			}
			for _, p := range r.HTTP.Paths {
				ingSummaries = append(ingSummaries, IngressHostSummary{
					IngressName: ing.Name,
					Host:        r.Host,
					Path:        p.Path,
					TLS:         tlsHosts[r.Host],
				})
			}
		}
	}

	return &ManifestSummary{
		WorkloadKind:    wKind,
		WorkloadName:    wName,
		Namespace:       wNS,
		TargetContainer: tc,
		Image:           targetImage,
		Replicas:        replicas,
		HPAManaged:      hpaManaged,
		Schedule:        schedule,
		RestartedAt:     wTpl.Annotations["kubectl.kubernetes.io/restartedAt"],
		PullSecrets:     pullSecrets,
		Containers:      containers,
		ReadinessProbe:  targetProbe,
		Services:        svcSummaries,
		Ingresses:       ingSummaries,
		RenderedYAML:    rendered.YAML,
	}, nil
}

func applyResourceQuotaPatch(containerPatch map[string]any, baseContainer *corev1.Container, rq *ResourceQuotaPatch) error {
	resMap := ensureMap(containerPatch, "resources")
	reqsMap := ensureMap(resMap, "requests")
	limsMap := ensureMap(resMap, "limits")

	_, baseHasCPUReq := baseContainer.Resources.Requests[corev1.ResourceCPU]
	_, baseHasMemReq := baseContainer.Resources.Requests[corev1.ResourceMemory]
	_, baseHasCPULim := baseContainer.Resources.Limits[corev1.ResourceCPU]
	_, baseHasMemLim := baseContainer.Resources.Limits[corev1.ResourceMemory]

	if err := applySingleQuantity(reqsMap, "cpu", rq.CPURequest, baseHasCPUReq); err != nil {
		return fmt.Errorf("invalid cpu_request: %w", err)
	}
	if err := applySingleQuantity(reqsMap, "memory", rq.MemoryRequest, baseHasMemReq); err != nil {
		return fmt.Errorf("invalid memory_request: %w", err)
	}
	if err := applySingleQuantity(limsMap, "cpu", rq.CPULimit, baseHasCPULim); err != nil {
		return fmt.Errorf("invalid cpu_limit: %w", err)
	}
	if err := applySingleQuantity(limsMap, "memory", rq.MemoryLimit, baseHasMemLim); err != nil {
		return fmt.Errorf("invalid memory_limit: %w", err)
	}

	cleanupEmptyNestedMaps(resMap, "requests")
	cleanupEmptyNestedMaps(resMap, "limits")
	cleanupEmptyNestedMaps(containerPatch, "resources")
	return nil
}

func applySingleQuantity(target map[string]any, key string, val *string, existsInBaseline bool) error {
	if val == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*val)
	if trimmed == "" {
		// 若基线中已存在该配额，必须显式输出 key: null 以通过 Strategic Merge Patch 删除基线值（§1.3 铁律 3）
		if existsInBaseline {
			target[key] = nil
		} else {
			delete(target, key)
		}
		return nil
	}
	if _, err := resource.ParseQuantity(trimmed); err != nil {
		return err
	}
	target[key] = trimmed
	return nil
}

func applyEnvOverrides(containerPatch map[string]any, baseContainer *corev1.Container, overrides []EnvOverride, replaceAllLiterals bool) {
	baseHasKey := map[string]bool{}
	baseHasValueFrom := map[string]bool{}
	baseIsLiteral := map[string]bool{}
	for _, e := range baseContainer.Env {
		baseHasKey[e.Name] = true
		if e.ValueFrom != nil {
			baseHasValueFrom[e.Name] = true
		} else {
			baseIsLiteral[e.Name] = true
		}
	}

	existingOrder := []string{}
	existingItems := map[string]map[string]any{}
	if rawList, ok := containerPatch["env"].([]any); ok {
		for _, item := range rawList {
			if m, ok := item.(map[string]any); ok {
				name := strings.TrimSpace(fmt.Sprint(m["name"]))
				if name != "" {
					existingOrder = append(existingOrder, name)
					existingItems[name] = m
				}
			}
		}
	}

	seenInInput := map[string]bool{}
	for _, ov := range overrides {
		name := strings.TrimSpace(ov.Name)
		if name == "" {
			continue
		}
		seenInInput[name] = true
		if _, existed := existingItems[name]; !existed {
			existingOrder = append(existingOrder, name)
		}
		if ov.Delete {
			if baseHasKey[name] {
				existingItems[name] = map[string]any{
					"name":   name,
					"$patch": "delete",
				}
			} else {
				delete(existingItems, name)
			}
			continue
		}
		item := map[string]any{
			"name":  name,
			"value": ov.Value,
		}
		// §1.3 铁律 3：若基线中同名变量原本使用 valueFrom，切换为字面值时必须显式输出 valueFrom: null，
		// 否则 K8s 校验报 422 may not specify more than 1 of value, valueFrom。
		if baseHasValueFrom[name] {
			item["valueFrom"] = nil
		}
		existingItems[name] = item
	}

	if replaceAllLiterals {
		// 删除旧 patch 中未提交的普通字面值变量
		for _, name := range existingOrder {
			if seenInInput[name] {
				continue
			}
			if m, ok := existingItems[name]; ok {
				if _, isDel := m["$patch"]; !isDel {
					if baseHasKey[name] {
						existingItems[name] = map[string]any{"name": name, "$patch": "delete"}
					} else {
						delete(existingItems, name)
					}
				}
			}
		}
		// 基线中的普通字面值变量若未在本次全量列表中，显式输出 $patch: delete（保留未覆盖的 valueFrom 引用）
		baseKeys := make([]string, 0, len(baseIsLiteral))
		for k := range baseIsLiteral {
			baseKeys = append(baseKeys, k)
		}
		sort.Strings(baseKeys)
		for _, k := range baseKeys {
			if seenInInput[k] {
				continue
			}
			if _, exists := existingItems[k]; !exists {
				existingOrder = append(existingOrder, k)
			}
			existingItems[k] = map[string]any{
				"name":   k,
				"$patch": "delete",
			}
		}
	}

	finalEnv := make([]any, 0, len(existingOrder))
	emitted := map[string]bool{}
	for _, name := range existingOrder {
		if emitted[name] {
			continue
		}
		if item, ok := existingItems[name]; ok {
			emitted[name] = true
			finalEnv = append(finalEnv, item)
		}
	}
	if len(finalEnv) == 0 {
		delete(containerPatch, "env")
	} else {
		containerPatch["env"] = finalEnv
	}
}

func findOrCreateContainerPatch(tplSpec map[string]any, targetContainer string) map[string]any {
	var list []any
	if raw, ok := tplSpec["containers"].([]any); ok {
		list = raw
	}
	for _, item := range list {
		if m, ok := item.(map[string]any); ok && fmt.Sprint(m["name"]) == targetContainer {
			return m
		}
	}
	created := map[string]any{"name": targetContainer}
	list = append(list, created)
	tplSpec["containers"] = list
	return created
}

func ensureMap(parent map[string]any, key string) map[string]any {
	if existing, ok := parent[key].(map[string]any); ok && existing != nil {
		return existing
	}
	m := map[string]any{}
	parent[key] = m
	return m
}

func cleanupEmptyNestedMaps(parent map[string]any, key string) {
	if m, ok := parent[key].(map[string]any); ok && len(m) == 0 {
		delete(parent, key)
	}
}

func defaultResourceList(files map[string]string) []string {
	var res []string
	primaryFiles := []string{"deployment.yaml", "statefulset.yaml", "cronjob.yaml"}
	primarySet := map[string]bool{}
	for _, pf := range primaryFiles {
		if _, ok := files[pf]; ok {
			res = append(res, pf)
			primarySet[pf] = true
		}
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		if primarySet[k] || k == "kustomization.yaml" || k == "kustomization.yml" || k == "Kustomization" {
			continue
		}
		if strings.HasPrefix(k, "configs/") || strings.Contains(k, "/") {
			continue
		}
		if strings.HasSuffix(k, ".yaml") || strings.HasSuffix(k, ".yml") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return append(res, keys...)
}

type baselineWorkloadInfo struct {
	Kind       string
	Name       string
	Namespace  string
	FileName   string
	Containers []corev1.Container
}

func extractBaselineWorkload(files map[string]string, preferredKind string) (*baselineWorkloadInfo, error) {
	kind := strings.TrimSpace(preferredKind)
	if kind == "" {
		switch {
		case files["deployment.yaml"] != "":
			kind = "Deployment"
		case files["statefulset.yaml"] != "":
			kind = "StatefulSet"
		case files["cronjob.yaml"] != "":
			kind = "CronJob"
		default:
			kind = "Deployment"
		}
	}
	switch kind {
	case "StatefulSet":
		raw, ok := files["statefulset.yaml"]
		if !ok {
			return nil, fmt.Errorf("missing statefulset.yaml")
		}
		var sts appsv1.StatefulSet
		if err := sigsyaml.Unmarshal([]byte(raw), &sts); err != nil {
			return nil, fmt.Errorf("parse baseline statefulset.yaml: %w", err)
		}
		return &baselineWorkloadInfo{
			Kind:       "StatefulSet",
			Name:       sts.Name,
			Namespace:  sts.Namespace,
			FileName:   "statefulset.yaml",
			Containers: sts.Spec.Template.Spec.Containers,
		}, nil
	case "CronJob":
		raw, ok := files["cronjob.yaml"]
		if !ok {
			return nil, fmt.Errorf("missing cronjob.yaml")
		}
		var cj batchv1.CronJob
		if err := sigsyaml.Unmarshal([]byte(raw), &cj); err != nil {
			return nil, fmt.Errorf("parse baseline cronjob.yaml: %w", err)
		}
		return &baselineWorkloadInfo{
			Kind:       "CronJob",
			Name:       cj.Name,
			Namespace:  cj.Namespace,
			FileName:   "cronjob.yaml",
			Containers: cj.Spec.JobTemplate.Spec.Template.Spec.Containers,
		}, nil
	default:
		raw, ok := files["deployment.yaml"]
		if !ok {
			return nil, fmt.Errorf("missing deployment.yaml")
		}
		var dep appsv1.Deployment
		if err := sigsyaml.Unmarshal([]byte(raw), &dep); err != nil {
			return nil, fmt.Errorf("parse baseline deployment.yaml: %w", err)
		}
		return &baselineWorkloadInfo{
			Kind:       "Deployment",
			Name:       dep.Name,
			Namespace:  dep.Namespace,
			FileName:   "deployment.yaml",
			Containers: dep.Spec.Template.Spec.Containers,
		}, nil
	}
}

func setQuantity(rl corev1.ResourceList, name corev1.ResourceName, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	q, err := resource.ParseQuantity(trimmed)
	if err != nil {
		return err
	}
	rl[name] = q
	return nil
}

func buildK8sProbe(spec *ProbeSpec, fallbackPort int32) *corev1.Probe {
	port := spec.Port
	if port <= 0 {
		port = fallbackPort
	}
	if port <= 0 {
		port = 8080
	}
	delay := spec.InitialDelaySeconds
	if delay <= 0 {
		delay = 10
	}
	period := spec.PeriodSeconds
	if period <= 0 {
		period = 10
	}
	p := &corev1.Probe{
		InitialDelaySeconds: delay,
		PeriodSeconds:       period,
	}
	if strings.EqualFold(spec.Type, "tcp") {
		p.ProbeHandler = corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(port)},
		}
		return p
	}
	httpPath := strings.TrimSpace(spec.Path)
	if httpPath == "" {
		httpPath = "/healthz"
	}
	p.ProbeHandler = corev1.ProbeHandler{
		HTTPGet: &corev1.HTTPGetAction{
			Path: httpPath,
			Port: intstr.FromInt32(port),
		},
	}
	return p
}

func extractProbeSpec(p *corev1.Probe) *ProbeSpec {
	if p == nil {
		return nil
	}
	out := &ProbeSpec{
		Enabled:             true,
		InitialDelaySeconds: p.InitialDelaySeconds,
		PeriodSeconds:       p.PeriodSeconds,
	}
	if p.HTTPGet != nil {
		out.Type = "http"
		out.Path = p.HTTPGet.Path
		out.Port = p.HTTPGet.Port.IntVal
		return out
	}
	if p.TCPSocket != nil {
		out.Type = "tcp"
		out.Port = p.TCPSocket.Port.IntVal
		return out
	}
	return out
}
