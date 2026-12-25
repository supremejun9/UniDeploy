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
	return DeploymentContainerHasImage(ctx, kubeconfig, namespace, name, "", image, requireReady)
}

// DeploymentContainerHasImage checks whether the specified targetContainer (or fallback primary container) runs the expected image.
func DeploymentContainerHasImage(ctx context.Context, kubeconfig []byte, namespace, name, targetContainer, image string, requireReady bool) (bool, error) {
	deployment, err := GetDeployment(ctx, kubeconfig, namespace, name)
	if err != nil {
		return false, err
	}
	return deploymentContainerHasImage(deployment, targetContainer, image, requireReady), nil
}

// DeploymentHasImageTag is a read-only fallback when ArgoCD omits status.summary.images
// for standard / PureGitOps deployments where only the target image tag (and optional repo) is tracked.
func DeploymentHasImageTag(ctx context.Context, kubeconfig []byte, namespace, name, repo, tag string, requireReady bool) (bool, error) {
	return DeploymentContainerHasImageTag(ctx, kubeconfig, namespace, name, "", repo, tag, requireReady)
}

// DeploymentContainerHasImageTag checks whether the specified targetContainer (or fallback primary container) runs the expected tag (or tag@sha256:digest).
func DeploymentContainerHasImageTag(ctx context.Context, kubeconfig []byte, namespace, name, targetContainer, repo, tag string, requireReady bool) (bool, error) {
	deployment, err := GetDeployment(ctx, kubeconfig, namespace, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return deploymentContainerHasImageTag(deployment, targetContainer, repo, tag, requireReady), nil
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
	return deploymentContainerHasImage(d, "", image, requireReady)
}

func deploymentContainerHasImage(d *appsv1.Deployment, targetContainer, image string, requireReady bool) bool {
	if image == "" {
		return false
	}
	return deploymentMatchesTargetContainerImage(d, targetContainer, func(actual string) bool {
		return actual == image
	}, requireReady)
}

func deploymentHasImageTag(d *appsv1.Deployment, repo, tag string, requireReady bool) bool {
	return deploymentContainerHasImageTag(d, "", repo, tag, requireReady)
}

func deploymentContainerHasImageTag(d *appsv1.Deployment, targetContainer, repo, tag string, requireReady bool) bool {
	if tag == "" {
		return false
	}
	wantTag, wantDigest, hasWantDigest := strings.Cut(strings.TrimSpace(tag), "@")
	return deploymentMatchesTargetContainerImage(d, targetContainer, func(actual string) bool {
		actual = strings.TrimSpace(actual)
		tagged, actualDigest, hasActualDigest := strings.Cut(actual, "@")
		if hasWantDigest {
			if !hasActualDigest || actualDigest != wantDigest {
				return false
			}
			if wantTag == "" {
				return repo == "" || strings.TrimSpace(tagged) == repo || strings.HasPrefix(tagged, repo+":")
			}
		}
		if !strings.HasSuffix(tagged, ":"+wantTag) {
			return false
		}
		if repo == "" {
			return true
		}
		actualRepo := strings.TrimSuffix(tagged, ":"+wantTag)
		return actualRepo == repo
	}, requireReady)
}

func deploymentMatchesContainerImage(d *appsv1.Deployment, match func(string) bool, requireReady bool) bool {
	return deploymentMatchesTargetContainerImage(d, "", match, requireReady)
}

func deploymentMatchesTargetContainerImage(d *appsv1.Deployment, targetContainer string, match func(string) bool, requireReady bool) bool {
	if d.Status.ObservedGeneration < d.Generation {
		return false
	}
	containers := d.Spec.Template.Spec.Containers
	matched := false
	foundNamed := false
	if target := strings.TrimSpace(targetContainer); target != "" {
		for _, c := range containers {
			if c.Name == target {
				matched = match(c.Image)
				foundNamed = true
				break
			}
		}
	}
	if !foundNamed {
		for _, c := range containers {
			if c.Name == d.Name {
				matched = match(c.Image)
				foundNamed = true
				break
			}
		}
	}
	// 多容器存量纳管工作负载的主容器名常为 app/main/server，
	// 未命中指定/同名容器时回退首个容器，避免误把已就绪的新版本判为未收敛。
	if !foundNamed && len(containers) > 0 {
		matched = match(containers[0].Image)
	}
	if !matched || !requireReady {
		return matched
	}
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	} else if d.Status.Replicas > 0 {
		// HPA 托管模式省略 spec.replicas 时，以当前控制器期望的 status.replicas 判定滚动收敛
		desired = d.Status.Replicas
	}
	return d.Status.UpdatedReplicas == desired && d.Status.ReadyReplicas == desired && d.Status.AvailableReplicas == desired && d.Status.Replicas == desired
}
