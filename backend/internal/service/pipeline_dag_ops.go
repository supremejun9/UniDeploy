package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

// CancelDAGRun 取消 DAG 运行：在跑节点收取消信号转 aborted，pending 节点级联 skipped。
// 仅 provider=dag 且处于 pending/running 的运行可取消；
// pending（引擎尚未接管）直接落 aborted 终态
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
		// 与引擎启动竞态时 FinishRun 的 active 守卫保证终态不被覆盖
		if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, runID, model.PipelineRunStatusAborted, nil, nil, nil); err != nil {
			return nil, err
		}
	case model.PipelineRunStatusRunning:
		if err := s.dagEngine.Cancel(ctx, mustRunUUID(runID)); err != nil {
			// 运行不在内存（如进程重启后尚未重放）：落 aborted 终态兜底，
			// 重放调度器看到终态 run 会自行退出
			if errors.Is(err, pipeline.ErrRunNotFound) {
				if _, uerr := s.pipelines.UpdateRunStatusIfActive(ctx, runID, model.PipelineRunStatusAborted, nil, nil, nil); uerr != nil {
					return nil, uerr
				}
			} else {
				return nil, err
			}
		}
	default:
		return nil, errx.Validation("运行已结束，无法取消")
	}
	fresh, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		return nil, err
	}
	logger.L.Info("DAG 运行已请求取消", zap.String("run", runID), zap.String("status", fresh.Status))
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
