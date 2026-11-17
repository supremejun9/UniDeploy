package middleware

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// SessionStore JWT 会话吊销名单（JTI 维度，生产就绪第 16 项）：
// 登出把当前 Token 的 JTI 写入吊销名单直至其自然过期；鉴权与 WS 票据消费
// 每次回查——不在本地缓存，Redis 故障时 fail-closed（503），不留隐式授权窗口。
// 全局吊销（改密/禁用/删除用户）仍由 users.token_version 递增完成。
type SessionStore interface {
	// Revoke 吊销指定 JTI 直至 expiresIn 后（与 Token 剩余有效期对齐，过期自动清理）
	Revoke(ctx context.Context, jti string, expiresIn time.Duration) error
	// IsRevoked 判断 JTI 是否已吊销；存储不可用返回 error（调用方 503 fail-closed）
	IsRevoked(ctx context.Context, jti string) (bool, error)
}

// RevokedSessionTTL 吊销记录的兜底有效期：Token 剩余有效期不可信时（如已过期
// 或时钟异常）按该时长保留；记录本身随时间自然消失，无需清理任务
const RevokedSessionTTL = 24 * time.Hour

const revokedSessionKeyPrefix = "jwt-revoked:"

// memorySessionStore 进程内存实现：单副本/测试形态（REDIS_ADDR 为空）
type memorySessionStore struct {
	mu      sync.Mutex
	revoked map[string]time.Time
}

// NewMemorySessionStore 内存吊销名单（单副本语义；多副本须配置 Redis 共享）
func NewMemorySessionStore() SessionStore {
	return &memorySessionStore{revoked: make(map[string]time.Time)}
}

func (s *memorySessionStore) Revoke(_ context.Context, jti string, expiresIn time.Duration) error {
	if jti == "" {
		return errors.New("jti 为空")
	}
	if expiresIn <= 0 || expiresIn > RevokedSessionTTL {
		expiresIn = RevokedSessionTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictExpiredLocked()
	s.revoked[jti] = time.Now().Add(expiresIn)
	return nil
}

func (s *memorySessionStore) IsRevoked(_ context.Context, jti string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	expiry, ok := s.revoked[jti]
	if !ok {
		return false, nil
	}
	if time.Now().After(expiry) {
		delete(s.revoked, jti)
		return false, nil
	}
	return true, nil
}

func (s *memorySessionStore) evictExpiredLocked() {
	now := time.Now()
	for jti, expiry := range s.revoked {
		if now.After(expiry) {
			delete(s.revoked, jti)
		}
	}
}

// redisSessionStore Redis 实现（多副本共享吊销名单）：
// Revoke 用 SET + EX（过期自动清理），IsRevoked 用 EXISTS；
// Redis 故障返回 error，由鉴权中间件转 503 fail-closed
type redisSessionStore struct {
	rdb *redis.Client
}

// NewRedisSessionStore Redis 吊销名单（REDIS_ADDR 非空且连通时启用）
func NewRedisSessionStore(rdb *redis.Client) SessionStore {
	return &redisSessionStore{rdb: rdb}
}

func (s *redisSessionStore) Revoke(ctx context.Context, jti string, expiresIn time.Duration) error {
	if jti == "" {
		return errors.New("jti 为空")
	}
	if expiresIn <= 0 || expiresIn > RevokedSessionTTL {
		expiresIn = RevokedSessionTTL
	}
	return s.rdb.Set(ctx, revokedSessionKey(jti), "1", expiresIn).Err()
}

func (s *redisSessionStore) IsRevoked(ctx context.Context, jti string) (bool, error) {
	n, err := s.rdb.Exists(ctx, revokedSessionKey(jti)).Result()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func revokedSessionKey(jti string) string {
	return revokedSessionKeyPrefix + jti
}
