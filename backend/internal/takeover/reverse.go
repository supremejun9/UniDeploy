package takeover

import (
	"fmt"
	"reflect"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// 系统标签/注解前缀与精确名：反推时排除，不进入 extraLabels/extraAnnotations。
// 仅剥离平台/ArgoCD 冲突的 app.kubernetes.io/instance 与 app.kubernetes.io/managed-by，
// 保留 app.kubernetes.io/name、component、part-of 等用户业务标签，避免破坏 Service/NetworkPolicy 选择器。
var (
	systemLabelNames = map[string]struct{}{
		"app":                          {},
		"pod-template-hash":            {},
		"controller-revision-hash":     {},
		"app.kubernetes.io/instance":   {},
		"app.kubernetes.io/managed-by": {},
	}
	systemLabelPrefixes = []string{}

	systemAnnotationPrefixes = []string{
		"deployment.kubernetes.io/",
		"kubectl.kubernetes.io/",
		"cattle.io/",
	}
)

// ImageRef 镜像解析结果
type ImageRef struct {
	Repository string
	Tag        string
	// HasDigest 为 true 时 Repository 含 @digest 尾巴（repo@sha256:...），Tag 为空
	HasDigest bool
}

// ParseImage 解析镜像引用，支持 registry:port/path/image:tag、无 tag、digest 形态。
// digest 形态：Repository = "repo@sha256:abc"（保持完整引用，渲染时不追加 tag）。
func ParseImage(image string) (ImageRef, error) {
	image = strings.TrimSpace(image)
	if image == "" {
		return ImageRef{}, fmt.Errorf("镜像为空")
	}
	if idx := strings.Index(image, "@"); idx >= 0 {
		if idx == 0 || idx == len(image)-1 {
			return ImageRef{}, fmt.Errorf("镜像 digest 格式非法: %s", image)
		}
		// Repository 保留完整引用（repo@sha256:...），渲染时原样使用、不追加 tag
		return ImageRef{Repository: image, HasDigest: true}, nil
	}
	// tag 起点必须是最后一个冒号，且位于最后一个 / 之后（registry:port 的冒号在前段）
	if colon := strings.LastIndex(image, ":"); colon > strings.LastIndex(image, "/") {
		return ImageRef{Repository: image[:colon], Tag: image[colon+1:]}, nil
	}
	// 无 tag：K8s 语义按 latest 处理（渲染一致性要求显式写 latest）
	return ImageRef{Repository: image, Tag: "latest"}, nil
}

// IsUserLabel 判断是否用户标签
func IsUserLabel(key string) bool {
	if _, ok := systemLabelNames[key]; ok {
		return false
	}
	for _, prefix := range systemLabelPrefixes {
		if strings.HasPrefix(key, prefix) {
			return false
		}
	}
	return true
}

// IsUserAnnotation 判断是否用户注解
func IsUserAnnotation(key string) bool {
	for _, prefix := range systemAnnotationPrefixes {
		if strings.HasPrefix(key, prefix) {
			return false
		}
	}
	return true
}

// ValuesContainer 反推 values 中保留的容器字段（渲染一致性所需白名单）
type ValuesContainer struct {
	Name  string `json:"name"`
	Image string `json:"image,omitempty"`
	// ImagePullPolicy 显式设置时原样保留；未设置时按容器自身镜像推导
	// （tag 空/latest → Always，否则 IfNotPresent），保证渲染与 API 默认值一致
	ImagePullPolicy          string                         `json:"imagePullPolicy,omitempty"`
	SecurityContext          *corev1.SecurityContext        `json:"securityContext,omitempty"`
	Command                  []string                       `json:"command,omitempty"`
	Args                     []string                       `json:"args,omitempty"`
	WorkingDir               string                         `json:"workingDir,omitempty"`
	Ports                    []corev1.ContainerPort         `json:"ports,omitempty"`
	Env                      []corev1.EnvVar                `json:"env,omitempty"`
	EnvFrom                  []corev1.EnvFromSource         `json:"envFrom,omitempty"`
	Resources                corev1.ResourceRequirements    `json:"resources,omitempty"`
	VolumeMounts             []corev1.VolumeMount           `json:"volumeMounts,omitempty"`
	VolumeDevices            []corev1.VolumeDevice          `json:"volumeDevices,omitempty"`
	Lifecycle                *corev1.Lifecycle              `json:"lifecycle,omitempty"`
	ReadinessProbe           *corev1.Probe                  `json:"readinessProbe,omitempty"`
	LivenessProbe            *corev1.Probe                  `json:"livenessProbe,omitempty"`
	StartupProbe             *corev1.Probe                  `json:"startupProbe,omitempty"`
	Stdin                    bool                           `json:"stdin,omitempty"`
	StdinOnce                bool                           `json:"stdinOnce,omitempty"`
	TTY                      bool                           `json:"tty,omitempty"`
	TerminationMessagePath   string                         `json:"terminationMessagePath,omitempty"`
	TerminationMessagePolicy string                         `json:"terminationMessagePolicy,omitempty"`
	RestartPolicy            *corev1.ContainerRestartPolicy `json:"restartPolicy,omitempty"`
	ResizePolicy             []corev1.ContainerResizePolicy `json:"resizePolicy,omitempty"`
}

// ReversedValues 反推出的应用 values（apps/<name>/values.yaml 内容）
type ReversedValues struct {
	App struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"app"`
	Image struct {
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
		PullPolicy string `json:"pullPolicy,omitempty"`
	} `json:"image"`
	Replicas int32 `json:"replicas"`
	// RevisionHistoryLimit 反推自现网 spec.revisionHistoryLimit（nil=未设置）；
	// 模板按 hasKey 条件渲染，API 默认 10 由比对归一化对称剔除
	RevisionHistoryLimit *int32 `json:"revisionHistoryLimit,omitempty"`
	// Strategy 滚动更新策略：反推自现网 spec.strategy（含 API 补全的默认值）；
	// 模板按此显式渲染，与 API-server 补全对称
	Strategy *appsv1.DeploymentStrategy `json:"strategy,omitempty"`
	// SelectorLabels 反推自 spec.selector.matchLabels（剔除 chart 固定渲染的 app 键）。
	// selector 不可变：接管现网时这些标签必须原样渲染回 selector，否则首次 sync
	// 被 API server 以 field immutable 拒绝；仅处理 matchLabels，matchExpressions
	// 未覆盖（渲染仍不一致，差异预览会以 major 拦截）
	SelectorLabels   map[string]string             `json:"selectorLabels,omitempty"`
	Containers       []ValuesContainer             `json:"containers"`
	InitContainers   []ValuesContainer             `json:"initContainers,omitempty"`
	Volumes          []corev1.Volume               `json:"volumes,omitempty"`
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`
	Tolerations      []corev1.Toleration           `json:"tolerations,omitempty"`
	NodeSelector     map[string]string             `json:"nodeSelector,omitempty"`
	Affinity         *corev1.Affinity              `json:"affinity,omitempty"`
	// MinReadySeconds 反推自现网 spec.minReadySeconds（0=API 默认不采集）；
	// 影响滚动发布节奏，非零值必须显式渲染回，否则接管首发布重置为 0
	MinReadySeconds *int32 `json:"minReadySeconds,omitempty"`
	// ProgressDeadlineSeconds 反推自现网 spec.progressDeadlineSeconds（nil=未设置）；
	// API 默认 600 由比对归一化对称剔除，非默认值必须显式渲染回
	ProgressDeadlineSeconds *int32 `json:"progressDeadlineSeconds,omitempty"`
	// PodTemplateName 反推自现网 pod template metadata.name（Rancher/MarketUI 等发布方
	// 会写入）；必须渲染回，否则预览与 ArgoCD 均永久显示该字段漂移
	PodTemplateName string `json:"podTemplateName,omitempty"`
	// SelectorOmitApp 现网 selector.matchLabels 不含 app 键（或 app 值与 Deployment 名不同）时置位：
	// 模板跳过固定 app 键渲染。selector 不可变，渲染必须与现网逐键一致
	SelectorOmitApp bool `json:"selectorOmitApp,omitempty"`
	// SelectorMatchExpressions 反推自 spec.selector.matchExpressions（不可变字段，原样渲染）
	SelectorMatchExpressions []metav1.LabelSelectorRequirement `json:"selectorMatchExpressions,omitempty"`
	// MetaOmitApp 现网 Deployment metadata.labels 不含与名称一致的 app 键时置位，避免模板强行注入 app 标签
	MetaOmitApp bool `json:"metaOmitApp,omitempty"`
	// PodOmitApp 现网 Pod template metadata.labels 不含与名称一致的 app 键时置位，避免模板注入触发滚动重建
	PodOmitApp bool `json:"podOmitApp,omitempty"`
	// Paused 反推自 spec.paused（仅 true 时输出）
	Paused bool `json:"paused,omitempty"`
	// ExtraPodAnnotations 反推自 pod template annotations（yangtse/opentelemetry 等
	// webhook 注入的稳定注解），渲染回 pod 模板保证预览与 ArgoCD 双侧一致
	ExtraPodAnnotations map[string]string `json:"extraPodAnnotations,omitempty"`
	// ExtraMetaLabels Deployment 元数据上的用户标签（不进 Pod 模板）
	ExtraMetaLabels  map[string]string `json:"extraMetaLabels,omitempty"`
	ExtraLabels      map[string]string `json:"extraLabels,omitempty"`
	ExtraAnnotations map[string]string `json:"extraAnnotations,omitempty"`
	// ExtraSpec 逃生舱：通用模板未结构化覆盖的 Pod spec 字段平铺于此
	// （hostNetwork/dnsPolicy/securityContext 等），模板原样并回渲染
	ExtraSpec map[string]any `json:"extraSpec,omitempty"`
}

// derivePullPolicy 按 K8s 默认规则推导镜像拉取策略（spec 未显式设置时保证渲染一致）：
// digest 固定镜像（repo@sha256:...）默认 IfNotPresent；无 tag 或 tag=latest → Always；否则 IfNotPresent
func derivePullPolicy(explicit, tag string, hasDigest bool) string {
	if explicit != "" {
		return explicit
	}
	if hasDigest {
		return string(corev1.PullIfNotPresent)
	}
	if tag == "" || tag == "latest" {
		return string(corev1.PullAlways)
	}
	return string(corev1.PullIfNotPresent)
}

func convertContainer(c corev1.Container) ValuesContainer {
	vc := ValuesContainer{
		Name:            c.Name,
		Image:           c.Image,
		ImagePullPolicy: deriveContainerPullPolicy(c),
		SecurityContext: c.SecurityContext,
		Command:         c.Command,
		Args:            c.Args,
		WorkingDir:      c.WorkingDir,
		Ports:           c.Ports,
		Env:             c.Env,
		EnvFrom:         c.EnvFrom,
		Resources:       c.Resources,
		VolumeMounts:    c.VolumeMounts,
		VolumeDevices:   c.VolumeDevices,
		Lifecycle:       c.Lifecycle,
		ReadinessProbe:  c.ReadinessProbe,
		LivenessProbe:   c.LivenessProbe,
		StartupProbe:    c.StartupProbe,
		Stdin:           c.Stdin,
		StdinOnce:       c.StdinOnce,
		TTY:             c.TTY,
		RestartPolicy:   c.RestartPolicy,
	}
	if c.TerminationMessagePath != "" && c.TerminationMessagePath != corev1.TerminationMessagePathDefault {
		vc.TerminationMessagePath = c.TerminationMessagePath
	}
	if c.TerminationMessagePolicy != "" && c.TerminationMessagePolicy != corev1.TerminationMessageReadFile {
		vc.TerminationMessagePolicy = string(c.TerminationMessagePolicy)
	}
	for _, rp := range c.ResizePolicy {
		if rp.RestartPolicy != "" && rp.RestartPolicy != corev1.NotRequired {
			vc.ResizePolicy = c.ResizePolicy
			break
		}
	}
	return vc
}

// deriveContainerPullPolicy 容器级拉取策略：显式值优先，否则按该容器自身镜像推导
// （K8s API 对未显式设置的容器补全默认值，反推同步补全以保证渲染对称）
func deriveContainerPullPolicy(c corev1.Container) string {
	if c.ImagePullPolicy != "" {
		return string(c.ImagePullPolicy)
	}
	tag := ""
	hasDigest := false
	if ref, err := ParseImage(c.Image); err == nil {
		tag = ref.Tag
		hasDigest = ref.HasDigest
	}
	return derivePullPolicy("", tag, hasDigest)
}

func convertContainers(list []corev1.Container) []ValuesContainer {
	if len(list) == 0 {
		return nil
	}
	out := make([]ValuesContainer, 0, len(list))
	for _, c := range list {
		out = append(out, convertContainer(c))
	}
	return out
}

func filterLabels(labels map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range labels {
		if IsUserLabel(k) {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterAnnotations(annotations map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range annotations {
		if IsUserAnnotation(k) {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// collectExtraSpec 收集 Pod spec 中通用模板未结构化覆盖的非零字段（只读提取，不改 Deployment）
func collectExtraSpec(spec corev1.PodSpec) map[string]any {
	extra := map[string]any{}
	add := func(key string, value any, isZero bool) {
		if !isZero {
			extra[key] = value
		}
	}
	add("activeDeadlineSeconds", spec.ActiveDeadlineSeconds, spec.ActiveDeadlineSeconds == nil)
	add("automountServiceAccountToken", spec.AutomountServiceAccountToken, spec.AutomountServiceAccountToken == nil)
	add("dnsConfig", spec.DNSConfig, spec.DNSConfig == nil)
	add("dnsPolicy", spec.DNSPolicy, spec.DNSPolicy == "")
	add("enableServiceLinks", spec.EnableServiceLinks, spec.EnableServiceLinks == nil)
	add("hostAliases", spec.HostAliases, len(spec.HostAliases) == 0)
	add("hostIPC", spec.HostIPC, !spec.HostIPC)
	add("hostNetwork", spec.HostNetwork, !spec.HostNetwork)
	add("hostPID", spec.HostPID, !spec.HostPID)
	add("hostname", spec.Hostname, spec.Hostname == "")
	add("nodeName", spec.NodeName, spec.NodeName == "")
	add("os", spec.OS, spec.OS == nil)
	add("overhead", spec.Overhead, len(spec.Overhead) == 0)
	add("preemptionPolicy", spec.PreemptionPolicy, spec.PreemptionPolicy == nil || *spec.PreemptionPolicy == corev1.PreemptLowerPriority)
	add("priorityClassName", spec.PriorityClassName, spec.PriorityClassName == "")
	add("readinessGates", spec.ReadinessGates, len(spec.ReadinessGates) == 0)
	add("resourceClaims", spec.ResourceClaims, len(spec.ResourceClaims) == 0)
	add("runtimeClassName", spec.RuntimeClassName, spec.RuntimeClassName == nil)
	add("schedulerName", spec.SchedulerName, spec.SchedulerName == "")
	add("schedulingGates", spec.SchedulingGates, len(spec.SchedulingGates) == 0)
	add("securityContext", spec.SecurityContext, spec.SecurityContext == nil)
	// 若旧工作负载仅填写了废弃的 serviceAccount 而未填 serviceAccountName，兜底归并到 serviceAccountName
	saName := spec.ServiceAccountName
	if saName == "" {
		saName = spec.DeprecatedServiceAccount
	}
	add("serviceAccountName", saName, saName == "")
	add("setHostnameAsFQDN", spec.SetHostnameAsFQDN, spec.SetHostnameAsFQDN == nil)
	add("shareProcessNamespace", spec.ShareProcessNamespace, spec.ShareProcessNamespace == nil)
	add("subdomain", spec.Subdomain, spec.Subdomain == "")
	add("terminationGracePeriodSeconds", spec.TerminationGracePeriodSeconds, spec.TerminationGracePeriodSeconds == nil)
	add("topologySpreadConstraints", spec.TopologySpreadConstraints, len(spec.TopologySpreadConstraints) == 0)
	if len(extra) == 0 {
		return nil
	}
	return extra
}

// ReverseDeployment 从 Deployment 反推 values（严格只读；同一 Deployment 两次反推结果一致）
func ReverseDeployment(d *appsv1.Deployment) (*ReversedValues, error) {
	if d == nil {
		return nil, fmt.Errorf("Deployment 为空")
	}
	if len(d.Spec.Template.Spec.Containers) == 0 {
		return nil, fmt.Errorf("Deployment %s/%s 无容器定义", d.Namespace, d.Name)
	}
	podSpec := d.Spec.Template.Spec
	first := podSpec.Containers[0]

	ref, err := ParseImage(first.Image)
	if err != nil {
		return nil, fmt.Errorf("解析镜像失败: %w", err)
	}

	values := &ReversedValues{}
	values.App.Name = d.Name
	values.App.Namespace = d.Namespace
	values.Image.Repository = ref.Repository
	if ref.HasDigest {
		// digest 固定版本，Tag 保持为空；渲染时 repository 原样使用
		values.Image.Tag = ""
	} else {
		values.Image.Tag = ref.Tag
	}
	values.Image.PullPolicy = derivePullPolicy(string(first.ImagePullPolicy), values.Image.Tag, ref.HasDigest)

	if d.Spec.Replicas == nil {
		values.Replicas = 1
	} else {
		values.Replicas = *d.Spec.Replicas
	}
	values.RevisionHistoryLimit = d.Spec.RevisionHistoryLimit
	// strategy：现网显式配置（如 maxSurge 100%/maxUnavailable 0）或 API 补全的默认值，
	// 显式化到 values 保证渲染输出与 API 序列化对称（默认值由归一化对称剔除）
	strategy := d.Spec.Strategy
	values.Strategy = &strategy
	values.Containers = convertContainers(podSpec.Containers)
	// 主容器镜像由顶层 image.repository/tag 承载（镜像升级参数 image.tag 的唯一覆盖入口）；
	// 容器自带整串 image 会遮蔽该参数（helper 优先取 $c.image），故主容器不输出 image 字段，
	// 渲染时回退 unideploy.image 顶层拼装，输出与原整串等价（含引号），保持渲染对称
	if len(values.Containers) > 0 {
		values.Containers[0].Image = ""
	}
	values.InitContainers = convertContainers(podSpec.InitContainers)
	values.Volumes = podSpec.Volumes
	values.ImagePullSecrets = podSpec.ImagePullSecrets
	values.Tolerations = podSpec.Tolerations
	values.NodeSelector = podSpec.NodeSelector
	// affinity：空结构（{}）与未设置语义等价，不产出空结构（比对归一化对称剔除空对象）
	if podSpec.Affinity != nil && !reflect.ValueOf(*podSpec.Affinity).IsZero() {
		values.Affinity = podSpec.Affinity
	}
	// Deployment spec 滚动发布参数：非 API 默认值必须显式渲染回
	if d.Spec.MinReadySeconds != 0 {
		v := d.Spec.MinReadySeconds
		values.MinReadySeconds = &v
	}
	values.ProgressDeadlineSeconds = d.Spec.ProgressDeadlineSeconds
	values.Paused = d.Spec.Paused
	// 标签：Pod 模板用户标签渲染回 Pod 模板；Deployment 元数据用户标签
	// （如 business/team 检索标签）单独保留，渲染回 Deployment 元数据，两侧各自对称。
	// 若现网不含 app 标签（如使用 app.kubernetes.io/name 的 Helm/Flink/Rancher 负载），
	// 或 app 值与 Deployment 名不一致，通过 metaOmitApp/podOmitApp 关闭模板硬编码 app，
	// 并原样保留自定义 app 值，避免假差异与接管同步触发 Pod 滚动重建。
	values.ExtraMetaLabels = filterLabels(d.Labels)
	if metaApp, hasMetaApp := d.Labels["app"]; !hasMetaApp {
		values.MetaOmitApp = true
	} else if metaApp != d.Name {
		values.MetaOmitApp = true
		if values.ExtraMetaLabels == nil {
			values.ExtraMetaLabels = map[string]string{}
		}
		values.ExtraMetaLabels["app"] = metaApp
	}
	values.ExtraLabels = filterLabels(d.Spec.Template.Labels)
	if podApp, hasPodApp := d.Spec.Template.Labels["app"]; !hasPodApp {
		values.PodOmitApp = true
	} else if podApp != d.Name {
		values.PodOmitApp = true
		if values.ExtraLabels == nil {
			values.ExtraLabels = map[string]string{}
		}
		values.ExtraLabels["app"] = podApp
	}
	values.ExtraAnnotations = filterAnnotations(d.Annotations)
	values.ExtraPodAnnotations = filterAnnotations(d.Spec.Template.Annotations)
	// pod template metadata.name：Rancher 形态会写入（值为 workload 名），渲染对称
	values.PodTemplateName = d.Spec.Template.Name
	// selector 未设置（非法但反推只读，不能 panic）时不产出 selectorLabels
	if d.Spec.Selector != nil {
		values.SelectorLabels = selectorExtraLabels(d.Spec.Selector.MatchLabels)
		if selApp, hasApp := d.Spec.Selector.MatchLabels["app"]; !hasApp {
			values.SelectorOmitApp = true
		} else if selApp != d.Name {
			values.SelectorOmitApp = true
			if values.SelectorLabels == nil {
				values.SelectorLabels = map[string]string{}
			}
			values.SelectorLabels["app"] = selApp
		}
		if len(d.Spec.Selector.MatchExpressions) > 0 {
			values.SelectorMatchExpressions = d.Spec.Selector.MatchExpressions
		}
	}
	values.ExtraSpec = collectExtraSpec(podSpec)
	return values, nil
}

// selectorExtraLabels 提取 selector.matchLabels 中除 app 外的标签。
// 不套用 IsUserLabel：app.kubernetes.io/name 等系统键同样不可变，需原样渲染。
func selectorExtraLabels(matchLabels map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range matchLabels {
		if k == "app" {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
