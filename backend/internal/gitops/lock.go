// Package gitops GitOps 并发写入防线：仓库级分布式锁（Redis，可降级进程内 Mutex）
// 与基于 GitLab commits API + last_commit_id 乐观锁的原子写入与冲突重试。
//
// 多副本部署必须配置 REDIS_ADDR 启用 Redis 锁；未配置时进程内 Mutex 仅保证
// 单副本互斥，多副本同时写同一仓库不受保护。
package gitops

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/unideploy/unideploy/pkg/logger"
)

// ErrLockTimeout 在等待上限内未能获取锁（锁被他人持有且未释放）
var ErrLockTimeout = errors.New("获取 GitOps 锁超时")

const (
	// DefaultTTL 锁 TTL：须大于单次 Git 提交耗时，30s 为保守值，操作更慢需调大
	DefaultTTL = 30 * time.Second
	// DefaultWaitTimeout 获取锁的等待上限，超时报 ErrLockTimeout
	DefaultWaitTimeout = 10 * time.Second
	// lockKeyPrefix 分布式锁 key 前缀：gitops:lock:<canonical repoURL>
	lockKeyPrefix = "gitops:lock:"
)

// Locker 按 key 互斥锁。release 幂等且只释放自己持有的锁；持锁期间进程崩溃
// 由 TTL 兜底自动过期，不会死锁。
type Locker interface {
	Lock(ctx context.Context, key string) (release func(), err error)
}

// LockKey 由仓库地址归一化出锁 key（去空白、尾斜杠与 .git 后缀），
// 使 https://git.example/t/r.git 与 https://git.example/t/r 竞争同一把锁。
func LockKey(repoURL string) string {
	u := strings.TrimSpace(repoURL)
	u = strings.TrimSuffix(u, "/")
	u = strings.TrimSuffix(u, ".git")
	return lockKeyPrefix + u
}

// NewLocker 按可用性装配：rdb 非 nil 用 Redis 锁（多副本共享互斥）；
// nil 降级进程内 Mutex，仅适用单副本部署（多副本必须配置 REDIS_ADDR）。
func NewLocker(rdb *redis.Client, ttl, wait time.Duration) Locker {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if wait <= 0 {
		wait = DefaultWaitTimeout
	}
	if rdb == nil {
		return newMutexLocker(wait)
	}
	return &redisLocker{
		rdb:     rdb,
		ttl:     ttl,
		wait:    wait,
		release: redis.NewScript(releaseLua),
	}
}

// releaseLua 仅当锁值等于自己的 token 时删除，防止释放他人的锁：
// 持锁超时被 TTL 回收后被第二个持有者抢走时，迟到的释放不会误删。
const releaseLua = `if redis.call("GET", KEYS[1]) == ARGV[1] then
return redis.call("DEL", KEYS[1])
end
return 0`

// redisLocker Redis 分布式锁。获取失败时按退避轮询直至 wait 上限。
// Redis 运行期故障不降级 Mutex 直接报错：静默降级会丢失多副本互斥语义
// （并发写可互相覆盖），操作失败可重试，丢数据不可逆。
type redisLocker struct {
	rdb     *redis.Client
	ttl     time.Duration
	wait    time.Duration
	release *redis.Script
}

func (l *redisLocker) Lock(ctx context.Context, key string) (func(), error) {
	token, err := newLockToken()
	if err != nil {
		return nil, fmt.Errorf("生成锁 token 失败: %w", err)
	}
	deadline := time.Now().Add(l.wait)
	backoff := 50 * time.Millisecond
	for {
		ok, err := l.rdb.SetNX(ctx, key, token, l.ttl).Result()
		if err != nil {
			return nil, fmt.Errorf("获取 GitOps 锁失败（Redis 不可用）: %w", err)
		}
		if ok {
			return l.buildRelease(key, token), nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: %s", ErrLockTimeout, key)
		}
		// 退避 + 抖动：避免释放者立即重入时等待者同拍唤醒集体落空、反复饥饿
		delay := backoff + time.Duration(rand.Int63n(int64(backoff/2)+1))
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %s", ErrLockTimeout, key)
		}
		if backoff < 200*time.Millisecond {
			backoff *= 2
		}
	}
}

// buildRelease 返回幂等释放闭包：Lua 校验 token 后删除；释放失败仅记日志，
// 锁由 TTL 兜底过期（不影响已持锁完成的写入）。
func (l *redisLocker) buildRelease(key, token string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := l.release.Run(ctx, l.rdb, []string{key}, token).Err(); err != nil {
				logger.L.Warn("释放 GitOps 锁失败，等待 TTL 过期", zap.String("key", key), zap.Error(err))
			}
		})
	}
}

// mutexLocker 进程内按 key 互斥，单副本部署的降级实现。
// TryLock + 抖动退避轮询实现与 Redis 路径一致的等待上限与 ctx 取消语义，
// 避免持锁方卡死时等待 goroutine 无限堆积。
type mutexLocker struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	wait  time.Duration
}

func newMutexLocker(wait time.Duration) *mutexLocker {
	if wait <= 0 {
		wait = DefaultWaitTimeout
	}
	return &mutexLocker{locks: make(map[string]*sync.Mutex), wait: wait}
}

func (l *mutexLocker) Lock(ctx context.Context, key string) (func(), error) {
	l.mu.Lock()
	m, ok := l.locks[key]
	if !ok {
		m = &sync.Mutex{}
		l.locks[key] = m
	}
	l.mu.Unlock()

	deadline := time.Now().Add(l.wait)
	backoff := time.Millisecond
	for {
		if m.TryLock() {
			var once sync.Once
			return func() { once.Do(m.Unlock) }, nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: %s", ErrLockTimeout, key)
		}
		// 与 Redis 路径同款抖动退避：避免同拍唤醒集体落空
		delay := backoff + time.Duration(rand.Int63n(int64(backoff)+1))
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %s", ErrLockTimeout, key)
		}
		if backoff < 50*time.Millisecond {
			backoff *= 2
		}
	}
}

func newLockToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := crand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
