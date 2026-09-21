package service

import (
	"fmt"
	"sync"
	"time"
)

// LoginLimiter 登录失败限流器接口（账号+IP 双维度）：
// 同一 key 在窗口期内连续失败达到 maxAttempts 后锁定 lockDuration；
// 成功登录立即清除计数。
//   - memoryLoginLimiter：进程内存实现，单副本（各副本独立计数）；
//   - redisLoginLimiter：Redis 实现，多副本共享计数（见 login_limiter_redis.go）。
type LoginLimiter interface {
	// Allowed 返回该 key 当前是否允许尝试登录；锁定时返回剩余等待时间
	Allowed(key string) (bool, time.Duration)
	// Fail 记录一次失败；达到阈值时锁定
	Fail(key string)
	// Reset 登录成功后清除计数
	Reset(key string)
}

// memoryLoginLimiter 进程内存实现
type memoryLoginLimiter struct {
	mu           sync.Mutex
	failures     map[string]*loginFailure
	maxAttempts  int
	failWindow   time.Duration
	lockDuration time.Duration
	lastPrune    time.Time
}

type loginFailure struct {
	count       int
	firstFail   time.Time
	lockedUntil time.Time
}

// NewLoginLimiter 内存限流器（REDIS_ADDR 为空时的默认实现，行为与 R08 前一致）
func NewLoginLimiter(maxAttempts int, failWindow time.Duration, lockDuration time.Duration) LoginLimiter {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if failWindow <= 0 {
		failWindow = 15 * time.Minute
	}
	if lockDuration <= 0 {
		lockDuration = 15 * time.Minute
	}
	return &memoryLoginLimiter{
		failures:     map[string]*loginFailure{},
		maxAttempts:  maxAttempts,
		failWindow:   failWindow,
		lockDuration: lockDuration,
		lastPrune:    time.Now(),
	}
}

// Allowed 返回该 key 当前是否允许尝试登录；锁定时返回剩余等待时间
func (l *memoryLoginLimiter) Allowed(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked()
	f, ok := l.failures[key]
	if !ok {
		return true, 0
	}
	if remaining := time.Until(f.lockedUntil); remaining > 0 {
		return false, remaining
	}
	// 锁定已过期且距离首次失败已超出窗口：重置计数
	if time.Since(f.firstFail) > l.failWindow && f.lockedUntil.IsZero() {
		delete(l.failures, key)
	}
	return true, 0
}

// Fail 记录一次失败；达到阈值时锁定
func (l *memoryLoginLimiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	f, ok := l.failures[key]
	if !ok || now.Sub(f.firstFail) > l.failWindow {
		f = &loginFailure{firstFail: now}
		l.failures[key] = f
	}
	f.count++
	if f.count >= l.maxAttempts {
		f.lockedUntil = now.Add(l.lockDuration)
	}
}

// Reset 登录成功后清除计数
func (l *memoryLoginLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, key)
}

// LockedErrorText 生成锁定提示（不含精确剩余时间，避免成为计时侧信道）
func LockedErrorText(remaining time.Duration) string {
	minutes := int(remaining.Minutes()) + 1
	return fmt.Sprintf("登录失败次数过多，账号已临时锁定，请约 %d 分钟后重试", minutes)
}

// pruneLocked 清理过期记录（每次调用最多每分钟做一次全量清理）
func (l *memoryLoginLimiter) pruneLocked() {
	now := time.Now()
	if now.Sub(l.lastPrune) < time.Minute {
		return
	}
	l.lastPrune = now
	for k, f := range l.failures {
		if now.Sub(f.firstFail) > l.failWindow && time.Until(f.lockedUntil) <= 0 {
			delete(l.failures, k)
		}
	}
}

// LoginLimitKey 生成限流键：账号+IP 双维度。
// 单一维度均可被绕过：仅账号时攻击者可换 IP 重置计数，仅 IP 时同一 IP 可锁定任意受害者账号；
// 组合键下伪造 XFF 已被 SetTrustedProxies(nil) 在来源层压制，ClientIP 取真实对端地址
func LoginLimitKey(username, ip string) string {
	return username + ":" + ip
}
