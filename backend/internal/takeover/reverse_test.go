package takeover

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/yaml"
)

// marshalValues 反序列化校验辅助：生成的 YAML 必须可解析
func mustMarshalValues(t *testing.T, v *ReversedValues) string {
	t.Helper()
	buf, err := yaml.Marshal(v)
	if err != nil {
		t.Fatalf("values 序列化失败: %v", err)
	}
	return string(buf)
}

func TestParseImage(t *testing.T) {
	cases := []struct {
		in      string
		repo    string
		tag     string
		digest  bool
		wantErr bool
	}{
		{"harbor.example.com:8443/dist/office-bpm:RC_260916_01-23", "harbor.example.com:8443/dist/office-bpm", "RC_260916_01-23", false, false},
		{"nginx", "nginx", "latest", false, false},
		{"library/nginx:1.25", "library/nginx", "1.25", false, false},
		{"repo/app@sha256:abc123", "repo/app@sha256:abc123", "", true, false},
		{"localhost:5000/a:1", "localhost:5000/a", "1", false, false},
		{"repo/app@", "", "", false, true},
		{"", "", "", false, true},
	}
	for _, tc := range cases {
		ref, err := ParseImage(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseImage(%q) 应报错", tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseImage(%q) 报错: %v", tc.in, err)
			continue
		}
		if ref.Repository != tc.repo || ref.Tag != tc.tag || ref.HasDigest != tc.digest {
			t.Errorf("ParseImage(%q) = %+v, want repo=%q tag=%q digest=%v", tc.in, ref, tc.repo, tc.tag, tc.digest)
		}
	}
}

func TestReverseFullDeployment(t *testing.T) {
	d := newDeployment("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm:RC_1", nil)
	d.Annotations = map[string]string{
		"deployment.kubernetes.io/revision":  "3",
		"kubectl.kubernetes.io/last-applied": "xxx",
		"cattle.io/creator":                  "rancher",
		"team":                               "office",
	}
	d.Labels = map[string]string{"app": "office-bpm"}
	d.Spec.Template.Labels = map[string]string{
		"app":                          "office-bpm",
		"app.kubernetes.io/name":       "office-bpm",
		"app.kubernetes.io/instance":   "office-bpm-prod",
		"app.kubernetes.io/managed-by": "Helm",
		"team":                         "office",
		"pod-template-hash":            "abc123",
	}
	podSpec := &d.Spec.Template.Spec
	podSpec.InitContainers = []corev1.Container{{Name: "init-db", Image: "busybox:1.36", Command: []string{"sh", "-c", "until nc -z db 5432"}}}
	podSpec.Containers[0].Ports = []corev1.ContainerPort{{Name: "tcp-8080", ContainerPort: 8080}}
	podSpec.Containers[0].Env = []corev1.EnvVar{{Name: "SPRING_PROFILES", Value: "prod"}}
	podSpec.Containers[0].Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{"cpu": resource.MustParse("100m"), "memory": resource.MustParse("256Mi")},
	}
	podSpec.Containers[0].ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt32(8080)}}}
	podSpec.Containers[0].LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/live", Port: intstr.FromInt32(8080)}}}
	podSpec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "config", MountPath: "/etc/app"}}
	podSpec.Volumes = []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "office-bpm"}}}}}
	podSpec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "harbor-cred"}}
	podSpec.Tolerations = []corev1.Toleration{{Key: "node-role", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
	podSpec.NodeSelector = map[string]string{"pool": "general"}
	// 现网 Rancher 形态：selector 含 Pod 模板上的用户标签（selector 不可变）
	d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{
		"app":     "office-bpm",
		"version": "secondary",
	}}
	d.Spec.Replicas = int32Ptr(2)

	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if values.App.Name != "office-bpm" || values.App.Namespace != "kr-local" {
		t.Fatalf("app 元信息错误: %+v", values.App)
	}
	if values.Image.Repository != "harbor.example.com:8443/dist/office-bpm" || values.Image.Tag != "RC_1" {
		t.Fatalf("镜像解析错误: %+v", values.Image)
	}
	if values.Image.PullPolicy != string(corev1.PullIfNotPresent) {
		t.Fatalf("tag 非 latest 时 pullPolicy 应推导为 IfNotPresent: %s", values.Image.PullPolicy)
	}
	if values.Replicas != 2 {
		t.Fatalf("replicas 错误: %d", values.Replicas)
	}
	if len(values.Containers) != 1 || len(values.Containers[0].Env) != 1 ||
		values.Containers[0].ReadinessProbe == nil || values.Containers[0].LivenessProbe == nil ||
		len(values.Containers[0].VolumeMounts) != 1 {
		t.Fatalf("容器字段保留不完整: %+v", values.Containers)
	}
	if len(values.InitContainers) != 1 || values.InitContainers[0].Name != "init-db" {
		t.Fatalf("initContainers 反推错误: %+v", values.InitContainers)
	}
	if len(values.Volumes) != 1 || len(values.ImagePullSecrets) != 1 || len(values.Tolerations) != 1 {
		t.Fatalf("volumes/imagePullSecrets/tolerations 反推错误")
	}
	if values.NodeSelector["pool"] != "general" {
		t.Fatalf("nodeSelector 反推错误: %v", values.NodeSelector)
	}
	// 系统冲突标签（app.kubernetes.io/instance、managed-by、pod-template-hash）被过滤，
	// 非冲突的 app.kubernetes.io/name 与用户标签 team 保留
	if values.ExtraLabels["team"] != "office" || values.ExtraLabels["app.kubernetes.io/name"] != "office-bpm" || len(values.ExtraLabels) != 2 {
		t.Fatalf("extraLabels 过滤错误: %v", values.ExtraLabels)
	}
	if values.ExtraAnnotations["team"] != "office" || len(values.ExtraAnnotations) != 1 {
		t.Fatalf("extraAnnotations 过滤错误: %v", values.ExtraAnnotations)
	}
	if values.ExtraSpec != nil {
		t.Fatalf("未设置逃生舱字段时 extraSpec 应为 nil: %v", values.ExtraSpec)
	}
	// selector 附加标签原样保留（app 键剔除）
	if values.SelectorLabels["version"] != "secondary" || len(values.SelectorLabels) != 1 {
		t.Fatalf("selectorLabels 反推错误: %v", values.SelectorLabels)
	}
	out := mustMarshalValues(t, values)
	if !strings.Contains(out, "selectorLabels:") {
		t.Fatalf("values.yaml 应包含 selectorLabels 键:\n%s", out)
	}
}

// TestReverseSelectorAppOnly selector 仅 app 标签时不输出 selectorLabels（渲染对称）
func TestReverseSelectorAppOnly(t *testing.T) {
	d := newDeployment("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm:RC_1", nil)
	d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "office-bpm"}}

	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if values.SelectorLabels != nil {
		t.Fatalf("selector 仅含 app 时 selectorLabels 应为 nil: %v", values.SelectorLabels)
	}
	if strings.Contains(mustMarshalValues(t, values), "selectorLabels") {
		t.Fatalf("selector 仅含 app 时 values.yaml 不应输出 selectorLabels 键")
	}
}

func TestReverseStrategyAndContainerFields(t *testing.T) {
	d := newDeployment("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm:RC_1", nil)
	// Deployment 元数据上的用户检索标签（真实场景：business/team）
	d.Labels = map[string]string{"app": "office-bpm", "business": "038", "team": "038009002"}
	d.Spec.Strategy = appsv1.DeploymentStrategy{
		Type: appsv1.RollingUpdateDeploymentStrategyType,
		RollingUpdate: &appsv1.RollingUpdateDeployment{
			MaxSurge:       intstrPtr(intstr.FromString("100%")),
			MaxUnavailable: intstrPtr(intstr.FromInt32(0)),
		},
	}
	podSpec := &d.Spec.Template.Spec
	podSpec.InitContainers = []corev1.Container{{
		Name:            "init-db",
		Image:           "busybox:1.36",
		ImagePullPolicy: corev1.PullAlways,
		SecurityContext: &corev1.SecurityContext{Privileged: boolPtr(true)},
		Command:         []string{"sh", "-c", "until nc -z db 5432"},
	}}
	d.Spec.Template.Spec.Containers[0].ImagePullPolicy = corev1.PullIfNotPresent
	d.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "JAVA_OPTS", Value: "-Xmx1g"}}

	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	// strategy 完整提取（maxSurge 百分比 / maxUnavailable 数值）
	if values.Strategy == nil || values.Strategy.RollingUpdate == nil ||
		values.Strategy.RollingUpdate.MaxSurge.String() != "100%" ||
		values.Strategy.RollingUpdate.MaxUnavailable.IntValue() != 0 {
		t.Fatalf("strategy 反推错误: %+v", values.Strategy)
	}
	// Deployment 元数据用户标签独立保留
	if values.ExtraMetaLabels["business"] != "038" || values.ExtraMetaLabels["team"] != "038009002" {
		t.Fatalf("extraMetaLabels 应含 business/team: %v", values.ExtraMetaLabels)
	}
	// initContainer：显式 pullPolicy 与 securityContext 原样保留
	ic := values.InitContainers[0]
	if ic.ImagePullPolicy != string(corev1.PullAlways) {
		t.Fatalf("initContainer 显式 Always 应保留: %q", ic.ImagePullPolicy)
	}
	if ic.SecurityContext == nil || ic.SecurityContext.Privileged == nil || !*ic.SecurityContext.Privileged {
		t.Fatalf("initContainer securityContext 应保留: %+v", ic.SecurityContext)
	}
	// 主容器显式 IfNotPresent 保留
	if got := values.Containers[0].ImagePullPolicy; got != string(corev1.PullIfNotPresent) {
		t.Fatalf("主容器显式 IfNotPresent 应保留: %q", got)
	}
	out := mustMarshalValues(t, values)
	for _, want := range []string{"strategy:", "maxSurge: 100%", "maxUnavailable: 0", "securityContext:", "privileged: true"} {
		if !strings.Contains(out, want) {
			t.Errorf("values 序列化缺少 %q:\n%s", want, out)
		}
	}
}

// TestReverseContainerPullPolicyDerived 未显式设置时按容器自身镜像推导（非 latest → IfNotPresent）
func TestReverseContainerPullPolicyDerived(t *testing.T) {
	d := newDeployment("app", "ns", "repo/main:1", nil)
	d.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "init", Image: "busybox:1.36"}}
	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if got := values.Containers[0].ImagePullPolicy; got != string(corev1.PullIfNotPresent) {
		t.Fatalf("非 latest 容器应推导 IfNotPresent: %q", got)
	}
	if got := values.InitContainers[0].ImagePullPolicy; got != string(corev1.PullIfNotPresent) {
		t.Fatalf("initContainer 非 latest 应推导 IfNotPresent: %q", got)
	}
	// latest 镜像推导 Always
	d2 := newDeployment("app2", "ns", "repo/main", nil)
	values2, err := ReverseDeployment(d2)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if got := values2.Containers[0].ImagePullPolicy; got != string(corev1.PullAlways) {
		t.Fatalf("latest 容器应推导 Always: %q", got)
	}
}

func TestReverseMinimal(t *testing.T) {
	d := newDeployment("simple", "ns", "repo/simple", nil)
	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if values.Replicas != 1 {
		t.Fatalf("nil replicas 应默认 1: %d", values.Replicas)
	}
	if values.Image.Tag != "latest" {
		t.Fatalf("无 tag 镜像 tag 应为 latest: %q", values.Image.Tag)
	}
	if values.Image.PullPolicy != string(corev1.PullAlways) {
		t.Fatalf("latest 镜像 pullPolicy 应推导为 Always: %s", values.Image.PullPolicy)
	}
	if len(values.Containers) != 1 {
		t.Fatalf("应有 1 个容器: %d", len(values.Containers))
	}
}

func TestReverseDigestImage(t *testing.T) {
	d := newDeployment("digest-app", "ns", "repo/app@sha256:abc123", nil)
	d.Spec.Template.Spec.Containers[0].ImagePullPolicy = ""
	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if values.Image.Repository != "repo/app@sha256:abc123" {
		t.Fatalf("digest 镜像 repository 应保留完整引用: %q", values.Image.Repository)
	}
	if values.Image.Tag != "" {
		t.Fatalf("digest 镜像 tag 应为空: %q", values.Image.Tag)
	}
}

func TestReverseMultiContainer(t *testing.T) {
	d := newDeployment("multi", "ns", "repo/main:1", nil)
	d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers,
		corev1.Container{Name: "sidecar", Image: "repo/sidecar:2"})
	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if len(values.Containers) != 2 || values.Containers[1].Name != "sidecar" {
		t.Fatalf("多容器应全部保留: %+v", values.Containers)
	}
	// image 字段取第一个容器
	if values.Image.Repository != "repo/main" {
		t.Fatalf("顶层 image 应取第一个容器: %+v", values.Image)
	}
}

func TestReverseExtraSpec(t *testing.T) {
	d := newDeployment("special", "ns", "repo/app:1", func(dep *appsv1.Deployment) {
		spec := &dep.Spec.Template.Spec
		spec.HostNetwork = true
		spec.DNSPolicy = corev1.DNSClusterFirstWithHostNet
		spec.PriorityClassName = "high-priority"
		spec.SecurityContext = &corev1.PodSecurityContext{RunAsUser: int64Ptr(1000)}
		spec.HostAliases = []corev1.HostAlias{{IP: "10.0.0.1", Hostnames: []string{"db.internal"}}}
	})
	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if values.ExtraSpec == nil {
		t.Fatalf("逃生舱字段应进 extraSpec")
	}
	for _, key := range []string{"hostNetwork", "dnsPolicy", "priorityClassName", "securityContext", "hostAliases"} {
		if _, ok := values.ExtraSpec[key]; !ok {
			t.Errorf("extraSpec 缺少 %s: %v", key, values.ExtraSpec)
		}
	}
	// 零值字段不应进入
	if _, ok := values.ExtraSpec["hostIPC"]; ok {
		t.Errorf("零值 hostIPC 不应进入 extraSpec")
	}
	out := mustMarshalValues(t, values)
	if !strings.Contains(out, "hostNetwork: true") {
		t.Errorf("extraSpec 应可序列化: %s", out)
	}
}

func TestReverseIdempotent(t *testing.T) {
	d := newDeployment("idem", "ns", "repo/app:1", func(dep *appsv1.Deployment) {
		dep.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "A", Value: "1"}}
	})
	v1, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	v2, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if mustMarshalValues(t, v1) != mustMarshalValues(t, v2) {
		t.Fatalf("同一 Deployment 两次反推结果应一致")
	}
}

func TestReverseNoContainers(t *testing.T) {
	d := newDeployment("empty", "ns", "repo/app:1", func(dep *appsv1.Deployment) {
		dep.Spec.Template.Spec.Containers = nil
	})
	if _, err := ReverseDeployment(d); err == nil {
		t.Fatalf("无容器 Deployment 应报错")
	}
}

func TestGenerateFiles(t *testing.T) {
	d := &DiscoveredDeployment{
		Info: ScannedDeployment{
			Name:            "office-bpm",
			Namespace:       "kr-local",
			Image:           "repo/office-bpm:RC_1",
			MatchedTemplate: "java-springboot",
			Confidence:      0.9,
		},
		Deployment: newDeployment("office-bpm", "kr-local", "repo/office-bpm:RC_1", nil),
	}
	files, err := GenerateFiles(d, "dev", "zhangsan", time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("生成文件应成功: %v", err)
	}
	if files.ChartPath != "apps/dev/office-bpm/Chart.yaml" ||
		files.ValuesPath != "apps/dev/office-bpm/values.yaml" ||
		files.MetaPath != "apps/dev/office-bpm/meta.yaml" {
		t.Fatalf("文件路径错误: %+v", files)
	}
	for _, want := range []string{
		"name: office-bpm",
		"java-springboot",
		`file://../../../templates/java-springboot`,
		`version: "1.x.x"`,
	} {
		if !strings.Contains(files.ChartYAML, want) {
			t.Errorf("Chart.yaml 缺少 %q:\n%s", want, files.ChartYAML)
		}
	}
	for _, want := range []string{"app:", "namespace: kr-local", "replicas: 1"} {
		if !strings.Contains(files.ValuesYAML, want) {
			t.Errorf("values.yaml 缺少 %q:\n%s", want, files.ValuesYAML)
		}
	}
	for _, want := range []string{
		"createdBy: zhangsan",
		`createdAt: "2026-09-22T10:00:00Z"`,
		"template: java-springboot",
		"sourceDeployment: office-bpm",
		"sourceNamespace: kr-local",
	} {
		if !strings.Contains(files.MetaYAML, want) {
			t.Errorf("meta.yaml 缺少 %q:\n%s", want, files.MetaYAML)
		}
	}
}

func int64Ptr(i int64) *int64                            { return &i }
func boolPtr(b bool) *bool                               { return &b }
func intstrPtr(v intstr.IntOrString) *intstr.IntOrString { return &v }

// TestReverseRancherForm Rancher/MarketUI 发布形态回归（接管渲染差异汇总的模式
// A/B/C/D 真实形态）：selector 无 app 键、pod 模板带 name 与 webhook 注入注解、
// 滚动发布参数非默认值、affinity 为空对象
func TestReverseRancherForm(t *testing.T) {
	d := newDeployment("bitv-otc-gateway", "kr-local", "harbor.example.com/uat/bitv-otc-gateway:v1", nil)
	d.Spec.Template.ObjectMeta = metav1.ObjectMeta{
		Name:   "bitv-otc-gateway",
		Labels: map[string]string{"app": "bitv-otc-gateway"},
		Annotations: map[string]string{
			"yangtse.io/network":                           "bitv-otc-gateway",
			"instrumentation.opentelemetry.io/inject-java": "java-instrumentation",
		},
	}
	d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{
		"workload.user.cattle.io/workloadselector": "apps.deployment-kr-local-bitv-otc-gateway",
	}}
	d.Spec.MinReadySeconds = 10
	d.Spec.ProgressDeadlineSeconds = int32Ptr(1200)
	d.Spec.Template.Spec.Affinity = &corev1.Affinity{}

	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if !values.SelectorOmitApp {
		t.Fatal("现网 selector 不含 app 键时应置位 selectorOmitApp")
	}
	if values.SelectorLabels["workload.user.cattle.io/workloadselector"] != "apps.deployment-kr-local-bitv-otc-gateway" {
		t.Fatalf("selector 非 app 标签应原样采集: %v", values.SelectorLabels)
	}
	if values.PodTemplateName != "bitv-otc-gateway" {
		t.Fatalf("pod template name 应采集: %q", values.PodTemplateName)
	}
	if values.ExtraPodAnnotations["yangtse.io/network"] != "bitv-otc-gateway" ||
		values.ExtraPodAnnotations["instrumentation.opentelemetry.io/inject-java"] != "java-instrumentation" {
		t.Fatalf("pod 模板注解应采集: %v", values.ExtraPodAnnotations)
	}
	if values.MinReadySeconds == nil || *values.MinReadySeconds != 10 {
		t.Fatalf("minReadySeconds 应采集: %v", values.MinReadySeconds)
	}
	if values.ProgressDeadlineSeconds == nil || *values.ProgressDeadlineSeconds != 1200 {
		t.Fatalf("progressDeadlineSeconds 应采集: %v", values.ProgressDeadlineSeconds)
	}
	if values.Affinity != nil {
		t.Fatalf("零值 affinity 不应产出: %+v", values.Affinity)
	}
}

// TestReverseRollingParamsDefaults 未设置时不应产出滚动参数键（模板按 hasKey 条件渲染）
func TestReverseRollingParamsDefaults(t *testing.T) {
	d := newDeployment("app-a", "dev", "harbor.example.com/dist/app-a:v1", nil)
	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推应成功: %v", err)
	}
	if values.MinReadySeconds != nil || values.ProgressDeadlineSeconds != nil {
		t.Fatalf("minReadySeconds/progressDeadlineSeconds 未设置时不应产出: %v/%v",
			values.MinReadySeconds, values.ProgressDeadlineSeconds)
	}
	if values.SelectorOmitApp {
		t.Fatal("selector 未设置时不应置位 selectorOmitApp")
	}
}
