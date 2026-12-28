package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	// PullSecretOwnerAnnotation 平台下发的密钥所属应用 ID 注解
	PullSecretOwnerAnnotation = "unideploy.io/application-id"
	// PullSecretManagedPrefix 平台为每个应用下发的全局唯一专属拉取凭证名前缀
	PullSecretManagedPrefix = "unideploy-regcred-"
	// SecretFieldManagerPrefix Server-Side Apply 应用级归属 FieldManager 前缀
	SecretFieldManagerPrefix = "unideploy-app-"
)

// ErrPullSecretOwnedByOther 同名密钥已归属其他应用/FieldManager（SSA 409 Conflict 防跨应用覆盖）
var ErrPullSecretOwnedByOther = errors.New("同名镜像拉取凭证已归属其他应用")

// SecretApplyOptions 零读权限 Server-Side Apply 密钥下发选项
type SecretApplyOptions struct {
	// AllowCreateNamespace 目标命名空间尚未由 ArgoCD 创建（Patch 返回 404 NotFound）时，
	// 是否允许幂等调用 Namespaces().Create 创建目标 Namespace 后重试 Patch
	AllowCreateNamespace bool
}

type secretApplyMeta struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type secretApplyPayload struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   secretApplyMeta   `json:"metadata"`
	Type       corev1.SecretType `json:"type"`
	Data       map[string][]byte `json:"data"`
}

// EnsureDockerConfigSecret 兼容既有调用签名：默认允许在目标 Namespace 缺失时幂等兜底建 NS，
// 并通过零读权限 Server-Side Apply 下发 type=kubernetes.io/dockerconfigjson 拉取凭证。
func EnsureDockerConfigSecret(ctx context.Context, kubeconfig []byte, namespace, name string, dockerConfigJSON []byte, ownerID string) error {
	return EnsurePullSecretWithOptions(ctx, kubeconfig, namespace, name, dockerConfigJSON, ownerID, SecretApplyOptions{
		AllowCreateNamespace: true,
	})
}

// EnsurePullSecretWithOptions 按选项通过零读权限 Server-Side Apply 下发镜像拉取凭证 Secret
func EnsurePullSecretWithOptions(
	ctx context.Context,
	kubeconfig []byte,
	namespace, name string,
	dockerConfigJSON []byte,
	ownerID string,
	opts SecretApplyOptions,
) error {
	return ApplySecretWithOptions(
		ctx,
		kubeconfig,
		namespace,
		name,
		corev1.SecretTypeDockerConfigJson,
		map[string][]byte{corev1.DockerConfigJsonKey: dockerConfigJSON},
		ownerID,
		opts,
	)
}

// ApplySecretWithOptions 零读权限（绝不调用 Secrets().Get()）通过 Server-Side Apply 下发 Secret：
//   - FieldManager 固定为 "unideploy-app-" + ownerID；
//   - 当 Secret 名以应用专属前缀 "unideploy-regcred-" 开头时允许 Force: true，平滑认领旧版 Update 遗留的 managedFields；
//   - 非 "unideploy-regcred-" 前缀的用户业务 Secret 强制 Force: false，跨应用同名触发原生 409 Conflict 并转为 ErrPullSecretOwnedByOther；
//   - 目标 Namespace 尚未创建（404 NotFound）且 opts.AllowCreateNamespace=true 时，幂等创建 Namespace（忽略 AlreadyExists）后重放 SSA Patch。
func ApplySecretWithOptions(
	ctx context.Context,
	kubeconfig []byte,
	namespace, name string,
	secretType corev1.SecretType,
	data map[string][]byte,
	ownerID string,
	opts SecretApplyOptions,
) error {
	namespace = strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	ownerID = strings.TrimSpace(ownerID)
	if namespace == "" || name == "" {
		return errors.New("目标命名空间与 Secret 名称不能为空")
	}
	if ownerID == "" {
		return errors.New("目标 Secret 归属应用 ID（ownerID）不能为空")
	}

	client, err := newClientset(kubeconfig)
	if err != nil {
		return err
	}

	payload, err := json.Marshal(secretApplyPayload{
		APIVersion: "v1",
		Kind:       "Secret",
		Metadata: secretApplyMeta{
			Name:      name,
			Namespace: namespace,
			Annotations: map[string]string{
				PullSecretOwnerAnnotation: ownerID,
			},
		},
		Type: secretType,
		Data: data,
	})
	if err != nil {
		return fmt.Errorf("序列化 Secret SSA 清单失败: %w", err)
	}

	force := strings.HasPrefix(name, PullSecretManagedPrefix)
	patchOpts := metav1.PatchOptions{
		FieldManager: SecretFieldManagerPrefix + ownerID,
		Force:        &force,
	}

	_, err = client.CoreV1().Secrets(namespace).Patch(ctx, name, types.ApplyPatchType, payload, patchOpts)
	if err != nil && apierrors.IsNotFound(err) && opts.AllowCreateNamespace {
		_, nsErr := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
		}, metav1.CreateOptions{})
		if nsErr != nil && !apierrors.IsAlreadyExists(nsErr) {
			return nsErr
		}
		_, err = client.CoreV1().Secrets(namespace).Patch(ctx, name, types.ApplyPatchType, payload, patchOpts)
	}
	if err != nil {
		if apierrors.IsConflict(err) {
			return fmt.Errorf("%w: %v", ErrPullSecretOwnedByOther, err)
		}
		return err
	}
	return nil
}
