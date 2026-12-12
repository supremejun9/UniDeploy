package k8s

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
)

// PodInfo Pod 列表项
type PodInfo struct {
	Name       string             `json:"name"`
	Namespace  string             `json:"namespace"`
	Status     string             `json:"status"` // Running / Pending / Failed / Succeeded / Unknown
	Reason     string             `json:"reason,omitempty"`
	IP         string             `json:"ip,omitempty"`
	Node       string             `json:"node"`
	Restarts   int32              `json:"restarts"`
	CreatedAt  time.Time          `json:"created_at"`
	Containers []ContainerSummary `json:"containers"`
	Labels     map[string]string  `json:"labels,omitempty"`
}

// ListPods 列出命名空间内的 Pod（namespace 为空串时查询全部命名空间；
// labelSelector 非空时下推到 API Server 过滤，如 app=demo-app-dev-demo）
func ListPods(ctx context.Context, kubeconfig []byte, namespace string, labelSelector ...string) ([]PodInfo, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	opts := metav1.ListOptions{}
	if len(labelSelector) > 0 && labelSelector[0] != "" {
		opts.LabelSelector = labelSelector[0]
	}
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("列出 Pod 失败: %w", err)
	}
	return podInfos(pods.Items), nil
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
	return podInfos(items), nil
}

func podInfos(pods []corev1.Pod) []PodInfo {
	out := make([]PodInfo, 0, len(pods))
	for _, pod := range pods {
		status, reason := podPhase(pod)
		out = append(out, PodInfo{
			Name:       pod.Name,
			Namespace:  pod.Namespace,
			Status:     status,
			Reason:     reason,
			IP:         pod.Status.PodIP,
			Node:       pod.Spec.NodeName,
			Restarts:   totalRestarts(pod),
			CreatedAt:  pod.CreationTimestamp.Time,
			Containers: podContainers(pod),
			Labels:     pod.Labels,
		})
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
	statuses := map[string]corev1.ContainerStatus{}
	for _, cs := range pod.Status.ContainerStatuses {
		statuses[cs.Name] = cs
	}
	out := make([]ContainerSummary, 0, len(pod.Spec.Containers))
	for _, cs := range pod.Spec.Containers {
		cn := ContainerSummary{Name: cs.Name, Image: cs.Image}
		if status, ok := statuses[cs.Name]; ok {
			cn.Ready = status.Ready
			cn.Restarts = status.RestartCount
			cn.State, cn.StateReason = containerState(status)
		}
		out = append(out, cn)
	}
	return out
}

// GetPodLogSince 读取 Pod 指定容器日志：sinceSeconds > 0 时返回最近 N 秒日志，否则取 tailLines 行
func GetPodLogSince(ctx context.Context, kubeconfig []byte, namespace string, pod string, container string, tailLines int64, sinceSeconds int64) (string, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return "", err
	}
	opts := &corev1.PodLogOptions{}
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
