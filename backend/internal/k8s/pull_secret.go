package k8s

import (
	"context"
	"errors"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PullSecretOwnerAnnotation 平台下发的拉取凭证所属应用 ID
const PullSecretOwnerAnnotation = "unideploy.io/application-id"

// ErrPullSecretOwnedByOther 同名拉取凭证已标注归属其他应用，拒绝覆盖
var ErrPullSecretOwnedByOther = errors.New("同名镜像拉取凭证已归属其他应用")

// EnsureDockerConfigSecret 在目标命名空间创建或更新 type=kubernetes.io/dockerconfigjson
// 的镜像拉取凭证（内容与 kubectl create secret docker-registry 同构），并以注解标注归属应用。
// 已存在且标注为其他应用的 Secret 不覆盖；无注解的存量 Secret 视为平台历史下发，更新时补注解。
// 命名空间不存在时兜底创建：ArgoCD syncOptions CreateNamespace=true 建立的
// 命名空间此刻可能尚未落地，等待 ArgoCD 先建会引入时序耦合
func EnsureDockerConfigSecret(ctx context.Context, kubeconfig []byte, namespace, name string, dockerConfigJSON []byte, ownerID string) error {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return err
	}
	if _, err := client.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{}); err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		_, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
		}, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
	}
	existing, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err := client.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:        name,
				Namespace:   namespace,
				Annotations: map[string]string{PullSecretOwnerAnnotation: ownerID},
			},
			Type: corev1.SecretTypeDockerConfigJson,
			Data: map[string][]byte{corev1.DockerConfigJsonKey: dockerConfigJSON},
		}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if owner, ok := existing.Annotations[PullSecretOwnerAnnotation]; ok && owner != ownerID {
		return ErrPullSecretOwnedByOther
	}
	if existing.Annotations == nil {
		existing.Annotations = map[string]string{}
	}
	existing.Annotations[PullSecretOwnerAnnotation] = ownerID
	existing.Type = corev1.SecretTypeDockerConfigJson
	existing.Data = map[string][]byte{corev1.DockerConfigJsonKey: dockerConfigJSON}
	_, err = client.CoreV1().Secrets(namespace).Update(ctx, existing, metav1.UpdateOptions{})
	return err
}
