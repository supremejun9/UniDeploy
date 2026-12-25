package k8s

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WorkloadPod 树节点：Pod 及其容器状态
type WorkloadPod struct {
	Name           string             `json:"name"`
	Status         string             `json:"status"` // Running / Pending / Failed / Succeeded / Unknown
	Restarts       int32              `json:"restarts"`
	StartTime      *time.Time         `json:"start_time"`
	Containers     []ContainerSummary `json:"containers"`
	InitContainers []ContainerSummary `json:"init_containers"`
}

type ContainerSummary struct {
	Name               string   `json:"name"`
	Image              string   `json:"image"`
	Ready              bool     `json:"ready"`
	Restarts           int32    `json:"restarts"`
	State              string   `json:"state"` // Running / Waiting / Terminated
	StateReason        string   `json:"state_reason,omitempty"`
	ExitCode           *int32   `json:"exit_code,omitempty"`
	LastStateReason    string   `json:"last_state_reason,omitempty"`
	LastExitCode       *int32   `json:"last_exit_code,omitempty"`
	CPUUsageMilli      *int64   `json:"cpu_usage_milli,omitempty"`
	MemoryUsageBytes   *int64   `json:"memory_usage_bytes,omitempty"`
	CPURequestMilli    *int64   `json:"cpu_request_milli,omitempty"`
	MemoryRequestBytes *int64   `json:"memory_request_bytes,omitempty"`
	CPULimitMilli      *int64   `json:"cpu_limit_milli,omitempty"`
	MemoryLimitBytes   *int64   `json:"memory_limit_bytes,omitempty"`
	CPUUsagePercent    *float64 `json:"cpu_usage_percent,omitempty"`
	MemoryUsagePercent *float64 `json:"memory_usage_percent,omitempty"`
}

// WorkloadDeployment 树节点：Deployment 及其 Pods
type WorkloadDeployment struct {
	Name      string        `json:"name"`
	Replicas  int32         `json:"replicas"`
	Ready     int32         `json:"ready"`
	Available int32         `json:"available"`
	Pods      []WorkloadPod `json:"pods"`
}

// WorkloadTree 返回命名空间内 Deployment → Pod → Container 树（跳过 ReplicaSet 层）
func WorkloadTree(ctx context.Context, kubeconfig []byte, namespace string) ([]WorkloadDeployment, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}

	deployments, err := clientset.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("列出 Deployment 失败: %w", err)
	}
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("列出 Pod 失败: %w", err)
	}

	// Pod → Deployment 归属：通过 OwnerRef（ReplicaSet 名）反查 ReplicaSet 的 OwnerRef（Deployment uid）
	rsList, err := clientset.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("列出 ReplicaSet 失败: %w", err)
	}
	rsUIDToDeploy := map[string]string{}
	for _, rs := range rsList.Items {
		for _, ref := range rs.OwnerReferences {
			if ref.Kind == "Deployment" {
				rsUIDToDeploy[string(rs.UID)] = string(ref.UID)
			}
		}
	}
	podOwnerDeploy := func(pod corev1.Pod) string {
		for _, ref := range pod.OwnerReferences {
			if ref.Kind == "ReplicaSet" {
				if deployUID, ok := rsUIDToDeploy[string(ref.UID)]; ok {
					return deployUID
				}
			}
		}
		return ""
	}

	podStatus := func(pod corev1.Pod) string {
		// 与 pod.go 的 podPhase 保持同一套 kubectl 风格状态：等待原因直出、Terminating/Init:Error 显式区分
		if pod.DeletionTimestamp != nil {
			return "Terminating"
		}
		for _, cs := range pod.Status.InitContainerStatuses {
			if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
				return "Init:Error"
			}
			if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
				return cs.State.Waiting.Reason
			}
		}
		switch pod.Status.Phase {
		case corev1.PodRunning:
			// 以第一个容器（主容器）为准：仅主容器异常时状态跟随等待原因，
			// 避免 sidecar CrashLoop 把整体状态带偏
			if len(pod.Status.ContainerStatuses) > 0 {
				main := pod.Status.ContainerStatuses[0]
				if main.State.Waiting != nil && main.State.Waiting.Reason != "" {
					return main.State.Waiting.Reason
				}
			}
			return "Running"
		case corev1.PodPending:
			for _, cs := range pod.Status.ContainerStatuses {
				if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
					return cs.State.Waiting.Reason
				}
			}
			return "Pending"
		case corev1.PodFailed:
			if pod.Status.Reason != "" {
				return pod.Status.Reason
			}
			return "Failed"
		case corev1.PodSucceeded:
			return "Succeeded"
		default:
			return "Unknown"
		}
	}

	tree := make([]WorkloadDeployment, 0, len(deployments.Items))
	for _, deploy := range deployments.Items {
		node := WorkloadDeployment{
			Name:      deploy.Name,
			Replicas:  deploy.Status.Replicas,
			Ready:     deploy.Status.ReadyReplicas,
			Available: deploy.Status.AvailableReplicas,
			Pods:      []WorkloadPod{},
		}
		for _, pod := range pods.Items {
			if podOwnerDeploy(pod) != string(deploy.UID) {
				continue
			}
			pn := WorkloadPod{
				Name:           pod.Name,
				Status:         podStatus(pod),
				StartTime:      startTimeOf(pod),
				Restarts:       totalRestarts(pod),
				Containers:     summarizeContainerSpecs(pod.Spec.Containers, pod.Status.ContainerStatuses),
				InitContainers: summarizeContainerSpecs(pod.Spec.InitContainers, pod.Status.InitContainerStatuses),
			}
			node.Pods = append(node.Pods, pn)
		}
		tree = append(tree, node)
	}
	return tree, nil
}

func startTimeOf(pod corev1.Pod) *time.Time {
	if pod.Status.StartTime == nil {
		return nil
	}
	t := pod.Status.StartTime.Time
	return &t
}

func totalRestarts(pod corev1.Pod) int32 {
	var n int32
	for _, cs := range pod.Status.ContainerStatuses {
		n += cs.RestartCount
	}
	return n
}

func summarizeContainerSpecs(specs []corev1.Container, statusList []corev1.ContainerStatus) []ContainerSummary {
	statuses := make(map[string]corev1.ContainerStatus, len(statusList))
	for _, cs := range statusList {
		statuses[cs.Name] = cs
	}
	out := make([]ContainerSummary, 0, len(specs))
	for _, cs := range specs {
		cn := ContainerSummary{Name: cs.Name, Image: cs.Image}
		if status, ok := statuses[cs.Name]; ok {
			cn.Ready = status.Ready
			cn.Restarts = status.RestartCount
			cn.State, cn.StateReason = containerState(status)
			if status.State.Terminated != nil {
				code := status.State.Terminated.ExitCode
				cn.ExitCode = &code
			}
			if status.LastTerminationState.Terminated != nil {
				lastCode := status.LastTerminationState.Terminated.ExitCode
				cn.LastExitCode = &lastCode
				cn.LastStateReason = status.LastTerminationState.Terminated.Reason
				if cn.ExitCode == nil {
					cn.ExitCode = &lastCode
				}
			}
		}
		out = append(out, cn)
	}
	return out
}

func containerState(cs corev1.ContainerStatus) (string, string) {
	switch {
	case cs.State.Running != nil:
		return "Running", ""
	case cs.State.Waiting != nil:
		return "Waiting", cs.State.Waiting.Reason
	case cs.State.Terminated != nil:
		return "Terminated", cs.State.Terminated.Reason
	default:
		return "Unknown", ""
	}
}

// PodEvent Pod 事件（时间倒序）
type PodEvent struct {
	FirstSeen  time.Time `json:"first_seen"`
	LastSeen   time.Time `json:"last_seen"`
	Type       string    `json:"type"` // Normal / Warning
	Reason     string    `json:"reason"`
	Message    string    `json:"message"`
	Count      int32     `json:"count"`
	ObjectName string    `json:"object_name"`
}

// ListPodEvents 列出命名空间内（可选指定 Pod）的事件
func ListPodEvents(ctx context.Context, kubeconfig []byte, namespace string, podName string) ([]PodEvent, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	opts := metav1.ListOptions{}
	if podName != "" {
		opts.FieldSelector = fmt.Sprintf("involvedObject.name=%s", podName)
	}
	events, err := clientset.CoreV1().Events(namespace).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("查询事件失败: %w", err)
	}
	out := make([]PodEvent, 0, len(events.Items))
	for _, e := range events.Items {
		first := e.FirstTimestamp.Time
		if first.IsZero() {
			first = e.CreationTimestamp.Time
		}
		last := e.LastTimestamp.Time
		if last.IsZero() {
			last = first
		}
		out = append(out, PodEvent{
			FirstSeen:  first,
			LastSeen:   last,
			Type:       e.Type,
			Reason:     e.Reason,
			Message:    strings.TrimSpace(e.Message),
			Count:      e.Count,
			ObjectName: e.InvolvedObject.Name,
		})
	}
	// 最近在前
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].LastSeen.After(out[i].LastSeen) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out, nil
}

// IsPodLogInvalid 判定日志请求本身无效（容器不存在、Pod 已消失等 API Server 400）：
// 调用方应映射为用户可理解的校验错误，而非 500
func IsPodLogInvalid(err error) bool {
	var se *apierrors.StatusError
	return errors.As(err, &se) && se.ErrStatus.Code == http.StatusBadRequest
}

// GetPodLog 读取 Pod 指定容器最近 tailLines 行日志；previous=true 时读上一次容器
// 实例（崩溃前）的日志——CrashLoopBackOff 排障场景本次启动日志不含崩溃现场
func GetPodLog(ctx context.Context, kubeconfig []byte, namespace string, pod string, container string, tailLines int64, previous bool) (string, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return "", err
	}
	if tailLines <= 0 || tailLines > 5000 {
		tailLines = 1000
	}
	opts := &corev1.PodLogOptions{TailLines: &tailLines}
	if previous {
		opts.Previous = true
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
