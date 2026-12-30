package kustomize

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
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
// 通过自定义 JSON 编解码（sigs.k8s.io/yaml 底层经 encoding/json 桥接）无损保留
// labels / commonAnnotations / generatorOptions 等用户自定义顶层字段。
type KustomizationFile struct {
	APIVersion         string                   `json:"apiVersion" yaml:"apiVersion"`
	Kind               string                   `json:"kind" yaml:"kind"`
	Resources          []string                 `json:"resources" yaml:"resources"`
	ConfigMapGenerator []ConfigMapGeneratorArgs `json:"configMapGenerator,omitempty" yaml:"configMapGenerator,omitempty"`
	Patches            []PatchEntry             `json:"patches,omitempty" yaml:"patches,omitempty"`

	extra map[string]json.RawMessage `json:"-" yaml:"-"`
}

var knownKustomizationTopKeys = map[string]bool{
	"apiVersion":         true,
	"kind":               true,
	"resources":          true,
	"configMapGenerator": true,
	"patches":            true,
}

// CopyExtraFrom 复制源 KustomizationFile 中保留的自定义顶层字段（如 labels / commonAnnotations / generatorOptions）。
func (k *KustomizationFile) CopyExtraFrom(src *KustomizationFile) {
	if k == nil || src == nil || len(src.extra) == 0 {
		return
	}
	k.extra = make(map[string]json.RawMessage, len(src.extra))
	for key, raw := range src.extra {
		k.extra[key] = append(json.RawMessage(nil), raw...)
	}
}

// UnmarshalJSON 解析标准字段并保留其余未知顶层键。
func (k *KustomizationFile) UnmarshalJSON(data []byte) error {
	type alias struct {
		APIVersion         string                   `json:"apiVersion"`
		Kind               string                   `json:"kind"`
		Resources          []string                 `json:"resources"`
		ConfigMapGenerator []ConfigMapGeneratorArgs `json:"configMapGenerator,omitempty"`
		Patches            []PatchEntry             `json:"patches,omitempty"`
	}
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawMap); err != nil {
		return err
	}
	var extra map[string]json.RawMessage
	for key, val := range rawMap {
		if knownKustomizationTopKeys[key] || key == "images" || key == "namespace" {
			continue
		}
		if extra == nil {
			extra = make(map[string]json.RawMessage)
		}
		extra[key] = append(json.RawMessage(nil), val...)
	}
	k.APIVersion = a.APIVersion
	k.Kind = a.Kind
	k.Resources = a.Resources
	k.ConfigMapGenerator = a.ConfigMapGenerator
	k.Patches = a.Patches
	k.extra = extra
	return nil
}

// MarshalJSON 按稳定字段顺序序列化标准字段与保留的未知顶层键。
func (k KustomizationFile) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	writeField := func(name string, raw []byte) {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		keyBytes, _ := json.Marshal(name)
		buf.Write(keyBytes)
		buf.WriteByte(':')
		buf.Write(raw)
	}
	writeVal := func(name string, val any) error {
		b, err := json.Marshal(val)
		if err != nil {
			return err
		}
		writeField(name, b)
		return nil
	}

	if err := writeVal("apiVersion", k.APIVersion); err != nil {
		return nil, err
	}
	if err := writeVal("kind", k.Kind); err != nil {
		return nil, err
	}
	res := k.Resources
	if res == nil {
		res = []string{}
	}
	if err := writeVal("resources", res); err != nil {
		return nil, err
	}
	if len(k.extra) > 0 {
		extraKeys := make([]string, 0, len(k.extra))
		for key := range k.extra {
			if knownKustomizationTopKeys[key] || key == "images" || key == "namespace" {
				continue
			}
			extraKeys = append(extraKeys, key)
		}
		sort.Strings(extraKeys)
		for _, key := range extraKeys {
			writeField(key, k.extra[key])
		}
	}
	if len(k.ConfigMapGenerator) > 0 {
		if err := writeVal("configMapGenerator", k.ConfigMapGenerator); err != nil {
			return nil, err
		}
	}
	if len(k.Patches) > 0 {
		if err := writeVal("patches", k.Patches); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// WorkloadGVK 动态映射 workloadKind 到 K8s Group/Version/Kind（支持 Deployment / StatefulSet / CronJob）。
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

// ProbeSpec 就绪探针配置（完整支持 http/HTTPS、tcp、exec、grpc 及命名端口 IntOrString）。
type ProbeSpec struct {
	Enabled             bool     `json:"enabled"`
	Type                string   `json:"type,omitempty"`   // "http" (default) | "tcp" | "exec" | "grpc"
	Scheme              string   `json:"scheme,omitempty"` // "HTTP" | "HTTPS"
	Path                string   `json:"path,omitempty"`
	Port                int32    `json:"port,omitempty"`
	PortName            string   `json:"port_name,omitempty"` // IntOrString 字符串命名端口
	Command             []string `json:"command,omitempty"`   // exec 探针命令
	Service             string   `json:"service,omitempty"`   // grpc 探针服务名
	InitialDelaySeconds int32    `json:"initial_delay_seconds,omitempty"`
	PeriodSeconds       int32    `json:"period_seconds,omitempty"`
}

// Equal 判断两个 ProbeSpec 是否语义等价（供运行配置保存判定是否真正修改探针）。
func (p *ProbeSpec) Equal(other *ProbeSpec) bool {
	if p == nil && other == nil {
		return true
	}
	if p == nil {
		return !other.Enabled
	}
	if other == nil {
		return !p.Enabled
	}
	if p.Enabled != other.Enabled {
		return false
	}
	if !p.Enabled && !other.Enabled {
		return true
	}
	normType := func(t string) string {
		v := strings.ToLower(strings.TrimSpace(t))
		if v == "" {
			return "http"
		}
		return v
	}
	normScheme := func(t, s string) string {
		if normType(t) != "http" {
			return ""
		}
		v := strings.ToUpper(strings.TrimSpace(s))
		if v == "" {
			return "HTTP"
		}
		return v
	}
	return normType(p.Type) == normType(other.Type) &&
		normScheme(p.Type, p.Scheme) == normScheme(other.Type, other.Scheme) &&
		strings.TrimSpace(p.Path) == strings.TrimSpace(other.Path) &&
		p.Port == other.Port &&
		strings.TrimSpace(p.PortName) == strings.TrimSpace(other.PortName) &&
		slices.Equal(p.Command, other.Command) &&
		strings.TrimSpace(p.Service) == strings.TrimSpace(other.Service) &&
		p.InitialDelaySeconds == other.InitialDelaySeconds &&
		p.PeriodSeconds == other.PeriodSeconds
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
	// ReadinessProbe 非 nil 时更新或移除目标容器就绪探针（nil=保持基线探针原样不变）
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
	Source      string `json:"source,omitempty"` // "gitops" | "live_k8s"
}

// IngressHostSummary 渲染后 Ingress 域名摘要。
type IngressHostSummary struct {
	IngressName string `json:"ingress_name"`
	Host        string `json:"host"`
	Path        string `json:"path"`
	TLS         bool   `json:"tls"`
	Source      string `json:"source,omitempty"` // "gitops" | "live_k8s"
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
	PodLabels       map[string]string    `json:"-"`
}
