package takeover

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func intstrFromInt(i int32) intstr.IntOrString { return intstr.FromInt32(i) }
func int64Ptr(i int64) *int64                  { return &i }

func buildBase(t *testing.T) *appsv1.Deployment {
	t.Helper()
	return &appsv1.Deployment{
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
}

func renderBrownfieldForTest(t *testing.T, d *appsv1.Deployment) *TakeoverFiles {
	t.Helper()
	disc := &DiscoveredDeployment{
		Info:       ScannedDeployment{Name: d.Name, Namespace: d.Namespace},
		Deployment: d,
	}
	files, err := GenerateFiles(disc, "dev", "tester", time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("GenerateFiles 失败: %v", err)
	}
	return files
}

func TestValidateConsistent(t *testing.T) {
	d := buildBase(t)
	files := renderBrownfieldForTest(t, d)
	result, err := ValidateKustomizeRendering(files.RenderedYAML, d.Name, d)
	if err != nil {
		t.Fatalf("ValidateKustomizeRendering 失败: %v", err)
	}
	if !result.Consistent || result.Severity != SeverityNone {
		t.Fatalf("一致场景应为 none: %+v\n diff: %s", result, result.Diff)
	}
	if len(result.Details) != 0 {
		t.Fatalf("一致场景不应有差异明细: %+v", result.Details)
	}
}

func TestValidateLabelDiffIsMinor(t *testing.T) {
	renderedDep := buildBase(t)
	files := renderBrownfieldForTest(t, renderedDep)

	liveDep := buildBase(t)
	liveDep.Spec.Template.Labels["team"] = "office"
	result, err := ValidateKustomizeRendering(files.RenderedYAML, liveDep.Name, liveDep)
	if err != nil {
		t.Fatal(err)
	}
	if result.Severity != SeverityMinor || result.Consistent {
		t.Fatalf("仅 label 差异应为 minor: %+v", result)
	}
}

func TestValidateReplicasDiffIsMajor(t *testing.T) {
	renderedDep := buildBase(t)
	renderedDep.Spec.Replicas = int32Ptr(3)
	files := renderBrownfieldForTest(t, renderedDep)

	liveDep := buildBase(t)
	result, err := ValidateKustomizeRendering(files.RenderedYAML, liveDep.Name, liveDep)
	if err != nil {
		t.Fatal(err)
	}
	if result.Severity != SeverityMajor || result.Consistent {
		t.Fatalf("副本数差异应为 major: %+v", result)
	}
	if len(result.Details) == 0 || result.Details[0].Path != "spec.replicas" {
		t.Fatalf("差异明细应包含 spec.replicas: %+v", result.Details)
	}
}

func TestValidateImageDiffIsMajor(t *testing.T) {
	renderedDep := buildBase(t)
	renderedDep.Spec.Template.Spec.Containers[0].Image = "harbor.example.com/dist/office-bpm:RC_2"
	files := renderBrownfieldForTest(t, renderedDep)

	liveDep := buildBase(t)
	result, err := ValidateKustomizeRendering(files.RenderedYAML, liveDep.Name, liveDep)
	if err != nil {
		t.Fatal(err)
	}
	if result.Severity != SeverityMajor || result.Consistent {
		t.Fatalf("镜像差异应为 major: %+v", result)
	}
}

func TestValidateEnvDiffIsMajor(t *testing.T) {
	renderedDep := buildBase(t)
	renderedDep.Spec.Template.Spec.Containers[0].Env[0].Value = "debug"
	files := renderBrownfieldForTest(t, renderedDep)

	liveDep := buildBase(t)
	result, err := ValidateKustomizeRendering(files.RenderedYAML, liveDep.Name, liveDep)
	if err != nil {
		t.Fatal(err)
	}
	if result.Severity != SeverityMajor || result.Consistent {
		t.Fatalf("env 差异应为 major: %+v", result)
	}
}

func TestValidateSystemFieldsIgnored(t *testing.T) {
	d := buildBase(t)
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
	files := renderBrownfieldForTest(t, d)
	result, err := ValidateKustomizeRendering(files.RenderedYAML, d.Name, d)
	if err != nil {
		t.Fatal(err)
	}
	if result.Severity != SeverityNone || !result.Consistent {
		t.Fatalf("系统字段差异应被忽略判定为 none: %+v\n diff: %s", result, result.Diff)
	}
}

func TestRenderDeterministic(t *testing.T) {
	d := buildBase(t)
	f1 := renderBrownfieldForTest(t, d)
	f2 := renderBrownfieldForTest(t, d)
	if f1.DeploymentYAML != f2.DeploymentYAML || f1.KustomizationYAML != f2.KustomizationYAML || f1.RenderedYAML != f2.RenderedYAML {
		t.Fatalf("同一输入两次渲染结果应完全确定一致")
	}
}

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

func TestValidateRancherFormConsistent(t *testing.T) {
	d := buildBase(t)
	d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{
		"workload.user.cattle.io/workloadselector": "apps.deployment-kr-local-office-bpm",
	}}
	d.Spec.Template.Labels = map[string]string{
		"workload.user.cattle.io/workloadselector": "apps.deployment-kr-local-office-bpm",
	}
	d.Spec.Template.Name = "office-bpm"
	d.Spec.Template.Annotations = map[string]string{"yangtse.io/network": "office-bpm"}
	d.Spec.MinReadySeconds = 10
	d.Spec.ProgressDeadlineSeconds = int32Ptr(1200)

	files := renderBrownfieldForTest(t, d)
	result, err := ValidateKustomizeRendering(files.RenderedYAML, d.Name, d)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Consistent || result.Severity != SeverityNone {
		t.Fatalf("Rancher 形态通过 Kustomize 净化渲染后应零差异一致: %+v\n diff: %s", result, result.Diff)
	}
}

func TestNormalizeDeploymentTypedQuantityEquivalent(t *testing.T) {
	d := buildBase(t)
	existingMap, err := DeploymentToMap(d)
	if err != nil {
		t.Fatal(err)
	}
	rendered := deepCopyMap(existingMap)
	spec := rendered["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	containers := spec["containers"].([]any)
	reqs := containers[0].(map[string]any)["resources"].(map[string]any)["requests"].(map[string]any)
	reqs["cpu"] = "0.1"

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
