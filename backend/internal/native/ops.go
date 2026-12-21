package native

import (
	"context"
	"fmt"
	"io"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// 构建日志读取上限：每容器尾部行数（对齐平台日志快照「保留尾部」语义）
const podLogTailLines = 5000

// CreateJob 创建构建 Job（幂等：已存在视为创建成功，重试路径安全）
func (c *Client) CreateJob(ctx context.Context, job *batchv1.Job) error {
	cs, err := c.Clientset()
	if err != nil {
		return fmt.Errorf("创建构建 Job 失败: %w", err)
	}
	if _, err := cs.BatchV1().Jobs(c.namespace).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		if k8serrors.IsAlreadyExists(err) {
			return nil
		}
		return fmt.Errorf("创建构建 Job 失败: %w", err)
	}
	return nil
}

// GetJob 按名查询构建 Job；NotFound 原样透出（调用方决定语义）
func (c *Client) GetJob(ctx context.Context, name string) (*batchv1.Job, error) {
	cs, err := c.Clientset()
	if err != nil {
		return nil, fmt.Errorf("查询构建 Job 失败: %w", err)
	}
	job, err := cs.BatchV1().Jobs(c.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("查询构建 Job 失败: %w", err)
	}
	return job, nil
}

// CreateSecret 创建构建凭证 Secret（幂等：已存在视为创建成功）
func (c *Client) CreateSecret(ctx context.Context, secret *corev1.Secret) error {
	cs, err := c.Clientset()
	if err != nil {
		return fmt.Errorf("创建构建凭证 Secret 失败: %w", err)
	}
	secret.Namespace = c.namespace
	_, err = cs.CoreV1().Secrets(c.namespace).Create(ctx, secret, metav1.CreateOptions{})
	if k8serrors.IsAlreadyExists(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("创建构建凭证 Secret 失败: %w", err)
	}
	return nil
}

// AttachJobOwner 将凭证 Secret 的 OwnerReferences 指向对应构建 Job：
// Job 终态 TTL 或取消删除时由 K8s GC 级联回收 Secret，覆盖平台崩溃/清理失败残留。
// Job 需先创建（OwnerReference 依赖 Job UID）；NotFound 的 Secret 幂等跳过。
func (c *Client) AttachJobOwner(ctx context.Context, jobName string, secretNames ...string) error {
	cs, err := c.Clientset()
	if err != nil {
		return fmt.Errorf("查询构建 Job 失败: %w", err)
	}
	job, err := cs.BatchV1().Jobs(c.namespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("查询构建 Job 失败: %w", err)
	}
	if job.UID == "" {
		return nil
	}
	controller := true
	owner := metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: job.UID, Controller: &controller}
	for _, name := range secretNames {
		if name == "" {
			continue
		}
		secret, err := cs.CoreV1().Secrets(c.namespace).Get(ctx, name, metav1.GetOptions{})
		if k8serrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("查询构建凭证 Secret 失败: %w", err)
		}
		owned := false
		for _, ref := range secret.OwnerReferences {
			if ref.Kind == "Job" && ref.UID == job.UID {
				owned = true
				break
			}
		}
		if owned {
			continue
		}
		secret.OwnerReferences = append(secret.OwnerReferences, owner)
		if _, err := cs.CoreV1().Secrets(c.namespace).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("设置凭证 Secret 级联回收失败: %w", err)
		}
	}
	return nil
}

// DeleteSecretsByRun 按 run-id 标签清理本次构建的凭证 Secret（终态后调用，幂等）：
// Job 有 TTLSecondsAfterFinished 自清理，Secret 没有，必须由平台显式回收
func (c *Client) DeleteSecretsByRun(ctx context.Context, runID string) error {
	cs, err := c.Clientset()
	if err != nil {
		return fmt.Errorf("列出构建凭证 Secret 失败: %w", err)
	}
	selector := LabelRunID + "=" + runID
	secrets, err := cs.CoreV1().Secrets(c.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("列出构建凭证 Secret 失败: %w", err)
	}
	for i := range secrets.Items {
		name := secrets.Items[i].Name
		if err := cs.CoreV1().Secrets(c.namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("删除构建凭证 Secret 失败: %w", err)
		}
	}
	return nil
}

// DeleteSecret 按名删除单个 Secret（幂等：NotFound 视为成功）。
// 供 SSH 部署节点回收自己的凭证——同 run 并行节点共用 run-id 标签，
// 不能走 DeleteSecretsByRun 连带误删其他节点的凭证
func (c *Client) DeleteSecret(ctx context.Context, name string) error {
	cs, err := c.Clientset()
	if err != nil {
		return fmt.Errorf("删除 Secret 失败: %w", err)
	}
	err = cs.CoreV1().Secrets(c.namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("删除 Secret 失败: %w", err)
	}
	return nil
}

// DeleteJobSecrets 按 Job 名派生名回收凭证 Secret（取消/重启重放路径：Job 已删而
// Execute 内的 defer 回收不会执行，Secret 无 TTL 与 OwnerReferences 必须显式删）。
// 幂等容 NotFound；单个失败返回错误前仍继续删其余，尽量减少残留
func (c *Client) DeleteJobSecrets(ctx context.Context, jobName string, suffixes ...string) error {
	var firstErr error
	for _, suffix := range suffixes {
		if err := c.DeleteSecret(ctx, SecretName(jobName, suffix)); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// JobPod 返回构建 Job 的 Pod（backoffLimit=0 且 restartPolicy=Never，至多一个；
// 多个时取最新创建的）
func (c *Client) JobPod(ctx context.Context, jobName string) (*corev1.Pod, error) {
	cs, err := c.Clientset()
	if err != nil {
		return nil, fmt.Errorf("查询构建 Pod 失败: %w", err)
	}
	// Job controller 为 Pod 自动打 job-name 标签
	pods, err := cs.CoreV1().Pods(c.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "job-name=" + jobName,
	})
	if err != nil {
		return nil, fmt.Errorf("查询构建 Pod 失败: %w", err)
	}
	if len(pods.Items) == 0 {
		return nil, nil
	}
	latest := &pods.Items[0]
	for i := range pods.Items {
		if pods.Items[i].CreationTimestamp.After(latest.CreationTimestamp.Time) {
			latest = &pods.Items[i]
		}
	}
	return latest, nil
}

// ContainerLog 读取构建 Pod 指定容器的尾部日志；读不到（容器未启动/已回收）
// 返回空串而非错误——日志是尽力而为的观测数据，不应阻断状态轮询
func (c *Client) ContainerLog(ctx context.Context, podName string, container string) (string, error) {
	cs, err := c.Clientset()
	if err != nil {
		return "", nil // 集群不可达等场景：空日志，不视为故障
	}
	tail := int64(podLogTailLines)
	req := cs.CoreV1().Pods(c.namespace).GetLogs(podName, &corev1.PodLogOptions{
		Container: container,
		TailLines: &tail,
	})
	data, err := req.DoRaw(ctx)
	if err != nil {
		return "", nil // 容器未就绪等场景：空日志，不视为故障
	}
	return string(data), nil
}

// FollowContainerLog 流式跟随构建 Pod 指定容器日志（follow=true）：
// 容器终止且日志排空后流关闭（EOF）。调用方负责关闭 ReadCloser
func (c *Client) FollowContainerLog(ctx context.Context, podName string, container string) (io.ReadCloser, error) {
	cs, err := c.Clientset()
	if err != nil {
		return nil, fmt.Errorf("打开容器日志流失败: %w", err)
	}
	tail := int64(podLogTailLines)
	stream, err := cs.CoreV1().Pods(c.namespace).GetLogs(podName, &corev1.PodLogOptions{
		Container: container,
		Follow:    true,
		TailLines: &tail,
	}).Stream(ctx)
	if err != nil {
		return nil, fmt.Errorf("打开容器日志流失败: %w", err)
	}
	return stream, nil
}

// DeleteJob 立即删除构建 Job（取消构建场景，MVP 预留）
func (c *Client) DeleteJob(ctx context.Context, name string, propagation metav1.DeletionPropagation) error {
	cs, err := c.Clientset()
	if err != nil {
		return fmt.Errorf("删除构建 Job 失败: %w", err)
	}
	err = cs.BatchV1().Jobs(c.namespace).Delete(ctx, name, metav1.DeleteOptions{
		PropagationPolicy: &propagation,
	})
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("删除构建 Job 失败: %w", err)
	}
	return nil
}

// SecretName 由 Job 名派生凭证 Secret 名（同一 run 的 Secret 与 Job 一一对应）
func SecretName(jobName, suffix string) string {
	name := jobName + "-" + suffix
	if len(name) > maxJobNameLength {
		name = name[:maxJobNameLength]
	}
	return strings.TrimSuffix(name, "-")
}
