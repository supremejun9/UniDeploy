package executors

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// BuildKitExecutor 镜像构建节点：直接复用 NativeProvider 的构建链路
// （git/registry 凭证 Secret 渲染、BuildKit 特权 Job、两容器增量日志）。
// 构建成功后 ReportOutput("IMAGE_REF", ...)，下游部署节点经 Variables 消费；
// 上报值与 Job 实际推送镜像同参同源推导，必然一致。
// config: image_tag（可选，注入 TAG 参数决定产物 tag；缺省走触发参数/应用配置推导）
type BuildKitExecutor struct {
	provider *service.NativeProvider
	runs     *repository.PipelineRepository
}

// 编译期接口满足性检查
var _ pipeline.TaskExecutor = (*BuildKitExecutor)(nil)

func NewBuildKitExecutor(provider *service.NativeProvider, runs *repository.PipelineRepository) *BuildKitExecutor {
	return &BuildKitExecutor{provider: provider, runs: runs}
}

func (e *BuildKitExecutor) Type() string { return "buildkit" }

func (e *BuildKitExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	// 定位 run → pipeline（native 触发链路按 pipeline 维度渲染凭证与参数）
	run, err := e.runs.FindRunByID(ctx, tc.RunID.String())
	if err != nil {
		return fmt.Errorf("加载运行记录失败: %w", err)
	}
	if run.Pipeline == nil {
		return fmt.Errorf("运行记录缺失流水线配置")
	}
	// 构建参数：Variables 为基底（含触发参数与上游产出）。
	// config.image_tag 显式配置时注入 TAG 参数参与实际构建——
	// 产物引用一律经 ResolveImageRef 推导（与 TriggerBuild 同参同源），
	// 上报值与 Job 实际推送的镜像必然一致，杜绝"上报值与产物脱节"
	params := maps.Clone(tc.Variables)
	if tag := configStr(tc.Node.Config, "image_tag"); tag != "" {
		params["TAG"] = tag
	}
	imageRef, err := e.provider.ResolveImageRef(ctx, run.Pipeline, params)
	if err != nil {
		return fmt.Errorf("推导产物镜像引用失败: %w", err)
	}

	// 触发构建：nodeRunID 作为 Job 命名与凭证 Secret 回收的关联键
	result, err := e.provider.TriggerBuild(ctx, run.Pipeline, tc.NodeRunID.String(), params)
	if err != nil {
		return err
	}
	jobName := result.ExternalRef
	tc.SetExternalRef(jobName)
	tc.WriteLog("构建 Job 已创建: " + jobName)

	// 轮询终态 + 增量上报日志（provider 的增量语义为字节偏移）
	since := 0
	ticker := time.NewTicker(executorPollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			since = e.drainLogs(ctx, jobName, since, tc)
			status, err := e.provider.GetBuildStatus(ctx, jobName, 0)
			if err != nil {
				continue // 单次状态查询抖动不判死，以超时/取消兜底
			}
			switch status {
			case native.BuildStatusSuccess:
				tc.ReportOutput("IMAGE_REF", imageRef)
				tc.WriteLog("构建完成，产物镜像: " + imageRef)
				return nil
			case native.BuildStatusFailure:
				return fmt.Errorf("BuildKit 构建失败（Job %s），详情见节点日志", jobName)
			case native.BuildStatusAborted:
				return fmt.Errorf("BuildKit 构建被中止（Job %s）", jobName)
			}
		}
	}
}

// drainLogs 拉取增量日志逐行上报，返回新偏移；单次失败保持原偏移下次重试
func (e *BuildKitExecutor) drainLogs(ctx context.Context, jobName string, since int, tc *pipeline.TaskContext) int {
	lines, next, err := e.provider.GetBuildLogs(ctx, jobName, 0, since)
	if err != nil {
		return since
	}
	for _, line := range lines {
		tc.WriteLog(line)
	}
	return next
}
