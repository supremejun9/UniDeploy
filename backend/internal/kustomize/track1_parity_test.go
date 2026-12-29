package kustomize

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestKustomizationUnknownTopLevelKeysPreservedOnPatchAndClone(t *testing.T) {
	files, _, err := BuildGreenfieldManifests(GreenfieldInput{
		Header: HeaderMeta{
			EnvName:      "dev",
			EnvDisplay:   "开发环境",
			ClusterName:  "k8s-dev.example.com:6443",
			Namespace:    "team-a",
			AppName:      "order-api",
			WorkloadKind: "Deployment",
			WorkloadName: "order-api",
		},
		WorkloadName:    "order-api",
		TargetContainer: "order-api",
		InitialImage:    "harbor.example.com/team/order-api:v1",
		Replicas:        2,
		ServicePort:     8080,
		CreateService:   true,
	})
	if err != nil {
		t.Fatalf("BuildGreenfieldManifests: %v", err)
	}

	// Simulate user editing kustomization.yaml with extra Kustomize top-level keys
	files["kustomization.yaml"] = files["kustomization.yaml"] + "\ncommonAnnotations:\n  team.example.com/owner: order-squad\ngeneratorOptions:\n  disableNameSuffixHash: false\n"

	newImg := "harbor.example.com/team/order-api:v2"
	kustYAML, _, _, err := ApplyPatchUpdate(files, PatchUpdateRequest{
		Header:          HeaderMeta{EnvName: "dev", Namespace: "team-a", AppName: "order-api"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "order-api",
		TargetContainer: "order-api",
		Image:           &newImg,
	})
	if err != nil {
		t.Fatalf("ApplyPatchUpdate: %v", err)
	}
	updated := map[string]string{
		"deployment.yaml":    files["deployment.yaml"],
		"service.yaml":       files["service.yaml"],
		"kustomization.yaml": kustYAML,
	}
	if !strings.Contains(updated["kustomization.yaml"], "commonAnnotations:") ||
		!strings.Contains(updated["kustomization.yaml"], "team.example.com/owner: order-squad") ||
		!strings.Contains(updated["kustomization.yaml"], "generatorOptions:") {
		t.Fatalf("expected unknown top-level kustomization keys preserved on ApplyPatchUpdate, got:\n%s", updated["kustomization.yaml"])
	}

	cloned, _, err := CloneEnvManifests(updated, CloneEnvInput{
		Header:             HeaderMeta{EnvName: "staging", Namespace: "team-a-stg", AppName: "order-api"},
		TargetWorkloadName: "order-api",
		TargetContainer:    "order-api",
		TargetImage:        "harbor.example.com/team/order-api:v2",
	})
	if err != nil {
		t.Fatalf("CloneEnvManifests: %v", err)
	}
	if !strings.Contains(cloned["kustomization.yaml"], "commonAnnotations:") ||
		!strings.Contains(cloned["kustomization.yaml"], "generatorOptions:") {
		t.Fatalf("expected unknown top-level kustomization keys preserved on CloneEnvManifests, got:\n%s", cloned["kustomization.yaml"])
	}
}

func TestProbesExecGrpcHttpsNamedPortAndNilPreservation(t *testing.T) {
	replicas := int32(1)
	liveDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "pay-svc", Namespace: "fin"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "pay-svc"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "pay-svc"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "pay-svc",
							Image: "harbor.example.com/fin/pay-svc:v1",
							Ports: []corev1.ContainerPort{{Name: "https-api", ContainerPort: 8443, Protocol: corev1.ProtocolTCP}},
							ReadinessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									HTTPGet: &corev1.HTTPGetAction{
										Path:   "/healthz",
										Port:   intstr.FromString("https-api"),
										Scheme: corev1.URISchemeHTTPS,
									},
								},
								InitialDelaySeconds: 5,
								PeriodSeconds:       10,
							},
						},
					},
				},
			},
		},
	}

	bf, err := BuildBrownfieldManifests(BrownfieldInput{
		Header:         HeaderMeta{EnvName: "prod", Namespace: "fin", AppName: "pay-svc"},
		LiveDeployment: liveDep,
	})
	if err != nil {
		t.Fatalf("BuildBrownfieldManifests: %v", err)
	}

	sum, err := InspectManifests(bf.Files, "pay-svc", "pay-svc")
	if err != nil {
		t.Fatalf("InspectManifests: %v", err)
	}
	if sum.ReadinessProbe == nil || !sum.ReadinessProbe.Enabled ||
		sum.ReadinessProbe.Type != "http" || sum.ReadinessProbe.Scheme != "HTTPS" ||
		sum.ReadinessProbe.PortName != "https-api" || sum.ReadinessProbe.Port != 0 {
		t.Fatalf("unexpected HTTPS named-port probe summary: %+v", sum.ReadinessProbe)
	}

	// Nil ReadinessProbe on ApplyPatchUpdate MUST preserve baseline brownfield probe untouched!
	newReplicas := int32(3)
	kustNil, _, _, err := ApplyPatchUpdate(bf.Files, PatchUpdateRequest{
		Header:          HeaderMeta{EnvName: "prod", Namespace: "fin", AppName: "pay-svc"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "pay-svc",
		TargetContainer: "pay-svc",
		Replicas:        &newReplicas,
		ReadinessProbe:  nil,
	})
	if err != nil {
		t.Fatalf("ApplyPatchUpdate(nil probe): %v", err)
	}
	patched := map[string]string{
		"deployment.yaml":    bf.Files["deployment.yaml"],
		"kustomization.yaml": kustNil,
	}
	sumAfterNil, err := InspectManifests(patched, "pay-svc", "pay-svc")
	if err != nil {
		t.Fatalf("InspectManifests after nil probe: %v", err)
	}
	if sumAfterNil.ReadinessProbe == nil || sumAfterNil.ReadinessProbe.PortName != "https-api" || sumAfterNil.ReadinessProbe.Scheme != "HTTPS" {
		t.Fatalf("baseline brownfield probe was clobbered when ReadinessProbe==nil: %+v", sumAfterNil.ReadinessProbe)
	}

	// Update to exec probe and verify extraction
	kustExec, _, _, err := ApplyPatchUpdate(patched, PatchUpdateRequest{
		Header:          HeaderMeta{EnvName: "prod", Namespace: "fin", AppName: "pay-svc"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "pay-svc",
		TargetContainer: "pay-svc",
		ReadinessProbe: &ProbeSpec{
			Enabled:       true,
			Type:          "exec",
			Command:       []string{"/bin/grpc_health_probe", "-addr=:8443"},
			PeriodSeconds: 15,
		},
	})
	if err != nil {
		t.Fatalf("ApplyPatchUpdate(exec probe): %v", err)
	}
	patchedExec := map[string]string{
		"deployment.yaml":    patched["deployment.yaml"],
		"kustomization.yaml": kustExec,
	}
	sumExec, err := InspectManifests(patchedExec, "pay-svc", "pay-svc")
	if err != nil {
		t.Fatalf("InspectManifests(exec): %v", err)
	}
	if sumExec.ReadinessProbe == nil || sumExec.ReadinessProbe.Type != "exec" || len(sumExec.ReadinessProbe.Command) != 2 {
		t.Fatalf("unexpected exec probe summary: %+v", sumExec.ReadinessProbe)
	}

	// Update to grpc probe and verify extraction
	svcName := "fin.PayService"
	kustGRPC, _, _, err := ApplyPatchUpdate(patchedExec, PatchUpdateRequest{
		Header:          HeaderMeta{EnvName: "prod", Namespace: "fin", AppName: "pay-svc"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "pay-svc",
		TargetContainer: "pay-svc",
		ReadinessProbe: &ProbeSpec{
			Enabled: true,
			Type:    "grpc",
			Port:    8443,
			Service: svcName,
		},
	})
	if err != nil {
		t.Fatalf("ApplyPatchUpdate(grpc probe): %v", err)
	}
	patchedGRPC := map[string]string{
		"deployment.yaml":    patchedExec["deployment.yaml"],
		"kustomization.yaml": kustGRPC,
	}
	sumGRPC, err := InspectManifests(patchedGRPC, "pay-svc", "pay-svc")
	if err != nil {
		t.Fatalf("InspectManifests(grpc): %v", err)
	}
	if sumGRPC.ReadinessProbe == nil || sumGRPC.ReadinessProbe.Type != "grpc" || sumGRPC.ReadinessProbe.Port != 8443 || sumGRPC.ReadinessProbe.Service != svcName {
		t.Fatalf("unexpected grpc probe summary: %+v", sumGRPC.ReadinessProbe)
	}
}

func TestLintRenderedManifestsCatchesSelectorMismatchDupPortAndMissingProbePort(t *testing.T) {
	baseFiles, rendered, err := BuildGreenfieldManifests(GreenfieldInput{
		Header:          HeaderMeta{EnvName: "dev", Namespace: "ns", AppName: "demo"},
		WorkloadName:    "demo",
		TargetContainer: "demo",
		InitialImage:    "nginx:1.25",
		Replicas:        1,
		ServicePort:     8080,
		CreateService:   true,
	})
	if err != nil {
		t.Fatalf("BuildGreenfieldManifests: %v", err)
	}
	if err := LintRenderedManifests(rendered); err != nil {
		t.Fatalf("expected valid greenfield manifests to pass lint, got: %v", err)
	}

	// (a) Service selector mismatch -> silent 503 prevention
	badSvc := map[string]string{
		"kustomization.yaml": baseFiles["kustomization.yaml"],
		"deployment.yaml":    baseFiles["deployment.yaml"],
		"service.yaml":       strings.ReplaceAll(baseFiles["service.yaml"], "app: demo", "app: wrong-label"),
	}
	resBadSvc, err := RenderInMemory(badSvc, false)
	if err != nil {
		t.Fatalf("RenderInMemory(badSvc): %v", err)
	}
	if err := LintRenderedManifests(resBadSvc); err == nil || !strings.Contains(err.Error(), "selector") {
		t.Fatalf("expected Service selector mismatch lint failure, got: %v", err)
	}

	// (b) Duplicate containerPort + protocol
	dupPortYAML := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo
spec:
  selector:
    matchLabels:
      app: demo
  template:
    metadata:
      labels:
        app: demo
    spec:
      containers:
        - name: demo
          image: nginx:1.25
          ports:
            - name: http-a
              containerPort: 8080
              protocol: TCP
            - name: http-b
              containerPort: 8080
              protocol: TCP
`
	resDup, err := RenderInMemory(map[string]string{
		"kustomization.yaml": "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - deployment.yaml\n",
		"deployment.yaml":    dupPortYAML,
	}, false)
	if err != nil {
		t.Fatalf("RenderInMemory(dupPort): %v", err)
	}
	if err := LintRenderedManifests(resDup); err == nil || !strings.Contains(err.Error(), "8080") {
		t.Fatalf("expected duplicate containerPort lint failure, got: %v", err)
	}

	// (c) Probe referencing undeclared named port
	badProbePortYAML := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo
spec:
  selector:
    matchLabels:
      app: demo
  template:
    metadata:
      labels:
        app: demo
    spec:
      containers:
        - name: demo
          image: nginx:1.25
          ports:
            - name: http
              containerPort: 8080
          readinessProbe:
            httpGet:
              path: /healthz
              port: metrics-missing
`
	resBadProbe, err := RenderInMemory(map[string]string{
		"kustomization.yaml": "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - deployment.yaml\n",
		"deployment.yaml":    badProbePortYAML,
	}, false)
	if err != nil {
		t.Fatalf("RenderInMemory(badProbe): %v", err)
	}
	if err := LintRenderedManifests(resBadProbe); err == nil || !strings.Contains(err.Error(), "metrics-missing") {
		t.Fatalf("expected undeclared named port lint failure, got: %v", err)
	}
}

func TestGreenfieldIngressAndExtendedWorkloadParity(t *testing.T) {
	// 1. Greenfield Ingress generation
	gfFiles, gfRendered, err := BuildGreenfieldManifests(GreenfieldInput{
		Header:          HeaderMeta{EnvName: "dev", Namespace: "web", AppName: "portal"},
		WorkloadName:    "portal",
		TargetContainer: "portal",
		InitialImage:    "harbor.example.com/web/portal:v1",
		Replicas:        2,
		ServicePort:     3000,
		IngressHost:     "portal.dev.example.com",
		IngressClass:    "nginx",
	})
	if err != nil {
		t.Fatalf("BuildGreenfieldManifests with IngressHost: %v", err)
	}
	if gfFiles["service.yaml"] == "" || gfFiles["ingress.yaml"] == "" {
		t.Fatalf("expected service.yaml and ingress.yaml auto-generated when IngressHost set")
	}
	if err := LintRenderedManifests(gfRendered); err != nil {
		t.Fatalf("greenfield with ingress failed lint: %v", err)
	}
	sumGF, err := InspectManifests(gfFiles, "portal", "portal")
	if err != nil {
		t.Fatalf("InspectManifests(gfFiles): %v", err)
	}
	if len(sumGF.Ingresses) != 1 || sumGF.Ingresses[0].Host != "portal.dev.example.com" {
		t.Fatalf("expected 1 ingress summary for portal.dev.example.com, got: %+v", sumGF.Ingresses)
	}

	// 2. Brownfield StatefulSet with multiple Ingresses + Clone + Drift Backfill
	replicas := int32(2)
	pathPrefix := networkingv1.PathTypePrefix
	ingClass := "nginx"
	liveSts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "redis-cluster", Namespace: "cache"},
		Spec: appsv1.StatefulSetSpec{
			ServiceName: "redis-headless",
			Replicas:    &replicas,
			Selector:    &metav1.LabelSelector{MatchLabels: map[string]string{"app": "redis-cluster"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "redis-cluster"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "redis", Image: "redis:7.2"}},
				},
			},
		},
	}
	ing1 := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "redis-admin-a", Namespace: "cache"},
		Spec: networkingv1.IngressSpec{
			IngressClassName: &ingClass,
			Rules: []networkingv1.IngressRule{{
				Host: "redis-a.example.com",
				IngressRuleValue: networkingv1.IngressRuleValue{
					HTTP: &networkingv1.HTTPIngressRuleValue{
						Paths: []networkingv1.HTTPIngressPath{{
							Path:     "/",
							PathType: &pathPrefix,
							Backend:  networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "redis-headless", Port: networkingv1.ServiceBackendPort{Number: 6379}}},
						}},
					},
				},
			}},
		},
	}
	ing2 := ing1.DeepCopy()
	ing2.Name = "redis-admin-b"
	ing2.Spec.Rules[0].Host = "redis-b.example.com"

	bfSts, err := BuildBrownfieldStatefulSet(BrownfieldStatefulSetInput{
		Header:          HeaderMeta{EnvName: "dev", Namespace: "cache", AppName: "redis-cluster"},
		LiveStatefulSet: liveSts,
		Ingresses:       []*networkingv1.Ingress{ing1, ing2},
	})
	if err != nil {
		t.Fatalf("BuildBrownfieldStatefulSet with 2 ingresses: %v", err)
	}
	clonedSts, _, err := CloneEnvManifests(bfSts.Files, CloneEnvInput{
		Header:             HeaderMeta{EnvName: "prod", Namespace: "cache-prod", AppName: "redis-cluster"},
		TargetWorkloadName: "redis-cluster",
		TargetContainer:    "redis",
		TargetImage:        "redis:7.2.5",
	})
	if err != nil {
		t.Fatalf("CloneEnvManifests(StatefulSet): %v", err)
	}
	driftedSts := liveSts.DeepCopy()
	newRep := int32(4)
	driftedSts.Spec.Replicas = &newRep
	driftedSts.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "MAX_CLIENTS", Value: "5000"}}
	backfilledSts, _, diffSts, err := BackfillDriftWorkloadManifests(clonedSts, driftedSts, DriftBackfillOptions{
		Header:          HeaderMeta{EnvName: "prod", Namespace: "cache-prod", AppName: "redis-cluster"},
		TargetContainer: "redis",
	})
	if err != nil {
		t.Fatalf("BackfillDriftWorkloadManifests(StatefulSet): %v", err)
	}
	if diffSts == "" || backfilledSts["statefulset.yaml"] == "" {
		t.Fatalf("expected non-empty StatefulSet drift backfill diff")
	}

	// 3. CronJob Clone + Drift Backfill
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly-bill", Namespace: "fin"},
		Spec: batchv1.CronJobSpec{
			Schedule: "0 2 * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyOnFailure,
							Containers:    []corev1.Container{{Name: "worker", Image: "harbor.example.com/fin/bill:v1"}},
						},
					},
				},
			},
		},
	}
	bfCJ, err := BuildBrownfieldCronJob(BrownfieldCronJobInput{
		Header:      HeaderMeta{EnvName: "dev", Namespace: "fin", AppName: "nightly-bill"},
		LiveCronJob: cj,
	})
	if err != nil {
		t.Fatalf("BuildBrownfieldCronJob: %v", err)
	}
	clonedCJ, _, err := CloneEnvManifests(bfCJ.Files, CloneEnvInput{
		Header:             HeaderMeta{EnvName: "prod", Namespace: "fin-prod", AppName: "nightly-bill"},
		TargetWorkloadName: "nightly-bill",
		TargetContainer:    "worker",
		TargetImage:        "harbor.example.com/fin/bill:v2",
	})
	if err != nil {
		t.Fatalf("CloneEnvManifests(CronJob): %v", err)
	}
	driftedCJ := cj.DeepCopy()
	driftedCJ.Spec.Schedule = "30 3 * * *"
	_, _, diffCJ, err := BackfillDriftWorkloadManifests(clonedCJ, driftedCJ, DriftBackfillOptions{
		Header:          HeaderMeta{EnvName: "prod", Namespace: "fin-prod", AppName: "nightly-bill"},
		TargetContainer: "worker",
	})
	if err != nil {
		t.Fatalf("BackfillDriftWorkloadManifests(CronJob): %v", err)
	}
	if !strings.Contains(diffCJ, "30 3 * * *") {
		t.Fatalf("expected CronJob schedule update in backfill diff, got:\n%s", diffCJ)
	}
}
