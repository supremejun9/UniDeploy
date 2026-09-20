package middleware

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newTestRedisTicketStore(t *testing.T, mr *miniredis.Miniredis) TicketStore {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewRedisTicketStore(rdb, 60*time.Second)
}

// TestRedisTicketStoreIssueConsumeOnce 签发后消费成功、二次消费必须失败：
// GETDEL 原子取出并删除，一次性语义跨副本成立
func TestRedisTicketStoreIssueConsumeOnce(t *testing.T) {
	mr := miniredis.RunT(t)
	store := newTestRedisTicketStore(t, mr)

	ticket, err := store.Issue("u-1", "alice", "admin")
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}
	userID, username, role, ok := store.Consume(ticket)
	if !ok {
		t.Fatal("首次消费有效票据应成功")
	}
	if userID != "u-1" || username != "alice" || role != "admin" {
		t.Fatalf("消费返回的用户信息不正确: %s %s %s", userID, username, role)
	}
	if _, _, _, ok := store.Consume(ticket); ok {
		t.Fatal("同一票据二次消费应失败（一次性语义）")
	}
}

// TestRedisTicketStoreExpiry 过期票据必须拒绝（EX ttl 由 Redis 过期驱动）
func TestRedisTicketStoreExpiry(t *testing.T) {
	mr := miniredis.RunT(t)
	store := newTestRedisTicketStore(t, mr)

	ticket, err := store.Issue("u-1", "alice", "admin")
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}
	// 时间快进越过 60s TTL，不真实等待
	mr.FastForward(61 * time.Second)
	if _, _, _, ok := store.Consume(ticket); ok {
		t.Fatal("过期票据消费应失败")
	}
}

// TestRedisTicketStoreConcurrentConsumeOnce 并发消费同一票据恰好一次成功：
// 模拟多副本（多 store 实例共享同一 Redis）同时握手的竞态
func TestRedisTicketStoreConcurrentConsumeOnce(t *testing.T) {
	mr := miniredis.RunT(t)
	storeA := newTestRedisTicketStore(t, mr)
	storeB := newTestRedisTicketStore(t, mr)

	ticket, err := storeA.Issue("u-1", "alice", "admin")
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}

	const consumers = 32
	var success atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range consumers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start // 全部 goroutine 就位后同时开跑，放大竞态
			// 交替使用两个副本的 store 实例，等价于签发与消费落在不同 Pod
			if _, _, _, ok := storeB.Consume(ticket); ok {
				success.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := success.Load(); got != 1 {
		t.Fatalf("并发消费同一票据应恰好一次成功，实际 %d 次", got)
	}
}

// TestRedisTicketStoreUnavailableFailClosed Redis 不可用时 fail-closed：
// 签发报错、消费拒绝，不发无效票据、不假放行
func TestRedisTicketStoreUnavailableFailClosed(t *testing.T) {
	mr := miniredis.RunT(t)
	store := newTestRedisTicketStore(t, mr)
	mr.Close()

	if _, err := store.Issue("u-1", "alice", "admin"); err == nil {
		t.Fatal("Redis 不可用时签发应返回错误")
	}
	if _, _, _, ok := store.Consume("any-ticket"); ok {
		t.Fatal("Redis 不可用时消费应拒绝（fail-closed）")
	}
}
