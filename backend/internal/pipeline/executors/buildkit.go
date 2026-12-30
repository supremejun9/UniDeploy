package executors

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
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
		// 优先消费上游 java_compile 产出的编译后工作区 COMPILED_WORKSPACE_REF（已含 target/*.jar 且完成权限归一化），
		// 未接入 java_compile 时平滑回退 git_clone 的原始源码工作区 WORKSPACE_REF
		key := strings.TrimSpace(vars["COMPILED_WORKSPACE_REF"])
		if key == "" {
			key = strings.TrimSpace(vars["WORKSPACE_REF"])
		}
		if key == "" {
			return nil, fmt.Errorf("源码来源为上游节点，但未获取到 COMPILED_WORKSPACE_REF 或 WORKSPACE_REF（请确认上游 git_clone / java_compile 节点已成功执行）")
		}
		if err := storage.ValidateObjectKey(key); err != nil {
			return nil, fmt.Errorf("上游工作区引用非法: %w", err)
		}
		return &buildSource{mode: buildSourceUpstream, objectKey: key}, nil
	default:
		return nil, fmt.Errorf("source 取值非法（仅允许 git / upstream）: %s", configStr(cfg, "source"))
	}
}

// configStringList 从节点 config 抽取去空去重保序的字符串列表，同时兼容
// JSON 字符串数组（[]any / []string）与逗号分隔字符串两种形态。
func configStringList(cfg model.JSONMap, key string) []string {
	raw, ok := cfg[key]
	if !ok || raw == nil {
		return nil
	}
	var candidates []string
	switch v := raw.(type) {
	case string:
		candidates = strings.Split(v, ",")
	case []string:
		candidates = v
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				candidates = append(candidates, s)
			}
		}
	default:
		return nil
	}
	out := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, item := range candidates {
		id := strings.TrimSpace(item)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// validateBuildKitNodeOverrides 校验节点级 resource_profile / disable_cache / node_selector 类型合法性
func validateBuildKitNodeOverrides(cfg model.JSONMap) error {
	if p := strings.TrimSpace(configStr(cfg, "resource_profile")); p != "" {
		if _, err := native.ResolveBuildResources(p); err != nil {
			return err
		}
	}
	if rawDisable, ok := cfg["disable_cache"]; ok && rawDisable != nil {
		switch v := rawDisable.(type) {
		case bool:
		case string:
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				if _, err := strconv.ParseBool(trimmed); err != nil {
					return fmt.Errorf("disable_cache 取值非法（须为布尔值 true/false）: %s", v)
				}
			}
		default:
			return fmt.Errorf("disable_cache 类型非法（须为布尔值）")
		}
	}
	if rawSelector, ok := cfg["node_selector"]; ok && rawSelector != nil {
		switch v := rawSelector.(type) {
		case string, map[string]string:
		case map[string]any:
			for k, val := range v {
				if strings.TrimSpace(k) == "" {
					return fmt.Errorf("node_selector 标签键不能为空")
				}
				if _, ok := val.(string); !ok {
					return fmt.Errorf("node_selector[%q] 标签值须为字符串", strings.TrimSpace(k))
				}
			}
		default:
			return fmt.Errorf("node_selector 类型非法（须为对象或字符串）")
		}
	}
	return nil
}

// pipelineForBuild 节点级构建配置覆盖流水线级 NativeConfig：
// DAG 流水线没有引擎配置表单，编译镜像（base_image→BUILD_BASE_IMAGE）、运行镜像
// （runtime_base_image→RUNTIME_BASE_IMAGE）、构建上下文子目录（context_dir）、
// 私有依赖凭证（build_credential_ids）、资源档位（resource_profile）、远端缓存开关
// （disable_cache）与构建节点选择器（node_selector）均可在 buildkit 节点上配置。
// 浅拷贝并克隆 NativeConfig，不污染缓存中的 pipeline 对象；
// 节点均未配置时原样返回（保留流水线级缺省，格式校验由 Job 渲染层统一把关）
func pipelineForBuild(pipeline *model.Pipeline, cfg model.JSONMap) *model.Pipeline {
	overrideKeys := []string{"base_image", "runtime_base_image", "context_dir", "resource_profile"}
	overrides := make(map[string]string, len(overrideKeys)+3)
	for _, key := range overrideKeys {
		if v := strings.TrimSpace(configStr(cfg, key)); v != "" {
			overrides[key] = v
		}
	}
	if credIDs := configStringList(cfg, "build_credential_ids"); len(credIDs) > 0 {
		overrides["build_credential_ids"] = strings.Join(credIDs, ",")
	}
	if rawDisable, ok := cfg["disable_cache"]; ok && rawDisable != nil {
		switch v := rawDisable.(type) {
		case bool:
			overrides["disable_cache"] = strconv.FormatBool(v)
		case string:
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				if b, err := strconv.ParseBool(trimmed); err == nil {
					overrides["disable_cache"] = strconv.FormatBool(b)
				} else {
					overrides["disable_cache"] = trimmed
				}
			}
		}
	}
	if rawSelector, ok := cfg["node_selector"]; ok && rawSelector != nil {
		switch v := rawSelector.(type) {
		case string:
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				overrides["node_selector"] = trimmed
			}
		case map[string]string:
			if buf, err := json.Marshal(v); err == nil {
				overrides["node_selector"] = string(buf)
			}
		case map[string]any:
			sel := make(map[string]string, len(v))
			for k, val := range v {
				if ck := strings.TrimSpace(k); ck != "" {
					if s, ok := val.(string); ok {
						sel[ck] = strings.TrimSpace(s)
					} else {
						sel[ck] = fmt.Sprint(val)
					}
				}
			}
			if buf, err := json.Marshal(sel); err == nil {
				overrides["node_selector"] = string(buf)
			}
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
	if err := validateBuildKitNodeOverrides(tc.Node.Config); err != nil {
		return err
	}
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
	params := make(map[string]string, len(tc.Variables)+1)
	maps.Copy(params, tc.Variables)
	if tag := configStr(tc.Node.Config, "image_tag"); tag != "" {
		params["TAG"] = tag
	}
	reserve := func(requested string) (string, error) {
		reserveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ref, err := e.runs.ReserveBuildImage(reserveCtx, run.ID, tc.NodeRunID.String(), tc.Attempt, tc.Lease, requested)
		if err == nil && ref != requested {
			tc.WriteLog("镜像引用已分配: " + requested + " -> " + ref)
		}
		return ref, err
	}
	result, err := e.provider.TriggerDAGBuildWithLog(ctx, pipelineForBuild(run.Pipeline, tc.Node.Config), tc.NodeRunID.String(), params, downloadURL, reserve, tc.WriteLog)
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
	pollGuard := jobPollGuard{target: jobName}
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
				if failErr := pollGuard.onErr(err); failErr != nil {
					return failErr
				}
				continue // 阈值内瞬态状态查询抖动继续等待，连续超阈值判死防无限挂起
			}
			pollGuard.ok()
			switch status {
			case native.BuildStatusSuccess:
				tc.ReportOutput("IMAGE_REF", result.ImageRef)
				tc.WriteLog("构建完成，产物镜像: " + result.ImageRef)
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
