package k8s

import (
	"context"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// DeploymentSummary Deployment/StatefulSet/CronJob 运行态摘要(实际副本与容器资源限制,只读运维视角)
type DeploymentSummary struct {
	Desired    int32                      `json:"desired"` // spec.replicas(未设置按 1)
	Ready      int32                      `json:"ready"`   // status.readyReplicas
	Suspended  bool                       `json:"suspended,omitempty"`
	Containers []DeploymentContainerLimit `json:"containers"`
}

type DeploymentContainerLimit struct {
	Name          string `json:"name"`
	CPURequest    string `json:"cpu_request,omitempty"`
	MemoryRequest string `json:"memory_request,omitempty"`
	CPULimit      string `json:"cpu_limit"`
	MemoryLimit   string `json:"memory_limit"`
}

func summarizeContainers(containers []corev1.Container) []DeploymentContainerLimit {
	out := make([]DeploymentContainerLimit, 0, len(containers))
	for _, c := range containers {
		item := DeploymentContainerLimit{Name: c.Name}
		if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			item.CPURequest = q.String()
		}
		if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			item.MemoryRequest = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			item.CPULimit = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			item.MemoryLimit = q.String()
		}
		out = append(out, item)
	}
	return out
}

func summarizeDeployment(d *appsv1.Deployment) *DeploymentSummary {
	out := &DeploymentSummary{Desired: 1, Ready: d.Status.ReadyReplicas}
	if d.Spec.Replicas != nil {
		out.Desired = *d.Spec.Replicas
	} else if d.Status.Replicas > 0 {
		out.Desired = d.Status.Replicas
	}
	out.Containers = summarizeContainers(d.Spec.Template.Spec.Containers)
	return out
}

func summarizeStatefulSet(s *appsv1.StatefulSet) *DeploymentSummary {
	out := &DeploymentSummary{Desired: 1, Ready: s.Status.ReadyReplicas}
	if s.Spec.Replicas != nil {
		out.Desired = *s.Spec.Replicas
	} else if s.Status.Replicas > 0 {
		out.Desired = s.Status.Replicas
	}
	out.Containers = summarizeContainers(s.Spec.Template.Spec.Containers)
	return out
}

func summarizeCronJob(cj *batchv1.CronJob) *DeploymentSummary {
	suspended := cj.Spec.Suspend != nil && *cj.Spec.Suspend
	active := int32(len(cj.Status.Active))
	out := &DeploymentSummary{
		Desired:    active,
		Ready:      active,
		Suspended:  suspended,
		Containers: summarizeContainers(cj.Spec.JobTemplate.Spec.Template.Spec.Containers),
	}
	return out
}

// GetWorkloadSummary 按工作负载类型（Deployment / StatefulSet / CronJob）读取实际运行态摘要。
func GetWorkloadSummary(ctx context.Context, kubeconfig []byte, namespace, workloadKind, name string) (*DeploymentSummary, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	return GetWorkloadSummaryWithClient(ctx, client, namespace, workloadKind, name)
}

// GetWorkloadSummaryWithClient 使用指定 kubernetes.Interface 按工作负载类型读取运行态摘要。
func GetWorkloadSummaryWithClient(ctx context.Context, client kubernetes.Interface, namespace, workloadKind, name string) (*DeploymentSummary, error) {
	switch strings.ToLower(strings.TrimSpace(workloadKind)) {
	case "statefulset", "sts":
		s, err := client.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return summarizeStatefulSet(s), nil
	case "cronjob", "cj":
		cj, err := client.BatchV1().CronJobs(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return summarizeCronJob(cj), nil
	default:
		d, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return summarizeDeployment(d), nil
	}
}

// GetDeploymentSummary 读取单个 Deployment 的副本数与容器 limits。
// 不存在时返回 k8s API 错误,调用方用 apierrors.IsNotFound 区分未部署。
func GetDeploymentSummary(ctx context.Context, kubeconfig []byte, namespace, name string) (*DeploymentSummary, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	d, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return summarizeDeployment(d), nil
}

// ListDeploymentSummaries 一次 LIST 命名空间内全部 Deployment 的副本数摘要,按名称索引。
// 列表接口批量装配用:同命名空间多应用时以一次 LIST 取代逐应用 GET;
// 应用不在结果中即视为未部署,与 GET 的 NotFound 语义对齐。
func ListDeploymentSummaries(ctx context.Context, kubeconfig []byte, namespace string) (map[string]*DeploymentSummary, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := client.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make(map[string]*DeploymentSummary, len(list.Items))
	for i := range list.Items {
		out[list.Items[i].Name] = summarizeDeployment(&list.Items[i])
	}
	return out, nil
}

// ListStatefulSetSummaries 一次 LIST 命名空间内全部 StatefulSet 的副本数摘要，按名称索引。
func ListStatefulSetSummaries(ctx context.Context, kubeconfig []byte, namespace string) (map[string]*DeploymentSummary, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := client.AppsV1().StatefulSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make(map[string]*DeploymentSummary, len(list.Items))
	for i := range list.Items {
		out[list.Items[i].Name] = summarizeStatefulSet(&list.Items[i])
	}
	return out, nil
}

// ListCronJobSummaries 一次 LIST 命名空间内全部 CronJob 的运行态摘要，按名称索引。
func ListCronJobSummaries(ctx context.Context, kubeconfig []byte, namespace string) (map[string]*DeploymentSummary, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := client.BatchV1().CronJobs(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make(map[string]*DeploymentSummary, len(list.Items))
	for i := range list.Items {
		out[list.Items[i].Name] = summarizeCronJob(&list.Items[i])
	}
	return out, nil
}
