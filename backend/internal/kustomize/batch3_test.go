package kustomize

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestConfigMapGeneratorLifecycle(t *testing.T) {
	files, _, err := BuildGreenfieldManifests(GreenfieldInput{
		Header: HeaderMeta{
			EnvName:   "uat",
			AppName:   "order-svc",
			Namespace: "uat-biz",
		},
		WorkloadName:    "order-svc",
		TargetContainer: "order-svc",
		InitialImage:    "harbor.local/biz/order-svc:v1.0.0",
		Replicas:        2,
		ServicePort:     8080,
		CreateService:   true,
	})
	if err != nil {
		t.Fatalf("BuildGreenfieldManifests: %v", err)
	}

	// 1. Upsert application.yaml mounted at /etc/order-svc
	updated, rendered, diff, err := UpsertConfigFile(files, ConfigFileUpsertRequest{
		Header:          HeaderMeta{EnvName: "uat", AppName: "order-svc", Namespace: "uat-biz"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "order-svc",
		TargetContainer: "order-svc",
		Name:            "application.yaml",
		Content:         "server:\n  port: 8080\n",
		MountPath:       "/etc/order-svc",
		AsEnvFrom:       false,
	})
	if err != nil {
		t.Fatalf("UpsertConfigFile: %v", err)
	}
	if diff == "" {
		t.Fatalf("expected non-empty rendered diff")
	}
	// Apply updates to repo map
	for k, v := range updated {
		files[k] = v
	}
	// Verify krusty generated a hashed ConfigMap and rewrote volume reference
	var cmName string
	for _, r := range rendered.Resources {
		if r.Kind == "ConfigMap" && strings.HasPrefix(r.Name, "order-svc-config-") {
			cmName = r.Name
		}
	}
	if cmName == "" {
		t.Fatalf("expected hashed ConfigMap order-svc-config-<hash> in rendered resources, got: %s", rendered.YAML)
	}
	dep := rendered.PrimaryDeployment("order-svc")
	if dep == nil || len(dep.Spec.Template.Spec.Volumes) == 0 {
		t.Fatalf("expected app-configs volume mounted on deployment")
	}
	if dep.Spec.Template.Spec.Volumes[0].ConfigMap == nil || dep.Spec.Template.Spec.Volumes[0].ConfigMap.Name != cmName {
		t.Fatalf("expected volume configMap.name=%s, got %+v", cmName, dep.Spec.Template.Spec.Volumes[0].ConfigMap)
	}

	// 2. ListConfigFiles
	listed, err := ListConfigFiles(files)
	if err != nil {
		t.Fatalf("ListConfigFiles: %v", err)
	}
	if len(listed) != 1 || listed[0].Name != "application.yaml" || listed[0].MountPath != "/etc/order-svc" {
		t.Fatalf("unexpected listed config files: %+v", listed)
	}

	// 3. DeleteConfigFile cleans generator & volume mount
	updated2, deletedPaths, rendered2, _, err := DeleteConfigFile(files, ConfigFileDeleteRequest{
		Header:          HeaderMeta{EnvName: "uat", AppName: "order-svc", Namespace: "uat-biz"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "order-svc",
		TargetContainer: "order-svc",
		Name:            "application.yaml",
	})
	if err != nil {
		t.Fatalf("DeleteConfigFile: %v", err)
	}
	if len(deletedPaths) != 1 || deletedPaths[0] != "configs/application.yaml" {
		t.Fatalf("unexpected deletedPaths: %v", deletedPaths)
	}
	for _, p := range deletedPaths {
		delete(files, p)
	}
	for k, v := range updated2 {
		files[k] = v
	}
	for _, r := range rendered2.Resources {
		if r.Kind == "ConfigMap" {
			t.Fatalf("expected ConfigMap removed after deleting last config file, still got %s", r.Name)
		}
	}
}

func TestBrownfieldStatefulSetAndPatchUpdate(t *testing.T) {
	replicas := int32(3)
	live := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "ledger-sts",
			Namespace:       "prod-fin",
			UID:             "old-uid",
			ResourceVersion: "99",
		},
		Spec: appsv1.StatefulSetSpec{
			ServiceName: "ledger-headless",
			Replicas:    &replicas,
			Selector:    &metav1.LabelSelector{MatchLabels: map[string]string{"app": "ledger-sts"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "ledger-sts"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "ledger",
						Image: "swr.local/fin/ledger:v1.0.0",
					}},
				},
			},
		},
	}

	out, err := BuildBrownfieldStatefulSet(BrownfieldStatefulSetInput{
		Header:          HeaderMeta{EnvName: "prod", AppName: "ledger", Namespace: "prod-fin"},
		LiveStatefulSet: live,
	})
	if err != nil {
		t.Fatalf("BuildBrownfieldStatefulSet: %v", err)
	}
	if out.WorkloadName != "ledger-sts" || out.TargetContainer != "ledger" {
		t.Fatalf("unexpected brownfield output: %+v", out)
	}

	newImg := "swr.local/fin/ledger:v2.0.0"
	newRep := int32(5)
	newKust, rendered, diff, err := ApplyPatchUpdate(out.Files, PatchUpdateRequest{
		Header:          HeaderMeta{EnvName: "prod", AppName: "ledger", Namespace: "prod-fin"},
		WorkloadKind:    "StatefulSet",
		WorkloadName:    "ledger-sts",
		TargetContainer: "ledger",
		Image:           &newImg,
		Replicas:        &newRep,
	})
	if err != nil {
		t.Fatalf("ApplyPatchUpdate StatefulSet: %v", err)
	}
	if diff == "" || newKust == "" {
		t.Fatalf("expected non-empty patch and diff")
	}
	sts := rendered.PrimaryStatefulSet("ledger-sts")
	if sts == nil || sts.Spec.Template.Spec.Containers[0].Image != newImg || *sts.Spec.Replicas != 5 {
		t.Fatalf("unexpected rendered StatefulSet: %+v", sts)
	}

	out.Files["kustomization.yaml"] = newKust
	summary, err := InspectManifests(out.Files, "ledger-sts", "ledger")
	if err != nil {
		t.Fatalf("InspectManifests StatefulSet: %v", err)
	}
	if summary.WorkloadKind != "StatefulSet" || summary.Image != newImg || summary.Replicas != 5 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}

func TestBrownfieldCronJobAndPatchUpdate(t *testing.T) {
	live := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "daily-settle",
			Namespace: "prod-fin",
		},
		Spec: batchv1.CronJobSpec{
			Schedule: "0 2 * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyOnFailure,
							Containers: []corev1.Container{{
								Name:  "settle",
								Image: "swr.local/fin/settle:v1.0.0",
							}},
						},
					},
				},
			},
		},
	}

	out, err := BuildBrownfieldCronJob(BrownfieldCronJobInput{
		Header:      HeaderMeta{EnvName: "prod", AppName: "daily-settle", Namespace: "prod-fin"},
		LiveCronJob: live,
	})
	if err != nil {
		t.Fatalf("BuildBrownfieldCronJob: %v", err)
	}

	newImg := "swr.local/fin/settle:v1.1.0"
	ignoredReplicas := int32(3)
	newKust, rendered, _, err := ApplyPatchUpdate(out.Files, PatchUpdateRequest{
		Header:          HeaderMeta{EnvName: "prod", AppName: "daily-settle", Namespace: "prod-fin"},
		WorkloadKind:    "CronJob",
		WorkloadName:    "daily-settle",
		TargetContainer: "settle",
		Image:           &newImg,
		Replicas:        &ignoredReplicas,
	})
	if err != nil {
		t.Fatalf("ApplyPatchUpdate CronJob: %v", err)
	}
	cj := rendered.PrimaryCronJob("daily-settle")
	if cj == nil || cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image != newImg {
		t.Fatalf("unexpected rendered CronJob: %+v", cj)
	}
	if strings.Contains(newKust, "replicas:") {
		t.Fatalf("CronJob patch must not contain replicas field")
	}

	out.Files["kustomization.yaml"] = newKust
	summary, err := InspectManifests(out.Files, "daily-settle", "settle")
	if err != nil {
		t.Fatalf("InspectManifests CronJob: %v", err)
	}
	if summary.WorkloadKind != "CronJob" || summary.Schedule != "0 2 * * *" || summary.Image != newImg {
		t.Fatalf("unexpected CronJob summary: %+v", summary)
	}
}

func TestBuildCanaryDeployment(t *testing.T) {
	replicas := int32(4)
	base := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "payment-api",
			Namespace: "prod-pay",
			Labels:    map[string]string{"app": "payment-api"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "payment-api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "payment-api"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "api",
						Image: "swr.local/pay/api:v1.0.0",
					}},
				},
			},
		},
	}

	canary, err := BuildCanaryDeployment(base, "api", "swr.local/pay/api:v2.0.0", "")
	if err != nil {
		t.Fatalf("BuildCanaryDeployment: %v", err)
	}
	if canary.Name != "payment-api-canary" || *canary.Spec.Replicas != 1 {
		t.Fatalf("unexpected canary name/replicas: %s / %d", canary.Name, *canary.Spec.Replicas)
	}
	if canary.Spec.Selector.MatchLabels[CanaryLabelKey] != "true" || canary.Spec.Template.Labels["app"] != "payment-api" {
		t.Fatalf("expected canary selector isolated and service label preserved: %+v / %+v", canary.Spec.Selector.MatchLabels, canary.Spec.Template.Labels)
	}
	if canary.Spec.Template.Spec.Containers[0].Image != "swr.local/pay/api:v2.0.0" {
		t.Fatalf("unexpected canary image: %s", canary.Spec.Template.Spec.Containers[0].Image)
	}
}
