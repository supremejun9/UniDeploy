package middleware

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// 生产就绪第 16 项：JWT 会话吊销名单——jti 维度登出吊销，记录随 Token 过期自动清理，
// 存储故障由调用方 fail-closed

func TestMemorySessionStoreRevoke(t *testing.T) {
	store := NewMemorySessionStore()
	ctx := context.Background()

	revoked, err := store.IsRevoked(ctx, "jti-a")
	if err != nil || revoked {
		t.Fatalf("未吊销 jti 应返回 (false,nil)，实际 (%v,%v)", revoked, err)
	}
	if err := store.Revoke(ctx, "jti-a", time.Minute); err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	if revoked, err := store.IsRevoked(ctx, "jti-a"); err != nil || !revoked {
		t.Fatalf("已吊销 jti 应返回 true，实际 (%v,%v)", revoked, err)
	}
	// 仅按 jti 生效：同用户的其他会话不受影响
	if revoked, _ := store.IsRevoked(ctx, "jti-b"); revoked {
		t.Fatal("其他会话 jti 不应被连带吊销")
	}
}

// 记录过期即自动失效（内存实现惰性清理）
func TestMemorySessionStoreExpires(t *testing.T) {
	mem := NewMemorySessionStore().(*memorySessionStore)
	ctx := context.Background()
	if err := mem.Revoke(ctx, "jti-short", 10*time.Millisecond); err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	mem.mu.Lock()
	mem.revoked["jti-short"] = time.Now().Add(-time.Second)
	mem.mu.Unlock()
	if revoked, err := mem.IsRevoked(ctx, "jti-short"); err != nil || revoked {
		t.Fatalf("过期吊销记录应视为未吊销，实际 (%v,%v)", revoked, err)
	}
}

func TestMemorySessionStoreEmptyJTI(t *testing.T) {
	if err := NewMemorySessionStore().Revoke(context.Background(), "", time.Minute); err == nil {
		t.Fatal("空 jti 应拒绝（避免误吊销空键）")
	}
}

func TestRedisSessionStoreRevokeAndTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	store := NewRedisSessionStore(rdb)
	ctx := context.Background()

	if err := store.Revoke(ctx, "jti-r1", time.Minute); err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	if revoked, err := store.IsRevoked(ctx, "jti-r1"); err != nil || !revoked {
		t.Fatalf("已吊销 jti 应返回 true，实际 (%v,%v)", revoked, err)
	}
	if revoked, _ := store.IsRevoked(ctx, "jti-r2"); revoked {
		t.Fatal("其他会话 jti 不应被连带吊销")
	}
	// 记录随 TTL 自动清理，无需清理任务
	mr.FastForward(2 * time.Minute)
	if revoked, _ := store.IsRevoked(ctx, "jti-r1"); revoked {
		t.Fatal("TTL 到期后吊销记录应消失")
	}
}

// Redis 不可达：IsRevoked 返回 error，调用方据此 503 fail-closed
func TestRedisSessionStoreUnavailable(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	store := NewRedisSessionStore(rdb)
	mr.Close()

	if _, err := store.IsRevoked(context.Background(), "jti-x"); err == nil {
		t.Fatal("Redis 不可达时应返回 error 供调用方 fail-closed")
	}
}

// errSessionStore 模拟吊销名单存储故障
type errSessionStore struct{}

func (errSessionStore) Revoke(context.Context, string, time.Duration) error {
	return errors.New("store down")
}

func (errSessionStore) IsRevoked(context.Context, string) (bool, error) {
	return false, errors.New("store down")
}
