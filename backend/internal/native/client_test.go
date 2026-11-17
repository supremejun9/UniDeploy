package native

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testKubeconfig = `apiVersion: v1
kind: Config
clusters:
  - name: test
    cluster:
      server: https://127.0.0.1:6443
contexts:
  - name: test
    context: {cluster: test, user: test}
current-context: test
users:
  - name: test
    user: {token: test-token}
`

// namespace 兜底：空值回落到 DefaultNamespace，显式值原样保留
func TestNewClientNamespace(t *testing.T) {
	if got := NewClient("").Namespace(); got != DefaultNamespace {
		t.Fatalf("空 namespace 应兜底 %s，实际 %s", DefaultNamespace, got)
	}
	if got := NewClient("custom-ns").Namespace(); got != "custom-ns" {
		t.Fatalf("显式 namespace 未生效: %s", got)
	}
}

// BUILDER_KUBECONFIG 文件模式：合法 kubeconfig 仅构造客户端（不发起网络请求）
func TestClientsetKubeconfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(testKubeconfig), 0o600); err != nil {
		t.Fatalf("写 kubeconfig 失败: %v", err)
	}
	t.Setenv(EnvKubeconfig, path)
	cs, err := NewClient("").Clientset()
	if err != nil {
		t.Fatalf("文件模式构造失败: %v", err)
	}
	if cs == nil {
		t.Fatal("clientset 不应为 nil")
	}
}

// 失败被记住：无效 kubeconfig 路径首次报错后，后续调用不再重复解析
func TestClientsetErrorMemoized(t *testing.T) {
	t.Setenv(EnvKubeconfig, filepath.Join(t.TempDir(), "missing"))
	c := NewClient("")
	_, firstErr := c.Clientset()
	if firstErr == nil || !strings.Contains(firstErr.Error(), EnvKubeconfig) {
		t.Fatalf("首次构造应报 kubeconfig 错误: %v", firstErr)
	}
	// 清除环境变量模拟配置变化：构造失败已被记住，不应产生新行为
	os.Unsetenv(EnvKubeconfig)
	_, secondErr := c.Clientset()
	if secondErr == nil || secondErr.Error() != firstErr.Error() {
		t.Fatalf("构造失败应被记住，实际: %v", secondErr)
	}
}

// in-cluster 回退：未设置 BUILDER_KUBECONFIG 且不在集群内时给出可行动的错误提示
func TestClientsetInClusterUnavailable(t *testing.T) {
	t.Setenv(EnvKubeconfig, "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	c := NewClient("")
	_, err := c.Clientset()
	if err == nil {
		t.Fatal("集群外且无 kubeconfig 时应报错")
	}
	if !strings.Contains(err.Error(), EnvKubeconfig) {
		t.Fatalf("错误信息应指引设置 %s: %v", EnvKubeconfig, err)
	}
}
