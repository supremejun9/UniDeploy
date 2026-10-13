package gitops

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestLockKeyCanonicalizesRepoURL(t *testing.T) {
	cases := map[string]string{
		"https://git.example.com/team/repo.git": "gitops:lock:https://git.example.com/team/repo",
		"https://git.example.com/team/repo/":    "gitops:lock:https://git.example.com/team/repo",
		"https://git.example.com/team/repo":     "gitops:lock:https://git.example.com/team/repo",
	}
	for in, want := range cases {
		if got := LockKey(in); got != want {
			t.Fatalf("LockKey(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestNewLockerNilRedisFallsBackToMutex(t *testing.T) {
	if _, ok := NewLocker(nil, time.Second, time.Second).(*mutexLocker); !ok {
		t.Fatal("nil Redis 应降级为进程内 Mutex")
	}
}

func TestMutexLockerMutualExclusion(t *testing.T) {
	locker := newMutexLocker(0)
	var counter atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				release, err := locker.Lock(context.Background(), "gitops:lock:repo")
				if err != nil {
					t.Errorf("加锁失败: %v", err)
					return
				}
				counter.Add(1)
				release()
			}
		}()
	}
	wg.Wait()
	if counter.Load() != 1000 {
		t.Fatalf("并发计数丢失: %d/1000", counter.Load())
	}
}

func TestMutexLockerDifferentKeysParallel(t *testing.T) {
	locker := newMutexLocker(0)
	r1, err := locker.Lock(context.Background(), "key-1")
	if err != nil {
		t.Fatal(err)
	}
	defer r1()
	r2, err := locker.Lock(context.Background(), "key-2")
	if err != nil {
		t.Fatal(err)
	}
	defer r2()
}

func TestRedisLockerExclusiveAccess(t *testing.T) {
	mr := miniredis.RunT(t)
	locker := NewLocker(redis.NewClient(&redis.Options{Addr: mr.Addr()}), 30*time.Second, time.Second)

	var inCritical atomic.Bool
	conflicts := atomic.Int64{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := locker.Lock(context.Background(), "gitops:lock:repo")
			if err != nil {
				t.Errorf("加锁失败: %v", err)
				return
			}
			defer release()
			if inCritical.Swap(true) {
				conflicts.Add(1)
			}
			time.Sleep(5 * time.Millisecond)
			inCritical.Store(false)
		}()
	}
	wg.Wait()
	if conflicts.Load() != 0 {
		t.Fatalf("Redis 锁未互斥：%d 次临界区重叠", conflicts.Load())
	}
}

func TestRedisLockerSetTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	locker := NewLocker(rdb, 30*time.Second, time.Second)
	release, err := locker.Lock(context.Background(), "gitops:lock:repo")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ttl, err := rdb.TTL(context.Background(), "gitops:lock:repo").Result()
	if err != nil {
		t.Fatal(err)
	}
	if ttl <= 0 || ttl > 31*time.Second {
		t.Fatalf("锁 TTL = %v，期望 (0, 31s]", ttl)
	}
}

func TestRedisLockerReleaseOnlyOwnToken(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	locker := NewLocker(rdb, 30*time.Second, time.Second)

	// 模拟持锁超时后锁值被他人覆盖：释放必须不生效
	r1, err := locker.Lock(context.Background(), "gitops:lock:repo")
	if err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(context.Background(), "gitops:lock:repo", "someone-else", 30*time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	r1() // 迟到的释放：token 不匹配，不得删除
	if !mr.Exists("gitops:lock:repo") {
		t.Fatal("迟到的释放删除了他人的锁")
	}
	// 锁被他人持有期间无法获取，他人释放后可正常加锁
	if _, err := locker.Lock(context.Background(), "gitops:lock:repo"); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("他人持锁时应返回 ErrLockTimeout，实际 %v", err)
	}
	if err := rdb.Del(context.Background(), "gitops:lock:repo").Err(); err != nil {
		t.Fatal(err)
	}
	r2, err := locker.Lock(context.Background(), "gitops:lock:repo")
	if err != nil {
		t.Fatalf("锁释放后重新加锁失败: %v", err)
	}
	r2()
	if mr.Exists("gitops:lock:repo") {
		t.Fatal("正常释放未删除锁")
	}
}

func TestMutexLockWaitTimeout(t *testing.T) {
	locker := newMutexLocker(50 * time.Millisecond)
	r1, err := locker.Lock(context.Background(), "gitops:lock:repo")
	if err != nil {
		t.Fatal(err)
	}
	defer r1()
	start := time.Now()
	if _, err := locker.Lock(context.Background(), "gitops:lock:repo"); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("持锁未释放时应返回 ErrLockTimeout，实际 %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Mutex 等待应受 wait 上限约束，实际 %v", elapsed)
	}
}

func TestMutexLockCtxCancel(t *testing.T) {
	locker := newMutexLocker(10 * time.Second)
	r1, err := locker.Lock(context.Background(), "gitops:lock:repo")
	if err != nil {
		t.Fatal(err)
	}
	defer r1()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := locker.Lock(ctx, "gitops:lock:repo")
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrLockTimeout) {
			t.Fatalf("ctx 取消应返回 ErrLockTimeout，实际 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后 Mutex 等待未中断")
	}
}

func TestRedisLockWaitTimeout(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	locker := NewLocker(rdb, 30*time.Second, 100*time.Millisecond)

	r1, err := locker.Lock(context.Background(), "gitops:lock:repo")
	if err != nil {
		t.Fatal(err)
	}
	defer r1()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := locker.Lock(ctx, "gitops:lock:repo"); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("持锁未释放时应返回 ErrLockTimeout，实际 %v", err)
	}
}

func TestRedisLockUnblocksAfterRelease(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	locker := NewLocker(rdb, 30*time.Second, 3*time.Second)

	r1, err := locker.Lock(context.Background(), "gitops:lock:repo")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		release, err := locker.Lock(context.Background(), "gitops:lock:repo")
		if err != nil {
			t.Errorf("等待方加锁失败: %v", err)
			return
		}
		release()
		close(done)
	}()
	time.Sleep(100 * time.Millisecond)
	r1()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("释放后等待方未获取到锁")
	}
}
