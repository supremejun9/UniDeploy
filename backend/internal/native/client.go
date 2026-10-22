// Package native 内建构建引擎（Native Builder）的 K8s 侧实现：
// 在平台所在集群的专用命名空间创建 K8s Job 执行 BuildKit 构建（特权模式）。
// 构建集群固定为平台自身集群（in-cluster），不读取部署环境表的 kubeconfig；
// 本地开发经 BUILDER_KUBECONFIG 指定 kubeconfig 文件。
package native

import (
	"fmt"
	"os"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// DefaultNamespace 构建专用命名空间（部署目标环境之外的平台自留地）
const DefaultNamespace = "unideploy-builds"

// EnvKubeconfig 本地开发用的 kubeconfig 文件路径环境变量；
// 设置时优先生效，未设置时使用 in-cluster 配置
const EnvKubeconfig = "BUILDER_KUBECONFIG"

// Client 构建集群客户端：clientset 惰性构造（首次使用时加载凭证），
// 构造失败（含 in-cluster 不可用）被记住，后续调用直接复用该错误——
// 凭证状态不会自行恢复，重试无意义，进程重启（重新部署/修复配置）后重建
type Client struct {
	namespace string

	mu        sync.Mutex
	clientset kubernetes.Interface
	loadErr   error
}

// NewClient 创建构建集群客户端；namespace 为空时使用 DefaultNamespace
func NewClient(namespace string) *Client {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	return &Client{namespace: namespace}
}

// NewClientWithClientset 注入现成 clientset（测试/高级用法），跳过凭证解析
func NewClientWithClientset(namespace string, cs kubernetes.Interface) *Client {
	c := NewClient(namespace)
	c.clientset = cs
	return c
}

// Namespace 构建专用命名空间
func (c *Client) Namespace() string { return c.namespace }

// Clientset 惰性构造 K8s 客户端：BUILDER_KUBECONFIG 文件模式优先（本地开发），
// 否则 in-cluster 配置（平台运行于集群内的生产形态，构建集群 = 平台所在集群）
func (c *Client) Clientset() (kubernetes.Interface, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded() {
		return c.clientset, c.loadErr
	}
	c.clientset, c.loadErr = newClientset()
	return c.clientset, c.loadErr
}

func (c *Client) loaded() bool { return c.clientset != nil || c.loadErr != nil }

// newClientset 按 BUILDER_KUBECONFIG → in-cluster 顺序解析访问凭证
func newClientset() (kubernetes.Interface, error) {
	if path := os.Getenv(EnvKubeconfig); path != "" {
		config, err := clientcmd.BuildConfigFromFlags("", path)
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败: %w", EnvKubeconfig, err)
		}
		return kubernetes.NewForConfig(config)
	}
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("当前未运行于集群内（构建集群固定为平台所在集群），本地开发请设置 %s: %w", EnvKubeconfig, err)
	}
	return kubernetes.NewForConfig(config)
}

// 标签键：run-id 是轮询与日志定位的幂等键，pipeline-id 支撑构建历史回查
const (
	LabelRunID      = "unideploy.io/run-id"
	LabelPipelineID = "unideploy.io/pipeline-id"
	LabelManagedBy  = "app.kubernetes.io/managed-by"
)

// BuildResourceLabels 构建资源的统一标签
func BuildResourceLabels(pipelineID, runID string) map[string]string {
	return map[string]string{
		LabelManagedBy:  "unideploy",
		LabelPipelineID: pipelineID,
		LabelRunID:      runID,
	}
}

// PodLogOptions 构建日志读取的通用选项（WS 流式与增量轮询共用），
// container 为空时由调用方按 git-clone/buildkit 两段拼接
func podLogOptions(container string, tailLines int64, follow bool) *corev1.PodLogOptions {
	return &corev1.PodLogOptions{
		Container:  container,
		TailLines:  &tailLines,
		Follow:     follow,
		Timestamps: false,
	}
}
