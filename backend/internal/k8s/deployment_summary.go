package k8s

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DeploymentSummary Deployment 运行态摘要(实际副本与容器资源限制,只读运维视角)
type DeploymentSummary struct {
	Desired    int32                      `json:"desired"`   // spec.replicas(未设置按 1)
	Ready      int32                      `json:"ready"`     // status.readyReplicas
	Available  int32                      `json:"available"` // status.availableReplicas
	Containers []DeploymentContainerLimit `json:"containers"`
}

type DeploymentContainerLimit struct {
	Name        string `json:"name"`
	CPULimit    string `json:"cpu_limit"`
	MemoryLimit string `json:"memory_limit"`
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
	out := &DeploymentSummary{Desired: 1, Ready: d.Status.ReadyReplicas, Available: d.Status.AvailableReplicas}
	if d.Spec.Replicas != nil {
		out.Desired = *d.Spec.Replicas
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		item := DeploymentContainerLimit{Name: c.Name}
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			item.CPULimit = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			item.MemoryLimit = q.String()
		}
		out.Containers = append(out.Containers, item)
	}
	return out, nil
}
