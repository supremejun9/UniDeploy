package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestGetDeploymentSummary(t *testing.T) {
	replicas := int32(3)
	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "ns1"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: "app", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("500m"),
						corev1.ResourceMemory: resource.MustParse("1Gi"),
					}}},
					{Name: "sidecar"},
				}},
			},
		},
		Status: appsv1.DeploymentStatus{ReadyReplicas: 2, AvailableReplicas: 2},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/ns1/deployments/demo":
			_ = json.NewEncoder(w).Encode(dep)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	kubeconfig := []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: " + server.URL + "\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n")
	out, err := GetDeploymentSummary(context.Background(), kubeconfig, "ns1", "demo")
	if err != nil || out.Desired != 3 || out.Ready != 2 || len(out.Containers) != 2 ||
		out.Containers[0].CPULimit != "500m" || out.Containers[0].MemoryLimit != "1Gi" || out.Containers[1].CPULimit != "" {
		t.Fatalf("wrong summary: %+v %v", out, err)
	}
	if _, err := GetDeploymentSummary(context.Background(), kubeconfig, "ns1", "missing"); err == nil {
		t.Fatal("missing deployment should error (caller checks IsNotFound)")
	}
}

func TestGetDeploymentSummaryDefaultReplicas(t *testing.T) {
	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "bare", Namespace: "ns1"},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			},
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/apis/apps/v1/namespaces/ns1/deployments/bare" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(dep)
	}))
	defer server.Close()
	kubeconfig := []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: " + server.URL + "\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n")
	out, err := GetDeploymentSummary(context.Background(), kubeconfig, "ns1", "bare")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Desired != 1 || out.Ready != 0 || out.Available != 0 {
		t.Fatalf("wrong defaults: %+v", out)
	}
}
