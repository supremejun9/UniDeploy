package executors

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/storage"
)

// buildkit 源码来源：config.source 合法值（缺省 = 原生 git 克隆，向后兼容老流水线）
const (
	buildSourceGit      = "git"
	buildSourceUpstream = "upstream"

	// upstreamDownloadTTL 上游工作区下载凭证时效：覆盖 2Gi 级解压构建全程的一半，
	// 短于 git_clone 上传 TTL（凭证各司其职、最小暴露面）
	upstreamDownloadTTL = 30 * time.Minute
)

// BuildKitExecutor 镜像构建节点：直接复用 NativeProvider 的构建链路
// （git/registry 凭证 Secret 渲染、BuildKit 特权 Job、两容器增量日志）。
// 构建成功后 ReportOutput("IMAGE_REF", ...)，下游部署节点经 Variables 消费；
// 上报值与 Job 实际推送镜像同参同源推导，必然一致。
// config: source（git=原生克隆[默认] | upstream=消费上游 WORKSPACE_REF 压缩包）、
// image_tag（可选，注入 TAG 参数决定产物 tag；缺省走触发参数/应用配置推导）、
// base_image（可选，编译镜像；覆盖流水线级 NativeConfig["base_image"]）、
// runtime_base_image（可选，运行镜像；覆盖流水线级 NativeConfig["runtime_base_image"]）
type BuildKitExecutor struct {
	provider *service.NativeProvider
	runs     *repository.PipelineRepository
	store    *storage.Client
}

// 编译期接口满足性检查
var _ pipeline.TaskExecutor = (*BuildKitExecutor)(nil)

func NewBuildKitExecutor(provider *service.NativeProvider, runs *repository.PipelineRepository, store *storage.Client) *BuildKitExecutor {
	return &BuildKitExecutor{provider: provider, runs: runs, store: store}
}

func (e *BuildKitExecutor) Type() string { return "buildkit" }

// CancelExternal 恢复重放路径回收孤儿构建 Job（统一 Cancel 接口）：
// 复用 provider.CancelBuild（自带独立短超时与幂等容 NotFound）
func (e *BuildKitExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	e.provider.CancelBuild(ctx, externalRef)
	tc.WriteLog("已回收构建 Job: " + externalRef)
}

// buildSource 校验后的源码来源配置
type buildSource struct {
	mode      string // git | upstream
	objectKey string // upstream 模式：上游产出的对象键
}

// parseBuildSource 解析并校验 config.source 与上游产出变量：
// 非法取值直接拒绝（防笔误静默回落 git 模式构建了错误源码）；
// upstream 模式缺失 WORKSPACE_REF 或键非法时立即报错（节点失败），
// 而不是等 init 容器下载 404 才暴露
func parseBuildSource(cfg model.JSONMap, vars map[string]string) (*buildSource, error) {
	switch configStr(cfg, "source") {
	case "", buildSourceGit:
		return &buildSource{mode: buildSourceGit}, nil
	case buildSourceUpstream:
		key := vars["WORKSPACE_REF"]
		if key == "" {
			return nil, fmt.Errorf("源码来源为上游节点，但未获取到 WORKSPACE_REF（请确认上游 git_clone 节点已成功执行并产出该变量）")
		}
		if err := storage.ValidateObjectKey(key); err != nil {
			return nil, fmt.Errorf("上游工作区引用非法: %w", err)
		}
		return &buildSource{mode: buildSourceUpstream, objectKey: key}, nil
	default:
		return nil, fmt.Errorf("source 取值非法（仅允许 git / upstream）: %s", configStr(cfg, "source"))
	}
}

// pipelineForBuild 节点级基础镜像/运行镜像覆盖流水线级 NativeConfig：
// DAG 流水线没有引擎配置表单，编译镜像（base_image→BUILD_BASE_IMAGE）与运行镜像
// （runtime_base_image→RUNTIME_BASE_IMAGE）在 buildkit 节点上选择（数据源＝系统设置
// 基础镜像库）。浅拷贝并克隆 NativeConfig，不污染缓存中的 pipeline 对象；
// 节点均未配置时原样返回（保留流水线级缺省，格式校验由 Job 渲染层统一把关）
func pipelineForBuild(pipeline *model.Pipeline, cfg model.JSONMap) *model.Pipeline {
	overrideKeys := []string{"base_image", "runtime_base_image"}
	overrides := make(map[string]string, len(overrideKeys))
	for _, key := range overrideKeys {
		if v := strings.TrimSpace(configStr(cfg, key)); v != "" {
			overrides[key] = v
		}
	}
	if len(overrides) == 0 {
		return pipeline
	}
	override := *pipeline
	override.NativeConfig = maps.Clone(pipeline.NativeConfig)
	if override.NativeConfig == nil {
		override.NativeConfig = model.ParamMap{}
	}
	maps.Copy(override.NativeConfig, overrides)
	return &override
}

func (e *BuildKitExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	// 源码来源判定先行：upstream 模式的变量/键校验在创建任何集群资源前完成
	src, err := parseBuildSource(tc.Node.Config, tc.Variables)
	if err != nil {
		return err
	}
	var downloadURL string
	if src.mode == buildSourceUpstream {
		if !e.store.Enabled() {
			return fmt.Errorf("平台未配置对象存储（S3_ENDPOINT 等），无法下载上游工作区")
		}
		downloadURL, err = e.store.PresignGetObjectTTL(ctx, src.objectKey, upstreamDownloadTTL)
		if err != nil {
			return fmt.Errorf("生成上游工作区下载签名失败: %w", err)
		}
		tc.WriteLog("源码来源: 上游工作区 " + src.objectKey)
	}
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
	// 同名 tag 防不滚动：ArgoCD 镜像引用未变化不触发滚动，与该流水线最近一次
	// 成功构建产物同 tag 时自动追加序号（app:v1 → app:v1-2）并按新 tag 重新推导，
	// 触发参数（params["TAG"]）同步改写保证 Job 实际推送与上报一致
	if newTag, hit := sameTagBump(imageRef, e.lastBuildImageRef(ctx, run, tc)); hit {
		params["TAG"] = newTag
		if bumped, berr := e.provider.ResolveImageRef(ctx, run.Pipeline, params); berr == nil {
			tc.WriteLog("镜像 tag 与最近一次构建重复，自动追加序号: " + imageRef + " -> " + bumped)
			imageRef = bumped
		}
	}

	// 触发构建：nodeRunID 作为 Job 命名与凭证 Secret 回收的关联键；
	// upstream 模式传预签名下载 URL（构建侧不再解析 Git 凭证）
	result, err := e.provider.TriggerBuild(ctx, pipelineForBuild(run.Pipeline, tc.Node.Config), tc.NodeRunID.String(), params, downloadURL)
	if err != nil {
		return err
	}
	jobName := result.ExternalRef
	tc.SetExternalRef(jobName)
	tc.WriteLog("构建 Job 已创建: " + jobName)
	if result.DockerfileSnapshot != "" {
		// 平台托管 Dockerfile 留痕：模板版本/参数/内容 hash 落节点 outputs
		tc.ReportOutput("DOCKERFILE_SNAPSHOT", result.DockerfileSnapshot)
	}

	// 轮询终态 + 增量上报日志（provider 的增量语义为字节偏移）
	since := 0
	ticker := time.NewTicker(executorPollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// 取消路径删除已提交的构建 Job：只删本 run 的 Job（ExternalRef 即 Job 名，
			// TriggerBuild 成功后才进入轮询）；删除失败由 Job TTL 兜底回收
			e.provider.CancelBuild(ctx, jobName)
			tc.WriteLog("构建已取消，已删除构建 Job: " + jobName)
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

// lastBuildImageRef 该流水线最近一次成功构建的产物引用；查询失败静默跳过去重
// （历史查询不可用不应阻断构建，回退到旧行为：同名 tag 不滚动由人工换 tag 规避）
func (e *BuildKitExecutor) lastBuildImageRef(ctx context.Context, run *model.PipelineRun, tc *pipeline.TaskContext) string {
	ref, err := e.runs.FindLastBuildImageRef(ctx, run.Pipeline.ID, tc.RunID.String())
	if err != nil {
		return ""
	}
	return ref
}

// sameTagBump 与最近一次构建产物同 tag 时返回追加序号后的 TAG 参数与命中标记；
// 仅精确同 tag 命中（上次已 bump 成 -2 后重推原 tag，与 -2 不同则正常推送原 tag，
// ArgoCD 引用变化自然滚动）
func sameTagBump(imageRef, lastRef string) (string, bool) {
	if lastRef == "" || imageRef != lastRef {
		return "", false
	}
	i := strings.LastIndex(imageRef, ":")
	if i < 0 {
		return "", false
	}
	return imageRef[i+1:] + "-2", true
}
