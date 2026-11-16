package leader

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// flakyLease 假 Lease 锁：healthy=false 时 Get/Update 一律失败——模拟
// 「续约失败被其他副本接管」的失主场景（发现 30 注入口径）。
type flakyLease struct {
	mu        sync.Mutex
	identity  string
	holder    string
	renewTime time.Time
	leaseTTL  time.Duration
	healthy   bool
}

// errUnhealthy 锁故障统一错误
var errUnhealthy = context.Canceled

func (l *flakyLease) Get(ctx context.Context) (*resourcelock.LeaderElectionRecord, []byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.healthy {
		return nil, nil, errUnhealthy
	}
	rec := &resourcelock.LeaderElectionRecord{
		HolderIdentity:       l.holder,
		LeaseDurationSeconds: int(l.leaseTTL.Seconds()),
		AcquireTime:          metav1.NewTime(l.renewTime),
		RenewTime:            metav1.NewTime(l.renewTime),
	}
	// raw 字节必须随记录内容变化——client-go 以字节变更触发 observedTime 刷新，
	// 恒空会让「租约已过期」永远观察不到
	raw, _ := json.Marshal(rec)
	return rec, raw, nil
}

func (l *flakyLease) Create(ctx context.Context, ler resourcelock.LeaderElectionRecord) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.healthy {
		return errUnhealthy
	}
	l.holder = l.identity
	l.renewTime = time.Now()
	return nil
}

func (l *flakyLease) Update(ctx context.Context, ler resourcelock.LeaderElectionRecord) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.healthy {
		return errUnhealthy
	}
	l.holder = l.identity
	l.renewTime = time.Now()
	return nil
}

func (l *flakyLease) RecordEvent(event string) {}

func (l *flakyLease) Identity() string { return l.identity }

func (l *flakyLease) Describe() string { return LeaseName }

// E5-2 发现 30 回归：失去 leadership 后 LeaderElector.Run 返回，副本必须
// 重新参选而非永久退出——故障恢复后重新当选；且重试期间不抢占其他副本的
// 未过期租约，仅当该租约过期后接管
func TestRunReentersElectionAfterLeadershipLoss(t *testing.T) {
	lock := &flakyLease{identity: "replica-a", healthy: true, leaseTTL: 400 * time.Millisecond}
	var mu sync.Mutex
	starts, stops := 0, 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, lock, Options{
		Namespace:     "test",
		Identity:      "replica-a",
		LeaseDuration: 400 * time.Millisecond,
		RenewDeadline: 200 * time.Millisecond,
		RetryPeriod:   40 * time.Millisecond,
	}, func(ctx context.Context) {
		mu.Lock()
		starts++
		mu.Unlock()
	}, func() {
		mu.Lock()
		stops++
		mu.Unlock()
	})

	// 首次当选
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return starts == 1
	}, "首次当选 onStarted")

	// 续约故障 → 失去 leadership（onStopped）→ 旧实现 Run 返回即永久退出
	lock.mu.Lock()
	lock.healthy = false
	lock.mu.Unlock()
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return stops == 1
	}, "故障触发 onStopped")

	// 故障持续：保持失主，不得重新当选
	time.Sleep(400 * time.Millisecond)
	mu.Lock()
	if starts != 1 {
		mu.Unlock()
		t.Fatalf("故障期间不应重新当选: starts=%d", starts)
	}
	lock.mu.Lock()
	lock.healthy = true
	lock.mu.Unlock()
	mu.Unlock()

	// 故障恢复后必须重新当选（修复点：Run 内层重试循环）
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return starts == 2
	}, "故障恢复后应重新参选当选（发现 30）")
}

// 失主副本重试期间不得抢占其他副本的未过期租约；该租约过期后才接管。
// 失主路径与真实场景一致：续约故障 → 失去 leadership → 重新参选，
// 此时另一副本 b 已持有租约
func TestRunDoesNotStealFreshLease(t *testing.T) {
	lock := &flakyLease{identity: "replica-a", holder: "replica-a", renewTime: time.Now(), healthy: true, leaseTTL: time.Second}
	var mu sync.Mutex
	starts, stops := 0, 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, lock, Options{
		Namespace:     "test",
		Identity:      "replica-a",
		LeaseDuration: time.Second,
		RenewDeadline: 400 * time.Millisecond,
		RetryPeriod:   40 * time.Millisecond,
	}, func(ctx context.Context) {
		mu.Lock()
		starts++
		mu.Unlock()
	}, func() {
		mu.Lock()
		stops++
		mu.Unlock()
	})

	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return starts == 1
	}, "首次当选")

	// 续约故障使 a 失去 leadership（真实失主路径）
	lock.mu.Lock()
	lock.healthy = false
	lock.mu.Unlock()
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return stops == 1
	}, "续约故障触发 onStopped")

	// 故障恢复，但租约已由副本 b 接管且持续续约（新鲜）：a 不得抢占
	lock.mu.Lock()
	lock.healthy = true
	lock.holder = "replica-b"
	lock.renewTime = time.Now()
	lock.mu.Unlock()
	stopRefresh := make(chan struct{})
	go func() {
		tk := time.NewTicker(100 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopRefresh:
				return
			case <-tk.C:
				lock.mu.Lock()
				if lock.holder == "replica-b" {
					lock.renewTime = time.Now()
				}
				lock.mu.Unlock()
			}
		}
	}()
	time.Sleep(800 * time.Millisecond)
	mu.Lock()
	if starts != 1 {
		close(stopRefresh)
		mu.Unlock()
		t.Fatalf("不得抢占其他副本的未过期租约: starts=%d", starts)
	}
	mu.Unlock()

	// b 停止续约（租约过期）：a 接管
	close(stopRefresh)
	time.Sleep(600 * time.Millisecond)
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return starts == 2
	}, "其他副本租约过期后应接管")
}

func waitFor(t *testing.T, d time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("条件在 %s 内未满足: %s", d, msg)
}
