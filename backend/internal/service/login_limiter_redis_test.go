package service

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newTestRedisLimiter(t *testing.T, mr *miniredis.Miniredis, maxAttempts int) LoginLimiter {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewRedisLoginLimiter(rdb, maxAttempts, 15*time.Minute, 15*time.Minute)
}

// TestRedisLoginLimiterCrossReplicaShared 失败计数跨副本共享：
// A 副本错 4 次、B 副本第 5 次被锁，两个副本均拒绝（模拟双 backend + 单 Redis）
func TestRedisLoginLimiterCrossReplicaShared(t *testing.T) {
	mr := miniredis.RunT(t)
	replicaA := newTestRedisLimiter(t, mr, 5)
	replicaB := newTestRedisLimiter(t, mr, 5)
	key := LoginLimitKey("alice", "10.0.0.1")

	for range 4 {
		replicaA.Fail(key)
	}
	if allowed, _ := replicaB.Allowed(key); !allowed {
		t.Fatal("B 副本前 4 次内不应被锁")
	}
	replicaB.Fail(key) // 第 5 次失败发生在 B 副本，计数共享应触发锁定
	if allowed, remaining := replicaA.Allowed(key); allowed || remaining <= 0 {
		t.Fatalf("A 副本应看到跨副本锁定的剩余时间，allowed=%v remaining=%v", allowed, remaining)
	}
	if allowed, remaining := replicaB.Allowed(key); allowed || remaining <= 0 {
		t.Fatalf("B 副本应被锁定且返回剩余时间，allowed=%v remaining=%v", allowed, remaining)
	}
}

// TestRedisLoginLimiterExpiryReleasesLock 失败窗口/锁定均由键过期驱动：
// 时间快进越过锁定时长后自动放行（无需 prune）
func TestRedisLoginLimiterExpiryReleasesLock(t *testing.T) {
	mr := miniredis.RunT(t)
	limiter := newTestRedisLimiter(t, mr, 3)
	key := LoginLimitKey("alice", "10.0.0.1")

	for range 3 {
		limiter.Fail(key)
	}
	if allowed, _ := limiter.Allowed(key); allowed {
		t.Fatal("达到失败阈值后应锁定")
	}
	mr.FastForward(16 * time.Minute)
	if allowed, remaining := limiter.Allowed(key); !allowed || remaining != 0 {
		t.Fatalf("锁定与计数键过期后应放行，allowed=%v remaining=%v", allowed, remaining)
	}
}

// TestRedisLoginLimiterReset 成功登录清除计数与锁定，其他 key 不受影响
func TestRedisLoginLimiterReset(t *testing.T) {
	mr := miniredis.RunT(t)
	limiter := newTestRedisLimiter(t, mr, 3)
	key := LoginLimitKey("alice", "10.0.0.1")
	other := LoginLimitKey("bob", "10.0.0.1")

	for range 3 {
		limiter.Fail(key)
		limiter.Fail(other)
	}
	limiter.Reset(key)
	if allowed, _ := limiter.Allowed(key); !allowed {
		t.Fatal("Reset 后应放行")
	}
	if allowed, _ := limiter.Allowed(other); allowed {
		t.Fatal("Reset 不应影响其他 key 的锁定")
	}
}

// TestRedisLoginLimiterDegradesToFallback Redis 不可用时降级内存实现：
// 不可用即放行是错误方向，内存兜底必须继续限流
// （故障前的 Redis 计数不迁移——降级后各副本从零独立累计，恢复后共享计数重新生效）
func TestRedisLoginLimiterDegradesToFallback(t *testing.T) {
	mr := miniredis.RunT(t)
	limiter := newTestRedisLimiter(t, mr, 3)
	key := LoginLimitKey("alice", "10.0.0.1")

	for range 3 {
		limiter.Fail(key) // Redis 在线期间达到阈值锁定
	}
	if allowed, _ := limiter.Allowed(key); allowed {
		t.Fatal("达到失败阈值后应锁定")
	}
	mr.Close()
	// 故障期间：兜底内存实现继续限流（重置后独立累计到阈值仍锁定）
	limiter.Reset(key)
	limiter.Fail(key)
	limiter.Fail(key)
	if allowed, _ := limiter.Allowed(key); !allowed {
		t.Fatal("降级期间内存计数未达阈值应放行")
	}
	limiter.Fail(key)
	if allowed, remaining := limiter.Allowed(key); allowed || remaining <= 0 {
		t.Fatalf("Redis 故障期间应降级内存限流，allowed=%v remaining=%v", allowed, remaining)
	}
}
