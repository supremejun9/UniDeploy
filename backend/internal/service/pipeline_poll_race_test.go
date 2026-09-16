package service

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
)

// 并发 startPolling 与 DrainPollers（流水线构建轮询同款契约）：
// 修复前 pollWG.Add(1) 在 goSafe 的 goroutine 内部执行，与 DrainPollers 的
// Wait 并发时违反 WaitGroup 契约，-race 下报 data race；修复后 Add 移至
// 父 goroutine 并与 Wait 经 pollLifecycle 读写锁互斥。
func TestPipelineStartPollingConcurrentWithDrain(t *testing.T) {
	svc := NewPipelineService(nil, nil, nil)

	var wg sync.WaitGroup
	stop := make(chan struct{})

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
				svc.startPolling(fmt.Sprintf("run-%d", i))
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
				svc.DrainPollers(ctx)
				cancel()
				runtime.Gosched()
			}
		}()
	}

	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()

	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	svc.DrainPollers(drainCtx)

	svc.pollMu.Lock()
	remaining := len(svc.pollCancels)
	svc.pollMu.Unlock()
	if remaining != 0 {
		t.Fatalf("drain 后不应残留轮询句柄，实际 %d", remaining)
	}
}
