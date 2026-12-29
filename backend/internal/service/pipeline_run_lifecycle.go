package service

import (
	"context"
	"errors"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/webhook"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

func (s *PipelineService) locatorFor(runID string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		return ""
	}
	if run.ExternalRef != "" {
		return run.ExternalRef
	}
	if run.Pipeline == nil {
		return ""
	}
	return run.Pipeline.JenkinsJob
}

// startPolling 异步轮询 Jenkins 构建状态；Jenkins Webhook 先行写入终态时会被取消
func (s *PipelineService) startPolling(runID string) {
	s.pollers.Start(runID, time.Duration(s.pollTimeout.Load()), func(ctx context.Context) error {
		// trace_id 透传至异步轮询：轮询内全部日志可按 run 维度检索
		ctx = logger.WithTraceID(ctx, "pipeline-run:"+runID)
		ticker := time.NewTicker(s.pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					// 注意：ctx 已超时，不能再用它做 DB 操作；以全新 context 写入终态
					finishCtx, finishCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer finishCancel()
					detail := &model.FailureDetail{
						Stage:      "轮询构建状态超时",
						Category:   "timeout",
						Summary:    "构建在跟踪时限内未达到终态",
						Suggestion: triggerSuggestions["timeout"],
						Source:     model.SourcePlatform,
						OccurredAt: time.Now(),
					}
					if _, err := s.finishRun(finishCtx, runID, model.PipelineRunStatusFailed, nil, detail); err != nil {
						logger.L.Error("标记构建轮询超时失败", zap.String("run", runID), zap.Error(err))
					}
					logger.WithCtx(ctx).Warn("流水线构建轮询超时", zap.String("run", runID))
				}
				return nil
			case <-ticker.C:
				run, err := s.pipelines.FindRunByID(ctx, runID)
				if err != nil {
					logger.WithCtx(ctx).Warn("查询流水线运行记录失败", zap.String("run", runID), zap.Error(err))
					continue
				}
				if run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning {
					return nil // 已被 Webhook 等写入终态
				}
				if s.refreshRun(ctx, run) && run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning {
					return nil // 达到终态（finishRun 内已取消轮询）
				}
			}
		}
	})
}

// RecoverActiveRuns 进程重启后的在途构建恢复：
// - dag 运行交 DAG 引擎重放恢复（engine.Run 支持 running 状态重入）；引擎未装配则收敛失败
// - Jenkins/Native 已配置时重新拉起轮询（从当前状态收敛）
// - 未配置引擎或已超轮询超时：直接收敛为 failed，避免记录永久悬挂
//
// ctx 约束扫描查询；replayCtx 承载重放 goroutine 生命周期——必须为 leader
// 任期派生 ctx（startLeaderTasks 传入），失主取消后引擎把在跑节点收敛 aborted，
// 新 leader 只恢复 pending/running，已终态 run 不再重放，避免双拉起双发 Job/通知。
// 用户请求路径的异步（TriggerBuild/RetryDAGRun）不受此约束，仍用 WithoutCancel
func (s *PipelineService) RecoverActiveRuns(ctx context.Context, replayCtx context.Context) (recovered int, expired int, err error) {
	runs, err := s.pipelines.ListRunsByStatuses(ctx, []string{
		model.PipelineRunStatusPending,
		model.PipelineRunStatusRunning,
	})
	if err != nil {
		return 0, 0, err
	}
	for i := range runs {
		run := &runs[i]
		if run.Provider == model.PipelineProviderDAG {
			if s.dagEngine == nil {
				s.expireRun(ctx, run, "DAG 调度引擎未装配，无法恢复运行，请重新触发构建", "unconfigured", "重启后端服务后重新触发构建")
				expired++
				continue
			}
			runID, parseErr := uuid.Parse(run.ID)
			if parseErr != nil {
				logger.L.Warn("恢复 DAG 运行失败：非法 run id", zap.String("run", run.ID), zap.Error(parseErr))
				expired++
				continue
			}
			s.startReplayDAGRun(replayCtx, runID)
			recovered++
			logger.L.Info("恢复 DAG 运行（引擎重放）", zap.String("run", run.ID))
			continue
		}
		provider := s.providerFor(run.Provider)
		if provider == nil || !provider.Configured() || time.Now().After(run.CreatedAt.Add(time.Duration(s.pollTimeout.Load()))) {
			summary := "平台重启后超过跟踪时限仍未终态，已收敛为失败"
			category := "timeout"
			suggestion := triggerSuggestions["timeout"]
			if provider == nil || !provider.Configured() {
				category = "unconfigured"
				summary = "构建引擎未配置或已断开，无法继续跟踪构建"
				suggestion = "配置 Jenkins 连接后重新触发构建"
			}
			s.expireRun(ctx, run, summary, category, suggestion)
			expired++
			continue
		}
		s.startPolling(run.ID)
		recovered++
		logger.L.Info("恢复在途构建轮询", zap.String("run", run.ID), zap.String("provider", run.Provider), zap.String("locator", s.locatorFor(run.ID)))
	}
	return recovered, expired, nil
}

// startReplayDAGRun 拉起 DAG 引擎恢复重放 goroutine：ctx 由调用方给定（leader
// 任期派生，失主取消），计入 replayWg 供失主排空等待。与触发路径（WithoutCancel）
// 区分：仅 leader 恢复重放需要绑定 leader 生命周期。引擎对 ctx 取消的语义为
// 在跑节点转 aborted、run 经 FinishRun（WithoutCancel）收敛 aborted 终态，
// aborted 支持断点续跑重试，与用户主动取消同语义
func (s *PipelineService) startReplayDAGRun(ctx context.Context, runID uuid.UUID) {
	s.replayWg.Add(1)
	safego.Go("pipeline.dagReplay", func() {
		defer s.replayWg.Done()
		if err := s.dagEngine.Run(ctx, runID); err != nil {
			logger.L.Error("DAG 流水线恢复重放失败", zap.String("run", runID.String()), zap.Error(err))
		}
	})
}

// DrainReplays 优雅关停：等待在途 DAG 恢复重放 goroutine 退出（重放 ctx 随
// leader ctx 取消，引擎收敛 aborted 终态后归零；受 ctx 超时约束，超时放弃告警，
// 未完成部分由新 leader 恢复兜底）
func (s *PipelineService) DrainReplays(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		s.replayWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		logger.L.Warn("等待 DAG 恢复重放退出超时", zap.Error(ctx.Err()))
	}
}

// expireRun 恢复阶段将悬挂运行收敛为 failed（供引擎未配置/超时/DAG 引擎缺失场景复用）
func (s *PipelineService) expireRun(ctx context.Context, run *model.PipelineRun, summary string, categoryAndSuggestion ...string) {
	category := "timeout"
	suggestion := triggerSuggestions["timeout"]
	if len(categoryAndSuggestion) == 2 {
		category, suggestion = categoryAndSuggestion[0], categoryAndSuggestion[1]
	}
	detail := &model.FailureDetail{
		Stage:      "恢复在途构建",
		Category:   category,
		Summary:    summary,
		Suggestion: suggestion,
		Source:     model.SourcePlatform,
		OccurredAt: time.Now(),
	}
	finishCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if _, err := s.finishRun(finishCtx, run.ID, model.PipelineRunStatusFailed, nil, detail); err != nil {
		logger.L.Warn("收敛在途构建失败", zap.String("run", run.ID), zap.Error(err))
	}
	cancel()
}

// HandleGitPush 由 Git Webhook 调用：按仓库 URL 匹配应用，触发开启 auto_trigger 的流水线。
// 返回成功创建的运行记录（无匹配时返回空切片）。
func (s *PipelineService) HandleGitPush(ctx context.Context, repoURLs []string, branch string) ([]*model.PipelineRun, error) {
	return s.HandleGitWebhook(ctx, webhook.GitPushEvent{
		RepoURLs: repoURLs,
		Branch:   branch,
	})
}

// HandleGitWebhook 处理 GitHub / GitLab 的分支 push 与 tag_push 事件：
//   - Tag 事件（event.IsTag=true）：匹配 AutoTriggerTag=true 且满足 TagFilter（逗号分隔 glob，空=全部）的流水线，
//     注入 GIT_REF=<tag> 与 TAG=<tag>；
//   - 分支事件（event.IsTag=false）：匹配 AutoTrigger=true、分支一致且（当配置了 WatchPaths 且携带变更文件时）
//     至少一个变更文件命中 WatchPaths 的流水线。
func (s *PipelineService) HandleGitWebhook(ctx context.Context, event webhook.GitPushEvent) ([]*model.PipelineRun, error) {
	normalized := make([]string, 0, len(event.RepoURLs))
	for _, u := range event.RepoURLs {
		if n := NormalizeGitURL(u); n != "" {
			normalized = append(normalized, n)
		}
	}
	if len(normalized) == 0 {
		return []*model.PipelineRun{}, nil
	}
	apps, err := s.apps.ListAllApplications(ctx)
	if err != nil {
		return nil, err
	}
	matchedIDs := make([]string, 0, 1)
	for _, app := range apps {
		appNorm := NormalizeGitURL(app.GitRepo)
		for _, n := range normalized {
			if n != "" && n == appNorm {
				matchedIDs = append(matchedIDs, app.ID)
				break
			}
		}
	}
	if len(matchedIDs) == 0 {
		return []*model.PipelineRun{}, nil
	}
	pipelines, err := s.pipelines.FindWebhookTriggerableByApplicationIDs(ctx, matchedIDs)
	if err != nil {
		return nil, err
	}
	runs := make([]*model.PipelineRun, 0, len(pipelines))

	if event.IsTag {
		pushedTag := strings.TrimSpace(strings.TrimPrefix(event.Tag, "refs/tags/"))
		if pushedTag == "" || !branchNamePattern.MatchString(pushedTag) {
			logger.L.Warn("Git Webhook Tag 名称为空或包含非法字符，跳过触发", zap.String("tag", event.Tag))
			return []*model.PipelineRun{}, nil
		}
		for i := range pipelines {
			p := &pipelines[i]
			if !p.AutoTriggerTag {
				continue
			}
			if !MatchesTagFilter(p.TagFilter, pushedTag) {
				logger.L.Info("Git Webhook Tag 未命中流水线 TagFilter，跳过触发",
					zap.String("pipeline", p.ID),
					zap.String("tag", pushedTag),
					zap.String("tag_filter", p.TagFilter),
				)
				continue
			}
			params := model.ParamMap{
				"GIT_REF": pushedTag,
				"TAG":     pushedTag,
			}
			run, err := s.startBuild(ctx, p, params, "webhook")
			if err != nil {
				logger.L.Warn("Git Webhook Tag 自动触发构建失败",
					zap.String("pipeline", p.ID),
					zap.String("tag", pushedTag),
					zap.Error(err),
				)
				continue
			}
			runs = append(runs, run)
		}
		return runs, nil
	}

	pushedBranch := normalizeGitBranch(event.Branch)
	for i := range pipelines {
		p := &pipelines[i]
		if !p.AutoTrigger {
			continue
		}
		if pushedBranch != "" && !s.pipelineMatchesBranch(ctx, p, pushedBranch) {
			logger.L.Info("Git Webhook 推送分支与流水线配置分支不匹配，跳过触发",
				zap.String("pipeline", p.ID),
				zap.String("branch", pushedBranch),
			)
			continue
		}
		if len(p.WatchPaths) > 0 && len(event.ChangedFiles) > 0 && !MatchesWatchPaths(p.WatchPaths, event.ChangedFiles) {
			logger.L.Info("Git Webhook 变更文件未命中流水线 WatchPaths，跳过触发",
				zap.String("pipeline", p.ID),
				zap.String("branch", pushedBranch),
				zap.Strings("watch_paths", p.WatchPaths),
			)
			continue
		}
		params := model.ParamMap{}
		if pushedBranch != "" {
			params["GIT_BRANCH"] = pushedBranch
			params["BRANCH"] = pushedBranch
		}
		run, err := s.startBuild(ctx, p, params, "webhook")
		if err != nil {
			logger.L.Warn("Git Webhook 自动触发构建失败",
				zap.String("pipeline", p.ID),
				zap.String("branch", pushedBranch),
				zap.Error(err),
			)
			continue
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// MatchesTagFilter 校验推送 Tag 是否匹配逗号分隔的 glob 过滤表达式（如 "v*,RC_*"；空串匹配任意 Tag）。
func MatchesTagFilter(tagFilter, tag string) bool {
	tagFilter = strings.TrimSpace(tagFilter)
	if tagFilter == "" {
		return true
	}
	parts := strings.Split(tagFilter, ",")
	hasPattern := false
	for _, raw := range parts {
		pat := strings.TrimSpace(raw)
		if pat == "" {
			continue
		}
		hasPattern = true
		if matchGlobPath(pat, tag) {
			return true
		}
	}
	return !hasPattern
}

// MatchesWatchPaths 校验变更文件集合中是否至少有一个文件命中 Monorepo watch_paths（支持目录前缀 dir/、filepath.Match 与 ** 递归通配）。
func MatchesWatchPaths(watchPaths []string, changedFiles []string) bool {
	patterns := make([]string, 0, len(watchPaths))
	for _, raw := range watchPaths {
		p := cleanRepoRelPath(raw, true)
		if p != "" {
			patterns = append(patterns, p)
		}
	}
	if len(patterns) == 0 || len(changedFiles) == 0 {
		return true
	}
	for _, rawFile := range changedFiles {
		file := cleanRepoRelPath(rawFile, false)
		if file == "" {
			continue
		}
		for _, pat := range patterns {
			if matchWatchPattern(pat, file) {
				return true
			}
		}
	}
	return false
}

func cleanRepoRelPath(p string, preserveTrailingSlash bool) string {
	s := filepath.ToSlash(strings.TrimSpace(p))
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	s = strings.TrimLeft(s, "/")
	if !preserveTrailingSlash {
		s = strings.TrimRight(s, "/")
	}
	return s
}

func matchWatchPattern(pat, file string) bool {
	if strings.HasSuffix(pat, "/") {
		dirPrefix := strings.TrimRight(pat, "/")
		if dirPrefix == "" {
			return true
		}
		return file == dirPrefix || strings.HasPrefix(file, dirPrefix+"/")
	}
	if !strings.ContainsAny(pat, "*?[") {
		return file == pat || strings.HasPrefix(file, pat+"/")
	}
	if ok, err := filepath.Match(filepath.FromSlash(pat), filepath.FromSlash(file)); err == nil && ok {
		return true
	}
	return matchGlobPath(pat, file)
}

func matchGlobPath(pat, target string) bool {
	if ok, err := path.Match(pat, target); err == nil && ok {
		return true
	}
	patSegs := strings.Split(pat, "/")
	tgtSegs := strings.Split(target, "/")
	return matchSegments(patSegs, tgtSegs)
}

func matchSegments(patSegs, tgtSegs []string) bool {
	if len(patSegs) == 0 {
		return len(tgtSegs) == 0
	}
	if patSegs[0] == "**" {
		for len(patSegs) > 1 && patSegs[1] == "**" {
			patSegs = patSegs[1:]
		}
		if len(patSegs) == 1 {
			return true
		}
		for i := 0; i <= len(tgtSegs); i++ {
			if matchSegments(patSegs[1:], tgtSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(tgtSegs) == 0 {
		return false
	}
	if ok, err := path.Match(patSegs[0], tgtSegs[0]); err != nil || !ok {
		return false
	}
	return matchSegments(patSegs[1:], tgtSegs[1:])
}

// normalizeGitBranch 归一化 Git 分支名：去掉首尾空白与 refs/heads/ 前缀
func normalizeGitBranch(ref string) string {
	s := strings.TrimSpace(ref)
	s = strings.TrimPrefix(s, "refs/heads/")
	return strings.TrimSpace(s)
}

// isStaticGitRef 判断配置的 git_ref 是否为固定分支/Ref（排除 ${BRANCH} / {{...}} 等模板变量）
func isStaticGitRef(ref string) bool {
	if ref == "" {
		return false
	}
	return !strings.Contains(ref, "${") && !strings.Contains(ref, "{{")
}

// pipelineMatchesBranch 判断推送分支是否匹配流水线已配置的目标分支。
// 依次从 DAG git_clone.config.git_ref、Variables["BRANCH"/"GIT_BRANCH"]、
// JenkinsParams["BRANCH"/"GIT_BRANCH"] 解析固定分支；若未配置任何分支则兼容放行。
func (s *PipelineService) pipelineMatchesBranch(ctx context.Context, p *model.Pipeline, pushedBranch string) bool {
	if p == nil || pushedBranch == "" {
		return true
	}
	var configured []string
	if p.Provider == model.PipelineProviderDAG && s.pipelines != nil {
		if nodes, err := s.pipelines.FindNodesByPipeline(ctx, p.ID); err == nil {
			for _, n := range nodes {
				if n == nil || n.NodeType != model.NodeTypeGitClone || n.Config == nil {
					continue
				}
				raw, ok := n.Config["git_ref"].(string)
				if !ok {
					continue
				}
				ref := normalizeGitBranch(raw)
				if isStaticGitRef(ref) {
					configured = append(configured, ref)
				}
			}
		}
	}
	if len(configured) == 0 && p.Variables != nil {
		for _, key := range []string{"BRANCH", "GIT_BRANCH"} {
			if raw, ok := p.Variables[key].(string); ok {
				if ref := normalizeGitBranch(raw); isStaticGitRef(ref) {
					configured = append(configured, ref)
					break
				}
			}
		}
	}
	if len(configured) == 0 && p.JenkinsParams != nil {
		for _, key := range []string{"BRANCH", "GIT_BRANCH"} {
			if ref := normalizeGitBranch(p.JenkinsParams[key]); isStaticGitRef(ref) {
				configured = append(configured, ref)
				break
			}
		}
	}
	if len(configured) == 0 {
		return true
	}
	for _, want := range configured {
		if want == pushedBranch {
			return true
		}
	}
	return false
}

// NormalizeGitURL 归一化 Git 仓库地址用于匹配：
// 去掉 .git 后缀、协议前缀与 git@ 前缀，scp 风格冒号转斜杠，统一小写。
func NormalizeGitURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, ".git")
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	s = strings.TrimPrefix(s, "git@")
	if i := strings.Index(s, ":"); i >= 0 {
		s = s[:i] + "/" + s[i+1:]
	}
	s = strings.TrimSuffix(s, "/")
	return strings.ToLower(s)
}

// stopPolling 取消指定运行记录的异步轮询
func (s *PipelineService) stopPolling(runID string) {
	s.pollers.Stop(runID)
}

// DrainPollers 优雅关停：取消全部在途构建轮询并等待 goroutine 退出（受 ctx 超时约束）。
// 语义见 poller.Manager.Drain；等待超时时放弃并告警（由重启恢复逻辑兜底）
func (s *PipelineService) DrainPollers(ctx context.Context) {
	s.pollers.Drain(ctx)
}
