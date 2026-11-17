package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

// CancelDAGRun 取消 DAG 运行：在跑节点收取消信号转 aborted，pending 节点级联 skipped。
// 仅 provider=dag 且处于 pending/running 的运行可取消。
// 跨副本语义（A7）：先落持久化取消请求（cancel_requested），本副本恰为 owner 时再
// ctx 直取（快路径）；请求在另一副本时由 owner 心跳（≤一个心跳周期）观察后收敛
// aborted 并清位——不再直接改终态制造「状态 aborted 但他副本仍在跑」的幽灵运行
func (s *PipelineService) CancelDAGRun(ctx context.Context, runID string) (*model.PipelineRun, error) {
	if s.dagEngine == nil {
		return nil, errx.ServiceUnavailable("DAG 调度引擎未就绪")
	}
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, err
	}
	if run.Provider != model.PipelineProviderDAG {
		return nil, errx.Validation("仅 DAG 流水线运行支持取消")
	}
	switch run.Status {
	case model.PipelineRunStatusPending:
		// 引擎尚未接管（异步 goroutine 未跑）：直接落 aborted；
		// 与引擎启动竞态时 FinishRun 的 fencing 守卫保证终态不被覆盖
		if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, runID, model.PipelineRunStatusAborted, nil, nil, nil); err != nil {
			return nil, err
		}
		// 直落终态不经引擎 FinishRun：节点行/审批单在此收敛（发现 44）
		if cerr := s.pipelines.ConvergeRunSideState(ctx, runID); cerr != nil {
			logger.L.Warn("DAG pending 运行落终态后附属状态收敛失败", zap.String("run", runID), zap.Error(cerr))
		}
	case model.PipelineRunStatusRunning:
		// 先落持久化取消请求（幂等）：无论 owner 在哪个副本，请求都是权威信号。
		// false = 已终态（并发收敛），按已结束处理
		requested, err := s.pipelines.RequestRunCancel(ctx, runID)
		if err != nil {
			return nil, err
		}
		if !requested {
			return nil, errx.Validation("运行已结束，无法取消")
		}
		if err := s.dagEngine.Cancel(ctx, mustRunUUID(runID)); err != nil {
			if !errors.Is(err, pipeline.ErrRunNotFound) {
				return nil, err
			}
			// 运行由其他副本持有（或本副本尚未重放）：请求已落库，
			// owner 心跳周期内观察后以 aborted 收敛——如实返回当前 running 态
		}
	default:
		return nil, errx.Validation("运行已结束，无法取消")
	}
	fresh, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		return nil, err
	}
	if fresh.Status == model.PipelineRunStatusRunning && fresh.CancelRequested {
		logger.L.Info("DAG 运行取消请求已提交，等待执行副本收敛",
			zap.String("run", runID), zap.String("owner", fresh.LeaseOwner))
	} else {
		logger.L.Info("DAG 运行已请求取消", zap.String("run", runID), zap.String("status", fresh.Status))
	}
	return fresh, nil
}

// RetryDAGRun 重试失败的 DAG 运行：断点续跑——已 success 节点复用产出跳过，
// 仅重跑 failed/aborted 及其下游（PrepareRunRetry 重置为 pending）。
// 仅 provider=dag 且处于 failed/aborted 的运行可重试
func (s *PipelineService) RetryDAGRun(ctx context.Context, runID string) (*model.PipelineRun, error) {
	if s.dagEngine == nil {
		return nil, errx.ServiceUnavailable("DAG 调度引擎未就绪")
	}
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return nil, errx.NotFound("流水线运行记录不存在")
		}
		return nil, err
	}
	if run.Provider != model.PipelineProviderDAG {
		return nil, errx.Validation("仅 DAG 流水线运行支持重试")
	}
	if run.Status != model.PipelineRunStatusFailed && run.Status != model.PipelineRunStatusAborted {
		return nil, errx.Validation("仅失败或已取消的运行可重试")
	}
	if run.Pipeline == nil {
		return nil, errx.NotFound("流水线定义不存在")
	}
	safego.Go("pipeline.dag.retry", func() {
		engineCtx := context.WithoutCancel(ctx)
		if err := s.dagEngine.Run(engineCtx, mustRunUUID(runID)); err != nil {
			logger.L.Error("DAG 运行重试失败", zap.String("run", runID), zap.Error(err))
		}
		if fresh, ferr := s.pipelines.FindRunByID(engineCtx, runID); ferr == nil {
			s.publishRunFinished(engineCtx, fresh, fresh.Status)
		}
	})
	logger.L.Info("DAG 运行已触发重试", zap.String("run", runID), zap.String("pipeline", run.PipelineID))
	return run, nil
}

// mustRunUUID 运行 ID → UUID（平台落库前已校验格式，非法时 panic 由调用链上层的
// 引擎错误路径兜底；独立函数收拢转换避免各处重复样板）
func mustRunUUID(runID string) uuid.UUID {
	id, err := uuid.Parse(runID)
	if err != nil {
		panic(fmt.Sprintf("运行记录 ID 非法: %s", runID))
	}
	return id
}

// TakeOverStaleDAGRuns 周期接管扫描（leader ticker 驱动）：owner 崩溃但 leader
// 存活时，租约过期的 DAG 在途 run 仍会被自动接管继续推进——启动时的
// RecoverActiveRuns 只覆盖进程重启场景，覆盖不了「owner 副本死、本副本不重启」。
// 已带取消请求的 stale 运行不重放（认领 WHERE 排除 cancel_requested），
// 直接落 aborted 终态——取消是权威信号，接管不得复活被取消的运行。
// replayCtx 承载重放 goroutine 生命周期（leader 任期派生，沿用 replayWg 排空）
func (s *PipelineService) TakeOverStaleDAGRuns(ctx context.Context, replayCtx context.Context) (taken int, aborted int, err error) {
	if s.dagEngine == nil {
		return 0, 0, nil
	}
	runs, err := s.pipelines.ListStaleActiveDAGRuns(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, run := range runs {
		if run.CancelRequested {
			ok, uerr := s.pipelines.UpdateRunStatusIfActive(ctx, run.ID, model.PipelineRunStatusAborted, nil, nil, nil)
			if uerr != nil {
				logger.L.Warn("DAG 取消中运行落终态失败", zap.String("run", run.ID), zap.Error(uerr))
				continue
			}
			if ok {
				aborted++
				// 直落终态不经引擎 FinishRun：节点行/审批单在此收敛（发现 44）
				if cerr := s.pipelines.ConvergeRunSideState(ctx, run.ID); cerr != nil {
					logger.L.Warn("DAG 取消收敛后附属状态收敛失败", zap.String("run", run.ID), zap.Error(cerr))
				}
			}
			continue
		}
		runID, parseErr := uuid.Parse(run.ID)
		if parseErr != nil {
			logger.L.Warn("接管 DAG 运行失败：非法 run id", zap.String("run", run.ID), zap.Error(parseErr))
			continue
		}
		s.startReplayDAGRun(replayCtx, runID)
		taken++
		logger.L.Info("接管过期租约的 DAG 运行", zap.String("run", run.ID), zap.String("prev_owner", run.LeaseOwner))
	}
	return taken, aborted, nil
}

// SweepTerminalRunOrphans 审批单/节点行清理器（发现 39/44，leader 周期任务兜底）：
// 运行已终态但附属状态悬挂的孤儿行批量收敛——pending 审批单 → expired
// （执行器随运行终态退出，单据永不再被消费）、pending/running 节点行 →
// skipped/aborted（自杀/取消/接管直落终态时收敛写库丢失的补偿）。
// 返回 (审批单收敛数, 节点行收敛数)
func (s *PipelineService) SweepTerminalRunOrphans(ctx context.Context) (expired int64, converged int64, err error) {
	now := time.Now()
	expired, err = s.pipelines.ExpirePendingOfTerminalRuns(ctx, now)
	if err != nil {
		return 0, 0, err
	}
	converged, err = s.pipelines.ConvergeNodesOfTerminalRuns(ctx, now)
	if err != nil {
		return expired, 0, err
	}
	return expired, converged, nil
}
