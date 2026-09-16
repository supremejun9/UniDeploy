package k8s

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/unideploy/unideploy/pkg/rt"
)

func CheckConnectivity(ctx context.Context, kubeconfig []byte) (string, error) {
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return "", fmt.Errorf("kubeconfig 解析失败: %w", err)
	}
	config.Timeout = 5 * time.Second
	httpClient, err := rest.HTTPClientFor(config)
	if err != nil {
		return "", fmt.Errorf("构造 K8s HTTP 客户端失败: %w", err)
	}
	client, err := discovery.NewDiscoveryClientForConfigAndClient(config, httpClient)
	if err != nil {
		return "", fmt.Errorf("构造 Discovery 客户端失败: %w", err)
	}
	// 只读探测：网络抖动（连接拒绝/超时）带退避重试，语义错误不重试
	var gitVersion string
	err = rt.Do(ctx, 3, 300*time.Millisecond, func() error {
		version, err := client.ServerVersion()
		if err != nil {
			if rt.RetryableTransport(err) {
				return rt.Mark(err)
			}
			return err
		}
		gitVersion = version.GitVersion
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("K8s API 连接失败: %w", err)
	}
	return gitVersion, nil
}

// CountPods 统计集群全部命名空间的 Pod 数量（仪表盘用，调用方自行缓存）
func CountPods(ctx context.Context, kubeconfig []byte) (int, error) {
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return 0, fmt.Errorf("kubeconfig 解析失败: %w", err)
	}
	config.Timeout = 5 * time.Second
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return 0, fmt.Errorf("构造 K8s 客户端失败: %w", err)
	}
	var count int
	err = rt.Do(ctx, 3, 300*time.Millisecond, func() error {
		pods, err := clientset.CoreV1().Pods(corev1.NamespaceAll).List(ctx, metav1.ListOptions{})
		if err != nil {
			if rt.RetryableTransport(err) {
				return rt.Mark(err)
			}
			return err
		}
		count = len(pods.Items)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("列出 Pod 失败: %w", err)
	}
	return count, nil
}
