package service

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// redisLoginLimiter Redis 实现的登录失败限流器（R08 多副本）：
//   - 失败计数键 rl:{key}：INCR 自增，首次失败 EXPIRE failWindow（键过期即窗口结束，无需 prune）；
//   - 锁定键 rl-lock:{key}：计数达到 maxAttempts 时 SET EX lockDuration，
//     Allowed 命中锁定键时用 TTL 返回剩余锁定时间；
//   - 计数/锁定跨副本共享：A 副本错 4 次、B 副本第 5 次即锁定。
//
// Redis 不可用时降级到各副本独立的内存实现并 Warn——不可用即放行是错误方向，
// 内存兜底仍保持单副本粒度的爆破成本。
type redisLoginLimiter struct {
	rdb          *redis.Client
	maxAttempts  int
	failWindow   time.Duration
	lockDuration time.Duration
	// fallback Redis 故障期间的内存兜底（与 Redis 计数独立，故障恢复后 Redis 计数生效）
	fallback LoginLimiter

	mu       sync.Mutex
	lastWarn time.Time
}

// NewRedisLoginLimiter Redis 限流器（REDIS_ADDR 非空时启用）；参数语义与内存版一致
func NewRedisLoginLimiter(rdb *redis.Client, maxAttempts int, failWindow time.Duration, lockDuration time.Duration) LoginLimiter {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if failWindow <= 0 {
		failWindow = 15 * time.Minute
	}
	if lockDuration <= 0 {
		lockDuration = 15 * time.Minute
	}
	return &redisLoginLimiter{
		rdb:          rdb,
		maxAttempts:  maxAttempts,
		failWindow:   failWindow,
		lockDuration: lockDuration,
		fallback:     NewLoginLimiter(maxAttempts, failWindow, lockDuration),
	}
}

// Allowed 返回该 key 当前是否允许尝试登录；锁定时返回剩余等待时间（TTL）
func (l *redisLoginLimiter) Allowed(key string) (bool, time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ttl, err := l.rdb.TTL(ctx, lockKey(key)).Result()
	switch {
	case err == nil && ttl > 0:
		return false, ttl
	case err != nil:
		l.degrade("Allowed", err)
		return l.fallback.Allowed(key)
	}
	return true, 0
}

// Fail 记录一次失败；达到阈值时锁定（跨副本生效）
func (l *redisLoginLimiter) Fail(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	count, err := l.rdb.Incr(ctx, countKey(key)).Result()
	if err != nil {
		l.degrade("Fail", err)
		l.fallback.Fail(key)
		return
	}
	if count == 1 {
		// 首次失败起算失败窗口；后续自增不刷新（固定窗口，过期即清）
		if err := l.rdb.Expire(ctx, countKey(key), l.failWindow).Err(); err != nil {
			l.degrade("Fail/expire", err)
			l.fallback.Fail(key)
			return
		}
	}
	if count >= int64(l.maxAttempts) {
		if err := l.rdb.Set(ctx, lockKey(key), 1, l.lockDuration).Err(); err != nil {
			l.degrade("Fail/lock", err)
			l.fallback.Fail(key)
		}
	}
}

// Reset 登录成功后清除计数与锁定
func (l *redisLoginLimiter) Reset(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := l.rdb.Del(ctx, countKey(key), lockKey(key)).Err(); err != nil {
		l.degrade("Reset", err)
		l.fallback.Reset(key)
	}
}

// degrade Redis 故障降级：切内存兜底并 Warn（同一分钟内不重复刷日志）
func (l *redisLoginLimiter) degrade(op string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.lastWarn) < time.Minute {
		return
	}
	l.lastWarn = time.Now()
	logger.L.Warn("登录限流 Redis 不可用，降级为进程内存限流（多副本计数暂不共享）",
		zap.String("op", op), zap.Error(err))
}

func countKey(key string) string {
	return "rl:" + key
}

func lockKey(key string) string {
	return "rl-lock:" + key
}
