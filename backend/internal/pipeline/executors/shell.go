package executors

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// 执行器公共常量与轮询节奏（对齐 native 构建的资源观感）
const (
	shellContainerName  = "main"
	shellLogWaitTimeout = 30 * time.Second // Job 终态后等待日志流排空的上限
)

var executorPollEvery = 2 * time.Second

// ShellExecutor 通用脚本节点：在平台所在集群 unideploy-builds 命名空间
// 拉起单容器 K8s Job 执行 config.script，标准输出/错误经 WriteLog 实时上报。
// config: image（留空使用 ALPINE_IMAGE）、script（必填，sh 语法）、timeout_seconds（可选）
type ShellExecutor struct {
	client       *native.Client
	defaultImage string
}

// 编译期接口满足性检查
var _ pipeline.TaskExecutor = (*ShellExecutor)(nil)

func NewShellExecutor(client *native.Client, defaultImage string) *ShellExecutor {
	return &ShellExecutor{client: client, defaultImage: defaultImage}
}

func (e *ShellExecutor) Type() string { return "shell" }

// CancelExternal 恢复重放路径回收孤儿脚本 Job（统一 Cancel 接口）：
// 进程重启前在跑的 Job watch 已消亡，引擎凭落库 ExternalRef 代调删除
func (e *ShellExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	deleteJobOnCancel(ctx, e.client, externalRef, tc, "脚本")
}

func (e *ShellExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	script, err := requireConfig(tc.Node.Config, "script")
	if err != nil {
		return err
	}
	image := configStr(tc.Node.Config, "image")
	if image == "" {
		image = e.defaultImage
	}
	jobName := "sh-" + native.DeriveJobName(tc.NodeRunID.String(), time.Now())
	job := shellJobSpec(shellJobInput{
		name:       jobName,
		namespace:  e.client.Namespace(),
		image:      image,
		script:     script,
		pipelineID: tc.Node.PipelineID,
		runID:      tc.RunID.String(),
		variables:  tc.Variables,
	})
	if err := e.client.CreateJob(ctx, job); err != nil {
		return fmt.Errorf("创建脚本 Job 失败: %w", err)
	}
	tc.SetExternalRef(jobName)
	tc.WriteLog(fmt.Sprintf("脚本 Job 已创建: %s（image=%s）", jobName, image))
	return e.watch(ctx, jobName, tc)
}

// watch 轮询 Job 终态；日志由独立 goroutine 流式跟读（绑定子 logCtx），终态排空后取消防止 goroutine 泄漏
func (e *ShellExecutor) watch(ctx context.Context, jobName string, tc *pipeline.TaskContext) error {
	logCtx, logCancel := context.WithCancel(ctx)
	defer logCancel()
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		e.streamLogs(logCtx, jobName, tc)
	}()

	ticker := time.NewTicker(executorPollEvery)
	defer ticker.Stop()
	guard := &jobPollGuard{target: jobName}
	for {
		select {
		case <-ctx.Done():
			logCancel()
			waitLogDrain(logDone)
			deleteJobOnCancel(ctx, e.client, jobName, tc, "脚本")
			return ctx.Err()
		case <-ticker.C:
			job, err := e.client.GetJob(ctx, jobName)
			if err != nil {
				// 瞬时抖动/传播延迟继续等；连续失败超阈值判死，防节点无限悬挂
				if ferr := guard.onErr(err); ferr != nil {
					return fmt.Errorf("脚本 Job 状态查询失败: %w", ferr)
				}
				continue
			}
			guard.ok()
			switch native.MapJobStatus(job) {
			case native.BuildStatusSuccess:
				waitLogDrain(logDone)
				tc.WriteLog("脚本执行完成")
				return nil
			case native.BuildStatusFailure:
				waitLogDrain(logDone)
				return fmt.Errorf("脚本 Job 失败（%s），详情见节点日志", jobName)
			case native.BuildStatusAborted:
				waitLogDrain(logDone)
				return fmt.Errorf("脚本 Job 被中止（%s）", jobName)
			}
		}
	}
}

// streamLogs 等 Pod 出现后跟读主容器日志逐行上报；读取错误静默结束
// （终态判定以 Job 状态为准，日志是尽力而为的数据面）
func (e *ShellExecutor) streamLogs(ctx context.Context, jobName string, tc *pipeline.TaskContext) {
	followPodLogs(ctx, e.client, jobName, shellContainerName, tc, nil)
}

// waitLogDrain 等日志流排空（终态后立刻返回会截掉尾部输出）
func waitLogDrain(done <-chan struct{}) {
	select {
	case <-done:
	case <-time.After(shellLogWaitTimeout):
	}
}

type shellJobInput struct {
	name       string
	namespace  string
	image      string
	script     string
	pipelineID string
	runID      string
	// variables 运行变量（触发参数 + 上游节点产出）注入容器 env：
	// 脚本可经 $TAG / $GIT_COMMIT 等引用；此前不注入导致 shell 节点拿不到任何变量
	variables map[string]string
}

// envNamePattern 容器 env 变量名合法形态（非法名跳过，不阻断节点）
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// buildEnv 变量表 → 容器 Env（按名排序保证 spec 稳定可预期）
func buildEnv(vars map[string]string) []corev1.EnvVar {
	if len(vars) == 0 {
		return nil
	}
	names := make([]string, 0, len(vars))
	for name := range vars {
		if envNamePattern.MatchString(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	env := make([]corev1.EnvVar, 0, len(names))
	for _, name := range names {
		env = append(env, corev1.EnvVar{Name: name, Value: vars[name]})
	}
	return env
}

// shellJobSpec 单容器脚本 Job：失败不重试（重试语义归平台）、完成 TTL 自清理、
// 资源配额对齐 native 构建，防止脚本挤占平台负载
func shellJobSpec(in shellJobInput) *batchv1.Job {
	deadline := int64(1800) // 与 native 构建超时对齐（30min）
	ttl := int32(3600)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      in.name,
			Namespace: in.namespace,
			Labels:    native.BuildResourceLabels(in.pipelineID, in.runID),
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            newInt32(0),
			ActiveDeadlineSeconds:   &deadline,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					// 与 native/job.go 同规则：构建 Pod 不挂载 ServiceAccount Token，
					// 持 K8s API 凭据等于把权限放大到集群控制面
					AutomountServiceAccountToken: newBoolPtr(false),
					Containers: []corev1.Container{{
						Name:            shellContainerName,
						Image:           in.image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"/bin/sh", "-c", in.script},
						Env:             buildEnv(in.variables),
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("500m"),
								corev1.ResourceMemory: resource.MustParse("512Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("2"),
								corev1.ResourceMemory: resource.MustParse("2Gi"),
							},
						},
					}},
				},
			},
		},
	}
}

func newInt32(v int32) *int32 { return &v }

func newBoolPtr(v bool) *bool { return &v }
