package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

type RunLogsResult struct {
	Lines    []string `json:"lines"`
	Next     int      `json:"next"`
	Status   string   `json:"status"`
	Finished bool     `json:"finished"`
	// Diagnostics 失败诊断行（无构建号或拉取不到日志时的原因回看）
	Diagnostics []string `json:"diagnostics,omitempty"`
	// LogFetchError 拉取引擎日志失败的原因；明确显示而非伪装成“暂无日志”
	LogFetchError string `json:"log_fetch_error,omitempty"`
}

// GetRunStatus 返回运行记录；pending/running 时同步刷新一次 Jenkins 状态
func (s *PipelineService) GetRunStatus(ctx context.Context, runID string) (*model.PipelineRun, error) {
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, err
	}
	if run.Status == model.PipelineRunStatusPending || run.Status == model.PipelineRunStatusRunning {
		if s.refreshRun(ctx, run) {
			// 刷新可能已写入终态/构建号，重取以保证返回最新落库数据
			if fresh, err := s.pipelines.FindRunByID(ctx, runID); err == nil {
				run = fresh
			}
		}
	}
	return run, nil
}

// GetRunLogs 增量拉取构建日志：since 为上一次返回的偏移；终态记录回退读取日志快照
func (s *PipelineService) GetRunLogs(ctx context.Context, runID string, since int) (*RunLogsResult, error) {
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, err
	}
	result := &RunLogsResult{Lines: []string{}, Next: since, Status: run.Status}
	if run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning {
		result.Finished = true
	}
	// 失败记录附带诊断行：刷新、重启或 Jenkins 离线后仍可回看当时原因
	if run.FailureDetail != nil {
		jobName := ""
		if run.Pipeline != nil {
			jobName = run.Pipeline.JenkinsJob
		}
		result.Diagnostics = run.FailureDetail.FormatLines(run.ID, jobName)
	}
	// 终态且已有快照：直接切片返回，避免依赖 Jenkins 可用性
	if result.Finished && run.LogSnapshot != nil {
		appendLogSlice(result, *run.LogSnapshot, since)
		return result, nil
	}
	// DAG 运行：无外部引擎，日志即各节点日志按执行顺序聚合。
	// 聚合文本随节点日志原位追加而非前缀稳定（前序节点段变长会使后序段头
	// 整体后移），字节偏移增量协议不成立——运行中每次全量返回，由前端按
	// provider 替换渲染；终态后节点日志不再变化，走快照增量分支
	if run.Provider == model.PipelineProviderDAG {
		text, err := s.aggregateDAGRunLog(ctx, runID)
		if err != nil {
			return nil, err
		}
		result.Lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		result.Next = len(text)
		return result, nil
	}
	provider := s.providerFor(run.Provider)
	if provider == nil || !provider.Configured() {
		return result, nil
	}
	// 引擎侧定位符：native 为 external_ref，jenkins 回退 pipeline 的 Job 名
	locator := run.ExternalRef
	if locator == "" {
		locator = run.Pipeline.JenkinsJob
	}
	// 无任何引擎侧定位符时无法拉取：明确返回空结果而非报错
	if locator == "" || (run.JenkinsBuildID == 0 && run.ExternalRef == "") {
		return result, nil
	}
	lines, next, err := provider.GetBuildLogs(ctx, locator, run.JenkinsBuildID, since)
	if err != nil {
		// 拉取失败明确返回原因，不伪装成“暂无日志”
		logger.L.Warn("拉取构建日志失败", zap.String("run", run.ID), zap.Error(err))
		result.LogFetchError = jenkins.RedactSensitive(err.Error())
		return result, nil
	}
	result.Lines = lines
	result.Next = next
	return result, nil
}

// HandleJenkinsCallback 处理 Jenkins 构建回调（Notification 插件格式）：
// STARTED → running，COMPLETED/FINIALIZED → 终态并取消轮询。返回是否更新了记录。
func (s *PipelineService) HandleJenkinsCallback(ctx context.Context, jobName string, buildID int, phase string, status string) (bool, error) {
	run, err := s.pipelines.FindActiveRunByBuild(ctx, jobName, buildID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return false, nil
		}
		return false, err
	}
	switch strings.ToUpper(phase) {
	case jenkinsPhaseStarted:
		return s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusRunning, nil, nil, nil)
	case jenkinsPhaseCompleted, jenkinsPhaseFinalized:
		return s.finishRun(ctx, run.ID, normalizeBuildStatus(status), &buildID, nil)
	default:
		return false, nil
	}
}

// normalizeBuildStatus 将 Provider 归一化状态映射为平台运行记录终态：
// 回调/查询已处于终态收敛场景，除 success/aborted 外（含 FAILURE 与未知值）
// 一律保守判定为 failed（基础映射收拢于 NormalizeCIStatus）
func normalizeBuildStatus(status string) string {
	switch NormalizeCIStatus(status) {
	case model.PipelineRunStatusSuccess:
		return model.PipelineRunStatusSuccess
	case model.PipelineRunStatusAborted:
		return model.PipelineRunStatusAborted
	default:
		return model.PipelineRunStatusFailed
	}
}

// HandleCICallback 处理通用 CI Webhook 回调（GitLab CI / GitHub Actions / Tekton 等
// 构建完成后回调推进状态，与 Jenkins Notification 插件格式解耦）：
// 按 pipeline 定位最新进行中的运行记录并推进状态；image_tag 合并进运行参数，
// build_log 保存为日志快照（超长保留尾部）。返回是否处理了记录。
func (s *PipelineService) HandleCICallback(ctx context.Context, pipelineID string, status string, imageTag string, buildLog string) (bool, error) {
	run, err := s.pipelines.FindLatestActiveByPipeline(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return false, nil
		}
		return false, err
	}
	// DAG 运行的状态推进由引擎租约独占，外部 CI 回调不允许越租约改写终态
	if run.Provider == model.PipelineProviderDAG {
		return false, errx.Validation("DAG 流水线不接受外部 CI 回调，状态由编排引擎推进")
	}
	if imageTag != "" {
		if err := s.pipelines.MergeRunParams(ctx, run.ID, map[string]string{"IMAGE_TAG": imageTag}); err != nil {
			return false, err
		}
	}
	if buildLog != "" {
		if len(buildLog) > logSnapshotMaxBytes {
			buildLog = buildLog[len(buildLog)-logSnapshotMaxBytes:]
		}
		if err := s.pipelines.SaveRunLogSnapshot(ctx, run.ID, buildLog); err != nil {
			return false, err
		}
	}
	// 状态映射统一走 NormalizeCIStatus（Provider 大写与回调小写两套命名收拢）；
	// 未知状态维持 400 拒绝，不静默吞掉
	normalized := NormalizeCIStatus(status)
	switch normalized {
	case model.PipelineRunStatusRunning:
		return s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusRunning, nil, nil, nil)
	case model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted:
		// buildID 为 nil：不触发 finishRun 内的引擎日志快照回拉（回调已自带日志）
		return s.finishRun(ctx, run.ID, normalized, nil, nil)
	default:
		return false, errx.Validation("不支持的构建状态: " + status)
	}
}

// refreshRun 同步刷新一次运行状态（轮询 /status 接口时调用）
func (s *PipelineService) refreshRun(ctx context.Context, run *model.PipelineRun) bool {
	provider := s.providerFor(run.Provider)
	if provider == nil || !provider.Configured() {
		return false
	}
	buildID := run.JenkinsBuildID
	if buildID == 0 && run.ExternalRef == "" {
		// 仅 jenkins 语义：触发后未获得构建号时按 Job 最新构建兜底；
		// native 的定位符在 external_ref，不走该兜底
		latest, _, err := provider.GetLastBuild(ctx, run.Pipeline.JenkinsJob)
		if err != nil || latest == 0 {
			return false
		}
		// 先到先得（批次 3.3）：仅当库中仍无构建号时占位兜底值——后台 ResolveQueue
		// 已回填正确构建号时以库中值为准，兜底值弃用
		if ok, perr := s.pipelines.UpdateRunBuildIDIfEmpty(ctx, run.ID, latest); perr == nil && !ok {
			if fresh, ferr := s.pipelines.FindRunByID(ctx, run.ID); ferr == nil && fresh.JenkinsBuildID > 0 {
				buildID = fresh.JenkinsBuildID
				run.JenkinsBuildID = fresh.JenkinsBuildID
			}
		} else if perr == nil {
			buildID = latest
			run.JenkinsBuildID = latest
		}
		// 已知限制（残余错绑窗口）：兜底值占位先于后台解析完成、且记录随后由本路径
		// 推进 running 时，BackfillBuildID 的 pending CAS 不再命中，错绑保留——
		// 仅「同 Job 并发触发 × 排队 × 详情页轮询」同时发生才触发，此处不修
	}
	// 引擎侧定位符：native 为 external_ref，jenkins 为 pipeline 的 Job 名
	locator := run.ExternalRef
	if locator == "" {
		locator = run.Pipeline.JenkinsJob
	}
	status, err := provider.GetBuildStatus(ctx, locator, buildID)
	if err != nil {
		return false
	}
	switch NormalizeCIStatus(status) {
	case model.PipelineRunStatusPending: // QUEUED：仅补全构建号，状态保持 pending
		if run.JenkinsBuildID == 0 && buildID != 0 {
			// 空值守卫：库中已被后台回填时不覆盖（先到先得）
			_, _ = s.pipelines.UpdateRunBuildIDIfEmpty(ctx, run.ID, buildID)
			run.JenkinsBuildID = buildID
		}
		return true
	case model.PipelineRunStatusRunning:
		if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusRunning, &buildID, nil, nil); err != nil {
			return false
		}
		run.Status = model.PipelineRunStatusRunning
		run.JenkinsBuildID = buildID
		return true
	default: // 终态（SUCCESS/FAILURE/ABORTED 及未知值经 normalizeBuildStatus 保守收敛）
		updated, err := s.finishRun(ctx, run.ID, normalizeBuildStatus(status), &buildID, nil)
		if updated {
			run.Status = normalizeBuildStatus(status)
			run.JenkinsBuildID = buildID
		}
		return err == nil
	}
}

// appendLogSlice 把 text 自 since 字节偏移起的增量按行写入 result（前缀稳定的
// 文本专用，如终态快照）：越界返回空增量；偏移落在 UTF-8 多字节字符中间时前跳
// 到字符起点，避免切割出乱码；result.Next 置为 len(text) 供下一轮增量
func appendLogSlice(result *RunLogsResult, text string, since int) {
	if since < 0 {
		since = 0
	}
	if since >= len(text) {
		return
	}
	for since < len(text) && !utf8.RuneStart(text[since]) {
		since++
	}
	part := strings.TrimSuffix(text[since:], "\n")
	if part != "" {
		result.Lines = strings.Split(part, "\n")
	}
	result.Next = len(text)
}

// aggregateDAGRunLog 聚合 DAG 运行的节点日志：按节点创建顺序拼接，
// 节点间以分段头分隔（无日志的节点保留占位行，保持执行顺序可读）
func (s *PipelineService) aggregateDAGRunLog(ctx context.Context, runID string) (string, error) {
	nodes, err := s.pipelines.FindRunNodesByRun(ctx, runID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for i := range nodes {
		n := nodes[i]
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(fmt.Sprintf("===== 节点 %s（%s）=====\n", n.NodeName, n.NodeType))
		if n.LogSnapshot != nil && *n.LogSnapshot != "" {
			b.WriteString(strings.TrimRight(*n.LogSnapshot, "\n"))
			b.WriteString("\n")
		} else {
			b.WriteString("（暂无日志）\n")
		}
	}
	return b.String(), nil
}

// finishRun 写入终态（带 pending/running 守卫）；detail 非空时与状态同一次更新落库；
// 成功写入时保存日志快照、取消轮询并发布构建终态事件（R27）
func (s *PipelineService) finishRun(ctx context.Context, runID string, status string, buildID *int, detail *model.FailureDetail) (bool, error) {
	now := time.Now()
	updated, err := s.pipelines.UpdateRunStatusIfActive(ctx, runID, status, buildID, &now, detail)
	if err != nil || !updated {
		return updated, err
	}
	// R13：构建终态打点（结果计数 + 耗时）；同一查询同时决定快照回拉目标：
	// native 按 external_ref、jenkins 按 Job 名 + 构建号
	if run, rerr := s.pipelines.FindRunByID(ctx, runID); rerr == nil {
		metrics.ObservePipelineRunResult(status, run.StartedAt, now)
		s.publishRunFinished(ctx, run, status)
		// DAG 运行：聚合节点日志为 run 级快照（终态后节点日志不再变化）
		if run.Provider == model.PipelineProviderDAG {
			goSafe("pipeline.dagLogSnapshot", func() {
				snapCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				log, err := s.aggregateDAGRunLog(snapCtx, runID)
				if err != nil {
					logger.L.Warn("聚合 DAG 节点日志失败", zap.String("run", runID), zap.Error(err))
					return
				}
				if len(log) > logSnapshotMaxBytes {
					log = log[len(log)-logSnapshotMaxBytes:]
				}
				if err := s.pipelines.SaveRunLogSnapshot(snapCtx, runID, log); err != nil {
					logger.L.Warn("保存日志快照失败", zap.String("run", runID), zap.Error(err))
				}
			})
			return updated, nil
		}
		if provider := s.providerFor(run.Provider); provider != nil && provider.Configured() {
			locator := run.ExternalRef
			if locator == "" && run.Pipeline != nil {
				locator = run.Pipeline.JenkinsJob
			}
			if locator != "" && (run.JenkinsBuildID > 0 || run.ExternalRef != "") {
				// 保存日志快照（截断到最大长度），供终态后回看
				goSafe("pipeline.logSnapshot", func() {
					snapCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					log, err := provider.GetBuildLog(snapCtx, locator, run.JenkinsBuildID)
					if err != nil {
						logger.L.Warn("拉取构建日志快照失败", zap.String("run", runID), zap.Error(err))
						return
					}
					if len(log) > logSnapshotMaxBytes {
						log = log[len(log)-logSnapshotMaxBytes:]
					}
					if err := s.pipelines.SaveRunLogSnapshot(snapCtx, runID, log); err != nil {
						logger.L.Warn("保存日志快照失败", zap.String("run", runID), zap.Error(err))
					}
				})
			}
		}
	}
	logger.L.Info("流水线构建结束", zap.String("run", runID), zap.String("status", status))
	return true, nil
}

// publishRunFinished 发布构建终态事件（R27）：pipeline.succeeded / pipeline.failed；
// 事件写失败仅记日志（分发订阅者的可靠性由事件总线重试保证）。
// payload 仅携带应用归属与应用 ID，供 Webhook/SSE 订阅者消费，不含密钥字段
func (s *PipelineService) publishRunFinished(ctx context.Context, run *model.PipelineRun, status string) {
	if s.events == nil || run.Provider == model.PipelineProviderDAG || run.Pipeline == nil || !model.IsTerminalPipelineStatus(status) {
		return
	}
	// 发现 38：终态事件按 run 判重——失租接管后原触发 goroutine 与接管重放
	// 都可能走到发布点，首个发布者定准绳，防双发
	for _, topic := range []string{model.TopicPipelineSucceeded, model.TopicPipelineFailed} {
		if n, err := s.events.CountByAggregate(ctx, topic, model.AggregatePipeline, run.ID); err == nil && n > 0 {
			return
		}
	}
	topic := model.TopicPipelineFailed
	if status == model.PipelineRunStatusSuccess {
		topic = model.TopicPipelineSucceeded
	}
	payload := model.JSONValue{
		"run_id":         run.ID,
		"application_id": run.Pipeline.ApplicationID,
		"status":         status,
	}
	pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.events.Publish(pubCtx, topic, model.AggregatePipeline, run.ID, payload); err != nil {
		logger.L.Warn("构建终态事件发布失败",
			zap.String("run", run.ID), zap.String("topic", topic), zap.Error(err))
	}
}

// locatorFor 运行记录的引擎侧定位符（日志与诊断展示用）：
// native 为 external_ref，jenkins 为 pipeline 的 Job 名；查询失败返回空串
