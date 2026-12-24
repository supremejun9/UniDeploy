package takeover

import (
	"os"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func intstrFromInt(i int32) intstr.IntOrString { return intstr.FromInt32(i) }

// buildExisting 构造与测试模板渲染结果对齐的现有 Deployment
func buildExisting(t *testing.T, mutate func(d *appsv1.Deployment, spec map[string]any)) (*appsv1.Deployment, map[string]any) {
	t.Helper()
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "office-bpm",
			Namespace:   "kr-local",
			Annotations: map[string]string{},
			Labels:      map[string]string{"app": "office-bpm"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: int32Ptr(2),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "office-bpm"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "office-bpm"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "office-bpm",
						Image: "harbor.example.com/dist/office-bpm:RC_1",
						Ports: []corev1.ContainerPort{{Name: "tcp-8080", ContainerPort: 8080}},
						Env: []corev1.EnvVar{
							{Name: "LOG_LEVEL", Value: "info"},
							{Name: "TZ", Value: "Asia/Shanghai"},
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								"cpu":    resource.MustParse("100m"),
								"memory": resource.MustParse("256Mi"),
							},
						},
					}},
				},
			},
		},
	}
	values := map[string]any{
		"app": map[string]any{"name": "office-bpm", "namespace": "kr-local"},
		"image": map[string]any{
			"repository": "harbor.example.com/dist/office-bpm",
			"tag":        "RC_1",
		},
		"replicas": float64(2),
		"containers": []any{map[string]any{
			"name":  "office-bpm",
			"ports": []any{map[string]any{"name": "tcp-8080", "containerPort": float64(8080)}},
			"env": []any{
				map[string]any{"name": "LOG_LEVEL", "value": "info"},
				map[string]any{"name": "TZ", "value": "Asia/Shanghai"},
			},
			"resources": map[string]any{
				"requests": map[string]any{"cpu": "100m", "memory": "256Mi"},
			},
		}},
	}
	if mutate != nil {
		mutate(d, values)
	}
	existingMap, err := DeploymentToMap(d)
	if err != nil {
		t.Fatalf("DeploymentToMap 失败: %v", err)
	}
	return d, withRenderedMap(t, values, existingMap, d)
}

// withRenderedMap 渲染 values 得到 rendered manifest，返回渲染结果（供直接对比测试）
func withRenderedMap(t *testing.T, values map[string]any, existingMap map[string]any, d *appsv1.Deployment) map[string]any {
	t.Helper()
	files, err := RenderChart(chartDirForTest(t), values, d.Name, d.Namespace)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	rendered, err := ExtractRenderedDeployment(files, d.Name)
	if err != nil {
		t.Fatalf("提取渲染 Deployment 失败: %v", err)
	}
	return rendered
}

func chartDirForTest(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// 测试 chart：testdata/test-springboot
	return dir + "/testdata/test-springboot"
}

func testdataBaseDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return dir + "/testdata"
}

func validateWith(t *testing.T, d *appsv1.Deployment, values map[string]any) *ValidationResult {
	t.Helper()
	files, err := RenderChart(chartDirForTest(t), values, d.Name, d.Namespace)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	rendered, err := ExtractRenderedDeployment(files, d.Name)
	if err != nil {
		t.Fatalf("提取渲染 Deployment 失败: %v", err)
	}
	existingMap, err := DeploymentToMap(d)
	if err != nil {
		t.Fatalf("DeploymentToMap 失败: %v", err)
	}
	return ValidateRendering(existingMap, rendered)
}

// baseValues 与 buildExisting 一致的 values
func baseValues() map[string]any {
	return map[string]any{
		"app": map[string]any{"name": "office-bpm", "namespace": "kr-local"},
		"image": map[string]any{
			"repository": "harbor.example.com/dist/office-bpm",
			"tag":        "RC_1",
		},
		"replicas": float64(2),
		"containers": []any{map[string]any{
			"name":  "office-bpm",
			"ports": []any{map[string]any{"name": "tcp-8080", "containerPort": float64(8080)}},
			"env": []any{
				map[string]any{"name": "LOG_LEVEL", "value": "info"},
				map[string]any{"name": "TZ", "value": "Asia/Shanghai"},
			},
			"resources": map[string]any{
				"requests": map[string]any{"cpu": "100m", "memory": "256Mi"},
			},
		}},
	}
}

func buildBase(t *testing.T) *appsv1.Deployment {
	t.Helper()
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "office-bpm",
			Namespace:   "kr-local",
			Annotations: map[string]string{},
			Labels:      map[string]string{"app": "office-bpm"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: int32Ptr(2),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "office-bpm"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "office-bpm"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "office-bpm",
						Image: "harbor.example.com/dist/office-bpm:RC_1",
						Ports: []corev1.ContainerPort{{Name: "tcp-8080", ContainerPort: 8080}},
						Env: []corev1.EnvVar{
							{Name: "LOG_LEVEL", Value: "info"},
							{Name: "TZ", Value: "Asia/Shanghai"},
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								"cpu":    resource.MustParse("100m"),
								"memory": resource.MustParse("256Mi"),
							},
						},
					}},
				},
			},
		},
	}
	return d
}

func TestValidateConsistent(t *testing.T) {
	d := buildBase(t)
	result := validateWith(t, d, baseValues())
	if !result.Consistent || result.Severity != SeverityNone {
		t.Fatalf("一致场景应为 none: %+v\n diff: %s", result, result.Diff)
	}
	if len(result.Details) != 0 {
		t.Fatalf("一致场景不应有差异明细: %+v", result.Details)
	}
}

func TestValidateLabelDiffIsMinor(t *testing.T) {
	d := buildBase(t)
	d.Spec.Template.Labels["team"] = "office" // 现有多了用户标签，values 未含
	values := baseValues()
	result := validateWith(t, d, values)
	if result.Severity != SeverityMinor {
		t.Fatalf("仅 label 差异应为 minor: %s\n diff: %s", result.Severity, result.Diff)
	}
	if result.Consistent {
		t.Fatalf("有差异时 consistent 应为 false")
	}
}

func TestValidateReplicasDiffIsMajor(t *testing.T) {
	d := buildBase(t)
	values := baseValues()
	values["replicas"] = float64(3) // 渲染 3 副本 vs 现有 2
	result := validateWith(t, d, values)
	if result.Severity != SeverityMajor || result.Consistent {
		t.Fatalf("副本数差异应为 major: %+v", result)
	}
	if len(result.Details) == 0 || result.Details[0].Path != "spec.replicas" {
		t.Fatalf("差异明细应包含 spec.replicas: %+v", result.Details)
	}
}

func TestValidateImageDiffIsMajor(t *testing.T) {
	d := buildBase(t)
	values := baseValues()
	values["image"] = map[string]any{
		"repository": "harbor.example.com/dist/office-bpm",
		"tag":        "RC_2",
	}
	result := validateWith(t, d, values)
	if result.Severity != SeverityMajor || result.Consistent {
		t.Fatalf("镜像差异应为 major: %+v", result)
	}
}

func TestValidateEnvDiffIsMajor(t *testing.T) {
	d := buildBase(t)
	values := baseValues()
	values["containers"] = []any{map[string]any{
		"name":  "office-bpm",
		"ports": []any{map[string]any{"name": "tcp-8080", "containerPort": float64(8080)}},
		"env": []any{
			map[string]any{"name": "LOG_LEVEL", "value": "debug"}, // 值不同
			map[string]any{"name": "TZ", "value": "Asia/Shanghai"},
		},
		"resources": map[string]any{
			"requests": map[string]any{"cpu": "100m", "memory": "256Mi"},
		},
	}}
	result := validateWith(t, d, values)
	if result.Severity != SeverityMajor || result.Consistent {
		t.Fatalf("env 差异应为 major: %+v", result)
	}
}

func TestValidateSystemFieldsIgnored(t *testing.T) {
	d := buildBase(t)
	// 现有对象带 API-server 补全的默认值字段
	d.UID = "uid-123"
	d.ResourceVersion = "999"
	d.Generation = 1
	d.CreationTimestamp = metav1.Now()
	d.Annotations["deployment.kubernetes.io/revision"] = "7"
	d.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyAlways
	d.Spec.Template.Spec.DNSPolicy = corev1.DNSClusterFirst
	d.Spec.Template.Spec.SchedulerName = "default-scheduler"
	d.Spec.Template.Spec.ServiceAccountName = "default"
	d.Spec.Template.Spec.TerminationGracePeriodSeconds = int64Ptr(30)
	d.Spec.Template.Spec.Containers[0].TerminationMessagePath = "/dev/termination-log"
	d.Spec.Template.Spec.Containers[0].TerminationMessagePolicy = corev1.TerminationMessageReadFile
	d.Spec.Template.Spec.Containers[0].ReadinessProbe = &corev1.Probe{
		ProbeHandler:     corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstrFromInt(8080)}},
		TimeoutSeconds:   1,
		PeriodSeconds:    10,
		SuccessThreshold: 1,
		FailureThreshold: 3,
	}
	values := baseValues()
	values["containers"] = []any{map[string]any{
		"name":  "office-bpm",
		"ports": []any{map[string]any{"name": "tcp-8080", "containerPort": float64(8080)}},
		"env": []any{
			map[string]any{"name": "LOG_LEVEL", "value": "info"},
			map[string]any{"name": "TZ", "value": "Asia/Shanghai"},
		},
		"resources": map[string]any{
			"requests": map[string]any{"cpu": "100m", "memory": "256Mi"},
		},
		"readinessProbe": map[string]any{
			"httpGet": map[string]any{"path": "/health", "port": float64(8080)},
		},
	}}
	result := validateWith(t, d, values)
	if result.Severity != SeverityNone || !result.Consistent {
		t.Fatalf("系统字段差异应被忽略判定为 none: %+v\n diff: %s", result, result.Diff)
	}
}

func TestRenderDeterministic(t *testing.T) {
	values := baseValues()
	files1, err := RenderChart(chartDirForTest(t), values, "office-bpm", "kr-local")
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	files2, err := RenderChart(chartDirForTest(t), values, "office-bpm", "kr-local")
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if files1["test-springboot/templates/deployment.yaml"] != files2["test-springboot/templates/deployment.yaml"] {
		t.Fatalf("同一 values 两次渲染结果应一致")
	}
}

func TestLocalChartSourceMissing(t *testing.T) {
	src := &LocalChartSource{BaseDir: testdataBaseDir(t)}
	if _, err := src.ChartDir(t.Context(), "not-exist"); err == nil {
		t.Fatalf("不存在的模板应报错")
	}
	dir, err := src.ChartDir(t.Context(), "test-springboot")
	if err != nil {
		t.Fatalf("存在的模板应返回目录: %v", err)
	}
	if dir == "" {
		t.Fatalf("目录不应为空")
	}
}

// TestValidateRenderingIgnoresPodTemplateNamespace pod template 的 namespace
// 是 API server 注入字段（live 带、渲染产物不带），不得判为差异
func TestValidateRenderingIgnoresPodTemplateNamespace(t *testing.T) {
	existing := map[string]any{
		"metadata": map[string]any{"name": "demo", "namespace": "custody"},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"namespace": "custody", "labels": map[string]any{"app": "demo"}},
				"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": "demo:v1"}}},
			},
		},
	}
	rendered := map[string]any{
		"metadata": map[string]any{"name": "demo", "namespace": "custody"},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "demo"}},
				"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": "demo:v1"}}},
			},
		},
	}
	result := ValidateRendering(existing, rendered)
	if !result.Consistent {
		t.Fatalf("namespace 注入字段不应判为差异: %v", result.Diff)
	}
}

// TestValidateRancherFormConsistent Rancher 形态回归：selector 无 app 键（由
// selectorOmitApp 控制）、pod 模板 name/注解采集渲染、滚动发布参数显式渲染，
// 全部对称后应判渲染一致
func TestValidateRancherFormConsistent(t *testing.T) {
	d := buildBase(t)
	d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{
		"workload.user.cattle.io/workloadselector": "apps.deployment-kr-local-office-bpm",
	}}
	d.Spec.Template.Name = "office-bpm"
	d.Spec.Template.Annotations = map[string]string{"yangtse.io/network": "office-bpm"}
	d.Spec.MinReadySeconds = 10
	d.Spec.ProgressDeadlineSeconds = int32Ptr(1200)

	values := baseValues()
	values["selectorLabels"] = map[string]any{
		"workload.user.cattle.io/workloadselector": "apps.deployment-kr-local-office-bpm",
	}
	values["selectorOmitApp"] = true
	values["podTemplateName"] = "office-bpm"
	values["extraPodAnnotations"] = map[string]any{"yangtse.io/network": "office-bpm"}
	values["minReadySeconds"] = float64(10)
	values["progressDeadlineSeconds"] = float64(1200)

	result := validateWith(t, d, values)
	if !result.Consistent || result.Severity != SeverityNone {
		t.Fatalf("Rancher 形态对称后应渲染一致: %+v\n diff: %s", result, result.Diff)
	}
}

// TestValidateAffinityEmptyMapNormalized affinity 空对象与未设置语义等价，不应判差异
func TestValidateAffinityEmptyMapNormalized(t *testing.T) {
	d := buildBase(t)
	d.Spec.Template.Spec.Affinity = &corev1.Affinity{}
	result := validateWith(t, d, baseValues())
	if !result.Consistent || result.Severity != SeverityNone {
		t.Fatalf("affinity 空对象应被归一化剔除: %+v\n diff: %s", result, result.Diff)
	}
}

// TestValidateRollingParamsDiffIsMajor 滚动发布参数（minReadySeconds）现网有值而
// 模板未渲染时必须以 major 拦截（接管首发布会重置发布节奏）
func TestValidateRollingParamsDiffIsMajor(t *testing.T) {
	d := buildBase(t)
	d.Spec.MinReadySeconds = 30
	result := validateWith(t, d, baseValues())
	if result.Consistent || result.Severity != SeverityMajor {
		t.Fatalf("minReadySeconds 丢失应判 major: %+v", result)
	}
}

// 等价资源量（渲染 0.1 vs live 100m）：未经 typed 规范化字面差异判 major，
// 经 NormalizeDeploymentTyped 后同一表达不再误报（接管预览/漂移回填接线依据）
func TestNormalizeDeploymentTypedQuantityEquivalent(t *testing.T) {
	_, existingMap := buildExisting(t, nil)
	values := baseValues()
	containers := values["containers"].([]any)
	requests := containers[0].(map[string]any)["resources"].(map[string]any)["requests"].(map[string]any)
	requests["cpu"] = "0.1"
	files, err := RenderChart(chartDirForTest(t), values, "office-bpm", "kr-local")
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	rendered, err := ExtractRenderedDeployment(files, "office-bpm")
	if err != nil {
		t.Fatalf("提取渲染 Deployment 失败: %v", err)
	}
	if raw := ValidateRendering(existingMap, rendered); raw.Consistent {
		t.Fatalf("未规范化前字面量差异应判不一致: %+v", raw)
	}
	normalized, err := NormalizeDeploymentTyped(rendered)
	if err != nil {
		t.Fatalf("NormalizeDeploymentTyped 失败: %v", err)
	}
	got := ValidateRendering(existingMap, normalized)
	if !got.Consistent || got.Severity != SeverityNone {
		t.Fatalf("等价资源量规范化后应完全一致: severity=%s diff=%s", got.Severity, got.Diff)
	}
}

// TestValidateSystemOnlyAnnotationsNoGhostNilDiff 仅含系统注解的一侧过滤后应删除 annotations 键，
// 不得留下 annotations: nil 导致与无 annotations 键一侧比对出假差异
func TestValidateSystemOnlyAnnotationsNoGhostNilDiff(t *testing.T) {
	existing := map[string]any{
		"metadata": map[string]any{
			"name":        "demo",
			"namespace":   "ns",
			"annotations": map[string]any{"deployment.kubernetes.io/revision": "5"},
		},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "demo"}},
				"spec": map[string]any{
					"serviceAccount":     "my-sa",
					"serviceAccountName": "my-sa",
					"containers":         []any{map[string]any{"name": "app", "image": "demo:v1"}},
				},
			},
		},
	}
	rendered := map[string]any{
		"metadata": map[string]any{"name": "demo", "namespace": "ns"},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "demo"}},
				"spec": map[string]any{
					"serviceAccountName": "my-sa",
					"containers":         []any{map[string]any{"name": "app", "image": "demo:v1"}},
				},
			},
		},
	}
	result := ValidateRendering(existing, rendered)
	if !result.Consistent || result.Severity != SeverityNone {
		t.Fatalf("系统注解与废弃 serviceAccount 镜像字段不应产生差异: severity=%s diff=%s", result.Severity, result.Diff)
	}
}
