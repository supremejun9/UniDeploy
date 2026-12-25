package takeover

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func fixtureGuardDeployment(name, namespace string, containers ...corev1.Container) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec:       corev1.PodSpec{Containers: containers},
			},
		},
	}
}

type fakeSTSLister struct {
	items appsv1.StatefulSetList
	err   error
}

func (f fakeSTSLister) List(context.Context, metav1.ListOptions) (*appsv1.StatefulSetList, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &f.items, nil
}

type fakeCronJobLister struct {
	items batchv1.CronJobList
	err   error
}

func (f fakeCronJobLister) List(context.Context, metav1.ListOptions) (*batchv1.CronJobList, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &f.items, nil
}

type fakeHPALister struct {
	items autoscalingv2.HorizontalPodAutoscalerList
	err   error
}

func (f fakeHPALister) List(context.Context, metav1.ListOptions) (*autoscalingv2.HorizontalPodAutoscalerList, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &f.items, nil
}

func TestPlaintextSensitiveEnvs(t *testing.T) {
	d := fixtureGuardDeployment("app", "ns",
		corev1.Container{Name: "main", Image: "repo/app:1", Env: []corev1.EnvVar{
			{Name: "DB_PASSWORD", Value: "plain"}, // 命中：敏感键明文
			{Name: "API_KEY", Value: "abcd"},      // 命中：api key
			{Name: "DB_PASSWORD_FROM", ValueFrom: &corev1.EnvVarSource{ // 引用 Secret 不算明文
				SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "p"},
			}},
			{Name: "PASSWORD_EMPTY", Value: ""},  // 空值不算
			{Name: "NORMAL_VAR", Value: "value"}, // 非敏感键不算
		}},
		corev1.Container{Name: "sidecar", Image: "repo/sidecar:2", Env: []corev1.EnvVar{
			{Name: "SIDECAR_TOKEN", Value: "t"},
		}},
	)
	d.Spec.Template.Spec.InitContainers = []corev1.Container{{
		Name: "init", Image: "repo/init:1", Env: []corev1.EnvVar{{Name: "INIT_SECRET", Value: "x"}},
	}}
	got := PlaintextSensitiveEnvs(d)
	want := []string{"init/INIT_SECRET", "main/API_KEY", "main/DB_PASSWORD", "sidecar/SIDECAR_TOKEN"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if PlaintextSensitiveEnvs(nil) != nil {
		t.Fatal("nil deployment must yield nil")
	}
}

func TestSidecarDetectionAndBrownfieldKeepsSidecars(t *testing.T) {
	d := fixtureGuardDeployment("app", "ns",
		corev1.Container{Name: "main", Image: "repo/app:1.2.3"},
		corev1.Container{Name: "sidecar", Image: "repo/sidecar:2"},
		corev1.Container{Name: "mesh-proxy", Image: "repo/proxy:9"},
	)
	if sidecars := SidecarNames(d); len(sidecars) != 2 || sidecars[0] != "sidecar" || sidecars[1] != "mesh-proxy" {
		t.Fatalf("sidecars=%v", sidecars)
	}
	disc := &DiscoveredDeployment{
		Info:       ScannedDeployment{Name: "app", Namespace: "ns"},
		Deployment: d,
	}
	files, err := GenerateFiles(disc, "dev", "alice", metav1.Now().Time)
	if err != nil {
		t.Fatal(err)
	}
	if files.TargetContainer != "main" || files.TargetImage != "repo/app:1.2.3" {
		t.Fatalf("unexpected target container/image: %+v", files)
	}
	val, err := ValidateKustomizeRendering(files.RenderedYAML, "app", d)
	if err != nil || !val.Consistent {
		t.Fatalf("brownfield sidecar deployment must render 0-diff: val=%+v err=%v", val, err)
	}
}

func fixtureSTS(name, namespace string, templateLabels map[string]string) appsv1.StatefulSet {
	sts := appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: appsv1.StatefulSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "x"}}},
			},
		},
	}
	if templateLabels != nil {
		sts.Spec.Template.Labels = templateLabels
	}
	return sts
}

func fixtureCronJob(name, namespace string, templateLabels map[string]string) batchv1.CronJob {
	job := batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: batchv1.CronJobSpec{
			JobTemplate: batchv1.JobTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "x"}}},
					},
				},
			},
		},
	}
	if templateLabels != nil {
		job.Spec.JobTemplate.Spec.Template.Labels = templateLabels
	}
	return job
}

func fixtureHPA(name, namespace, targetName string) autoscalingv2.HorizontalPodAutoscaler {
	return autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{Kind: "Deployment", Name: targetName},
			MaxReplicas:    5,
		},
	}
}

func TestScannerCompanionGuardrails(t *testing.T) {
	target := fixtureGuardDeployment("order-api", "biz",
		corev1.Container{Name: "main", Image: "repo/order-api:1"},
		corev1.Container{Name: "sidecar", Image: "repo/sidecar:2"},
	)
	other := fixtureGuardDeployment("billing", "biz", corev1.Container{Name: "main", Image: "repo/billing:1"})
	scanner := NewScanner(newFakeLister(t, target, other), nil, "dev").WithCompanions(CompanionListers{
		StatefulSets: fakeSTSLister{items: appsv1.StatefulSetList{Items: []appsv1.StatefulSet{
			fixtureSTS("order-api", "biz", nil), // 同名命中
			fixtureSTS("order-worker", "biz", map[string]string{"app": "order-api", "role": "worker"}), // selector 标签命中
			fixtureSTS("unrelated", "biz", nil),      // 无关不命中
			fixtureSTS("order-api", "other-ns", nil), // 跨 ns 不命中
		}}},
		CronJobs: fakeCronJobLister{items: batchv1.CronJobList{Items: []batchv1.CronJob{
			fixtureCronJob("order-cleanup", "biz", map[string]string{"app": "order-api"}), // 模板标签命中
			fixtureCronJob("unrelated-job", "biz", nil),
		}}},
		HPAs: fakeHPALister{items: autoscalingv2.HorizontalPodAutoscalerList{Items: []autoscalingv2.HorizontalPodAutoscaler{
			fixtureHPA("order-api-hpa", "biz", "order-api"), // 指向目标
			fixtureHPA("ghost-hpa", "biz", "ghost-svc"),     // 指向不在扫描结果里的工作负载
		}}},
	})
	discovered, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]ScannedDeployment{}
	for _, d := range discovered {
		byName[d.Info.Name] = d.Info
	}
	order := byName["order-api"]
	if !order.HasHPA {
		t.Fatal("order-api must be flagged with HPA conflict")
	}
	if len(order.CompanionWorkloads) != 3 || order.CompanionWorkloads[0] != "CronJob/order-cleanup" ||
		order.CompanionWorkloads[1] != "StatefulSet/order-api" || order.CompanionWorkloads[2] != "StatefulSet/order-worker" {
		t.Fatalf("companion workloads=%v", order.CompanionWorkloads)
	}
	if len(order.Sidecars) != 1 || order.Sidecars[0] != "sidecar" {
		t.Fatalf("sidecars=%v", order.Sidecars)
	}
	if len(order.PlaintextSensitiveEnv) != 0 {
		t.Fatalf("plaintext env=%v", order.PlaintextSensitiveEnv)
	}
	billing := byName["billing"]
	if billing.HasHPA || len(billing.CompanionWorkloads) != 0 {
		t.Fatalf("billing must be untouched by others' companions: %+v", billing)
	}
}

func TestScannerCompanionListerFailureDegrades(t *testing.T) {
	target := fixtureGuardDeployment("order-api", "biz", corev1.Container{Name: "main", Image: "repo/x:1"})
	scanner := NewScanner(newFakeLister(t, target), nil, "dev").
		WithCompanions(CompanionListers{
			StatefulSets: fakeSTSLister{err: context.DeadlineExceeded},
			HPAs:         fakeHPALister{err: context.DeadlineExceeded},
		})
	discovered, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("companion lister failure must degrade, not fail scan: %v", err)
	}
	if discovered[0].Info.HasHPA || len(discovered[0].Info.CompanionWorkloads) != 0 {
		t.Fatalf("degraded scan must leave guardrail fields empty: %+v", discovered[0].Info)
	}
}

func TestScannerNilSelectorDeployment(t *testing.T) {
	// 无 selector 的 Deployment（K8s 合法形态）不得让伴生标注 panic
	target := fixtureGuardDeployment("order-api", "biz", corev1.Container{Name: "main", Image: "repo/x:1"})
	target.Spec.Selector = nil
	scanner := NewScanner(newFakeLister(t, target), nil, "dev").WithCompanions(CompanionListers{
		StatefulSets: fakeSTSLister{items: appsv1.StatefulSetList{Items: []appsv1.StatefulSet{
			fixtureSTS("order-api", "biz", nil),
		}}},
	})
	discovered, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	info := discovered[0].Info
	// 同名命中仍成立（selector 判空后走名称短路），其余伴生字段不 panic
	if len(info.CompanionWorkloads) != 1 || info.CompanionWorkloads[0] != "StatefulSet/order-api" {
		t.Fatalf("companion workloads=%v", info.CompanionWorkloads)
	}
}

func TestGuardrailFindingsSeverities(t *testing.T) {
	info := ScannedDeployment{
		Name:                  "order-api",
		HasHPA:                true,
		HPAManaged:            true,
		PlaintextSensitiveEnv: []string{"main/DB_PASSWORD"},
		CompanionWorkloads:    []string{"StatefulSet/order-api"},
		Sidecars:              []string{"sidecar"},
	}
	byKind := map[string]GuardrailFinding{}
	for _, f := range GuardrailFindings(info) {
		byKind[f.Kind] = f
	}
	if byKind["plaintext_env"].Severity != GuardrailBlock {
		t.Fatalf("plaintext_env must be block: %+v", byKind["plaintext_env"])
	}
	// v2.0 HPA 不再作为硬阻断错误，而是以 hpa_managed=true 副本免管态安全纳管
	if byKind["hpa_managed"].Severity != GuardrailInfo {
		t.Fatalf("hpa_managed must be info (non-blocking): %+v", byKind["hpa_managed"])
	}
	if byKind["extra_workload"].Severity != GuardrailWarn || byKind["sidecar"].Severity != GuardrailInfo {
		t.Fatalf("advisory findings severities wrong: %+v %+v", byKind["extra_workload"], byKind["sidecar"])
	}
	if !HasBlockingGuardrail(info) {
		t.Fatal("plaintext_env must report blocking")
	}

	hpaOnly := ScannedDeployment{Name: "hpa-app", HasHPA: true, HPAManaged: true}
	if HasBlockingGuardrail(hpaOnly) {
		t.Fatal("HPA alone must NOT block brownfield onboarding in v2.0")
	}

	clean := ScannedDeployment{Name: "clean"}
	if findings := GuardrailFindings(clean); len(findings) != 0 || HasBlockingGuardrail(clean) {
		t.Fatalf("clean deployment must have no findings: %v", findings)
	}
}
