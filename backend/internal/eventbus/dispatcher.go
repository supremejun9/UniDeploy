package eventbus

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

// subscriberTimeout 单订阅者单事件处理上限：避免单个下游挂起拖死分发
// （Webhook 内部另有 5s 超时兜底）
const subscriberTimeout = 15 * time.Second

// eventStore 分发器对事件存储的依赖抽象：与 *repository.PlatformEventRepository
// 方法集一致（隐式实现），便于包内单测注入 fake
type eventStore interface {
	Backlog(ctx context.Context) (count int64, oldestAgeSeconds float64, err error)
	ClaimPending(ctx context.Context, limit int) ([]model.PlatformEvent, error)
	MarkSent(ctx context.Context, id string) error
	MarkFailed(ctx context.Context, id string, attempts int, errMsg string) error
}

// Dispatcher 平台事件分发器：周期领取 pending 事件 → 并行投递给全部订阅者 →
// 全部成功标记 sent，任一失败标记退避重试。模式与 OutboxDispatcher 一致。
//
// 订阅者并行分发：每个订阅者一个独立 worker 按序消费同一批事件（单订阅者内保序），
// 订阅者之间完全并行，单个订阅者的慢响应只拖慢自己的队列，不再拖住其他订阅者。
// 慢订阅会拖住事件确认（收齐全部订阅者结果才 MarkSent/MarkFailed），表现为确认背压：
// 极端下事件停留 sending 超过 5 分钟会被 ClaimPending 停滞回收重新领取，
// 语义退化为 at-least-once 重复投递，与订阅者失败重试语义一致，可接受
type Dispatcher struct {
	events      eventStore
	subscribers []Subscriber
	interval    time.Duration

	lifecycleMu sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	batchWG     sync.WaitGroup
	// inFlight 上一批未确认时跳过新 tick：慢订阅背压下不限量叠加并行批次
	// 会线性放大 goroutine 与重复领取（停滞回收会把旧批 sending 重投）
	inFlight atomic.Bool
}

// events 参数为 eventStore 接口：生产传入 *repository.PlatformEventRepository（隐式实现）
func NewDispatcher(events eventStore, subscribers ...Subscriber) *Dispatcher {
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
			if !d.inFlight.CompareAndSwap(false, true) {
				continue // 上一批仍在分发（慢订阅确认背压），本轮不叠加并行批次
			}
			d.batchWG.Add(1)
			batchCtx := runCtx
			safego.Go("eventbus.dispatch", func() {
				defer d.inFlight.Store(false)
				defer d.batchWG.Done()
				d.ProcessOnce(batchCtx)
			})
		}
	}
}

// GracefulStop 优雅停止分发器：停止领取新事件，等待分发循环、在途批次与
// 全部订阅者 worker 的在途投递退出。未启动过或已停止时安全返回（幂等）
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

// ProcessOnce 执行一轮分发：刷新积压指标 → 领取 pending → 并行投递全部订阅者。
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
	d.dispatchBatch(ctx, rows)
}

// subResult 单个订阅者对单条事件的处理结果：worker 经 channel 汇总给确认方，
// 避免跨 goroutine 直接写共享 slice 产生数据竞争
type subResult struct {
	subIdx int
	rowIdx int
	err    error
}

// dispatchBatch 将一批事件并行分发给全部订阅者：
//   - 每个订阅者一个独立 worker，按序消费整批 → 同一订阅者的事件严格保序
//   - 订阅者之间完全并行 → 快订阅不被慢订阅拖住
//   - 单条事件收齐全部订阅者结果后立即确认（任一失败 → 整条退避重试）。
//     逐条确认而非批末统一确认：慢订阅存在时批末确认会让整批 sending 停滞
//     超过 5 分钟，被 ClaimPending 停滞回收重新领取，放大重复投递范围
//   - ctx 取消时停止确认，剩余事件保持 sending，由停滞回收机制重投（崩溃语义）
func (d *Dispatcher) dispatchBatch(ctx context.Context, rows []model.PlatformEvent) {
	if len(rows) == 0 {
		return
	}
	n := len(d.subscribers)
	if n == 0 {
		// 与原串行实现一致：无订阅者即视为分发成功
		for i := range rows {
			if err := d.events.MarkSent(ctx, rows[i].ID); err != nil {
				logger.L.Error("标记事件已分发失败", zap.String("event", rows[i].ID), zap.Error(err))
			}
		}
		return
	}

	events := make([]Event, len(rows))
	for i := range rows {
		evt := &events[i]
		evt.ID = rows[i].ID
		evt.Topic = rows[i].Topic
		evt.AggregateType = rows[i].AggregateType
		evt.AggregateID = rows[i].AggregateID
		evt.Payload = rows[i].Payload
		evt.CreatedAt = rows[i].CreatedAt
	}

	results := make(chan subResult, n*len(rows))
	var wg sync.WaitGroup
	for i, sub := range d.subscribers {
		wg.Add(1)
		safego.Go("eventbus.dispatch.subscriber", func() {
			processed := 0
			defer func() {
				// panic 隔离：单订阅者 panic 不炸分发循环；
				// 该订阅者剩余未处理事件按失败补报，触发整条退避重试（at-least-once）
				if r := recover(); r != nil {
					logger.L.Error("事件订阅者 panic",
						zap.String("subscriber", sub.Name()),
						zap.Any("panic", r), zap.Stack("stack"))
					for j := processed; j < len(events); j++ {
						results <- subResult{i, j, fmt.Errorf("subscriber %s panic: %v", sub.Name(), r)}
					}
				}
				wg.Done()
			}()
			for j := range events {
				if ctx.Err() != nil {
					return
				}
				subCtx, cancel := context.WithTimeout(ctx, subscriberTimeout)
				err := sub.OnEvent(subCtx, events[j])
				cancel()
				results <- subResult{i, j, err}
				processed++
			}
		})
	}

	// 汇总确认：收齐单条事件的全部订阅者结果后立即 MarkSent / MarkFailed
	errs := make([][]error, len(rows))
	counts := make([]int, len(rows))
	remaining := n * len(rows)
	cancelled := false
	for remaining > 0 && !cancelled {
		select {
		case r := <-results:
			remaining--
			if errs[r.rowIdx] == nil {
				errs[r.rowIdx] = make([]error, n)
			}
			errs[r.rowIdx][r.subIdx] = r.err
			counts[r.rowIdx]++
			if counts[r.rowIdx] == n {
				d.confirm(ctx, &rows[r.rowIdx], errs[r.rowIdx])
			}
		case <-ctx.Done():
			cancelled = true
		}
	}
	// 等待全部 worker 退出，保证 GracefulStop 的 batchWG 覆盖所有在途投递
	wg.Wait()
}

// confirm 事件确认：全部订阅者成功 → sent；任一失败 → 整条退避重试
func (d *Dispatcher) confirm(ctx context.Context, row *model.PlatformEvent, errs []error) {
	var firstErr error
	for i, err := range errs {
		if err == nil {
			continue
		}
		logger.L.Warn("事件订阅者处理失败，将整条退避重试",
			zap.String("event", row.ID), zap.String("topic", row.Topic),
			zap.String("subscriber", d.subscribers[i].Name()), zap.Error(err))
		if firstErr == nil {
			firstErr = err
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
