package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

const paramSupersedePostScan = "SUPERSEDE_POST_SCAN"

type buildTriggerActor struct {
	username           string
	userID             string
	role               string
	canBypassEnforcing bool
	ip                 string
}

func (s *PipelineService) isPreemptiblePostScanRun(ctx context.Context, active *model.PipelineRun) bool {
	if active == nil || active.Provider != model.PipelineProviderDAG {
		return false
	}
	nodes, err := s.pipelines.FindRunNodesByRun(ctx, active.ID)
	if err != nil || len(nodes) == 0 {
		return false
	}
	hasCompletedDeploy := false
	hasActivePostScan := false
	for _, rn := range nodes {
		if (rn.NodeType == model.NodeTypeArgoCDDeploy || rn.NodeType == model.NodeTypeSSHDeploy) &&
			(rn.Status == model.NodeStatusSuccess || rn.Status == model.NodeStatusWarning) {
			hasCompletedDeploy = true
		}
		if rn.Status == model.NodeStatusPending || rn.Status == model.NodeStatusRunning {
			if rn.NodeType == model.NodeTypeNotify {
				continue
			}
			if !model.IsSecurityScanNodeType(rn.NodeType) {
				return false
			}
			if pol, _ := rn.ConfigSnapshot["policy"].(string); strings.EqualFold(strings.TrimSpace(pol), "enforcing") {
				return false
			}
			hasActivePostScan = true
		}
	}
	return hasCompletedDeploy && hasActivePostScan
}

func (s *PipelineService) startBuild(ctx context.Context, pl *model.Pipeline, paramOverrides model.ParamMap, triggeredBy string) (*model.PipelineRun, error) {
	return s.startBuildWithActor(ctx, pl, paramOverrides, buildTriggerActor{username: triggeredBy})
}

func (s *PipelineService) startBuildForUser(ctx context.Context, pl *model.Pipeline, paramOverrides model.ParamMap, user middleware.CurrentUser, ip string) (*model.PipelineRun, error) {
	username := strings.TrimSpace(user.Username)
	if username == "" {
		username = "unknown"
	}
	return s.startBuildWithActor(ctx, pl, paramOverrides, buildTriggerActor{
		username:           username,
		userID:             user.ID,
		role:               user.Role,
		canBypassEnforcing: user.IsAdmin() || user.HasRole(model.RoleOps),
		ip:                 ip,
	})
}

func (s *PipelineService) startBuildWithActor(ctx context.Context, pl *model.Pipeline, paramOverrides model.ParamMap, actor buildTriggerActor) (*model.PipelineRun, error) {
	triggeredBy := actor.username
	if triggeredBy == "" {
		triggeredBy = "unknown"
	}
	supersedePostScan := false
	if paramOverrides != nil && strings.EqualFold(strings.TrimSpace(paramOverrides[paramSupersedePostScan]), "true") {
		supersedePostScan = true
		cleaned := model.ParamMap{}
		for k, v := range paramOverrides {
			if k != paramSupersedePostScan {
				cleaned[k] = v
			}
		}
		paramOverrides = cleaned
	}
	// 构建并发互斥：按流水线维度（应用 × 环境）互斥，不同环境的独立流水线互不阻塞
	if active, err := s.pipelines.FindLatestActiveByPipeline(ctx, pl.ID); err != nil && !errors.Is(err, model.ErrPipelineRunNotFound) {
		return nil, err
	} else if active != nil {
		if s.isPreemptiblePostScanRun(ctx, active) {
			if !supersedePostScan {
				return nil, errx.Conflict("上一轮发布已完成部署，正在后台执行投产后安全扫描；可等待其结束，或确认抢占终止后置扫描并立即启动新构建").WithDetail(map[string]any{
					"can_supersede_post_scan": true,
					"active_run_id":           active.ID,
				})
			}
			logger.WithCtx(ctx).Warn("触发抢占终止上一轮投产后安全扫描",
				zap.String("pipeline", pl.ID),
				zap.String("superseded_run_id", active.ID),
				zap.String("operator", triggeredBy),
			)
			if _, cerr := s.CancelDAGRun(ctx, active.ID); cerr != nil {
				logger.WithCtx(ctx).Warn("抢占终止上一轮投产后安全扫描失败",
					zap.String("pipeline", pl.ID),
					zap.String("superseded_run_id", active.ID),
					zap.Error(cerr),
				)
				return nil, errx.Conflict("终止上一轮投产后安全扫描失败，请稍后重试: " + cerr.Error())
			}
			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				stillActive, aerr := s.pipelines.FindLatestActiveByPipeline(ctx, pl.ID)
				if errors.Is(aerr, model.ErrPipelineRunNotFound) || stillActive == nil {
					active = nil
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if active != nil {
				return nil, errx.Conflict("正在终止上一轮投产后安全扫描，请稍候 1~2 秒重试")
			}
		} else {
			return nil, errx.Conflict("该流水线已有进行中的构建/发布（" + active.Status + "），请等待其结束后再触发")
		}
	}
	// DAG 编排流水线不走单构建引擎链路：落 run 后由调度引擎异步接管
	if pl.Provider == model.PipelineProviderDAG {
		return s.startDAGBuildWithActor(ctx, pl, paramOverrides, actor)
	}
	app, err := s.apps.FindByID(ctx, pl.ApplicationID)
	if err != nil {
		return nil, err
	}

	provider := s.providerFor(pl.Provider)
	if provider == nil || !provider.Configured() {
		return nil, errx.ServiceUnavailable(providerUnavailableMessage(pl.Provider))
	}
	merged := model.ParamMap{}
	for k, v := range pl.JenkinsParams {
		merged[k] = v
	}
	for k, v := range paramOverrides {
		if v != "" {
			merged[k] = v
		}
	}
	// 分支名白名单：手动触发参数覆盖、流水线配置与 Git Webhook 注入的分支
	// 统一在此校验（非法值在触发前拒绝，不落库不触发）
	if err := validateBranchParams(merged); err != nil {
		return nil, err
	}
	now := time.Now()
	run := &model.PipelineRun{
		PipelineID:      pl.ID,
		ApplicationName: app.Name,
		Status:          model.PipelineRunStatusPending,
		Provider:        pl.Provider,
		TriggeredBy:     triggeredBy,
		Parameters:      merged,
		StartedAt:       &now,
	}
	// 先落库（pending）再触发引擎：本地创建失败时引擎侧未被触发，
	// 不会产生「引擎已构建但平台无记录」的构建孤儿；
	// 触发失败时记录已存在，走下方补偿路径收敛为 failed
	if err := s.pipelines.CreateRun(ctx, run); err != nil {
		// 在途互斥索引兜底：并发触发越过上方预检时被 0070 部分唯一索引拦截
		if errors.Is(err, model.ErrPipelineRunActiveConflict) {
			return nil, errx.Conflict("该应用已有进行中的构建/发布，请等待其结束后再触发")
		}
		return nil, err
	}
	result, err := provider.TriggerBuild(ctx, pl, run.ID, merged, "")
	if err != nil {
		// 引擎触发失败：记录收敛 failed（终态时间与失败诊断同一次落库），
		// 不留孤儿 pending；构建号未知（buildID=nil），原因随后续日志接口可回看
		requestID := logger.RequestIDFrom(ctx)
		detail := buildTriggerFailureDetail(err, requestID)
		if _, ferr := s.finishRun(ctx, run.ID, model.PipelineRunStatusFailed, nil, detail); ferr != nil {
			logger.L.Error("标记构建触发失败状态时出错", zap.String("run", run.ID), zap.Error(ferr))
		}
		// 后台留痕：带 run_id 与脱敏摘要的失败日志
		logger.L.Error("流水线构建触发失败",
			zap.String("run", run.ID),
			zap.String("request_id", requestID),
			zap.String("category", detail.Category),
			zap.String("summary", detail.Summary),
			zap.Error(err),
		)
		var appErr *errx.AppError
		switch {
		case errors.Is(err, jenkins.ErrJobNotFound):
			appErr = errx.NotFound("Jenkins Job 不存在: " + pl.JenkinsJob)
		case errors.Is(err, jenkins.ErrUnauthorized):
			appErr = errx.Validation("Jenkins 认证或权限校验失败，请检查用户名、API Token 与 Job 权限")
		default:
			// 原因摘要来自引擎原文（已脱敏），可安全返回前端
			appErr = errx.ServiceUnavailable("触发构建失败: " + detail.Summary)
		}
		return nil, &PipelineTriggerError{RunID: run.ID, RequestID: requestID, Detail: detail, appErr: appErr}
	}
	// 回填引擎侧构建标识（触发成功后才能获得）：状态保持 pending 仅补标识。
	// Jenkins 补构建号，native 补 external_ref（轮询/日志定位的生命线）
	if result.BuildID > 0 {
		if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusPending, &result.BuildID, nil, nil); err != nil {
			logger.L.Warn("回填构建号失败", zap.String("run", run.ID), zap.Error(err))
		}
		run.JenkinsBuildID = result.BuildID
	}
	if result.ExternalRef != "" {
		if err := s.pipelines.UpdateRunExternalRef(ctx, run.ID, result.ExternalRef); err != nil {
			logger.L.Warn("回填外部引用失败", zap.String("run", run.ID), zap.Error(err))
		}
		run.ExternalRef = result.ExternalRef
	}
	// 关联对象随返回值透出（TriggerBuild 的调用方拿到完整 run，
	// 后续 refreshRun 等路径依赖 run.Pipeline.JobName）
	run.Pipeline = pl
	s.startPolling(run.ID)
	logger.L.Info("流水线构建已触发",
		zap.String("run", run.ID),
		zap.String("provider", pl.Provider),
		zap.String("job", pl.JenkinsJob),
		zap.Int("build", result.BuildID),
		zap.String("external_ref", result.ExternalRef),
		zap.String("triggered_by", triggeredBy),
	)
	return run, nil
}

func (s *PipelineService) ListRuns(ctx context.Context, filter repository.PipelineRunListFilter) (*repository.PipelineRunListResult, error) {
	return s.pipelines.ListRuns(ctx, filter)
}

// resolveDeployEnvs 从编排定义解析目标环境 ID 集合：argocd_deploy 节点的 env_name
// 在触发时定死为环境 ID 快照（环境改名不影响历史 run 归属）。环境仓库未装配时
// 返回空（run 仍可经部署记录推导归属）；引用的环境不存在属编排错误，触发即拒绝
func (s *PipelineService) resolveDeployEnvs(ctx context.Context, defs []*model.PipelineNode) (model.StringList, error) {
	if s.envs == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	var ids model.StringList
	for _, def := range defs {
		if def.NodeType != model.NodeTypeArgoCDDeploy {
			continue
		}
		name, _ := def.Config["env_name"].(string)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		env, err := s.envs.FindByName(ctx, name)
		if err != nil {
			return nil, errx.Validation(fmt.Sprintf("部署节点 %q 引用的环境 %q 不存在，请修正编排后再触发", def.NodeName, name))
		}
		ids = append(ids, env.ID)
	}
	return ids, nil
}

// startDAGBuild DAG 流水线触发：仅落 run（pending）后交调度引擎异步接管
// （初始化 run_nodes 快照、拓扑并发调度、节点状态与日志落库、事件广播）。
// 触发前预检编排合法性（无节点/成环/幽灵依赖），引擎内 BuildGraph 二次兜底；
// 引擎与 HTTP 请求生命周期解耦：请求 ctx 随响应取消，Run 用脱离取消的派生 ctx
func (s *PipelineService) startDAGBuild(ctx context.Context, dag *model.Pipeline, paramOverrides model.ParamMap, triggeredBy string) (*model.PipelineRun, error) {
	return s.startDAGBuildWithActor(ctx, dag, paramOverrides, buildTriggerActor{username: triggeredBy})
}

func (s *PipelineService) startDAGBuildWithActor(ctx context.Context, dag *model.Pipeline, paramOverrides model.ParamMap, actor buildTriggerActor) (*model.PipelineRun, error) {
	triggeredBy := actor.username
	if triggeredBy == "" {
		triggeredBy = "unknown"
	}
	if s.dagEngine == nil {
		return nil, errx.ServiceUnavailable("DAG 调度引擎未就绪")
	}
	app, err := s.apps.FindByID(ctx, dag.ApplicationID)
	if err != nil {
		return nil, err
	}
	defs, err := s.pipelines.FindNodesByPipeline(ctx, dag.ID)
	if err != nil {
		return nil, err
	}
	if len(defs) == 0 {
		return nil, errx.Validation("流水线尚未配置编排节点，无法触发")
	}
	if _, err := pipeline.BuildGraph(defs); err != nil {
		return nil, errx.Validation("流水线编排非法: " + err.Error())
	}
	// 目标环境快照：合并流水线自身绑定环境（0077）与编排 argocd_deploy 目标环境（0071）
	envIDs, err := s.resolveDeployEnvs(ctx, defs)
	if err != nil {
		return nil, err
	}
	if boundEnv := dag.EnvID(); boundEnv != "" {
		has := false
		for _, id := range envIDs {
			if id == boundEnv {
				has = true
				break
			}
		}
		if !has {
			envIDs = append([]string{boundEnv}, envIDs...)
		}
	}
	// 参数基底：pipeline.variables（转字符串）+ 触发参数覆盖
	merged := model.ParamMap{}
	for k, v := range dag.Variables {
		if k == pipeline.ParamSecurityGateBypassActor {
			continue
		}
		merged[k] = fmt.Sprintf("%v", v)
	}
	for k, v := range paramOverrides {
		if k == pipeline.ParamSecurityGateBypassActor {
			continue
		}
		if v != "" {
			merged[k] = v
		}
	}
	// enforcing 安全门禁豁免校验：仅运维（ops）或管理员（admin）可跳过 policy=enforcing 的扫描节点
	bypassedEnforcing := pipeline.EnforcingNodesRequestedToSkip(defs, merged)
	if len(bypassedEnforcing) > 0 {
		if !actor.canBypassEnforcing {
			return nil, errx.Forbidden(fmt.Sprintf(
				"流水线包含严格阻断（enforcing）安全扫描门禁（%s），仅运维或管理员可紧急豁免跳过",
				strings.Join(bypassedEnforcing, "、"),
			))
		}
		merged[pipeline.ParamSecurityGateBypassActor] = triggeredBy
	}
	if err := validateBranchParams(merged); err != nil {
		return nil, err
	}
	now := time.Now()
	run := &model.PipelineRun{
		PipelineID:      dag.ID,
		ApplicationName: app.Name,
		Status:          model.PipelineRunStatusPending,
		Provider:        model.PipelineProviderDAG,
		TriggeredBy:     triggeredBy,
		Parameters:      merged,
		EnvironmentIDs:  envIDs,
		StartedAt:       &now,
	}
	if err := s.pipelines.CreateRun(ctx, run); err != nil {
		// 在途互斥索引兜底：并发触发越过 startBuild 预检时被 0070 部分唯一索引拦截
		if errors.Is(err, model.ErrPipelineRunActiveConflict) {
			return nil, errx.Conflict("该应用已有进行中的构建/发布，请等待其结束后再触发")
		}
		return nil, err
	}
	if len(bypassedEnforcing) > 0 {
		logger.WithCtx(ctx).Warn("已紧急豁免严格阻断安全扫描门禁",
			zap.String("run", run.ID),
			zap.String("pipeline", dag.ID),
			zap.String("operator", triggeredBy),
			zap.Strings("bypassed_nodes", bypassedEnforcing),
		)
		if s.audits != nil {
			statusCode := 201
			var actorIDPtr *string
			if actor.userID != "" {
				uid := actor.userID
				actorIDPtr = &uid
			}
			auditEntry := &model.AuditLog{
				ActorID:       actorIDPtr,
				ActorUsername: triggeredBy,
				ActorRole:     actor.role,
				Action:        "pipeline.security_gate_bypass",
				ResourceType:  "pipeline_run",
				ResourceID:    run.ID,
				Detail: model.JSONValue{
					"pipeline_id":    dag.ID,
					"application_id": dag.ApplicationID,
					"bypassed_nodes": bypassedEnforcing,
					"skip_all":       strings.EqualFold(strings.TrimSpace(merged[pipeline.ParamSkipSecurityScan]), "true"),
				},
				IP:         actor.ip,
				RequestID:  logger.RequestIDFrom(ctx),
				StatusCode: &statusCode,
			}
			if aerr := s.audits.Create(ctx, auditEntry); aerr != nil {
				logger.WithCtx(ctx).Warn("写入安全门禁豁免审计日志失败", zap.String("run", run.ID), zap.Error(aerr))
			}
		}
	}
	run.Pipeline = dag
	runID, perr := uuid.Parse(run.ID)
	if perr != nil {
		return nil, fmt.Errorf("运行记录 ID 非法: %s", run.ID)
	}
	safego.Go("pipeline.dag", func() {
		engineCtx := context.WithoutCancel(ctx)
		if err := s.dagEngine.Run(engineCtx, runID); err != nil {
			logger.L.Error("DAG 流水线执行失败", zap.String("run", run.ID), zap.Error(err))
		}
	})
	logger.L.Info("DAG 流水线已触发",
		zap.String("run", run.ID),
		zap.String("pipeline", dag.ID),
		zap.Int("nodes", len(defs)),
		zap.String("triggered_by", triggeredBy),
	)
	return run, nil
}

// RunLogsResult 增量日志结果；Next 为下次请求应携带的偏移。
// Diagnostics 为失败记录的诊断行：与 Jenkins 日志的字节偏移互不影响，前端单独渲染，
// 避免混入增量轮询造成重复或漏行
