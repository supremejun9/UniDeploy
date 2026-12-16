package k8s

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// argoInstanceLabel ArgoCD 默认追踪标签：值为其应用名
const argoInstanceLabel = "argocd.argoproj.io/instance"

// FindDeploymentByInstance 定位 ArgoCD 应用对应的 Deployment：
// 应用名直查优先，未命中回退 ArgoCD 追踪标签（工作负载名与应用名不一致的接管形态）
func FindDeploymentByInstance(ctx context.Context, kubeconfig []byte, namespace, appName string) (*appsv1.Deployment, error) {
	live, err := GetDeployment(ctx, kubeconfig, namespace, appName)
	if err == nil {
		return live, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, err
	}
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := client.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: argoInstanceLabel + "=" + appName,
	})
	if err != nil {
		return nil, err
	}
	if len(list.Items) == 0 {
		return nil, apierrors.NewNotFound(appsv1.Resource("deployments"), appName)
	}
	return &list.Items[0], nil
}
