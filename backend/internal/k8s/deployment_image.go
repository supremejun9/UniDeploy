package k8s

import (
	"context"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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

// DeploymentHasImageTag is a read-only fallback when ArgoCD omits status.summary.images
// for standard / PureGitOps deployments where only the target image tag (and optional repo) is tracked.
func DeploymentHasImageTag(ctx context.Context, kubeconfig []byte, namespace, name, repo, tag string, requireReady bool) (bool, error) {
	deployment, err := GetDeployment(ctx, kubeconfig, namespace, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return deploymentHasImageTag(deployment, repo, tag, requireReady), nil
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
	if image == "" {
		return false
	}
	return deploymentMatchesContainerImage(d, func(actual string) bool {
		return actual == image
	}, requireReady)
}

func deploymentHasImageTag(d *appsv1.Deployment, repo, tag string, requireReady bool) bool {
	if tag == "" {
		return false
	}
	return deploymentMatchesContainerImage(d, func(actual string) bool {
		tagged, _, _ := strings.Cut(strings.TrimSpace(actual), "@")
		if !strings.HasSuffix(tagged, ":"+tag) {
			return false
		}
		if repo == "" {
			return true
		}
		actualRepo := strings.TrimSuffix(tagged, ":"+tag)
		return actualRepo == repo
	}, requireReady)
}

func deploymentMatchesContainerImage(d *appsv1.Deployment, match func(string) bool, requireReady bool) bool {
	if d.Status.ObservedGeneration < d.Generation {
		return false
	}
	containers := d.Spec.Template.Spec.Containers
	matched := false
	foundNamed := false
	for _, c := range containers {
		if c.Name == d.Name {
			matched = match(c.Image)
			foundNamed = true
			break
		}
	}
	// 多容器存量纳管工作负载的主容器名常为 app/main/server（与 reverse.go 约定一致取 Containers[0]），
	// 未命中同名容器时回退首个容器，避免误把已就绪的新版本判为未收敛。
	if !foundNamed && len(containers) > 0 {
		matched = match(containers[0].Image)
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
