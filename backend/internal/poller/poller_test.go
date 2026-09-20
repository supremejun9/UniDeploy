package poller

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
)

// 并发 Start 与 Drain（deployment/pipeline 两份 service race 测试场景合并，R10）：
// wg.Add（轮询启动路径）与 wg.Wait（drain 路径）由不同 goroutine 并发触发。
// 原实现 Add 在 goroutine 内部执行、且 drain 与启动间无生命周期互斥，-race 下
// 稳定报 WaitGroup data race；Manager 内 Add 在父 goroutine 读锁内同步完成，
// Wait 在写锁内执行，二者互斥
func TestStartConcurrentWithDrain(t *testing.T) {
	m := NewManager[string]("deployment")
	var wg sync.WaitGroup
	stop := make(chan struct{})
	fn := func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				m.Start(fmt.Sprintf("key-%d", i), time.Minute, fn)
				runtime.Gosched()
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
				m.Drain(ctx)
				cancel()
				runtime.Gosched()
			}
		}()
	}

	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()

	// 收尾：等待全部在途轮询退出，无 goroutine 泄漏到后续测试
	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.Drain(drainCtx)

	if remaining := m.ActiveCount(); remaining != 0 {
		t.Fatalf("drain 后不应残留轮询句柄，实际 %d", remaining)
	}
}

// 同 key 重复 Start 先取消旧句柄：旧 fn 的 ctx 必须已取消，新 fn 继续在途
func TestStartCancelsPrevious(t *testing.T) {
	m := NewManager[string]("build")
	started := make(chan struct{}, 2)
	oldDone := make(chan struct{})
	newDone := make(chan struct{})

	m.Start("run-1", time.Minute, func(ctx context.Context) error {
		started <- struct{}{}
		<-ctx.Done()
		close(oldDone)
		return nil
	})
	<-started
	m.Start("run-1", time.Minute, func(ctx context.Context) error {
		started <- struct{}{}
		<-ctx.Done()
		close(newDone)
		return nil
	})
	<-started

	// 旧 fn 收到取消信号后的唤醒需经调度，轮询等待而非立即断言
	select {
	case <-oldDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("重复 Start 后旧轮询应已被取消")
	}
	if n := m.ActiveCount(); n != 1 {
		t.Fatalf("同 key 轮询应只有 1 个在途，实际 %d", n)
	}

	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.Drain(drainCtx)
	select {
	case <-newDone:
	default:
		t.Fatalf("Drain 应取消并等待新轮询退出")
	}
}

// Drain 等待在途 fn 退出（排空后即时返回，不得等满 ctx 超时）；
// ctx 超时时放弃等待并保留阻塞中的 fn（由其自行结束）
func TestDrainWaitsAndTimesOut(t *testing.T) {
	m := NewManager[string]("deployment")

	// 可等待退出：fn 收到取消后返回，Drain 应在 fn 退出后立即返回
	released := make(chan struct{})
	m.Start("run-a", time.Minute, func(ctx context.Context) error {
		<-ctx.Done()
		close(released)
		return nil
	})
	start := time.Now()
	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.Drain(drainCtx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Drain 应在轮询退出后即时返回，实际耗时 %v", elapsed)
	}
	select {
	case <-released:
	default:
		t.Fatalf("Drain 应取消在途轮询")
	}

	// 阻塞 fn：drain ctx 超时后放弃等待，不再阻塞调用方
	m.Start("run-b", time.Minute, func(ctx context.Context) error {
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	start = time.Now()
	timeoutCtx, cancel2 := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel2()
	m.Drain(timeoutCtx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Drain 超时后应立即返回，实际阻塞 %v", elapsed)
	}
	// 收尾等待 fn 退出，避免 goroutine 泄漏到后续用例
	finalCtx, cancel3 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel3()
	m.Drain(finalCtx)
}

// Stop 单独取消指定 key；超时 ctx 触发 DeadlineExceeded 后 fn 内可感知
func TestStopAndTimeoutPropagation(t *testing.T) {
	m := NewManager[string]("deployment")
	m.Start("run-1", time.Minute, func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	})
	m.Stop("run-1")
	if n := m.ActiveCount(); n != 0 {
		t.Fatalf("Stop 后在途数应为 0，实际 %d", n)
	}

	// timeout 生效：deadline 到达时 fn ctx 超时
	timedOut := make(chan struct{})
	m.Start("run-2", 30*time.Millisecond, func(ctx context.Context) error {
		<-ctx.Done()
		if ctx.Err() == context.DeadlineExceeded {
			close(timedOut)
		}
		return nil
	})
	select {
	case <-timedOut:
	case <-time.After(2 * time.Second):
		t.Fatalf("轮询超时后 fn 应收到 DeadlineExceeded")
	}
	m.Drain(context.Background())
}

// 泛型 key：非 string key 类型可用（如 int）
func TestGenericKey(t *testing.T) {
	m := NewManager[int]("build")
	m.Start(42, time.Minute, func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	})
	if n := m.ActiveCount(); n != 1 {
		t.Fatalf("在途数应为 1，实际 %d", n)
	}
	m.Stop(42)
	if n := m.ActiveCount(); n != 0 {
		t.Fatalf("Stop 后在途数应为 0，实际 %d", n)
	}
}
