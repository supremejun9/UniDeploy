package k8s

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	maxCronJobManualNameLen = 63
	diagnosisLogTailLines   = int64(30)
	maxDiagnosisEvidenceLen = 800
)

// ListStatefulSets 列出命名空间内所有 StatefulSet。
func ListStatefulSets(ctx context.Context, kubeconfig []byte, namespace string) ([]appsv1.StatefulSet, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := clientset.AppsV1().StatefulSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("列出 StatefulSet 失败: %w", err)
	}
	return list.Items, nil
}

// GetStatefulSet 获取指定命名空间内的单个 StatefulSet。
func GetStatefulSet(ctx context.Context, kubeconfig []byte, namespace, name string) (*appsv1.StatefulSet, error) {
	namespace = strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	if namespace == "" || name == "" {
		return nil, fmt.Errorf("StatefulSet 命名空间和名称不能为空")
	}
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	sts, err := clientset.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取 StatefulSet %s/%s 失败: %w", namespace, name, err)
	}
	return sts, nil
}

// ListCronJobs 列出命名空间内所有 CronJob。
func ListCronJobs(ctx context.Context, kubeconfig []byte, namespace string) ([]batchv1.CronJob, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := clientset.BatchV1().CronJobs(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("列出 CronJob 失败: %w", err)
	}
	return list.Items, nil
}

// GetCronJob 获取指定命名空间内的单个 CronJob。
func GetCronJob(ctx context.Context, kubeconfig []byte, namespace, name string) (*batchv1.CronJob, error) {
	namespace = strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	if namespace == "" || name == "" {
		return nil, fmt.Errorf("CronJob 命名空间和名称不能为空")
	}
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	cj, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取 CronJob %s/%s 失败: %w", namespace, name, err)
	}
	return cj, nil
}

// buildManualCronJobName 生成满足 K8s 63 字符上限且带随机后缀的手动触发 Job 名：
// <cronJobName>-manual-<6位随机hex>，消除同秒并发/连击触发时的 409 Conflict。
func buildManualCronJobName(cronJobName string, _ time.Time) string {
	uid := strings.ReplaceAll(uuid.NewString(), "-", "")
	if len(uid) > 6 {
		uid = uid[:6]
	}
	suffix := fmt.Sprintf("-manual-%s", uid)
	maxPrefix := maxCronJobManualNameLen - len(suffix)
	prefix := strings.ToLower(strings.TrimSpace(cronJobName))
	if len(prefix) > maxPrefix {
		prefix = strings.TrimRight(prefix[:maxPrefix], "-")
	}
	if prefix == "" {
		prefix = "cronjob"
	}
	return prefix + suffix
}

// TriggerCronJobOnce 基于 CronJob 模板立即创建一次性手动 Job（<=63 字符，挂 OwnerReference 与触发人注解）。
func TriggerCronJobOnce(ctx context.Context, kubeconfig []byte, namespace, cronJobName, triggeredBy string) (*batchv1.Job, error) {
	namespace = strings.TrimSpace(namespace)
	cronJobName = strings.TrimSpace(cronJobName)
	if namespace == "" || cronJobName == "" {
		return nil, fmt.Errorf("CronJob 命名空间和名称不能为空")
	}
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	cj, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, cronJobName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("读取 CronJob %s/%s 失败: %w", namespace, cronJobName, err)
	}

	labels := make(map[string]string, len(cj.Spec.JobTemplate.Labels))
	for k, v := range cj.Spec.JobTemplate.Labels {
		labels[k] = v
	}
	annotations := make(map[string]string, len(cj.Spec.JobTemplate.Annotations)+2)
	for k, v := range cj.Spec.JobTemplate.Annotations {
		annotations[k] = v
	}
	annotations["cronjob.kubernetes.io/instantiate"] = "manual"
	annotations["unideploy.io/triggered-by"] = strings.TrimSpace(triggeredBy)

	controller := true
	blockOwnerDeletion := true
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        buildManualCronJobName(cj.Name, time.Now()),
			Namespace:   namespace,
			Labels:      labels,
			Annotations: annotations,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion:         "batch/v1",
				Kind:               "CronJob",
				Name:               cj.Name,
				UID:                cj.UID,
				Controller:         &controller,
				BlockOwnerDeletion: &blockOwnerDeletion,
			}},
		},
		Spec: *cj.Spec.JobTemplate.Spec.DeepCopy(),
	}

	created, err := clientset.BatchV1().Jobs(namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("手动触发 CronJob %s/%s 失败: %w", namespace, cronJobName, err)
	}
	return created, nil
}

// ApplyCanaryDeployment 在目标命名空间创建或更新单副本金丝雀 Deployment。
func ApplyCanaryDeployment(ctx context.Context, kubeconfig []byte, canary *appsv1.Deployment) (*appsv1.Deployment, error) {
	if canary == nil {
		return nil, fmt.Errorf("金丝雀 Deployment 不能为空")
	}
	ns := strings.TrimSpace(canary.Namespace)
	name := strings.TrimSpace(canary.Name)
	if ns == "" || name == "" {
		return nil, fmt.Errorf("金丝雀 Deployment 的 namespace 与 name 不能为空")
	}
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}

	desired := canary.DeepCopy()
	desired.Namespace = ns
	desired.Name = name
	if desired.Spec.Replicas == nil {
		one := int32(1)
		desired.Spec.Replicas = &one
	}

	existing, err := clientset.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			created, createErr := clientset.AppsV1().Deployments(ns).Create(ctx, desired, metav1.CreateOptions{})
			if createErr != nil {
				return nil, fmt.Errorf("创建金丝雀 Deployment %s/%s 失败: %w", ns, name, createErr)
			}
			return created, nil
		}
		return nil, fmt.Errorf("查询金丝雀 Deployment %s/%s 失败: %w", ns, name, err)
	}

	desired.ResourceVersion = existing.ResourceVersion
	updated, err := clientset.AppsV1().Deployments(ns).Update(ctx, desired, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("更新金丝雀 Deployment %s/%s 失败: %w", ns, name, err)
	}
	return updated, nil
}

// DeleteCanaryDeployment 删除金丝雀 Deployment（不存在时幂等忽略 NotFound）。
func DeleteCanaryDeployment(ctx context.Context, kubeconfig []byte, namespace, canaryName string) error {
	namespace = strings.TrimSpace(namespace)
	canaryName = strings.TrimSpace(canaryName)
	if namespace == "" || canaryName == "" {
		return fmt.Errorf("金丝雀 Deployment 命名空间和名称不能为空")
	}
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return err
	}
	err = clientset.AppsV1().Deployments(namespace).Delete(ctx, canaryName, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("删除金丝雀 Deployment %s/%s 失败: %w", namespace, canaryName, err)
	}
	return nil
}

// PodRestartSnapshot 单个 Pod 容器维度的重启与异常状态快照（供发版后观察窗与诊断复用）。
type PodRestartSnapshot struct {
	PodName       string `json:"pod_name"`
	ContainerName string `json:"container_name"`
	Restarts      int32  `json:"restarts"`
	OOMKilled     bool   `json:"oom_killed"`
	CrashLoop     bool   `json:"crash_loop"`
	WaitingReason string `json:"waiting_reason,omitempty"`
	LastMessage   string `json:"last_message,omitempty"`
}

// resolveWorkloadLabelSelector 按 Deployment/StatefulSet 解析 Pod 标签选择器，不可得时回退 app=<name>。
func resolveWorkloadLabelSelector(ctx context.Context, clientset kubernetes.Interface, namespace, workloadKind, workloadName string) string {
	kind := strings.ToLower(strings.TrimSpace(workloadKind))
	switch kind {
	case "statefulset", "sts":
		if sts, err := clientset.AppsV1().StatefulSets(namespace).Get(ctx, workloadName, metav1.GetOptions{}); err == nil && sts != nil && sts.Spec.Selector != nil {
			if sel, err := metav1.LabelSelectorAsSelector(sts.Spec.Selector); err == nil && !sel.Empty() {
				return sel.String()
			}
		}
	case "", "deployment", "deploy":
		if dep, err := clientset.AppsV1().Deployments(namespace).Get(ctx, workloadName, metav1.GetOptions{}); err == nil && dep != nil && dep.Spec.Selector != nil {
			if sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector); err == nil && !sel.Empty() {
				return sel.String()
			}
		}
	}
	return fmt.Sprintf("app=%s", workloadName)
}

func snapshotContainerStatus(podName string, cs corev1.ContainerStatus) PodRestartSnapshot {
	oom := (cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason == "OOMKilled") ||
		(cs.State.Terminated != nil && cs.State.Terminated.Reason == "OOMKilled")

	waitingReason := ""
	if cs.State.Waiting != nil {
		waitingReason = cs.State.Waiting.Reason
	}

	lastMsg := ""
	switch {
	case cs.State.Waiting != nil && strings.TrimSpace(cs.State.Waiting.Message) != "":
		lastMsg = strings.TrimSpace(cs.State.Waiting.Message)
	case cs.State.Terminated != nil && strings.TrimSpace(cs.State.Terminated.Message) != "":
		lastMsg = strings.TrimSpace(cs.State.Terminated.Message)
	case cs.LastTerminationState.Terminated != nil && strings.TrimSpace(cs.LastTerminationState.Terminated.Message) != "":
		lastMsg = strings.TrimSpace(cs.LastTerminationState.Terminated.Message)
	case cs.State.Terminated != nil && cs.State.Terminated.Reason != "":
		lastMsg = fmt.Sprintf("%s (exit=%d)", cs.State.Terminated.Reason, cs.State.Terminated.ExitCode)
	case cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason != "":
		lastMsg = fmt.Sprintf("%s (exit=%d)", cs.LastTerminationState.Terminated.Reason, cs.LastTerminationState.Terminated.ExitCode)
	}

	return PodRestartSnapshot{
		PodName:       podName,
		ContainerName: cs.Name,
		Restarts:      cs.RestartCount,
		OOMKilled:     oom,
		CrashLoop:     waitingReason == "CrashLoopBackOff",
		WaitingReason: waitingReason,
		LastMessage:   lastMsg,
	}
}

// listWorkloadRawPods 按 Deployment / StatefulSet / CronJob 解析对应的 Pod 列表。
func listWorkloadRawPods(ctx context.Context, clientset kubernetes.Interface, namespace, workloadKind, workloadName string) ([]corev1.Pod, error) {
	kind := strings.ToLower(strings.TrimSpace(workloadKind))
	if kind == "cronjob" || kind == "cj" {
		cj, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, workloadName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("读取 CronJob 失败: %w", err)
		}
		jobs, err := clientset.BatchV1().Jobs(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("查询 CronJob 关联 Job 失败: %w", err)
		}
		ownedJobs := make(map[string]struct{})
		for _, job := range jobs.Items {
			owner := metav1.GetControllerOf(&job)
			if owner != nil && owner.Kind == "CronJob" && owner.Name == cj.Name && (cj.UID == "" || owner.UID == cj.UID) && job.UID != "" {
				ownedJobs[string(job.UID)] = struct{}{}
			}
		}
		if len(ownedJobs) == 0 {
			return nil, nil
		}
		pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("查询工作负载 Pod 失败: %w", err)
		}
		items := make([]corev1.Pod, 0, len(pods.Items))
		for _, pod := range pods.Items {
			owner := metav1.GetControllerOf(&pod)
			if owner != nil && owner.Kind == "Job" {
				if _, ok := ownedJobs[string(owner.UID)]; ok {
					items = append(items, pod)
				}
			}
		}
		return items, nil
	}
	selector := resolveWorkloadLabelSelector(ctx, clientset, namespace, workloadKind, workloadName)
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("查询工作负载 Pod 失败: %w", err)
	}
	return pods.Items, nil
}

// CollectWorkloadPodHealth 采集目标工作负载下所有匹配 Pod 的逐容器重启、OOM 与异常等待状态。
func CollectWorkloadPodHealth(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName string) ([]PodRestartSnapshot, error) {
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	return CollectWorkloadPodHealthWithClient(ctx, clientset, namespace, workloadKind, workloadName)
}

// CollectWorkloadPodHealthWithClient 复用已缓存的 kubernetes.Interface 采集目标工作负载的 Pod 容器健康快照。
func CollectWorkloadPodHealthWithClient(ctx context.Context, clientset kubernetes.Interface, namespace, workloadKind, workloadName string) ([]PodRestartSnapshot, error) {
	namespace = strings.TrimSpace(namespace)
	workloadName = strings.TrimSpace(workloadName)
	if namespace == "" || workloadName == "" {
		return nil, fmt.Errorf("工作负载命名空间和名称不能为空")
	}
	if clientset == nil {
		return nil, fmt.Errorf("kubernetes client 不能为空")
	}
	podItems, err := listWorkloadRawPods(ctx, clientset, namespace, workloadKind, workloadName)
	if err != nil {
		return nil, err
	}

	out := make([]PodRestartSnapshot, 0, len(podItems))
	for _, pod := range podItems {
		for _, cs := range pod.Status.InitContainerStatuses {
			out = append(out, snapshotContainerStatus(pod.Name, cs))
		}
		for _, cs := range pod.Status.ContainerStatuses {
			out = append(out, snapshotContainerStatus(pod.Name, cs))
		}
	}
	return out, nil
}

// DiagnoseDeploymentFailure 综合工作负载 Pod 状态、Warning 事件与崩溃容器日志，输出一句话中文根因诊断。
func DiagnoseDeploymentFailure(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName, targetContainer string) (*model.DeploymentDiagnosis, error) {
	namespace = strings.TrimSpace(namespace)
	workloadName = strings.TrimSpace(workloadName)
	targetContainer = strings.TrimSpace(targetContainer)
	if namespace == "" || workloadName == "" {
		return nil, fmt.Errorf("工作负载命名空间和名称不能为空")
	}
	clientset, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}

	rawPods, err := listWorkloadRawPods(ctx, clientset, namespace, workloadKind, workloadName)
	if err != nil {
		return nil, fmt.Errorf("诊断读取 Pod 列表失败: %w", err)
	}
	podList := &corev1.PodList{Items: rawPods}

	podNames := make(map[string]struct{}, len(podList.Items))
	for _, p := range podList.Items {
		podNames[p.Name] = struct{}{}
	}

	// 最佳努力拉取命名空间内与工作负载/Pod 相关的 Warning 事件
	var warningEvents []corev1.Event
	if evList, evErr := clientset.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{}); evErr == nil && evList != nil {
		for _, ev := range evList.Items {
			if ev.Type != corev1.EventTypeWarning {
				continue
			}
			objName := ev.InvolvedObject.Name
			if _, ok := podNames[objName]; ok || objName == workloadName || strings.HasPrefix(objName, workloadName+"-") {
				warningEvents = append(warningEvents, ev)
			}
		}
		sort.SliceStable(warningEvents, func(i, j int) bool {
			return eventLastTime(warningEvents[i]).After(eventLastTime(warningEvents[j]))
		})
	}

	// 汇总容器状态，若指定 targetContainer 则优先排序在前
	var checks []diagnosisContainerCheck
	for _, pod := range podList.Items {
		for _, cs := range pod.Status.InitContainerStatuses {
			checks = append(checks, diagnosisContainerCheck{pod: pod, cs: cs, snap: snapshotContainerStatus(pod.Name, cs)})
		}
		for _, cs := range pod.Status.ContainerStatuses {
			checks = append(checks, diagnosisContainerCheck{pod: pod, cs: cs, snap: snapshotContainerStatus(pod.Name, cs)})
		}
	}
	if targetContainer != "" {
		sort.SliceStable(checks, func(i, j int) bool {
			iMatch := checks[i].cs.Name == targetContainer
			jMatch := checks[j].cs.Name == targetContainer
			return iMatch && !jMatch
		})
	}

	now := time.Now().UTC()

	// 1. OOM 内存溢出
	for _, c := range checks {
		if c.snap.OOMKilled {
			evParts := []string{}
			if c.snap.LastMessage != "" {
				evParts = append(evParts, c.snap.LastMessage)
			}
			if logSnippet := fetchDiagnosisLogTail(ctx, clientset, namespace, c.pod.Name, c.cs.Name, true); logSnippet != "" {
				evParts = append(evParts, "最近日志:\n"+logSnippet)
			}
			return &model.DeploymentDiagnosis{
				Category:    "oom",
				Summary:     fmt.Sprintf("容器 %s（Pod %s）因内存超限被内核 OOMKilled，已重启 %d 次", c.cs.Name, c.pod.Name, c.snap.Restarts),
				Evidence:    truncateDiagnosisEvidence(strings.Join(evParts, "\n")),
				Suggestion:  "请适当调大工作负载内存 Limits，或排查应用内存泄漏与运行期堆上限配置。",
				DiagnosedAt: now,
			}, nil
		}
	}
	for _, ev := range warningEvents {
		if ev.Reason == "OOMKilling" || strings.Contains(ev.Message, "OOMKilled") {
			return &model.DeploymentDiagnosis{
				Category:    "oom",
				Summary:     fmt.Sprintf("工作负载 %s 触发 OOMKilled 内存溢出告警", workloadName),
				Evidence:    truncateDiagnosisEvidence(fmt.Sprintf("[%s] %s", ev.Reason, strings.TrimSpace(ev.Message))),
				Suggestion:  "请适当调大工作负载内存 Limits，或排查应用内存泄漏与运行期堆上限配置。",
				DiagnosedAt: now,
			}, nil
		}
	}

	// 2. 镜像拉取失败
	for _, c := range checks {
		if isImagePullReason(c.snap.WaitingReason) {
			evText := c.snap.LastMessage
			if evText == "" {
				if ev := findFirstEventMatching(warningEvents, func(e corev1.Event) bool {
					return isImagePullEvent(e)
				}); ev != nil {
					evText = fmt.Sprintf("[%s] %s", ev.Reason, strings.TrimSpace(ev.Message))
				}
			}
			return &model.DeploymentDiagnosis{
				Category:    "image_pull",
				Summary:     fmt.Sprintf("容器 %s（Pod %s）拉取镜像失败（%s）", c.cs.Name, c.pod.Name, c.snap.WaitingReason),
				Evidence:    truncateDiagnosisEvidence(evText),
				Suggestion:  "请核对镜像仓库地址、Tag 是否存在，以及命名空间 imagePullSecrets 凭证是否有效且未过期。",
				DiagnosedAt: now,
			}, nil
		}
	}
	if ev := findFirstEventMatching(warningEvents, isImagePullEvent); ev != nil {
		return &model.DeploymentDiagnosis{
			Category:    "image_pull",
			Summary:     fmt.Sprintf("工作负载 %s 镜像拉取失败（%s）", workloadName, ev.Reason),
			Evidence:    truncateDiagnosisEvidence(fmt.Sprintf("[%s] %s", ev.Reason, strings.TrimSpace(ev.Message))),
			Suggestion:  "请核对镜像仓库地址、Tag 是否存在，以及命名空间 imagePullSecrets 凭证是否有效且未过期。",
			DiagnosedAt: now,
		}, nil
	}

	// 3. 调度失败
	for _, pod := range podList.Items {
		for _, cond := range pod.Status.Conditions {
			if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse {
				return &model.DeploymentDiagnosis{
					Category:    "scheduling",
					Summary:     fmt.Sprintf("Pod %s 无法调度：集群暂无满足资源或调度约束的可用节点", pod.Name),
					Evidence:    truncateDiagnosisEvidence(fmt.Sprintf("[%s] %s", cond.Reason, strings.TrimSpace(cond.Message))),
					Suggestion:  "请检查集群节点 CPU/内存余量、NodeSelector/污点容忍（Tolerations）及 PVC 绑定状态。",
					DiagnosedAt: now,
				}, nil
			}
		}
	}
	if ev := findFirstEventMatching(warningEvents, func(e corev1.Event) bool {
		return e.Reason == "FailedScheduling"
	}); ev != nil {
		return &model.DeploymentDiagnosis{
			Category:    "scheduling",
			Summary:     fmt.Sprintf("工作负载 %s 调度失败：集群暂无满足条件的可用节点", workloadName),
			Evidence:    truncateDiagnosisEvidence(fmt.Sprintf("[%s] %s", ev.Reason, strings.TrimSpace(ev.Message))),
			Suggestion:  "请检查集群节点 CPU/内存余量、NodeSelector/污点容忍（Tolerations）及 PVC 绑定状态。",
			DiagnosedAt: now,
		}, nil
	}

	// 4. 探针健康检查失败
	if ev := findFirstEventMatching(warningEvents, isProbeEvent); ev != nil {
		evParts := []string{fmt.Sprintf("[%s] %s", ev.Reason, strings.TrimSpace(ev.Message))}
		if podName, containerName := pickLogTarget(checks, ev.InvolvedObject.Name, targetContainer); podName != "" {
			if logSnippet := fetchDiagnosisLogTail(ctx, clientset, namespace, podName, containerName, false); logSnippet != "" {
				evParts = append(evParts, "最近日志:\n"+logSnippet)
			}
		}
		return &model.DeploymentDiagnosis{
			Category:    "probe",
			Summary:     fmt.Sprintf("工作负载 %s 健康检查探针失败，容器未通过就绪/存活探测", workloadName),
			Evidence:    truncateDiagnosisEvidence(strings.Join(evParts, "\n")),
			Suggestion:  "请检查探针路径、端口与 initialDelaySeconds 宽限时间，并确认服务启动耗时及依赖连接正常。",
			DiagnosedAt: now,
		}, nil
	}

	// 5. 容器崩溃 / 启动错误
	for _, c := range checks {
		if isCrashContainer(c.cs, c.snap) {
			reason := c.snap.WaitingReason
			if reason == "" && c.cs.State.Terminated != nil {
				reason = c.cs.State.Terminated.Reason
				if reason == "" {
					reason = fmt.Sprintf("ExitCode=%d", c.cs.State.Terminated.ExitCode)
				}
			}
			if reason == "" && c.cs.LastTerminationState.Terminated != nil {
				reason = fmt.Sprintf("ExitCode=%d", c.cs.LastTerminationState.Terminated.ExitCode)
			}
			if reason == "" {
				reason = "Crash"
			}
			evParts := []string{}
			if c.snap.LastMessage != "" {
				evParts = append(evParts, c.snap.LastMessage)
			}
			preferPrev := c.snap.Restarts > 0 || c.snap.CrashLoop
			if logSnippet := fetchDiagnosisLogTail(ctx, clientset, namespace, c.pod.Name, c.cs.Name, preferPrev); logSnippet != "" {
				evParts = append(evParts, "最近日志:\n"+logSnippet)
			}
			return &model.DeploymentDiagnosis{
				Category:    "crash",
				Summary:     fmt.Sprintf("容器 %s（Pod %s）启动异常并发生崩溃（%s，已重启 %d 次）", c.cs.Name, c.pod.Name, reason, c.snap.Restarts),
				Evidence:    truncateDiagnosisEvidence(strings.Join(evParts, "\n")),
				Suggestion:  "请优先排查崩溃日志中的异常堆栈、环境变量/ConfigMap/Secret 挂载及启动命令配置。",
				DiagnosedAt: now,
			}, nil
		}
	}
	if ev := findFirstEventMatching(warningEvents, func(e corev1.Event) bool {
		return e.Reason == "BackOff" || e.Reason == "Failed"
	}); ev != nil {
		return &model.DeploymentDiagnosis{
			Category:    "crash",
			Summary:     fmt.Sprintf("工作负载 %s 容器启动或运行异常（%s）", workloadName, ev.Reason),
			Evidence:    truncateDiagnosisEvidence(fmt.Sprintf("[%s] %s", ev.Reason, strings.TrimSpace(ev.Message))),
			Suggestion:  "请查看异常 Pod 容器日志及启动配置（环境变量、挂载卷与命令参数）。",
			DiagnosedAt: now,
		}, nil
	}

	// 6. 超时
	if ev := findFirstEventMatching(warningEvents, isTimeoutEvent); ev != nil {
		return &model.DeploymentDiagnosis{
			Category:    "timeout",
			Summary:     fmt.Sprintf("工作负载 %s 发布滚动更新超时，新副本未在期限内就绪", workloadName),
			Evidence:    truncateDiagnosisEvidence(fmt.Sprintf("[%s] %s", ev.Reason, strings.TrimSpace(ev.Message))),
			Suggestion:  "请检查镜像拉取耗时、应用冷启动速度及集群资源水位，必要时调大进度超时阈值。",
			DiagnosedAt: now,
		}, nil
	}

	// 7. 兜底 unknown
	evidence := ""
	if len(warningEvents) > 0 {
		ev := warningEvents[0]
		evidence = truncateDiagnosisEvidence(fmt.Sprintf("[%s] %s", ev.Reason, strings.TrimSpace(ev.Message)))
	} else if len(podList.Items) == 0 {
		evidence = fmt.Sprintf("未在命名空间 %s 中找到工作负载 %s 关联的 Pod", namespace, workloadName)
	}
	return &model.DeploymentDiagnosis{
		Category:    "unknown",
		Summary:     fmt.Sprintf("未在工作负载 %s 中定位到单一明确根因，请结合 Pod 状态与集群事件排查", workloadName),
		Evidence:    evidence,
		Suggestion:  "建议检查目标工作负载 Pod 日志、Warning 事件以及 ArgoCD/控制器同步详情。",
		DiagnosedAt: now,
	}, nil
}

func eventLastTime(e corev1.Event) time.Time {
	if !e.LastTimestamp.IsZero() {
		return e.LastTimestamp.Time
	}
	if !e.EventTime.IsZero() {
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

func findFirstEventMatching(events []corev1.Event, match func(corev1.Event) bool) *corev1.Event {
	for i := range events {
		if match(events[i]) {
			return &events[i]
		}
	}
	return nil
}

func isImagePullReason(reason string) bool {
	switch reason {
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "RegistryUnavailable":
		return true
	default:
		return false
	}
}

func isImagePullEvent(ev corev1.Event) bool {
	msg := strings.ToLower(ev.Message)
	return ev.Reason == "ErrImagePull" || ev.Reason == "ImagePullBackOff" ||
		strings.Contains(msg, "failed to pull image") ||
		strings.Contains(msg, "errimagepull") ||
		strings.Contains(msg, "imagepullbackoff") ||
		strings.Contains(msg, "pull access denied") ||
		strings.Contains(msg, "manifest unknown")
}

func isProbeEvent(ev corev1.Event) bool {
	if ev.Reason == "Unhealthy" {
		return true
	}
	msg := strings.ToLower(ev.Message)
	return strings.Contains(msg, "liveness probe failed") ||
		strings.Contains(msg, "readiness probe failed") ||
		strings.Contains(msg, "startup probe failed")
}

func isCrashContainer(cs corev1.ContainerStatus, snap PodRestartSnapshot) bool {
	if snap.CrashLoop {
		return true
	}
	switch snap.WaitingReason {
	case "CreateContainerConfigError", "CreateContainerError", "RunContainerError", "StartError":
		return true
	}
	if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
		return true
	}
	if cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.ExitCode != 0 && cs.RestartCount > 0 && !cs.Ready {
		return true
	}
	return false
}

func isTimeoutEvent(ev corev1.Event) bool {
	if ev.Reason == "ProgressDeadlineExceeded" || ev.Reason == "DeadlineExceeded" {
		return true
	}
	msg := strings.ToLower(ev.Message)
	return strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "timed out") || strings.Contains(msg, "timeout")
}

type diagnosisContainerCheck struct {
	pod  corev1.Pod
	cs   corev1.ContainerStatus
	snap PodRestartSnapshot
}

func pickLogTarget(checks []diagnosisContainerCheck, preferredPod, preferredContainer string) (string, string) {
	for _, c := range checks {
		if preferredPod != "" && c.pod.Name == preferredPod {
			if preferredContainer == "" || c.cs.Name == preferredContainer {
				return c.pod.Name, c.cs.Name
			}
		}
	}
	if len(checks) > 0 {
		return checks[0].pod.Name, checks[0].cs.Name
	}
	return "", ""
}

func fetchDiagnosisLogTail(ctx context.Context, clientset kubernetes.Interface, namespace, podName, containerName string, preferPrevious bool) string {
	tail := diagnosisLogTailLines
	tryFetch := func(prev bool) string {
		opts := &corev1.PodLogOptions{
			TailLines: &tail,
			Previous:  prev,
		}
		if containerName != "" {
			opts.Container = containerName
		}
		raw, err := clientset.CoreV1().Pods(namespace).GetLogs(podName, opts).DoRaw(ctx)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	if preferPrevious {
		if s := tryFetch(true); s != "" {
			return s
		}
	}
	return tryFetch(false)
}

func truncateDiagnosisEvidence(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxDiagnosisEvidenceLen {
		return s
	}
	return string(runes[:maxDiagnosisEvidenceLen]) + "..."
}
