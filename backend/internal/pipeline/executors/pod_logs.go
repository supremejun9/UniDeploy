package executors

import (
	"bufio"
	"context"
	"io"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// podLogFollowTimeout 日志跟随总预算：覆盖 Pod 调度等待与容器 waiting（拉镜像/
// 排队）阶段的重试；上限须大于节点 Job 的常规启动耗时，避免长镜像拉取期间
// 日志与 GIT_COMMIT 捕获再次丢失
const podLogFollowTimeout = 10 * time.Minute

// followPodLogs 等 Pod 出现后跟读容器日志逐行上报（onLine 可空，供 GIT_COMMIT 等
// 产物捕获回调）。容器 waiting（ContainerCreating 拉镜像/排队）时打开日志流会失败：
// 重试直到可跟随、Job 进入终态或超出预算，而不是直接放弃丢失全部日志。
// 日志是尽力而为的数据面（终态判定以 Job 状态为准），任何退出都不报错
func followPodLogs(ctx context.Context, client *native.Client, jobName string, container string, tc *pipeline.TaskContext, onLine func(string)) {
	deadline := time.Now().Add(podLogFollowTimeout)
	var pod *corev1.Pod
	for {
		pod, _ = client.JobPod(ctx, jobName)
		if pod != nil || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(executorPollEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if pod == nil {
		return
	}
	tc.WriteLog("Pod " + pod.Name + " 已启动，开始跟读日志")
	var reader io.ReadCloser
	for attempt := 0; ; attempt++ {
		var err error
		reader, err = client.FollowContainerLog(ctx, pod.Name, container)
		if err == nil {
			break
		}
		// Job 已终态：容器不会再产生日志，放弃（无日志流 ≠ 无终态）
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		job, jerr := client.GetJob(qctx, jobName)
		qcancel()
		if jerr == nil {
			switch native.MapJobStatus(job) {
			case native.BuildStatusSuccess, native.BuildStatusFailure, native.BuildStatusAborted:
				return
			}
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			tc.WriteLog("日志流打开失败（容器可能尚未启动）: " + err.Error())
			return
		}
		if attempt == 0 {
			tc.WriteLog("容器尚未启动（拉取镜像或排队中），等待日志流…")
		}
		timer := time.NewTimer(executorPollEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	defer reader.Close()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := scanner.Text()
		tc.WriteLog(line)
		if onLine != nil {
			onLine(line)
		}
	}
	// 扫描异常退出（如超长行外的 IO 错误）不静默：写一行告警便于排查
	// （GIT_COMMIT 捕获可能因此缺失，节点日志留痕）
	if err := scanner.Err(); err != nil {
		tc.WriteLog("日志流读取异常终止: " + err.Error())
	}
}
