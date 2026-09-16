package service

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// 并发 startPolling 与 DrainPollers：pollWG.Add（轮询启动路径）与 pollWG.Wait
// （drain 路径）由不同 goroutine 并发触发。修复前 Add 在 goroutine 内部执行、
// 且 drain 与启动间无生命周期互斥，-race 下稳定报 WaitGroup data race；
// 修复后 Add 在父 goroutine 读锁内同步完成，Wait 在写锁内执行，二者互斥。
func TestStartPollingConcurrentWithDrain(t *testing.T) {
	svc := NewDeploymentService(nil, nil, nil, DefaultArgoCDClientFactory, nil, nil, time.Hour)
	env := &model.Environment{ArgoCDURL: "http://127.0.0.1:1", ArgoCDToken: "unused"}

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
				svc.startPolling(fmt.Sprintf("dep-%d", i), "argocd-app", env)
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

	// 收尾：等待全部在途轮询退出，无 goroutine 泄漏到后续测试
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
