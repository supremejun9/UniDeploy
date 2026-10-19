package k8s

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DeploymentHasImage is a read-only fallback when ArgoCD omits summary.images.
func DeploymentHasImage(ctx context.Context, kubeconfig []byte, namespace, name, image string, requireReady bool) (bool, error) {
	deployment, err := GetDeployment(ctx, kubeconfig, namespace, name)
	if err != nil {
		return false, err
	}
	return deploymentHasImage(deployment, image, requireReady), nil
}

// GetDeployment 读取单个 Deployment 完整对象（不存在返回 k8s API 原生错误）
func GetDeployment(ctx context.Context, kubeconfig []byte, namespace, name string) (*appsv1.Deployment, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	return client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
}

func deploymentHasImage(d *appsv1.Deployment, image string, requireReady bool) bool {
	if image == "" || d.Status.ObservedGeneration < d.Generation {
		return false
	}
	containers := d.Spec.Template.Spec.Containers
	matched := false
	for _, c := range containers {
		if c.Name == d.Name || len(containers) == 1 {
			matched = c.Image == image
			break
		}
	}
	if !matched || !requireReady {
		return matched
	}
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	return d.Status.UpdatedReplicas == desired && d.Status.ReadyReplicas == desired && d.Status.AvailableReplicas == desired && d.Status.Replicas == desired
}
