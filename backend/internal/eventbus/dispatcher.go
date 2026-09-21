package eventbus

import (
	"context"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

// Dispatcher 平台事件分发器：周期领取 pending 事件 → 逐个投递给全部订阅者 →
// 全部成功标记 sent，任一失败标记退避重试。模式与 OutboxDispatcher 一致。
// 订阅者顺序执行，单个订阅者的慢响应会拖住整批（Webhook 已有 5s 超时兜底）
type Dispatcher struct {
	events      *repository.PlatformEventRepository
	subscribers []Subscriber
	interval    time.Duration

	lifecycleMu sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	batchWG     sync.WaitGroup
}

func NewDispatcher(events *repository.PlatformEventRepository, subscribers ...Subscriber) *Dispatcher {
	return &Dispatcher{
		events:      events,
		subscribers: subscribers,
		interval:    2 * time.Second,
	}
}

// Start 阻塞式分发循环（调用方以 go dispatcher.Start(ctx) 启动）；ctx 取消即退出。
// 每轮分发经 safego 隔离 panic：单个订阅者异常不能打死分发器
func (d *Dispatcher) Start(ctx context.Context) {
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
			d.batchWG.Add(1)
			batchCtx := runCtx
			safego.Go("eventbus.dispatch", func() {
				defer d.batchWG.Done()
				d.ProcessOnce(batchCtx)
			})
		}
	}
}

// GracefulStop 优雅停止分发器：停止领取新事件，等待分发循环与在途批次退出。
// 未启动过或已停止时安全返回（幂等）
func (d *Dispatcher) GracefulStop(ctx context.Context) {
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
		logger.L.Warn("等待事件分发循环退出超时", zap.Error(ctx.Err()))
	}
	batchDone := make(chan struct{})
	go func() {
		d.batchWG.Wait()
		close(batchDone)
	}()
	select {
	case <-batchDone:
	case <-ctx.Done():
		logger.L.Warn("等待事件分发批次完成超时", zap.Error(ctx.Err()))
	}
}

// ProcessOnce 执行一轮分发：刷新积压指标 → 领取 pending → 逐条投递全部订阅者。
// 导出以便测试与外部调度器驱动
func (d *Dispatcher) ProcessOnce(ctx context.Context) {
	if count, oldestAge, err := d.events.Backlog(ctx); err != nil {
		logger.L.Warn("统计事件分发积压失败", zap.Error(err))
	} else {
		metrics.SetPlatformEventsPending(count)
		metrics.SetPlatformEventsOldestPendingAge(oldestAge)
	}
	rows, err := d.events.ClaimPending(ctx, 50)
	if err != nil {
		logger.WithCtx(ctx).Error("领取待分发事件失败", zap.Error(err))
		return
	}
	for i := range rows {
		if ctx.Err() != nil {
			return
		}
		d.dispatch(ctx, &rows[i])
	}
}

func (d *Dispatcher) dispatch(ctx context.Context, row *model.PlatformEvent) {
	// event/topic 注入分发日志：单条事件的全部分发日志可按事件检索
	logger.L.Debug("分发平台事件",
		zap.String("event", row.ID), zap.String("topic", row.Topic))
	evt := Event{
		ID:            row.ID,
		Topic:         row.Topic,
		AggregateType: row.AggregateType,
		AggregateID:   row.AggregateID,
		Payload:       row.Payload,
		CreatedAt:     row.CreatedAt,
	}

	var firstErr error
	for _, sub := range d.subscribers {
		if ctx.Err() != nil {
			return
		}
		// 单订阅者限时，避免单个下游挂起拖住整批（Webhook 内部另有 5s 超时）
		subCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := sub.OnEvent(subCtx, evt)
		cancel()
		if err != nil {
			logger.L.Warn("事件订阅者处理失败，将整条退避重试",
				zap.String("event", row.ID), zap.String("topic", row.Topic),
				zap.String("subscriber", sub.Name()), zap.Error(err))
			if firstErr == nil {
				firstErr = err
			}
		}
	}

	if firstErr == nil {
		if err := d.events.MarkSent(ctx, row.ID); err != nil {
			logger.L.Error("标记事件已分发失败", zap.String("event", row.ID), zap.Error(err))
		}
		return
	}
	if err := d.events.MarkFailed(ctx, row.ID, row.Attempts, firstErr.Error()); err != nil {
		logger.L.Error("标记事件分发失败状态时出错", zap.String("event", row.ID), zap.Error(err))
	}
	metrics.IncPlatformEventsDispatchFailures()
}
