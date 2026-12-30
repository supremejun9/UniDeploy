package service

import (
	"context"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestIngressExclusiveAndSanitizeGuardrails(t *testing.T) {
	pathType := networkingv1.PathTypePrefix

	// 1. 独占 Ingress：所有 rule path 均指向本应用 svcSet -> exclusive=true
	exclusiveIng := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "office-bpm",
			Namespace:  "kr-local",
			Finalizers: []string{"ingress.k8s.aws/resources"},
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{
				Host: "office-bpm.k8s-uat.bitv-ex.com",
				IngressRuleValue: networkingv1.IngressRuleValue{
					HTTP: &networkingv1.HTTPIngressRuleValue{
						Paths: []networkingv1.HTTPIngressPath{{
							Path:     "/",
							PathType: &pathType,
							Backend: networkingv1.IngressBackend{
								Service: &networkingv1.IngressServiceBackend{
									Name: "office-bpm",
									Port: networkingv1.ServiceBackendPort{Number: 80},
								},
							},
						}},
					},
				},
			}},
		},
	}
	ok, others := k8s.IngressExclusiveToServices(exclusiveIng, map[string]bool{"office-bpm": true})
	if !ok || len(others) != 0 {
		t.Fatalf("expected exclusive ingress, got ok=%v others=%v", ok, others)
	}

	// 2. 共享网关 Ingress：同时引用 office-bpm 与 pay-api -> exclusive=false，返回 pay-api
	sharedIng := exclusiveIng.DeepCopy()
	sharedIng.Name = "shared-gateway"
	sharedIng.Spec.Rules[0].HTTP.Paths = append(sharedIng.Spec.Rules[0].HTTP.Paths, networkingv1.HTTPIngressPath{
		Path:     "/pay",
		PathType: &pathType,
		Backend: networkingv1.IngressBackend{
			Service: &networkingv1.IngressServiceBackend{
				Name: "pay-api",
				Port: networkingv1.ServiceBackendPort{Number: 8080},
			},
		},
	})
	ok, others = k8s.IngressExclusiveToServices(sharedIng, map[string]bool{"office-bpm": true})
	if ok || len(others) != 1 || others[0] != "pay-api" {
		t.Fatalf("expected shared ingress blocked with other=[pay-api], got ok=%v others=%v", ok, others)
	}

	// 3. 外部 ArgoCD 托管冲突检查
	conflict := k8s.ExternalManagementConflict(metav1.ObjectMeta{
		Annotations: map[string]string{"argocd.argoproj.io/tracking-id": "gateway-shared:networking.k8s.io/Ingress:kr-local/office-bpm"},
	}, "office-bpm-uat")
	if !strings.Contains(conflict, "gateway-shared") {
		t.Fatalf("expected external ArgoCD conflict, got %q", conflict)
	}
	if same := k8s.ExternalManagementConflict(metav1.ObjectMeta{
		Annotations: map[string]string{"argocd.argoproj.io/tracking-id": "office-bpm-uat:networking.k8s.io/Ingress:kr-local/office-bpm"},
	}, "office-bpm-uat"); same != "" {
		t.Fatalf("same ArgoCD app should not conflict, got %q", same)
	}

	// 4. SanitizeService & SanitizeIngress 必须剥离 Finalizers 与运行时 IPFamilies
	ipPolicy := corev1.IPFamilyPolicySingleStack
	trafficPolicy := corev1.ServiceInternalTrafficPolicyCluster
	liveSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "office-bpm",
			Namespace:  "kr-local",
			Finalizers: []string{"service.kubernetes.io/load-balancer-cleanup"},
		},
		Spec: corev1.ServiceSpec{
			Type:                  corev1.ServiceTypeClusterIP,
			ClusterIP:             "10.96.10.22",
			ClusterIPs:            []string{"10.96.10.22"},
			IPFamilies:            []corev1.IPFamily{corev1.IPv4Protocol},
			IPFamilyPolicy:        &ipPolicy,
			InternalTrafficPolicy: &trafficPolicy,
			Selector:              map[string]string{"app": "office-bpm"},
			Ports: []corev1.ServicePort{{
				Name:       "http",
				Port:       80,
				TargetPort: intstr.FromInt32(8080),
			}},
		},
	}
	header := kustomize.HeaderMeta{EnvName: "uat", AppName: "office-bpm", Namespace: "kr-local"}
	cleanedSvc, svcYAML, err := kustomize.SanitizeService(liveSvc, header)
	if err != nil {
		t.Fatalf("SanitizeService failed: %v", err)
	}
	if len(cleanedSvc.Finalizers) != 0 || len(cleanedSvc.Spec.IPFamilies) != 0 || cleanedSvc.Spec.ClusterIP != "" {
		t.Fatalf("SanitizeService did not strip runtime fields: finalizers=%v ipFamilies=%v clusterIP=%q", cleanedSvc.Finalizers, cleanedSvc.Spec.IPFamilies, cleanedSvc.Spec.ClusterIP)
	}
	if strings.Contains(svcYAML, "finalizers") || strings.Contains(svcYAML, "ipFamilies") {
		t.Fatalf("cleaned service yaml still contains runtime fields:\n%s", svcYAML)
	}

	cleanedIng, ingYAML, err := kustomize.SanitizeIngress(exclusiveIng, header)
	if err != nil {
		t.Fatalf("SanitizeIngress failed: %v", err)
	}
	if len(cleanedIng.Finalizers) != 0 || strings.Contains(ingYAML, "finalizers") {
		t.Fatalf("SanitizeIngress did not strip finalizers:\n%s", ingYAML)
	}

	// 5. GitOps SummarizeServices / SummarizeIngresses 默认标注 source="gitops"
	svcSums := kustomize.SummarizeServices([]*corev1.Service{cleanedSvc})
	ingSums := kustomize.SummarizeIngresses([]*networkingv1.Ingress{cleanedIng})
	if len(svcSums) != 1 || svcSums[0].Source != "gitops" {
		t.Fatalf("expected gitops source on SummarizeServices, got %+v", svcSums)
	}
	if len(ingSums) != 1 || ingSums[0].Source != "gitops" {
		t.Fatalf("expected gitops source on SummarizeIngresses, got %+v", ingSums)
	}
	_ = context.Background()
}
