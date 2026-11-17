package native

import (
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// 标准构建状态：与 service.BuildStatusQueued 等常量逐字对齐。
// 本地定义而非引用 service——步骤 3 的 NativeProvider 适配器位于 service 包，
// 反向引用会形成循环依赖
const (
	BuildStatusQueued  = "QUEUED"
	BuildStatusRunning = "RUNNING"
	BuildStatusSuccess = "SUCCESS"
	BuildStatusFailure = "FAILURE"
	BuildStatusAborted = "ABORTED"
)

// MapJobStatus 将 K8s Job 状态归一化为 PipelineProvider 标准状态集
// （QUEUED/RUNNING/SUCCESS/FAILURE/ABORTED），规则：
//   - 删除中（DeletionTimestamp 非空）→ ABORTED（平台/运维取消）
//   - JobComplete=True → SUCCESS
//   - JobFailed=True → FAILURE（activeDeadlineSeconds 到点的
//     DeadlineExceeded 同样经 Failed 条件进入该分支）
//   - Spec.Suspend=true → QUEUED（挂起即排队）
//   - 有活跃 Pod 但尚无 Ready Pod → QUEUED（调度/拉镜像/启动中）
//   - 其余 → RUNNING
//
// 注意：Ready 语义依赖主容器无 readinessProbe（未定义探针时 Running 即 Ready），
// 本模板恰好如此，该判据成立
func MapJobStatus(job *batchv1.Job) string {
	if job == nil {
		return ""
	}
	if job.DeletionTimestamp != nil {
		return BuildStatusAborted
	}
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return BuildStatusSuccess
		case batchv1.JobFailed:
			return BuildStatusFailure
		}
	}
	if job.Spec.Suspend != nil && *job.Spec.Suspend {
		return BuildStatusQueued
	}
	// Ready 为 nil（旧版语义）或显式 0：有活跃 Pod 但尚无可服务 Pod → 排队
	if job.Status.Active > 0 && (job.Status.Ready == nil || *job.Status.Ready == 0) {
		return BuildStatusQueued
	}
	return BuildStatusRunning
}
