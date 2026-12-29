package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// ErrPodNotOwnedByDeployment 目标 Pod 不归属指定应用的工作负载（防同命名空间越权驱逐他人 Pod）
var ErrPodNotOwnedByDeployment = errors.New("目标 Pod 不属于当前应用工作负载")

// PodInfo Pod 列表项
type PodInfo struct {
	Name               string             `json:"name"`
	Namespace          string             `json:"namespace"`
	Status             string             `json:"status"` // Running / Pending / Failed / Succeeded / Unknown
	Reason             string             `json:"reason,omitempty"`
	IP                 string             `json:"ip,omitempty"`
	Node               string             `json:"node"`
	Restarts           int32              `json:"restarts"`
	CreatedAt          time.Time          `json:"created_at"`
	Containers         []ContainerSummary `json:"containers"`
	InitContainers     []ContainerSummary `json:"init_containers"`
	Labels             map[string]string  `json:"labels,omitempty"`
	CPUUsageMilli      *int64             `json:"cpu_usage_milli,omitempty"`
	MemoryUsageBytes   *int64             `json:"memory_usage_bytes,omitempty"`
	CPURequestMilli    *int64             `json:"cpu_request_milli,omitempty"`
	MemoryRequestBytes *int64             `json:"memory_request_bytes,omitempty"`
	CPULimitMilli      *int64             `json:"cpu_limit_milli,omitempty"`
	MemoryLimitBytes   *int64             `json:"memory_limit_bytes,omitempty"`
	CPUUsagePercent    *float64           `json:"cpu_usage_percent,omitempty"`
	MemoryUsagePercent *float64           `json:"memory_usage_percent,omitempty"`
}

// ListPods 列出命名空间内的 Pod（namespace 为空串时查询全部命名空间；
// labelSelector 非空时下推到 API Server 过滤，如 app=demo-app-dev-demo）
func ListPods(ctx context.Context, kubeconfig []byte, namespace string, labelSelector ...string) ([]PodInfo, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	return ListPodsWithClient(ctx, clientset, namespace, labelSelector...)
}

// ListPodsWithClient 使用指定 kubernetes.Interface 列出命名空间内的 Pod，
// 并最佳努力读取 metrics-server 实时水位（<=1.5s 超时，缺失/无权限时优雅降级不报错）。
func ListPodsWithClient(ctx context.Context, clientset kubernetes.Interface, namespace string, labelSelector ...string) ([]PodInfo, error) {
	opts := metav1.ListOptions{}
	if len(labelSelector) > 0 && labelSelector[0] != "" {
		opts.LabelSelector = labelSelector[0]
	}
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("列出 Pod 失败: %w", err)
	}
	var metrics map[string]PodUsageMetrics
	if len(pods.Items) > 0 {
		metrics, _ = FetchNamespacePodMetrics(ctx, clientset, namespace)
	}
	return podInfosWithMetrics(pods.Items, metrics), nil
}

// ListWorkloadPods 按工作负载类型（Deployment / StatefulSet / CronJob）严格沿控制器归属链列出 Pod。
func ListWorkloadPods(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName string) ([]PodInfo, error) {
	if namespace == "" || workloadName == "" {
		return nil, fmt.Errorf("工作负载命名空间和名称不能为空")
	}
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	return ListWorkloadPodsWithClient(ctx, clientset, namespace, workloadKind, workloadName)
}

// ListWorkloadPodsWithClient 使用指定 kubernetes.Interface 按工作负载类型（Deployment / StatefulSet / CronJob）
// 沿控制器 OwnerReference 归属链列出 Pod，禁止跨应用串显。
func ListWorkloadPodsWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, workloadKind, workloadName string) ([]PodInfo, error) {
	if namespace == "" || workloadName == "" {
		return nil, fmt.Errorf("工作负载命名空间和名称不能为空")
	}
	switch strings.ToLower(strings.TrimSpace(workloadKind)) {
	case "statefulset", "sts":
		return listStatefulSetPodsWithClient(ctx, clientset, namespace, workloadName)
	case "cronjob", "cj":
		return listCronJobPodsWithClient(ctx, clientset, namespace, workloadName)
	default:
		return ListDeploymentPodsWithClient(ctx, clientset, namespace, workloadName)
	}
}

func listStatefulSetPodsWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, name string) ([]PodInfo, error) {
	sts, err := clientset.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return []PodInfo{}, nil
		}
		return nil, fmt.Errorf("读取应用 StatefulSet 失败: %w", err)
	}
	if sts.UID == "" || sts.Spec.Selector == nil {
		return nil, fmt.Errorf("应用 StatefulSet 缺少 UID 或 Pod 选择器")
	}
	selector, err := metav1.LabelSelectorAsSelector(sts.Spec.Selector)
	if err != nil || selector.Empty() {
		return nil, fmt.Errorf("应用 StatefulSet 的 Pod 选择器无效")
	}
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return nil, fmt.Errorf("读取应用 Pod 失败: %w", err)
	}
	items := make([]corev1.Pod, 0, len(pods.Items))
	for _, pod := range pods.Items {
		owner := metav1.GetControllerOf(&pod)
		if owner != nil && owner.Kind == "StatefulSet" && owner.UID == sts.UID && selector.Matches(labels.Set(pod.Labels)) {
			items = append(items, pod)
		}
	}
	var metrics map[string]PodUsageMetrics
	if len(items) > 0 {
		metrics, _ = FetchNamespacePodMetrics(ctx, clientset, namespace)
	}
	return podInfosWithMetrics(items, metrics), nil
}

func listCronJobPodsWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, name string) ([]PodInfo, error) {
	cj, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return []PodInfo{}, nil
		}
		return nil, fmt.Errorf("读取应用 CronJob 失败: %w", err)
	}
	jobs, err := clientset.BatchV1().Jobs(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("读取应用 CronJob 关联 Job 失败: %w", err)
	}
	ownedJobs := make(map[types.UID]bool)
	for _, job := range jobs.Items {
		owner := metav1.GetControllerOf(&job)
		if owner != nil && owner.Kind == "CronJob" && owner.Name == cj.Name && (cj.UID == "" || owner.UID == cj.UID) && job.UID != "" {
			ownedJobs[job.UID] = true
		}
	}
	if len(ownedJobs) == 0 {
		return []PodInfo{}, nil
	}
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("读取应用 Pod 失败: %w", err)
	}
	items := make([]corev1.Pod, 0, len(pods.Items))
	for _, pod := range pods.Items {
		owner := metav1.GetControllerOf(&pod)
		if owner != nil && owner.Kind == "Job" && ownedJobs[owner.UID] {
			items = append(items, pod)
		}
	}
	var metrics map[string]PodUsageMetrics
	if len(items) > 0 {
		metrics, _ = FetchNamespacePodMetrics(ctx, clientset, namespace)
	}
	return podInfosWithMetrics(items, metrics), nil
}

// ListDeploymentPods follows Deployment → ReplicaSet → Pod controller ownership.
// Shared namespaces must never fall back to listing another application's Pods.
func ListDeploymentPods(ctx context.Context, kubeconfig []byte, namespace, deployment string) ([]PodInfo, error) {
	if namespace == "" || deployment == "" {
		return nil, fmt.Errorf("工作负载命名空间和名称不能为空")
	}
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	return ListDeploymentPodsWithClient(ctx, clientset, namespace, deployment)
}

// ListDeploymentPodsWithClient 使用指定 kubernetes.Interface 按 Deployment → ReplicaSet → Pod 归属链列出 Pod，
// 并最佳努力附加 metrics-server 实时 CPU/内存水位。
func ListDeploymentPodsWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, deployment string) ([]PodInfo, error) {
	if namespace == "" || deployment == "" {
		return nil, fmt.Errorf("工作负载命名空间和名称不能为空")
	}
	dep, err := clientset.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
	if err != nil {
		// Deployment 尚未下发（ArgoCD 首次同步前）或已被清理：按无 Pod 处理，
		// 事件/日志面板展示空态而非 500。
		if apierrors.IsNotFound(err) {
			return []PodInfo{}, nil
		}
		return nil, fmt.Errorf("读取应用 Deployment 失败: %w", err)
	}
	if dep.UID == "" || dep.Spec.Selector == nil {
		return nil, fmt.Errorf("应用 Deployment 缺少 UID 或 Pod 选择器")
	}
	selector, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil || selector.Empty() {
		return nil, fmt.Errorf("应用 Deployment 的 Pod 选择器无效")
	}
	opts := metav1.ListOptions{LabelSelector: selector.String()}
	replicas, err := clientset.AppsV1().ReplicaSets(namespace).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("读取应用 ReplicaSet 失败: %w", err)
	}
	owned := make(map[types.UID]bool)
	for _, rs := range replicas.Items {
		owner := metav1.GetControllerOf(&rs)
		if owner != nil && owner.Kind == "Deployment" && owner.UID == dep.UID && rs.UID != "" {
			owned[rs.UID] = true
		}
	}
	if len(owned) == 0 {
		return []PodInfo{}, nil
	}
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("读取应用 Pod 失败: %w", err)
	}
	items := make([]corev1.Pod, 0, len(pods.Items))
	for _, pod := range pods.Items {
		owner := metav1.GetControllerOf(&pod)
		if owner != nil && owner.Kind == "ReplicaSet" && owned[owner.UID] && selector.Matches(labels.Set(pod.Labels)) {
			items = append(items, pod)
		}
	}
	var metrics map[string]PodUsageMetrics
	if len(items) > 0 {
		metrics, _ = FetchNamespacePodMetrics(ctx, clientset, namespace)
	}
	return podInfosWithMetrics(items, metrics), nil
}

func podInfos(pods []corev1.Pod) []PodInfo {
	return podInfosWithMetrics(pods, nil)
}

func podInfosWithMetrics(pods []corev1.Pod, metrics map[string]PodUsageMetrics) []PodInfo {
	out := make([]PodInfo, 0, len(pods))
	for _, pod := range pods {
		status, reason := podPhase(pod)
		info := PodInfo{
			Name:           pod.Name,
			Namespace:      pod.Namespace,
			Status:         status,
			Reason:         reason,
			IP:             pod.Status.PodIP,
			Node:           pod.Spec.NodeName,
			Restarts:       totalRestarts(pod),
			CreatedAt:      pod.CreationTimestamp.Time,
			Containers:     podContainers(pod),
			InitContainers: podInitContainers(pod),
			Labels:         pod.Labels,
		}
		applyPodResourcesAndMetrics(pod, &info, metrics)
		out = append(out, info)
	}
	return out
}

// podPhase 以 kubectl get pods 的 STATUS 列为准返回细粒度状态：
// 容器 Waiting 时直接返回等待原因（CrashLoopBackOff/ImagePullBackOff/ContainerCreating 等），
// 而非笼统的 Running/Failed；reason 同步回填供告警横幅等按原因分派动作。
// 与 WorkloadTree 的 podStatus 保持同一套状态语义。
func podPhase(pod corev1.Pod) (string, string) {
	if pod.DeletionTimestamp != nil {
		return "Terminating", ""
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			return "Init:Error", ""
		}
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return cs.State.Waiting.Reason, cs.State.Waiting.Reason
		}
	}
	switch pod.Status.Phase {
	case corev1.PodRunning:
		// 仅主容器参与判定，避免 sidecar CrashLoop 把整体状态带偏
		if len(pod.Status.ContainerStatuses) > 0 {
			main := pod.Status.ContainerStatuses[0]
			if main.State.Waiting != nil && main.State.Waiting.Reason != "" {
				return main.State.Waiting.Reason, main.State.Waiting.Reason
			}
		}
		return "Running", ""
	case corev1.PodPending:
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
				return cs.State.Waiting.Reason, cs.State.Waiting.Reason
			}
		}
		return "Pending", ""
	case corev1.PodFailed:
		if pod.Status.Reason != "" {
			return pod.Status.Reason, ""
		}
		return "Failed", ""
	case corev1.PodSucceeded:
		return "Succeeded", ""
	default:
		return "Unknown", ""
	}
}

func podContainers(pod corev1.Pod) []ContainerSummary {
	return summarizeContainerSpecs(pod.Spec.Containers, pod.Status.ContainerStatuses)
}

func podInitContainers(pod corev1.Pod) []ContainerSummary {
	return summarizeContainerSpecs(pod.Spec.InitContainers, pod.Status.InitContainerStatuses)
}

// GetPodLogSince 读取 Pod 指定容器日志：sinceSeconds > 0 时返回最近 N 秒日志，否则取 tailLines 行
func GetPodLogSince(ctx context.Context, kubeconfig []byte, namespace string, pod string, container string, tailLines int64, sinceSeconds int64) (string, error) {
	return GetPodLogWithOptions(ctx, kubeconfig, namespace, pod, container, tailLines, sinceSeconds, false)
}

// GetPodLogWithOptions 支持 previous=true 获取上一次崩溃退出容器实例的现场堆栈日志。
func GetPodLogWithOptions(ctx context.Context, kubeconfig []byte, namespace string, pod string, container string, tailLines int64, sinceSeconds int64, previous bool) (string, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return "", err
	}
	opts := &corev1.PodLogOptions{Previous: previous}
	if sinceSeconds > 0 {
		if sinceSeconds > 3600 {
			sinceSeconds = 3600
		}
		opts.SinceSeconds = &sinceSeconds
	} else {
		if tailLines <= 0 || tailLines > 5000 {
			tailLines = 500
		}
		opts.TailLines = &tailLines
	}
	if container != "" {
		opts.Container = container
	}
	req := clientset.CoreV1().Pods(namespace).GetLogs(pod, opts)
	data, err := req.DoRaw(ctx)
	if err != nil {
		return "", fmt.Errorf("读取 Pod 日志失败: %w", err)
	}
	return string(data), nil
}

// DeleteWorkloadPod 按工作负载类型（Deployment / StatefulSet / CronJob）严格校验控制器归属链后驱逐单实例 Pod。
func DeleteWorkloadPod(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName, podName string) error {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return err
	}
	return DeleteWorkloadPodWithClient(ctx, clientset, namespace, workloadKind, workloadName, podName)
}

// DeleteWorkloadPodWithClient 使用给定的 kubernetes.Interface 按工作负载类型校验归属并驱逐单实例 Pod。
func DeleteWorkloadPodWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, workloadKind, workloadName, podName string) error {
	switch strings.ToLower(strings.TrimSpace(workloadKind)) {
	case "statefulset", "sts":
		return deleteStatefulSetPodWithClient(ctx, clientset, namespace, workloadName, podName)
	case "cronjob", "cj":
		return deleteCronJobPodWithClient(ctx, clientset, namespace, workloadName, podName)
	default:
		return DeleteDeploymentPodWithClient(ctx, clientset, namespace, workloadName, podName)
	}
}

func deleteStatefulSetPodWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, name, podName string) error {
	namespace = strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	podName = strings.TrimSpace(podName)
	if namespace == "" || name == "" || podName == "" {
		return fmt.Errorf("命名空间、工作负载名与 Pod 名称均不能为空")
	}
	sts, err := clientset.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ErrPodNotOwnedByDeployment
		}
		return fmt.Errorf("读取应用 StatefulSet 失败: %w", err)
	}
	if sts.Spec.Selector == nil {
		return ErrPodNotOwnedByDeployment
	}
	selector, err := metav1.LabelSelectorAsSelector(sts.Spec.Selector)
	if err != nil || selector.Empty() {
		return ErrPodNotOwnedByDeployment
	}
	pod, err := clientset.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if !selector.Matches(labels.Set(pod.Labels)) {
		return ErrPodNotOwnedByDeployment
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "StatefulSet" || owner.Name != sts.Name || (sts.UID != "" && owner.UID != sts.UID) {
		return ErrPodNotOwnedByDeployment
	}
	return clientset.CoreV1().Pods(namespace).Delete(ctx, podName, metav1.DeleteOptions{})
}

func deleteCronJobPodWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, name, podName string) error {
	namespace = strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	podName = strings.TrimSpace(podName)
	if namespace == "" || name == "" || podName == "" {
		return fmt.Errorf("命名空间、工作负载名与 Pod 名称均不能为空")
	}
	cj, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ErrPodNotOwnedByDeployment
		}
		return fmt.Errorf("读取应用 CronJob 失败: %w", err)
	}
	pod, err := clientset.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "Job" {
		return ErrPodNotOwnedByDeployment
	}
	job, err := clientset.BatchV1().Jobs(namespace).Get(ctx, owner.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ErrPodNotOwnedByDeployment
		}
		return fmt.Errorf("读取应用 Job 失败: %w", err)
	}
	jobOwner := metav1.GetControllerOf(job)
	if jobOwner == nil || jobOwner.Kind != "CronJob" || jobOwner.Name != cj.Name || (cj.UID != "" && jobOwner.UID != cj.UID) {
		return ErrPodNotOwnedByDeployment
	}
	return clientset.CoreV1().Pods(namespace).Delete(ctx, podName, metav1.DeleteOptions{})
}

// DeleteDeploymentPod 安全驱逐重建指定应用 Deployment 所属的单实例 Pod：
// 严格校验 Pod 标签匹配 Deployment Selector 且 OwnerReference ReplicaSet 链路归属该 Deployment，
// 严禁越权删除同 Namespace 下其他应用的 Pod。
func DeleteDeploymentPod(ctx context.Context, kubeconfig []byte, namespace, deployment, podName string) error {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return err
	}
	return DeleteDeploymentPodWithClient(ctx, clientset, namespace, deployment, podName)
}

// DeleteDeploymentPodWithClient 使用给定的 kubernetes.Interface 校验归属并驱逐单实例 Pod。
func DeleteDeploymentPodWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, deployment, podName string) error {
	namespace = strings.TrimSpace(namespace)
	deployment = strings.TrimSpace(deployment)
	podName = strings.TrimSpace(podName)
	if namespace == "" || deployment == "" || podName == "" {
		return fmt.Errorf("命名空间、工作负载名与 Pod 名称均不能为空")
	}
	dep, err := clientset.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ErrPodNotOwnedByDeployment
		}
		return fmt.Errorf("读取应用 Deployment 失败: %w", err)
	}
	if dep.Spec.Selector == nil {
		return ErrPodNotOwnedByDeployment
	}
	selector, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil || selector.Empty() {
		return ErrPodNotOwnedByDeployment
	}
	pod, err := clientset.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if !selector.Matches(labels.Set(pod.Labels)) {
		return ErrPodNotOwnedByDeployment
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "ReplicaSet" || !strings.HasPrefix(owner.Name, deployment+"-") {
		return ErrPodNotOwnedByDeployment
	}
	rs, err := clientset.AppsV1().ReplicaSets(namespace).Get(ctx, owner.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ErrPodNotOwnedByDeployment
		}
		return fmt.Errorf("读取应用 ReplicaSet 失败: %w", err)
	}
	rsOwner := metav1.GetControllerOf(rs)
	if rsOwner == nil || rsOwner.Kind != "Deployment" || rsOwner.Name != dep.Name || (dep.UID != "" && rsOwner.UID != dep.UID) {
		return ErrPodNotOwnedByDeployment
	}
	return clientset.CoreV1().Pods(namespace).Delete(ctx, podName, metav1.DeleteOptions{})
}
