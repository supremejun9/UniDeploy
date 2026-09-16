package k8s

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/remotecommand"
)

// execRESTConfig 构建 exec 专用 REST 配置：不带 HTTP 超时，避免长连接被客户端超时切断
func execRESTConfig(kubeconfig []byte) (*rest.Config, *kubernetes.Clientset, error) {
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, nil, fmt.Errorf("kubeconfig 解析失败: %w", err)
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, nil, err
	}
	return config, clientset, nil
}

func newExecExecutor(config *rest.Config, clientset *kubernetes.Clientset, namespace string, pod string, container string, command []string, stdin bool, tty bool) (remotecommand.Executor, error) {
	req := clientset.CoreV1().RESTClient().Post().
		Resource("pods").Name(pod).Namespace(namespace).SubResource("exec")
	req.VersionedParams(&corev1.PodExecOptions{
		Container: container,
		Command:   command,
		Stdin:     stdin,
		Stdout:    true,
		Stderr:    true,
		TTY:       tty,
	}, scheme.ParameterCodec)
	return remotecommand.NewSPDYExecutor(config, "POST", req.URL())
}

// ExecStream 在 Pod 内启动交互式 Shell：
// stdin/stdout/stderr 由调用方桥接（WebSocket 终端），sizeQueue 处理终端尺寸变化
func ExecStream(
	ctx context.Context,
	kubeconfig []byte,
	namespace string,
	pod string,
	container string,
	command []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	sizeQueue remotecommand.TerminalSizeQueue,
) error {
	config, clientset, err := execRESTConfig(kubeconfig)
	if err != nil {
		return err
	}
	exec, err := newExecExecutor(config, clientset, namespace, pod, container, command, true, true)
	if err != nil {
		return err
	}
	return exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin:             stdin,
		Stdout:            stdout,
		Stderr:            stderr,
		Tty:               true,
		TerminalSizeQueue: sizeQueue,
	})
}

// ExecCapture 在 Pod 内执行一次性命令并合并捕获输出（网络测试等），返回输出与退出错误
func ExecCapture(ctx context.Context, kubeconfig []byte, namespace string, pod string, container string, command []string, timeout time.Duration) (string, error) {
	config, clientset, err := execRESTConfig(kubeconfig)
	if err != nil {
		return "", err
	}
	exec, err := newExecExecutor(config, clientset, namespace, pod, container, command, false, false)
	if err != nil {
		return "", err
	}
	captureCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		captureCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var buf bytes.Buffer
	w := io.MultiWriter(&buf)
	streamErr := exec.StreamWithContext(captureCtx, remotecommand.StreamOptions{
		Stdout: w,
		Stderr: w,
		Tty:    false,
	})
	return buf.String(), streamErr
}
