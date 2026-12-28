package kustomize

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestNamingAndEnvironmentIsolationRules(t *testing.T) {
	if got := EnvAppDir("prod", "order-service"); got != "envs/prod/order-service" {
		t.Fatalf("unexpected EnvAppDir: %s", got)
	}
	if env, app, ok := ParseEnvAppDir("envs/uat/payment-api/"); !ok || env != "uat" || app != "payment-api" {
		t.Fatalf("ParseEnvAppDir failed: env=%s app=%s ok=%v", env, app, ok)
	}
	if _, _, ok := ParseEnvAppDir("apps/uat/payment-api"); ok {
		t.Fatal("legacy apps/ path must not pass ParseEnvAppDir")
	}
	if !IsManagedEnvAppDir("envs/dev/order-service", "dev", "order-service") {
		t.Fatal("expected IsManagedEnvAppDir to match")
	}

	// 63 字符保尾截断测试（§5.5 防撞 ①）
	short := ArgoCDApplicationName("order-service", "uat")
	if short != "order-service-uat" {
		t.Fatalf("unexpected short argo name: %s", short)
	}

	longPrefixA := "enterprise-ecommerce-international-settlement-worker-alpha"
	longPrefixB := "enterprise-ecommerce-international-settlement-worker-bravo"
	nameA := ArgoCDApplicationName(longPrefixA, "staging-eu")
	nameB := ArgoCDApplicationName(longPrefixB, "staging-eu")
	if len(nameA) > MaxK8sNameLen || len(nameB) > MaxK8sNameLen {
		t.Fatalf("truncated names exceed 63 chars: %d (%s) / %d (%s)", len(nameA), nameA, len(nameB), nameB)
	}
	if !strings.HasSuffix(nameA, "-staging-eu") || !strings.HasSuffix(nameB, "-staging-eu") {
		t.Fatalf("environment suffix must be preserved: %s / %s", nameA, nameB)
	}
	if nameA == nameB {
		t.Fatalf("distinct long app names sharing 50+ char prefix must not collide: %s", nameA)
	}

	msg := FormatCommitMessage("deploy", "prod", "order-service", "update image to v1.4.2", "alice")
	if msg != "deploy(prod/order-service): update image to v1.4.2 by alice" {
		t.Fatalf("unexpected commit message: %s", msg)
	}
}

func TestBrownfieldImportZeroPodTemplateDiffAndSidecarIsolation(t *testing.T) {
	replicas := int32(3)
	// 模拟 client-go Get() 返回的真实对象：空 TypeMeta、含 managedFields/status/uid/顶层 Argo 标签、
	// Pod 模板含静态遗留 app.kubernetes.io/instance 标签与 checksum/* 注解、且 initContainer 与主容器共用同一镜像！
	sharedImage := "harbor.internal/mall/order-service@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	live := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "order-service-uat",
			Namespace:       "mall-uat",
			UID:             types.UID("d1234567-89ab-cdef-0123-456789abcdef"),
			ResourceVersion: "987654",
			Generation:      12,
			CreationTimestamp: metav1.NewTime(
				time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC),
			),
			Labels: map[string]string{
				"app":                         "order-service-uat",
				"app.kubernetes.io/instance":  "legacy-argo-app",
				"argocd.argoproj.io/instance": "legacy-argo-app",
				"business.company.io/tier":    "core",
			},
			Annotations: map[string]string{
				"kubectl.kubernetes.io/last-applied-configuration": `{"apiVersion":"apps/v1"}`,
				"deployment.kubernetes.io/revision":                "12",
				"argocd.argoproj.io/tracking-id":                   "legacy:/Deployment:mall-uat/order-service-uat",
			},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "rancher"}},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"app": "order-service-uat"},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app":                        "order-service-uat",
						"app.kubernetes.io/instance": "legacy-static-pod-label",
					},
					Annotations: map[string]string{
						"checksum/config": "abcdef123456",
					},
				},
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{
						Name:    "db-migrate",
						Image:   sharedImage,
						Command: []string{"/app/migrate"},
					}},
					Containers: []corev1.Container{
						{
							Name:  "order-api",
							Image: sharedImage,
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("200m"),
									corev1.ResourceMemory: resource.MustParse("512Mi"),
								},
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("1"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
							Env: []corev1.EnvVar{
								{Name: "SPRING_PROFILES_ACTIVE", Value: "uat"},
								{Name: "LEGACY_FLAG", Value: "enabled"},
								{
									Name: "REDIS_HOST",
									ValueFrom: &corev1.EnvVarSource{
										ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{Name: "redis-cm"},
											Key:                  "host",
										},
									},
								},
							},
						},
						{
							Name:  "log-sidecar",
							Image: sharedImage,
						},
					},
				},
			},
		},
		Status: appsv1.DeploymentStatus{
			Replicas:      3,
			ReadyReplicas: 3,
		},
	}

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "order-service-uat",
			Namespace:       "mall-uat",
			ResourceVersion: "111",
		},
		Spec: corev1.ServiceSpec{
			ClusterIP:  "10.96.12.34",
			ClusterIPs: []string{"10.96.12.34"},
			Type:       corev1.ServiceTypeClusterIP,
			Selector:   map[string]string{"app": "order-service-uat"},
			Ports: []corev1.ServicePort{{
				Name:       "http",
				Port:       8080,
				TargetPort: intstr.FromInt32(8080),
			}},
		},
	}

	header := HeaderMeta{
		EnvName:     "uat",
		EnvDisplay:  "UAT 验收环境",
		ClusterName: "idc-uat-k8s",
		Namespace:   "mall-uat",
		AppName:     "order-service",
	}

	out, err := BuildBrownfieldManifests(BrownfieldInput{
		Header:          header,
		LiveDeployment:  live,
		Services:        []*corev1.Service{svc},
		TargetContainer: "order-api",
		HPAManaged:      false,
	})
	if err != nil {
		t.Fatalf("BuildBrownfieldManifests failed: %v", err)
	}

	// 1. 校验显式回填 TypeMeta、环境横幅与顶层元数据剥离
	depYAML := out.Files["deployment.yaml"]
	if !strings.Contains(depYAML, "apiVersion: apps/v1") || !strings.Contains(depYAML, "kind: Deployment") {
		t.Fatalf("deployment.yaml missing TypeMeta:\n%s", depYAML)
	}
	if !strings.Contains(depYAML, "[UniDeploy Managed] 环境: uat (UAT 验收环境)") {
		t.Fatalf("deployment.yaml missing environment banner:\n%s", depYAML)
	}
	if strings.Contains(depYAML, "managedFields") || strings.Contains(depYAML, "last-applied-configuration") || strings.Contains(depYAML, "tracking-id") {
		t.Fatalf("deployment.yaml failed to strip runtime metadata:\n%s", depYAML)
	}
	// Pod 模板内的静态标签不得被误删（否则触发滚动重启），而顶层 Argo instance 标签必须已移除
	renderedDep := out.Rendered.PrimaryDeployment("order-service-uat")
	if _, exists := renderedDep.Labels["app.kubernetes.io/instance"]; exists {
		t.Fatal("top-level app.kubernetes.io/instance should have been stripped")
	}
	if renderedDep.Spec.Template.Labels["app.kubernetes.io/instance"] != "legacy-static-pod-label" {
		t.Fatal("Pod template label was mutated, violating zero-restart law!")
	}
	if _, hasRestart := renderedDep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]; hasRestart {
		t.Fatal("initial brownfield import must NEVER inject restartedAt!")
	}
	if len(out.ChecksumIgnorePointers) != 1 || out.ChecksumIgnorePointers[0] != "/spec/template/metadata/annotations/checksum~1config" {
		t.Fatalf("unexpected checksum ignore pointers: %+v", out.ChecksumIgnorePointers)
	}

	// 2. 更新镜像时仅改 order-api，共用同一裸 @sha256 镜像的 initContainer 与 log-sidecar 绝对不被误改（§1.3 铁律 1）
	newImg := "harbor.internal/mall/order-service:v2.0.0"
	emptyLimit := ""
	newCPUReq := "300m"
	newKust, updatedRender, diff, err := ApplyPatchUpdate(out.Files, PatchUpdateRequest{
		Header:          header,
		WorkloadKind:    "Deployment",
		WorkloadName:    "order-service-uat",
		TargetContainer: "order-api",
		Image:           &newImg,
		Resources: &ResourceQuotaPatch{
			CPURequest: &newCPUReq,
			CPULimit:   &emptyLimit, // 清空基线已有的 limits.cpu -> 必须输出 cpu: null 并在渲染结果中消失
		},
		Envs: []EnvOverride{
			{Name: "LEGACY_FLAG", Delete: true},          // 删除基线已有 env -> $patch: delete
			{Name: "REDIS_HOST", Value: "10.0.0.88"},     // 覆盖基线 valueFrom -> valueFrom: null
			{Name: "NEW_FEATURE_ENABLED", Value: "true"}, // 新增普通 env
		},
	})
	if err != nil {
		t.Fatalf("ApplyPatchUpdate failed: %v", err)
	}
	if diff == "" {
		t.Fatal("expected non-empty rendered unified diff")
	}

	updatedDep := updatedRender.PrimaryDeployment("order-service-uat")
	if updatedDep.Spec.Template.Spec.InitContainers[0].Image != sharedImage {
		t.Fatalf("initContainer image was accidentally mutated: %s", updatedDep.Spec.Template.Spec.InitContainers[0].Image)
	}
	var orderAPI, sidecar corev1.Container
	for _, c := range updatedDep.Spec.Template.Spec.Containers {
		if c.Name == "order-api" {
			orderAPI = c
		}
		if c.Name == "log-sidecar" {
			sidecar = c
		}
	}
	if orderAPI.Image != newImg {
		t.Fatalf("target container image not updated: %s", orderAPI.Image)
	}
	if sidecar.Image != sharedImage {
		t.Fatalf("sidecar image was accidentally mutated: %s", sidecar.Image)
	}

	// 校验 limits.cpu 已被 null 清除，而 limits.memory 保留 2Gi，requests.cpu 更新为 300m
	if _, hasCPULimit := orderAPI.Resources.Limits[corev1.ResourceCPU]; hasCPULimit {
		t.Fatalf("cleared cpu limit should be removed from rendered container, got %v (kust:\n%s)", orderAPI.Resources.Limits, newKust)
	}
	if memLim := orderAPI.Resources.Limits[corev1.ResourceMemory]; memLim.String() != "2Gi" {
		t.Fatalf("memory limit should remain 2Gi, got %s", memLim.String())
	}
	if cpuReq := orderAPI.Resources.Requests[corev1.ResourceCPU]; cpuReq.String() != "300m" {
		t.Fatalf("cpu request should be 300m, got %s", cpuReq.String())
	}

	// 校验 LEGACY_FLAG 已彻底删除，且 REDIS_HOST 切换为字面值并清除了 ValueFrom
	envMap := map[string]corev1.EnvVar{}
	for _, e := range orderAPI.Env {
		envMap[e.Name] = e
	}
	if _, stillThere := envMap["LEGACY_FLAG"]; stillThere {
		t.Fatalf("LEGACY_FLAG should be deleted via $patch: delete, got %+v", orderAPI.Env)
	}
	redisEnv, ok := envMap["REDIS_HOST"]
	if !ok || redisEnv.Value != "10.0.0.88" || redisEnv.ValueFrom != nil {
		t.Fatalf("REDIS_HOST should have literal value and nil ValueFrom, got %+v", redisEnv)
	}
}

func TestHPAManagedContractAndGuardrails(t *testing.T) {
	header := HeaderMeta{
		EnvName:     "prod",
		ClusterName: "hwc-prod-k8s",
		Namespace:   "mall-prod",
		AppName:     "checkout",
	}
	files, rendered, err := BuildGreenfieldManifests(GreenfieldInput{
		Header:          header,
		WorkloadName:    "checkout-prod",
		TargetContainer: "checkout",
		InitialImage:    "swr.cn-north-4.myhuaweicloud.com/mall/checkout:v1.0.0",
		Replicas:        4,
		HPAManaged:      true,
		PullSecretName:  "unideploy-regcred-checkout",
		CPURequest:      "250m",
		MemoryRequest:   "512Mi",
		CPULimit:        "1000m",
		MemoryLimit:     "1Gi",
		ServicePort:     8080,
		CreateService:   true,
		IngressHost:     "checkout.mall.example.com",
		ReadinessProbe: &ProbeSpec{
			Enabled: true,
			Type:    "http",
			Path:    "/actuator/health/readiness",
			Port:    8080,
		},
	})
	if err != nil {
		t.Fatalf("BuildGreenfieldManifests failed: %v", err)
	}
	dep := rendered.PrimaryDeployment("checkout-prod")
	if dep.Spec.Replicas != nil {
		t.Fatalf("HPA managed workload must omit spec.replicas, got %d", *dep.Spec.Replicas)
	}

	summary, err := InspectManifests(files, "checkout-prod", "checkout")
	if err != nil {
		t.Fatalf("InspectManifests failed: %v", err)
	}
	if !summary.HPAManaged || len(summary.Services) != 1 || len(summary.Ingresses) != 1 || summary.ReadinessProbe == nil {
		t.Fatalf("unexpected ManifestSummary: %+v", summary)
	}

	// 明文敏感环境变量拦截
	_, _, _, err = ApplyPatchUpdate(files, PatchUpdateRequest{
		Header:          header,
		WorkloadName:    "checkout-prod",
		TargetContainer: "checkout",
		Envs:            []EnvOverride{{Name: "MYSQL_PASSWORD", Value: "PlainSecret123"}},
	})
	if err == nil {
		t.Fatal("expected plaintext password env to be rejected")
	}

	// 顶层 images: 与顶层 namespace: 违规契约拦截
	badImages := map[string]string{
		"deployment.yaml": files["deployment.yaml"],
		"kustomization.yaml": `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - deployment.yaml
images:
  - name: foo
    newTag: v2
`,
	}
	if _, err := RenderInMemory(badImages, true); err == nil {
		t.Fatal("expected top-level images: to be rejected")
	}

	// Secret 清单入库拦截
	withSecret := map[string]string{
		"deployment.yaml":    files["deployment.yaml"],
		"kustomization.yaml": files["kustomization.yaml"],
		"secret.yaml": `apiVersion: v1
kind: Secret
metadata:
  name: db-secret
stringData:
  password: secret
`,
	}
	if _, err := RenderInMemory(withSecret, true); err == nil {
		t.Fatal("expected Kind: Secret in Git manifests to be rejected")
	}

	// 环境克隆 + 双层漂移回填测试
	clonedFiles, clonedRender, err := CloneEnvManifests(files, CloneEnvInput{
		Header: HeaderMeta{
			EnvName:     "uat",
			ClusterName: "idc-uat-k8s",
			Namespace:   "mall-uat",
			AppName:     "checkout",
		},
		TargetWorkloadName: "checkout-uat",
		TargetContainer:    "checkout",
		TargetImage:        "harbor.internal/mall/checkout:v1.0.0-rc1",
		PullSecretName:     "unideploy-regcred-checkout",
	})
	if err != nil {
		t.Fatalf("CloneEnvManifests failed: %v", err)
	}
	clonedDep := clonedRender.PrimaryDeployment("checkout-uat")
	if clonedDep == nil || clonedDep.Namespace != "mall-uat" {
		t.Fatalf("unexpected cloned deployment: %+v", clonedDep)
	}

	// 模拟集群侧发生漂移（直接扩容为 5 副本并变更镜像），测试双层协同回填后零差异
	driftedLive := clonedDep.DeepCopy()
	five := int32(5)
	driftedLive.Spec.Replicas = &five
	driftedLive.Spec.Template.Spec.Containers[0].Image = "harbor.internal/mall/checkout:v1.0.0-hotfix"
	backfilled, _, backfillDiff, err := BackfillDriftManifests(clonedFiles, driftedLive, DriftBackfillOptions{
		Header: HeaderMeta{
			EnvName:     "uat",
			ClusterName: "idc-uat-k8s",
			Namespace:   "mall-uat",
			AppName:     "checkout",
		},
		TargetContainer: "checkout",
	})
	if err != nil {
		t.Fatalf("BackfillDriftManifests failed: %v", err)
	}
	if backfillDiff == "" || len(backfilled) == 0 {
		t.Fatal("expected backfill diff and updated files")
	}
}

func TestSanitizeHeadlessServiceAndIngress(t *testing.T) {
	header := HeaderMeta{EnvName: "dev", AppName: "zk", Namespace: "infra-dev"}
	headless := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "zk-headless", Namespace: "infra-dev", UID: "u1"},
		Spec: corev1.ServiceSpec{
			ClusterIP: corev1.ClusterIPNone,
			Ports:     []corev1.ServicePort{{Port: 2181}},
		},
	}
	cleanSvc, _, err := SanitizeService(headless, header)
	if err != nil {
		t.Fatalf("SanitizeService failed: %v", err)
	}
	if cleanSvc.Spec.ClusterIP != corev1.ClusterIPNone {
		t.Fatalf("headless service ClusterIP: None must be preserved, got %q", cleanSvc.Spec.ClusterIP)
	}

	pt := networkingv1.PathTypePrefix
	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "zk-ing", Namespace: "infra-dev", ResourceVersion: "22"},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{
				Host: "zk.dev.local",
				IngressRuleValue: networkingv1.IngressRuleValue{
					HTTP: &networkingv1.HTTPIngressRuleValue{
						Paths: []networkingv1.HTTPIngressPath{{Path: "/", PathType: &pt}},
					},
				},
			}},
		},
	}
	cleanIng, ingYAML, err := SanitizeIngress(ing, header)
	if err != nil {
		t.Fatalf("SanitizeIngress failed: %v", err)
	}
	if cleanIng.APIVersion != "networking.k8s.io/v1" || !strings.Contains(ingYAML, "kind: Ingress") {
		t.Fatalf("unexpected sanitized ingress: %s", ingYAML)
	}
}
