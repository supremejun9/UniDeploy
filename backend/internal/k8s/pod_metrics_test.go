package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestParsePodMetricsList_UnitsAndMultiContainer(t *testing.T) {
	raw := []byte(`{
		"kind": "PodMetricsList",
		"apiVersion": "metrics.k8s.io/v1beta1",
		"items": [
			{
				"metadata": {"name": "order-abc", "namespace": "prod"},
				"containers": [
					{"name": "app", "usage": {"cpu": "125000000n", "memory": "512Mi"}},
					{"name": "sidecar", "usage": {"cpu": "250m", "memory": "256Ki"}}
				]
			},
			{
				"metadata": {"name": "worker-xyz", "namespace": "prod"},
				"containers": [
					{"name": "worker", "usage": {"cpu": "1", "memory": "134217728"}},
					{"name": "cache", "usage": {"cpu": "500m", "memory": "1Gi"}}
				]
			}
		]
	}`)

	got, err := ParsePodMetricsList(raw)
	if err != nil {
		t.Fatalf("ParsePodMetricsList failed: %v", err)
	}

	order, ok := lookupPodMetrics(got, "prod", "order-abc")
	if !ok {
		t.Fatal("missing metrics for prod/order-abc")
	}
	// 125000000n = 125m, 250m = 250m => total 375m
	if order.CPUUsageMilli != 375 {
		t.Fatalf("order CPUUsageMilli = %d, want 375", order.CPUUsageMilli)
	}
	wantOrderMem := int64(512*1024*1024 + 256*1024)
	if order.MemoryUsageBytes != wantOrderMem {
		t.Fatalf("order MemoryUsageBytes = %d, want %d", order.MemoryUsageBytes, wantOrderMem)
	}
	if order.Containers["app"].CPUUsageMilli != 125 || order.Containers["app"].MemoryUsageBytes != 512*1024*1024 {
		t.Fatalf("unexpected app container metrics: %+v", order.Containers["app"])
	}
	if order.Containers["sidecar"].CPUUsageMilli != 250 || order.Containers["sidecar"].MemoryUsageBytes != 256*1024 {
		t.Fatalf("unexpected sidecar container metrics: %+v", order.Containers["sidecar"])
	}

	worker, ok := lookupPodMetrics(got, "prod", "worker-xyz")
	if !ok {
		t.Fatal("missing metrics for prod/worker-xyz")
	}
	// 1 core (1000m) + 500m = 1500m
	if worker.CPUUsageMilli != 1500 {
		t.Fatalf("worker CPUUsageMilli = %d, want 1500", worker.CPUUsageMilli)
	}
	wantWorkerMem := int64(134217728 + 1024*1024*1024)
	if worker.MemoryUsageBytes != wantWorkerMem {
		t.Fatalf("worker MemoryUsageBytes = %d, want %d", worker.MemoryUsageBytes, wantWorkerMem)
	}
}

func TestApplyPodResourcesAndMetrics_PercentagePriorityAndRounding(t *testing.T) {
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "uat"},
		Spec: corev1.PodSpec{
			// initContainer 配额不应混入业务容器聚合
			InitContainers: []corev1.Container{
				{
					Name: "init-db",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("500m"),
							corev1.ResourceMemory: resource.MustParse("512Mi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
					},
				},
			},
			Containers: []corev1.Container{
				{
					Name: "main",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("200m"),
							corev1.ResourceMemory: resource.MustParse("256Mi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("600m"),
							corev1.ResourceMemory: resource.MustParse("512Mi"),
						},
					},
				},
				{
					// 无 limit 时应回退使用 request 作为分母
					Name: "metrics-agent",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("100m"),
							corev1.ResourceMemory: resource.MustParse("128Mi"),
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	metrics := map[string]PodUsageMetrics{
		"uat/api-1": {
			Namespace:        "uat",
			Name:             "api-1",
			CPUUsageMilli:    250,
			MemoryUsageBytes: 320 * 1024 * 1024,
			Containers: map[string]ContainerUsageMetrics{
				"main":          {CPUUsageMilli: 200, MemoryUsageBytes: 256 * 1024 * 1024},
				"metrics-agent": {CPUUsageMilli: 50, MemoryUsageBytes: 64 * 1024 * 1024},
			},
		},
	}

	infos := podInfosWithMetrics([]corev1.Pod{pod}, metrics)
	if len(infos) != 1 {
		t.Fatalf("len(infos) = %d, want 1", len(infos))
	}
	info := infos[0]

	// Pod 汇总只含业务容器: CPU req=300m, lim=600m; Mem req=384Mi, lim=512Mi
	if info.CPURequestMilli == nil || *info.CPURequestMilli != 300 {
		t.Fatalf("Pod CPURequestMilli = %v, want 300", info.CPURequestMilli)
	}
	if info.CPULimitMilli == nil || *info.CPULimitMilli != 600 {
		t.Fatalf("Pod CPULimitMilli = %v, want 600", info.CPULimitMilli)
	}
	if info.MemoryRequestBytes == nil || *info.MemoryRequestBytes != 384*1024*1024 {
		t.Fatalf("Pod MemoryRequestBytes = %v, want %d", info.MemoryRequestBytes, 384*1024*1024)
	}
	if info.MemoryLimitBytes == nil || *info.MemoryLimitBytes != 512*1024*1024 {
		t.Fatalf("Pod MemoryLimitBytes = %v, want %d", info.MemoryLimitBytes, 512*1024*1024)
	}
	// Pod 百分比优先 limit: CPU = 250 / 600 * 100 = 41.7%, Mem = 320 / 512 * 100 = 62.5%
	if info.CPUUsagePercent == nil || *info.CPUUsagePercent != 41.7 {
		t.Fatalf("Pod CPUUsagePercent = %v, want 41.7", info.CPUUsagePercent)
	}
	if info.MemoryUsagePercent == nil || *info.MemoryUsagePercent != 62.5 {
		t.Fatalf("Pod MemoryUsagePercent = %v, want 62.5", info.MemoryUsagePercent)
	}

	// main 容器: CPU = 200 / 600 = 33.3%, Mem = 256 / 512 = 50.0%
	main := info.Containers[0]
	if main.CPUUsagePercent == nil || *main.CPUUsagePercent != 33.3 {
		t.Fatalf("main CPUUsagePercent = %v, want 33.3", main.CPUUsagePercent)
	}
	if main.MemoryUsagePercent == nil || *main.MemoryUsagePercent != 50.0 {
		t.Fatalf("main MemoryUsagePercent = %v, want 50.0", main.MemoryUsagePercent)
	}

	// metrics-agent 容器无 limit，回退 request: CPU = 50 / 100 = 50.0%, Mem = 64 / 128 = 50.0%
	agent := info.Containers[1]
	if agent.CPULimitMilli != nil || agent.MemoryLimitBytes != nil {
		t.Fatalf("agent should have nil limits, got cpu=%v mem=%v", agent.CPULimitMilli, agent.MemoryLimitBytes)
	}
	if agent.CPUUsagePercent == nil || *agent.CPUUsagePercent != 50.0 {
		t.Fatalf("agent CPUUsagePercent = %v, want 50.0", agent.CPUUsagePercent)
	}
	if agent.MemoryUsagePercent == nil || *agent.MemoryUsagePercent != 50.0 {
		t.Fatalf("agent MemoryUsagePercent = %v, want 50.0", agent.MemoryUsagePercent)
	}
}

func newFakeK8sClientsetWithMetricsHandler(t *testing.T, metricsHandler http.HandlerFunc) kubernetes.Interface {
	t.Helper()
	podList := corev1.PodList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
		Items: []corev1.Pod{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "web-0", Namespace: "demo"},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "web",
							Image: "nginx:1.25",
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("100m"),
									corev1.ResourceMemory: resource.MustParse("128Mi"),
								},
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("500m"),
									corev1.ResourceMemory: resource.MustParse("256Mi"),
								},
							},
						},
					},
				},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/namespaces/demo/pods":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(podList)
		case "/apis/metrics.k8s.io/v1beta1/namespaces/demo/pods":
			metricsHandler(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig failed: %v", err)
	}
	return cs
}

func TestListPodsWithClient_MetricsSuccessAndGracefulDegradation(t *testing.T) {
	t.Run("metrics available", func(t *testing.T) {
		cs := newFakeK8sClientsetWithMetricsHandler(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"items": [{
					"metadata": {"name": "web-0", "namespace": "demo"},
					"containers": [{"name": "web", "usage": {"cpu": "250000000n", "memory": "128Mi"}}]
				}]
			}`))
		})

		pods, err := ListPodsWithClient(context.Background(), cs, "demo")
		if err != nil {
			t.Fatalf("ListPodsWithClient failed: %v", err)
		}
		if len(pods) != 1 {
			t.Fatalf("len(pods) = %d, want 1", len(pods))
		}
		if pods[0].CPUUsageMilli == nil || *pods[0].CPUUsageMilli != 250 {
			t.Fatalf("CPUUsageMilli = %v, want 250", pods[0].CPUUsageMilli)
		}
		if pods[0].CPUUsagePercent == nil || *pods[0].CPUUsagePercent != 50.0 {
			t.Fatalf("CPUUsagePercent = %v, want 50.0", pods[0].CPUUsagePercent)
		}
		if pods[0].MemoryUsagePercent == nil || *pods[0].MemoryUsagePercent != 50.0 {
			t.Fatalf("MemoryUsagePercent = %v, want 50.0", pods[0].MemoryUsagePercent)
		}
	})

	t.Run("404 metrics-server not installed degrades silently", func(t *testing.T) {
		cs := newFakeK8sClientsetWithMetricsHandler(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Failure","code":404}`))
		})

		pods, err := ListPodsWithClient(context.Background(), cs, "demo")
		if err != nil {
			t.Fatalf("ListPodsWithClient must not fail on 404 metrics-server: %v", err)
		}
		if len(pods) != 1 {
			t.Fatalf("len(pods) = %d, want 1", len(pods))
		}
		if pods[0].CPUUsageMilli != nil || pods[0].MemoryUsageBytes != nil || pods[0].CPUUsagePercent != nil {
			t.Fatalf("usage fields should be nil on 404 degradation: %+v", pods[0])
		}
		// Requests/Limits 仍应正常填充
		if pods[0].CPURequestMilli == nil || *pods[0].CPURequestMilli != 100 {
			t.Fatalf("CPURequestMilli should still be populated: %v", pods[0].CPURequestMilli)
		}
	})

	t.Run("403 RBAC forbidden degrades silently", func(t *testing.T) {
		cs := newFakeK8sClientsetWithMetricsHandler(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Failure","code":403}`))
		})

		pods, err := ListPodsWithClient(context.Background(), cs, "demo")
		if err != nil {
			t.Fatalf("ListPodsWithClient must not fail on 403 RBAC: %v", err)
		}
		if len(pods) != 1 || pods[0].CPUUsageMilli != nil {
			t.Fatalf("unexpected pods on 403 degradation: %+v", pods)
		}
	})

	t.Run("slow metrics server >1.5s aborts automatically without blocking list", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })

		cs := newFakeK8sClientsetWithMetricsHandler(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(5 * time.Second):
			case <-r.Context().Done():
			case <-release:
			}
		})

		start := time.Now()
		pods, err := ListPodsWithClient(context.Background(), cs, "demo")
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("ListPodsWithClient must not fail on slow metrics-server: %v", err)
		}
		if len(pods) != 1 {
			t.Fatalf("len(pods) = %d, want 1", len(pods))
		}
		if pods[0].CPUUsageMilli != nil || pods[0].MemoryUsageBytes != nil {
			t.Fatalf("usage fields should be nil on timeout: %+v", pods[0])
		}
		// 应在 1.5s 超时附近放弃，绝不等待 5s
		if elapsed > 2800*time.Millisecond {
			t.Fatalf("slow metrics-server blocked too long: %v", elapsed)
		}
	})
}
