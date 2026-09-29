// Package poller 泛化后台轮询生命周期管理（R10）：
// deployment/pipeline 两个 service 原各持有一份逐行复制的
// pollHandle/pollMu/pollCancels/pollWG/pollLifecycle 实现，统一收拢为 Manager。
// 保留原语义：
//   - 同一 key 重复 Start 时先取消旧句柄（Webhook 已推进状态时旧轮询立即退出）；
//   - Start 内部用带超时的 context 约束单次轮询生命周期；
//   - 在途轮询 goroutine 启动（计数自增）与 Drain 的等待互斥（读写锁），避免
//     等待执行期间新轮询进入（原 WaitGroup 契约：正增量 Add 必须 happen-before Wait）；
//   - Drain 取消全部在途轮询并等待退出，受 ctx 超时约束；
//   - ActiveCount 与 metrics.SetActivePollers(kind) 打点对接（unideploy_active_pollers）。
//
// 等待退出不用 sync.WaitGroup：多次/并发 Drain 会使 Wait 与「上一轮 Wait 尚未返回
// 的 goroutine」并发，违反 WaitGroup 复用契约（race 检测必报，且可能触发
// "reused before previous Wait has returned" panic）。改为自管在途计数 + 归零通知。
package poller

import (
	"context"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

// handle 标识一次进行中的轮询，用于取消（重复 Start / Stop / Drain）
type handle struct {
	cancel context.CancelFunc
}

// Manager 按 key 管理后台轮询 goroutine 的启动、取消与排空
type Manager[T comparable] struct {
	// kind 指标维度（unideploy_active_pollers 的 kind 标签，如 deployment/build）
	kind string

	mu      sync.Mutex
	handles map[T]*handle
	// inFlight 在途轮询 goroutine 计数：优雅关停时等待归零，避免终态收敛被硬杀截断
	inFlight int
	// drained 归零通知：每次 Drain 重新武装（inFlight 从正归零时 close）；
	// 均在 mu 内读写，无并发风险
	drained chan struct{}
	// lifecycle 序列化「轮询启动（inFlight 自增）」与「Drain（等待归零）」：
	// 写锁在 drain 期间阻塞新轮询启动，保证等待执行时不会再有新的启动进入
	lifecycle sync.RWMutex
}

// NewManager 创建轮询管理器；kind 用于在途轮询数量指标打点
func NewManager[T comparable](kind string) *Manager[T] {
	return &Manager[T]{kind: kind, handles: make(map[T]*handle)}
}

// Start 启动 key 维度的轮询：fn 在带超时（timeout）的 ctx 上运行直至终态返回或 ctx 取消。
// 同一 key 重复 Start 时先取消旧轮询。fn 返回值仅为签名完备性预留，业务错误
// 应在 fn 内部记录日志（框架不消费）
func (m *Manager[T]) Start(key T, timeout time.Duration, fn func(ctx context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	h := &handle{cancel: cancel}

	// 读锁仅阻塞 Drain，不阻塞并发多路轮询启动
	m.lifecycle.RLock()
	m.mu.Lock()
	if prev, ok := m.handles[key]; ok && prev != nil {
		prev.cancel()
	}
	m.handles[key] = h
	// 计数从 0→1 重新武装归零通知（上一次归零后已被 close 置 nil）
	if m.inFlight == 0 {
		m.drained = make(chan struct{})
	}
	m.inFlight++
	metrics.SetActivePollers(m.kind, len(m.handles))
	m.mu.Unlock()

	safego.Go("poller."+m.kind, func() {
		defer func() {
			m.mu.Lock()
			// 仅当映射仍指向本次轮询时才清理，避免误删后续新轮询的句柄
			if cur, ok := m.handles[key]; ok && cur == h {
				delete(m.handles, key)
			}
			metrics.SetActivePollers(m.kind, len(m.handles))
			m.inFlight--
			if m.inFlight == 0 && m.drained != nil {
				close(m.drained)
				m.drained = nil
			}
			m.mu.Unlock()
			cancel()
		}()
		_ = fn(ctx)
	})
	// 启动计数已在持有读锁期间同步完成，与 Drain 的等待互斥（写锁排他）
	m.lifecycle.RUnlock()
}

// Stop 取消指定 key 的轮询（业务回调先于轮询到达终态时调用）
func (m *Manager[T]) Stop(key T) {
	m.mu.Lock()
	h, ok := m.handles[key]
	if ok {
		delete(m.handles, key)
		metrics.SetActivePollers(m.kind, len(m.handles))
	}
	m.mu.Unlock()
	if ok && h != nil {
		h.cancel()
	}
}

// Drain 优雅关停：取消全部在途轮询并等待 goroutine 退出（受 ctx 超时约束）。
// 写锁阻塞 Start 的新启动，使等待与启动不再并发。
// 进程退出时轮询 goroutine 被硬杀会丢失终态收敛与通知时机，取消（Canceled，
// 不触发超时收敛）后等待其清理完毕再退出；等待超时时放弃并告警（由重启恢复逻辑兜底）。
// 并发 Drain 经写锁互斥，等待逻辑本身无共享可变状态（归零通知为一次性 close）
func (m *Manager[T]) Drain(ctx context.Context) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	handles := make([]*handle, 0, len(m.handles))
	for key, h := range m.handles {
		handles = append(handles, h)
		delete(m.handles, key)
	}
	metrics.SetActivePollers(m.kind, 0)
	drained := m.drained
	if m.inFlight == 0 {
		drained = closedChan()
	}
	m.mu.Unlock()
	for _, h := range handles {
		if h != nil {
			h.cancel()
		}
	}
	select {
	case <-drained:
	case <-ctx.Done():
		logger.L.Warn("等待轮询退出超时", zap.String("kind", m.kind), zap.Error(ctx.Err()))
	}
}

// ActiveCount 当前在途轮询数量
func (m *Manager[T]) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.handles)
}

// Running 指定 key 是否有在途轮询（只读观测口：EnsurePolling 幂等守卫与测试用）
func (m *Manager[T]) Running(key T) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.handles[key] != nil
}

func closedChan() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}
