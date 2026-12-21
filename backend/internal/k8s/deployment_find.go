package k8s

import (
	"context"
	"regexp"
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// argoInstanceLabel ArgoCD 默认追踪标签：值为其应用名
const argoInstanceLabel = "argocd.argoproj.io/instance"

// stdInstanceLabel Kubernetes 标准实例标签（与 takeover/scan.go 口径一致）
const stdInstanceLabel = "app.kubernetes.io/instance"

// systemNSRe 系统命名空间判定，与 takeover/scan.go 保持同源口径
var systemNSRe = regexp.MustCompile(`^(kube-|cattle-|fleet-|kubesphere-|argocd$|cert-manager$)`)

// ExistingDeployment 集群中存量同名 Deployment 摘要（环境接入预检与首次部署防覆盖）
type ExistingDeployment struct {
	Name           string `json:"name"`
	Namespace      string `json:"namespace"`
	Image          string `json:"image"`
	Replicas       int32  `json:"replicas"`
	ReadyReplicas  int32  `json:"ready_replicas"`
	AlreadyManaged bool   `json:"already_managed"`
}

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

// CheckDeploymentExists 探测目标命名空间是否已存在未删除的同名 Deployment。
// 不存在（或正在删除）返回 (false, nil)；K8s 连接/鉴权失败透传错误由调用方 fail-closed 处置。
func CheckDeploymentExists(ctx context.Context, kubeconfig []byte, namespace, name string) (bool, error) {
	live, err := GetDeployment(ctx, kubeconfig, namespace, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if live == nil || live.DeletionTimestamp != nil {
		return false, nil
	}
	return true, nil
}

// FindDeploymentsByName 跨全业务命名空间查找与指定名称一致的存量 Deployment。
// 使用 metadata.name FieldSelector 减少传输，并在客户端侧二次按名称与非系统命名空间过滤。
func FindDeploymentsByName(ctx context.Context, kubeconfig []byte, name string) ([]ExistingDeployment, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	return FindDeploymentsByNameWithClient(ctx, client, name)
}

// FindDeploymentsByNameWithClient 复用已缓存的 kubernetes.Interface 探测同名存量 Deployment。
func FindDeploymentsByNameWithClient(ctx context.Context, client kubernetes.Interface, name string) ([]ExistingDeployment, error) {
	list, err := client.AppsV1().Deployments(corev1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector: "metadata.name=" + name,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ExistingDeployment, 0)
	for i := range list.Items {
		d := &list.Items[i]
		if d.Name != name || d.DeletionTimestamp != nil || systemNSRe.MatchString(d.Namespace) {
			continue
		}
		replicas := int32(1)
		if d.Spec.Replicas != nil {
			replicas = *d.Spec.Replicas
		}
		image := ""
		if len(d.Spec.Template.Spec.Containers) > 0 {
			image = d.Spec.Template.Spec.Containers[0].Image
		}
		out = append(out, ExistingDeployment{
			Name:           d.Name,
			Namespace:      d.Namespace,
			Image:          image,
			Replicas:       replicas,
			ReadyReplicas:  d.Status.ReadyReplicas,
			AlreadyManaged: hasManagedLabel(d),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Namespace < out[j].Namespace })
	return out, nil
}

func hasManagedLabel(d *appsv1.Deployment) bool {
	for _, key := range []string{stdInstanceLabel, argoInstanceLabel} {
		if _, ok := d.Labels[key]; ok {
			return true
		}
		if _, ok := d.Spec.Template.Labels[key]; ok {
			return true
		}
	}
	return false
}
