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
	// DefaultLockBudget 锁内单次 Git 操作预算：留出 TTL 安全余量，防止超时释放后仍向 GitLab 提交
	DefaultLockBudget = 25 * time.Second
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

// ErrLockLost 锁续租失败或锁已被他人持有：持锁方必须立即停止写入
// （生产就绪第 19b 项：TTL 到期后旧持有者不得继续提交）
var ErrLockLost = errors.New("GitOps 锁已失效（续租失败或已过期）")

// Lease 可续租租约：Lost 关闭表示锁已丢失（续租失败/被抢占/Redis 故障），
// 持锁方应停止一切写操作
type Lease interface {
	Release()
	Lost() <-chan struct{}
}

// LeaseLocker 带续租能力的锁（Redis 实现）。Writer 优先使用该能力：
// 续租失败即取消锁内操作 context，停止后续读取/提交
type LeaseLocker interface {
	Acquire(ctx context.Context, key string) (Lease, error)
}

// Acquire 获取租约并在后台按 TTL/3 续租；续租失败关闭 Lost。
// 未实现 LeaseLocker 的 Locker（如测试替身）仍可按 Lock 语义使用
func (l *redisLocker) Acquire(ctx context.Context, key string) (Lease, error) {
	token, err := newLockToken()
	if err != nil {
		return nil, fmt.Errorf("生成锁 token 失败: %w", err)
	}
	if err := l.acquire(ctx, key, token); err != nil {
		return nil, err
	}
	lease := &redisLease{
		locker: l,
		key:    key,
		token:  token,
		lost:   make(chan struct{}),
		stop:   make(chan struct{}),
	}
	lease.wg.Add(1)
	go lease.renewLoop()
	return lease, nil
}

// acquire SETNX 轮询（Acquire/Lock 共用，等待上限与退避语义一致）
func (l *redisLocker) acquire(ctx context.Context, key, token string) error {
	deadline := time.Now().Add(l.wait)
	backoff := 50 * time.Millisecond
	for {
		ok, err := l.rdb.SetNX(ctx, key, token, l.ttl).Result()
		if err != nil {
			return fmt.Errorf("获取 GitOps 锁失败（Redis 不可用）: %w", err)
		}
		if ok {
			return nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return fmt.Errorf("%w: %s", ErrLockTimeout, key)
		}
		// 退避 + 抖动：避免释放者立即重入时等待者同拍唤醒集体落空、反复饥饿
		delay := backoff + time.Duration(rand.Int63n(int64(backoff/2)+1))
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return fmt.Errorf("%w: %s", ErrLockTimeout, key)
		}
		if backoff < 200*time.Millisecond {
			backoff *= 2
		}
	}
}

// renewLua 仅当仍持有锁（token 匹配）时续期，返回 1；锁已被他人持有返回 0
const renewLua = `if redis.call("GET", KEYS[1]) == ARGV[1] then
return redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
return 0`

// redisLease 持有期间的续租状态；release 与续租循环经 stop 通道收敛
type redisLease struct {
	locker *redisLocker
	key    string
	token  string
	lost   chan struct{}
	stop   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup
}

func (l *redisLease) Lost() <-chan struct{} { return l.lost }

func (l *redisLease) Release() {
	l.once.Do(func() {
		close(l.stop)
		l.wg.Wait()
		l.locker.buildReleaseFn(l.key, l.token)()
	})
}

func (l *redisLease) renewLoop() {
	defer l.wg.Done()
	interval := l.locker.ttl / 3
	if interval < 20*time.Millisecond {
		interval = 20 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
			if !l.renewOnce() {
				close(l.lost)
				logger.L.Warn("GitOps 锁续租失败，持锁方已停止写入",
					zap.String("key", l.key))
				return
			}
		}
	}
}

// renewOnce 单次续租：token 不符（n==0，锁过期被抢占）立即返回 false；
// 瞬时 Redis 网络错误在剩余 TTL 安全窗口内快速重试最多 2 次，防单次网络抖动误杀在途 Git 提交
func (l *redisLease) renewOnce() bool {
	retryDelay := l.locker.ttl / 10
	if retryDelay > 150*time.Millisecond {
		retryDelay = 150 * time.Millisecond
	}
	if retryDelay < 5*time.Millisecond {
		retryDelay = 5 * time.Millisecond
	}
	for attempt := 0; attempt < 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		n, err := l.locker.renew.Run(ctx, l.locker.rdb, []string{l.key}, l.token,
			l.locker.ttl.Milliseconds()).Int()
		cancel()
		if err == nil {
			return n == 1
		}
		logger.L.Warn("GitOps 锁续租异常",
			zap.String("key", l.key), zap.Int("attempt", attempt+1), zap.Error(err))
		if attempt < 2 {
			select {
			case <-l.stop:
				return false
			case <-time.After(retryDelay):
			}
		}
	}
	return false
}

// Acquire 进程内锁的永久租约（无 TTL，不存在丢失）
func (l *mutexLocker) Acquire(ctx context.Context, key string) (Lease, error) {
	release, err := l.Lock(ctx, key)
	if err != nil {
		return nil, err
	}
	return &staticLease{release: release, lost: make(chan struct{})}, nil
}

// staticLease 无 TTL 的租约：Lost 永不关闭
type staticLease struct {
	release func()
	lost    chan struct{}
}

func (l *staticLease) Release()              { l.release() }
func (l *staticLease) Lost() <-chan struct{} { return l.lost }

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
		renew:   redis.NewScript(renewLua),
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
	renew   *redis.Script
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
	return l.buildReleaseFn(key, token)
}

func (l *redisLocker) buildReleaseFn(key, token string) func() {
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
