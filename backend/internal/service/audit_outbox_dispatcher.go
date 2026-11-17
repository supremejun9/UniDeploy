package service

import (
	"context"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// AuditOutboxDispatcher 审计发件箱派发器（生产就绪第 15 项）：
// 周期领取 pending 审计事件 → 幂等投递 audit_logs → 回写 sent/失败退避。
// 请求内即时投递已覆盖常态；本派发器兜底即时投递失败（DB 抖动/进程在
// 入队后崩溃）的事件，重启后继续补派，无重复可见审计（主键幂等）。
type AuditOutboxDispatcher struct {
	outbox   *repository.AuditOutboxRepository
	interval time.Duration

	lifecycleMu sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
}

func NewAuditOutboxDispatcher(outbox *repository.AuditOutboxRepository) *AuditOutboxDispatcher {
	return &AuditOutboxDispatcher{outbox: outbox, interval: 10 * time.Second}
}

// Start 阻塞式派发循环（调用方以 go dispatcher.Start(ctx) 启动），ctx 取消即退出
func (d *AuditOutboxDispatcher) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	d.lifecycleMu.Lock()
	d.cancel = cancel
	d.done = make(chan struct{})
	done := d.done
	d.lifecycleMu.Unlock()
	defer close(done)

	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		select {
		case <-runCtx.Done():
			return
		case <-ticker.C:
			d.ProcessOnce(runCtx)
		}
	}
}

// GracefulStop 停止派发循环（幂等；未投递行留库，重启后补派）
func (d *AuditOutboxDispatcher) GracefulStop(ctx context.Context) {
	d.lifecycleMu.Lock()
	cancel := d.cancel
	done := d.done
	d.lifecycleMu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
		logger.L.Warn("等待审计派发循环退出超时", zap.Error(ctx.Err()))
	}
}

// ProcessOnce 执行一轮派发（导出以便测试与外部调度器驱动）
func (d *AuditOutboxDispatcher) ProcessOnce(ctx context.Context) {
	if count, oldestAge, err := d.outbox.Backlog(ctx); err != nil {
		logger.L.Warn("统计审计积压失败", zap.Error(err))
	} else {
		metrics.SetAuditOutboxPending(count)
		metrics.SetAuditOutboxOldestPendingAge(oldestAge)
	}
	if failed, err := d.outbox.FailedCount(ctx); err != nil {
		logger.L.Warn("统计审计终态失败数失败", zap.Error(err))
	} else {
		metrics.SetAuditOutboxFailed(failed)
	}
	rows, err := d.outbox.ClaimPending(ctx, 50)
	if err != nil {
		logger.WithCtx(ctx).Error("领取待投递审计事件失败", zap.Error(err))
		return
	}
	for i := range rows {
		if ctx.Err() != nil {
			return
		}
		if err := d.outbox.Deliver(ctx, &rows[i]); err != nil {
			metrics.IncAuditOutboxDispatchFailures()
			if markErr := d.outbox.MarkFailed(ctx, rows[i].ID, rows[i].Attempts, err.Error()); markErr != nil {
				logger.L.Error("标记审计投递失败状态时出错", zap.String("id", rows[i].ID), zap.Error(markErr))
			}
			logger.WithCtx(ctx).Warn("审计投递失败，将按退避重试",
				zap.String("id", rows[i].ID), zap.Int("attempt", rows[i].Attempts+1), zap.Error(err))
			continue
		}
		if err := d.outbox.MarkSent(ctx, rows[i].ID); err != nil {
			logger.L.Error("标记审计已投递失败", zap.String("id", rows[i].ID), zap.Error(err))
		}
	}
}
