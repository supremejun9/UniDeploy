package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes"
)

// PodMetricsTimeout 读取 metrics.k8s.io/v1beta1 实时指标的独立超时上限（严守 <=1.5s 不阻塞 Pod 列表）。
const PodMetricsTimeout = 1500 * time.Millisecond

// ContainerUsageMetrics 单个容器的实时 CPU/内存用量
type ContainerUsageMetrics struct {
	CPUUsageMilli    int64
	MemoryUsageBytes int64
}

// PodUsageMetrics 单个 Pod 及其各容器的实时 CPU/内存用量
type PodUsageMetrics struct {
	Namespace        string
	Name             string
	CPUUsageMilli    int64
	MemoryUsageBytes int64
	Containers       map[string]ContainerUsageMetrics
}

type podMetricsListResponse struct {
	Items []podMetricsItem `json:"items"`
}

type podMetricsItem struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Containers []containerMetricsItem `json:"containers"`
}

type containerMetricsItem struct {
	Name  string `json:"name"`
	Usage struct {
		CPU    string `json:"cpu"`
		Memory string `json:"memory"`
	} `json:"usage"`
}

// FetchNamespacePodMetrics 以 <=1.5s 独立超时子 context 最佳努力读取命名空间（为空时全集群）实时 PodMetrics：
// 若集群未安装 metrics-server(404)、RBAC 无权限(403)、请求超时(>1.5s)或返回异常报文，
// 一律静默返回 nil, nil，绝不阻塞或报错 Pod 列表。
func FetchNamespacePodMetrics(ctx context.Context, clientset kubernetes.Interface, namespace string) (map[string]PodUsageMetrics, error) {
	if clientset == nil || clientset.Discovery() == nil {
		return nil, nil
	}
	restClient := clientset.Discovery().RESTClient()
	if restClient == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	metricsCtx, cancel := context.WithTimeout(ctx, PodMetricsTimeout)
	defer cancel()

	ns := strings.TrimSpace(namespace)
	path := "/apis/metrics.k8s.io/v1beta1/pods"
	if ns != "" {
		path = "/apis/metrics.k8s.io/v1beta1/namespaces/" + url.PathEscape(ns) + "/pods"
	}

	raw, err := restClient.Get().AbsPath(path).DoRaw(metricsCtx)
	if err != nil {
		// 优雅降级：404（未安装 metrics-server）/ 403（无 RBAC 权限）/ 超时 / 网络失败均静默置空
		return nil, nil
	}

	parsed, err := ParsePodMetricsList(raw)
	if err != nil {
		return nil, nil
	}
	return parsed, nil
}

// ParsePodMetricsList 解析 Kubernetes metrics.k8s.io/v1beta1 PodMetricsList JSON，
// 使用 resource.ParseQuantity 精确换算 CPU 为毫核（MilliValue）及内存为字节（Value）。
func ParsePodMetricsList(raw []byte) (map[string]PodUsageMetrics, error) {
	var list podMetricsListResponse
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("解析 PodMetricsList 失败: %w", err)
	}
	if len(list.Items) == 0 {
		return map[string]PodUsageMetrics{}, nil
	}

	result := make(map[string]PodUsageMetrics, len(list.Items))
	for _, item := range list.Items {
		podName := strings.TrimSpace(item.Metadata.Name)
		if podName == "" {
			continue
		}
		podNS := strings.TrimSpace(item.Metadata.Namespace)
		containers := make(map[string]ContainerUsageMetrics, len(item.Containers))
		var totalCPU, totalMem int64

		for _, c := range item.Containers {
			var cpuMilli, memBytes int64
			if cpuRaw := strings.TrimSpace(c.Usage.CPU); cpuRaw != "" {
				if q, err := resource.ParseQuantity(cpuRaw); err == nil {
					cpuMilli = q.MilliValue()
				}
			}
			if memRaw := strings.TrimSpace(c.Usage.Memory); memRaw != "" {
				if q, err := resource.ParseQuantity(memRaw); err == nil {
					memBytes = q.Value()
				}
			}
			totalCPU += cpuMilli
			totalMem += memBytes
			if c.Name != "" {
				containers[c.Name] = ContainerUsageMetrics{
					CPUUsageMilli:    cpuMilli,
					MemoryUsageBytes: memBytes,
				}
			}
		}

		usage := PodUsageMetrics{
			Namespace:        podNS,
			Name:             podName,
			CPUUsageMilli:    totalCPU,
			MemoryUsageBytes: totalMem,
			Containers:       containers,
		}
		result[podMetricsKey(podNS, podName)] = usage
	}
	return result, nil
}

func podMetricsKey(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}

func lookupPodMetrics(metrics map[string]PodUsageMetrics, namespace, name string) (PodUsageMetrics, bool) {
	if len(metrics) == 0 {
		return PodUsageMetrics{}, false
	}
	if m, ok := metrics[podMetricsKey(namespace, name)]; ok {
		return m, true
	}
	if m, ok := metrics[name]; ok {
		return m, true
	}
	return PodUsageMetrics{}, false
}

// applyPodResourcesAndMetrics 汇总 Pod 所有业务容器（不含 initContainers）的 Requests/Limits，
// 并结合实时指标计算容器级与 Pod 级 CPU/内存水位百分比（优先 usage/limit*100，无 limit 回退 usage/request*100，保留 1 位小数）。
func applyPodResourcesAndMetrics(pod corev1.Pod, info *PodInfo, metrics map[string]PodUsageMetrics) {
	if info == nil {
		return
	}
	specByName := make(map[string]corev1.Container, len(pod.Spec.Containers))
	for _, spec := range pod.Spec.Containers {
		specByName[spec.Name] = spec
	}

	podUsage, hasPodUsage := lookupPodMetrics(metrics, pod.Namespace, pod.Name)

	var (
		sumCPUReq, sumMemReq, sumCPULim, sumMemLim int64
		hasCPUReq, hasMemReq, hasCPULim, hasMemLim bool
	)

	for i := range info.Containers {
		cn := &info.Containers[i]
		if spec, ok := specByName[cn.Name]; ok {
			if q, ok := spec.Resources.Requests[corev1.ResourceCPU]; ok && !q.IsZero() {
				v := q.MilliValue()
				cn.CPURequestMilli = &v
				sumCPUReq += v
				hasCPUReq = true
			}
			if q, ok := spec.Resources.Requests[corev1.ResourceMemory]; ok && !q.IsZero() {
				v := q.Value()
				cn.MemoryRequestBytes = &v
				sumMemReq += v
				hasMemReq = true
			}
			if q, ok := spec.Resources.Limits[corev1.ResourceCPU]; ok && !q.IsZero() {
				v := q.MilliValue()
				cn.CPULimitMilli = &v
				sumCPULim += v
				hasCPULim = true
			}
			if q, ok := spec.Resources.Limits[corev1.ResourceMemory]; ok && !q.IsZero() {
				v := q.Value()
				cn.MemoryLimitBytes = &v
				sumMemLim += v
				hasMemLim = true
			}
		}

		if hasPodUsage {
			if cu, ok := podUsage.Containers[cn.Name]; ok {
				cpuUsage := cu.CPUUsageMilli
				memUsage := cu.MemoryUsageBytes
				cn.CPUUsageMilli = &cpuUsage
				cn.MemoryUsageBytes = &memUsage
				cn.CPUUsagePercent = calcUsagePercent(cpuUsage, cn.CPULimitMilli, cn.CPURequestMilli)
				cn.MemoryUsagePercent = calcUsagePercent(memUsage, cn.MemoryLimitBytes, cn.MemoryRequestBytes)
			}
		}
	}

	if hasCPUReq {
		info.CPURequestMilli = &sumCPUReq
	}
	if hasMemReq {
		info.MemoryRequestBytes = &sumMemReq
	}
	if hasCPULim {
		info.CPULimitMilli = &sumCPULim
	}
	if hasMemLim {
		info.MemoryLimitBytes = &sumMemLim
	}

	if hasPodUsage {
		podCPU := podUsage.CPUUsageMilli
		podMem := podUsage.MemoryUsageBytes
		info.CPUUsageMilli = &podCPU
		info.MemoryUsageBytes = &podMem
		info.CPUUsagePercent = calcUsagePercent(podCPU, info.CPULimitMilli, info.CPURequestMilli)
		info.MemoryUsagePercent = calcUsagePercent(podMem, info.MemoryLimitBytes, info.MemoryRequestBytes)
	}
}

// calcUsagePercent 计算资源使用率百分比：优先 usage / limit * 100，无有效 limit 时回退 usage / request * 100，保留 1 位小数。
func calcUsagePercent(usage int64, limit *int64, request *int64) *float64 {
	var denom int64
	if limit != nil && *limit > 0 {
		denom = *limit
	} else if request != nil && *request > 0 {
		denom = *request
	} else {
		return nil
	}
	pct := math.Round((float64(usage)/float64(denom))*1000) / 10
	return &pct
}
