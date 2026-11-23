package takeover

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/yaml"
)

// seedDir 4 套通用模板在本仓库的落盘位置（模板仓 templates/ 的 seed 源）
func seedDir(name string) string {
	return filepath.Join("..", "..", "..", "templates-seed", name)
}

var seedTemplates = []string{"java-springboot", "go-generic", "node-generic", "generic"}

// renderSeed 用 Helm 引擎渲染 templates-seed 下指定模板
func renderSeed(t *testing.T, templateName string, values map[string]any, releaseName, namespace string) map[string]string {
	t.Helper()
	files, err := RenderChart(seedDir(templateName), values, releaseName, namespace)
	if err != nil {
		t.Fatalf("渲染模板 %s 失败: %v", templateName, err)
	}
	return files
}

// TestTemplateSeedComplete 4 套模板文件结构齐备且 Chart.yaml 名称正确
func TestTemplateSeedComplete(t *testing.T) {
	for _, name := range seedTemplates {
		dir := seedDir(name)
		for _, f := range []string{"Chart.yaml", "values.yaml",
			"templates/_helpers.tpl", "templates/deployment.yaml", "templates/service.yaml", "templates/ingress.yaml"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
				t.Errorf("模板 %s 缺少 %s", name, f)
			}
		}
		buf, err := os.ReadFile(filepath.Join(dir, "Chart.yaml"))
		if err != nil {
			t.Errorf("读取 %s Chart.yaml 失败: %v", name, err)
			continue
		}
		if !strings.Contains(string(buf), "name: "+name) {
			t.Errorf("模板 %s Chart.yaml name 不匹配:\n%s", name, buf)
		}
	}
}

// TestTemplateDefaultValuesRenderable 空 values 渲染出结构合法的 Deployment
// （containers 非空、selector 与 pod 标签一致；service/ingress 默认关闭）
func TestTemplateDefaultValuesRenderable(t *testing.T) {
	for _, name := range seedTemplates {
		files := renderSeed(t, name, map[string]any{}, "demo-app", "demo-ns")
		dep, err := ExtractRenderedDeployment(files, "demo-app")
		if err != nil {
			t.Fatalf("模板 %s 默认 values 应渲染出 Deployment demo-app: %v", name, err)
		}
		spec, _ := dep["spec"].(map[string]any)
		if spec == nil {
			t.Fatalf("模板 %s 渲染产物缺少 spec", name)
		}
		if replicas, _ := spec["replicas"].(float64); replicas != 1 {
			t.Errorf("模板 %s 默认 replicas 应为 1: %v", name, spec["replicas"])
		}
		tmpl, _ := spec["template"].(map[string]any)
		podSpec, _ := tmpl["spec"].(map[string]any)
		containers, _ := podSpec["containers"].([]any)
		if len(containers) == 0 {
			t.Fatalf("模板 %s 默认渲染 containers 不应为空", name)
		}
		first := anyMap(containers[0])
		if first == nil || first["image"] == "" {
			t.Errorf("模板 %s 默认容器缺少 image", name)
		}
		sel, _ := spec["selector"].(map[string]any)
		match, _ := sel["matchLabels"].(map[string]any)
		if match["app"] != "demo-app" {
			t.Errorf("模板 %s selector.matchLabels.app 应为 demo-app: %v", name, match)
		}
		for _, content := range files {
			if strings.Contains(content, "kind: Service") || strings.Contains(content, "kind: Ingress") {
				t.Errorf("模板 %s 默认不应渲染 Service/Ingress", name)
			}
		}
	}
}

// TestTemplateOfficeBpmConsistency 反推 office-bpm 真实形态的 Deployment 后，
// 用 java-springboot 模板渲染应与现有 Deployment 完全一致（none 差异）。
// 场景覆盖曾导致 major 拒绝接管的 5 类差异：元数据检索标签、strategy、
// initContainer 的 imagePullPolicy/securityContext。
func TestTemplateOfficeBpmConsistency(t *testing.T) {
	d := newDeployment("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm:RC_260916_01-23", func(dep *appsv1.Deployment) {
		dep.Annotations = map[string]string{
			"deployment.kubernetes.io/revision": "3",
			"team":                              "office",
		}
		dep.Labels = map[string]string{"app": "office-bpm", "business": "038", "team": "038009002"}
		dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "office-bpm"}}
		dep.Spec.Strategy = appsv1.DeploymentStrategy{
			Type: appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{
				MaxSurge:       intstrPtr(intstr.FromString("100%")),
				MaxUnavailable: intstrPtr(intstr.FromInt32(0)),
			},
		}
		dep.Spec.Template.Labels = map[string]string{
			"app":                    "office-bpm",
			"app.kubernetes.io/name": "office-bpm",
			"team":                   "office",
			"business":               "038",
			"pod-template-hash":      "abc123",
		}
		podSpec := &dep.Spec.Template.Spec
		// 模拟 API-server 读回形态：补全非零默认值（normalizeManifest 不剔除的字段）
		podSpec.HostNetwork = true
		podSpec.DNSPolicy = corev1.DNSClusterFirstWithHostNet
		podSpec.PriorityClassName = "high-priority"
		podSpec.SecurityContext = &corev1.PodSecurityContext{RunAsUser: int64Ptr(1000)}
		podSpec.HostAliases = []corev1.HostAlias{{IP: "10.0.0.1", Hostnames: []string{"db.internal"}}}
		podSpec.TerminationGracePeriodSeconds = int64Ptr(31)
		podSpec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "harbor-cred"}}
		podSpec.Tolerations = []corev1.Toleration{{Key: "node-role", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
		podSpec.NodeSelector = map[string]string{"pool": "general"}
		podSpec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{
					{Key: "pool", Operator: corev1.NodeSelectorOpIn, Values: []string{"general"}},
				}}},
			},
		}}
		podSpec.Volumes = []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "office-bpm"}},
		}}}
		podSpec.InitContainers = []corev1.Container{{
			Name:            "init-db",
			Image:           "busybox:1.36",
			ImagePullPolicy: corev1.PullAlways,
			SecurityContext: &corev1.SecurityContext{Privileged: boolPtr(true)},
			Command:         []string{"sh", "-c", "until nc -z db 5432"},
		}}
		main := &podSpec.Containers[0]
		main.ImagePullPolicy = corev1.PullIfNotPresent
		main.Ports = []corev1.ContainerPort{{Name: "tcp-8080", ContainerPort: 8080, Protocol: corev1.ProtocolTCP}}
		main.Env = []corev1.EnvVar{
			{Name: "SPRING_PROFILES", Value: "prod"},
			{Name: "JAVA_OPTS", Value: "-Xms512m -Xmx1g"},
		}
		main.Resources = corev1.ResourceRequirements{
			Requests: corev1.ResourceList{"cpu": resource.MustParse("100m"), "memory": resource.MustParse("256Mi")},
		}
		main.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt32(8080)}}}
		main.LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/live", Port: intstr.FromInt32(8080)}}}
		main.VolumeMounts = []corev1.VolumeMount{{Name: "config", MountPath: "/etc/app"}}
		main.Lifecycle = &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"sh", "-c", "sleep 5"}}}}
		dep.Spec.Replicas = int32Ptr(2)
	})

	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推失败: %v", err)
	}
	valuesMap, err := ValuesToMap(values)
	if err != nil {
		t.Fatalf("values 转 map 失败: %v", err)
	}
	result, err := ValidateFromFiles(seedDir("java-springboot"), valuesMap, d)
	if err != nil {
		t.Fatalf("渲染验证失败: %v", err)
	}
	if !result.Consistent {
		t.Fatalf("渲染应与现有 Deployment 一致，severity=%s\ndiff:\n%s", result.Severity, result.Diff)
	}
}

// TestTemplateSelectorLabelsConsistency 现网 Rancher 形态（selector 含不可变附加
// 标签，如 version: secondary）：反推 + 渲染必须与 live 完全一致。selector 是
// immutable 字段，缺标签会导致接管后首次 sync 被 API server 拒绝。
func TestTemplateSelectorLabelsConsistency(t *testing.T) {
	const name = "bitex-api-verify-local-kr"
	d := newDeployment(name, "kr-local", "harbor.example.com/uat/"+name+":release_20261119-2", func(dep *appsv1.Deployment) {
		// API-server 读回形态：Deployment 元数据 app 标签与容器 imagePullPolicy 已补全
		dep.Labels = map[string]string{"app": name}
		dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{
			"app":     name,
			"version": "secondary",
		}}
		dep.Spec.Template.Labels = map[string]string{
			"app":               name,
			"version":           "secondary",
			"pod-template-hash": "abc123",
		}
		dep.Spec.Template.Spec.Containers[0].ImagePullPolicy = corev1.PullIfNotPresent
	})

	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推失败: %v", err)
	}
	if values.SelectorLabels["version"] != "secondary" {
		t.Fatalf("selectorLabels 反推错误: %v", values.SelectorLabels)
	}
	valuesMap, err := ValuesToMap(values)
	if err != nil {
		t.Fatalf("values 转 map 失败: %v", err)
	}
	result, err := ValidateFromFiles(seedDir("java-springboot"), valuesMap, d)
	if err != nil {
		t.Fatalf("渲染验证失败: %v", err)
	}
	if !result.Consistent {
		t.Fatalf("渲染应与现有 Deployment 一致，severity=%s\ndiff:\n%s", result.Severity, result.Diff)
	}
	// 渲染产物 selector 双标签核对
	rendered, err := ExtractRenderedDeployment(renderSeed(t, "java-springboot", valuesMap, name, "kr-local"), name)
	if err != nil {
		t.Fatalf("提取渲染产物失败: %v", err)
	}
	match, _ := rendered["spec"].(map[string]any)["selector"].(map[string]any)["matchLabels"].(map[string]any)
	if match["app"] != name || match["version"] != "secondary" {
		t.Fatalf("渲染 selector.matchLabels 应含 app 与 version: %v", match)
	}
}

// TestTemplateExtraSpecEscape 逃生舱字段原样并回渲染
func TestTemplateExtraSpecEscape(t *testing.T) {
	values := map[string]any{
		"app":      map[string]any{"name": "spec-app"},
		"image":    map[string]any{"repository": "repo/app", "tag": "1.0", "pullPolicy": "IfNotPresent"},
		"replicas": 1,
		"containers": []any{
			map[string]any{"name": "app", "image": "repo/app:1.0"},
		},
		"extraSpec": map[string]any{
			"hostNetwork":       true,
			"priorityClassName": "high-priority",
			"dnsPolicy":         "ClusterFirstWithHostNet",
		},
	}
	files := renderSeed(t, "generic", values, "spec-app", "ns")
	dep, err := ExtractRenderedDeployment(files, "spec-app")
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	out, err := yaml.Marshal(dep)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	for _, want := range []string{"hostNetwork: true", "priorityClassName: high-priority", "dnsPolicy: ClusterFirstWithHostNet"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("extraSpec 字段 %q 未生效:\n%s", want, out)
		}
	}
}

// TestTemplateDigestImage digest 镜像（tag 为空）渲染时不追加 :tag
func TestTemplateDigestImage(t *testing.T) {
	values := map[string]any{
		"app":      map[string]any{"name": "digest-app"},
		"image":    map[string]any{"repository": "repo/app@sha256:abc123", "tag": "", "pullPolicy": "IfNotPresent"},
		"replicas": 1,
		"containers": []any{
			map[string]any{"name": "app"},
		},
	}
	files := renderSeed(t, "go-generic", values, "digest-app", "ns")
	dep, err := ExtractRenderedDeployment(files, "digest-app")
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	tmpl := dep["spec"].(map[string]any)["template"].(map[string]any)
	podSpec := tmpl["spec"].(map[string]any)
	containers := podSpec["containers"].([]any)
	first := containers[0].(map[string]any)
	if first["image"] != "repo/app@sha256:abc123" {
		t.Errorf("digest 镜像应原样渲染，得到 %v", first["image"])
	}
}

// TestTemplateMultiContainerImage 多容器各用各的 image（容器自带优先于顶层拼装）
func TestTemplateMultiContainerImage(t *testing.T) {
	values := map[string]any{
		"app":      map[string]any{"name": "multi"},
		"image":    map[string]any{"repository": "repo/main", "tag": "1", "pullPolicy": "IfNotPresent"},
		"replicas": 1,
		"containers": []any{
			map[string]any{"name": "main", "image": "repo/main:1"},
			map[string]any{"name": "sidecar", "image": "repo/sidecar:2"},
			map[string]any{"name": "fallback"},
		},
	}
	files := renderSeed(t, "node-generic", values, "multi", "ns")
	dep, err := ExtractRenderedDeployment(files, "multi")
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	podSpec := dep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	containers := podSpec["containers"].([]any)
	want := []string{"repo/main:1", "repo/sidecar:2", "repo/main:1"}
	for i, w := range want {
		got := containers[i].(map[string]any)["image"]
		if got != w {
			t.Errorf("containers[%d].image = %v, want %v", i, got, w)
		}
	}
}

// TestTemplateRenderDeterministic 同 values 渲染两次产物一致
func TestTemplateRenderDeterministic(t *testing.T) {
	d := newDeployment("demo", "ns", "repo/demo:1", nil)
	values, err := ReverseDeployment(d)
	if err != nil {
		t.Fatalf("反推失败: %v", err)
	}
	valuesMap, err := ValuesToMap(values)
	if err != nil {
		t.Fatalf("values 转 map 失败: %v", err)
	}
	out1 := renderSeed(t, "generic", valuesMap, "demo", "ns")
	out2 := renderSeed(t, "generic", valuesMap, "demo", "ns")
	if len(out1) != len(out2) {
		t.Fatalf("两次渲染文件数不一致: %d vs %d", len(out1), len(out2))
	}
	for k, v1 := range out1 {
		v2, ok := out2[k]
		if !ok {
			t.Fatalf("第二次渲染缺少文件 %s", k)
		}
		if v1 != v2 {
			t.Errorf("文件 %s 两次渲染不一致:\n--- 第一次 ---\n%s\n--- 第二次 ---\n%s", k, v1, v2)
		}
	}
}

// TestTemplateServiceEnabled 开启 service.enabled 后渲染出 Service
func TestTemplateServiceEnabled(t *testing.T) {
	values := map[string]any{
		"app":      map[string]any{"name": "svc-app"},
		"image":    map[string]any{"repository": "repo/app", "tag": "1", "pullPolicy": "IfNotPresent"},
		"replicas": 1,
		"containers": []any{
			map[string]any{"name": "app", "image": "repo/app:1"},
		},
		"service": map[string]any{
			"enabled": true,
			"type":    "ClusterIP",
			"ports": []any{
				map[string]any{"name": "http", "port": 80, "targetPort": 8080, "protocol": "TCP"},
			},
		},
	}
	files := renderSeed(t, "generic", values, "svc-app", "ns")
	found := false
	for _, content := range files {
		if strings.Contains(content, "kind: Service") {
			found = true
			if !strings.Contains(content, "name: svc-app") {
				t.Errorf("Service 名称应为 svc-app:\n%s", content)
			}
		}
	}
	if !found {
		t.Fatalf("service.enabled=true 应渲染出 Service")
	}
}

// anyMap any → map[string]any（测试辅助，非 map 返回 nil）
func anyMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
