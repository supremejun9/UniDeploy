package middleware

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// TicketStore WebSocket 一次性连接票据存储：
// 浏览器 WebSocket 无法携带 Authorization 头，此前把长期 JWT 放 URL 查询参数，
// token 会泄漏到访问日志/代理日志/浏览器历史。改为两步握手：
// 1) 前端先经普通认证接口换取 60 秒一次性 ticket；
// 2) WS 握手带 ticket，消费即作废。
//
// 多副本（R08）下签发与消费可能落在不同实例，存储须跨副本共享：
//   - memoryTicketStore：进程内存实现，单副本/测试用（REDIS_ADDR 为空时的现状行为）；
//   - redisTicketStore：Redis 实现（SET NX + GETDEL 保证跨副本一次性语义）。
//
// Redis 故障时 fail-closed：签发报错、消费拒绝（WS 暂不可用，HTTP 不受影响），
// 不降级到各副本独立内存——降级会造成「A 签发、B 无法消费」的半可用假象。
// 票据无效/过期时由 AuthWS（auth.go）返回标准 JSON 错误
// （ErrorEnvelope：code + message），不会挂断或返回空白错误。
type TicketStore interface {
	// Issue 为已认证用户签发一次性票据；存储不可用时返回错误
	Issue(userID, username, role string) (string, error)
	// Consume 消费票据（一次性）：有效则返回用户信息，无效/过期/已用/存储不可用返回 false
	Consume(ticket string) (userID, username, role string, ok bool)
}

// ErrTicketIssueFailed 票据签发失败（Redis 碰撞重试耗尽等极端情况）
var ErrTicketIssueFailed = fmt.Errorf("票据签发失败，请重试")

// wsTicketPayload 票据负载（Redis 实现的 value 编码；内存实现直接存结构体）
type wsTicketPayload struct {
	UserID   string `json:"u"`
	Username string `json:"n"`
	Role     string `json:"r"`
}

// randomTicket 生成 256 位随机票据；crypto/rand 失败（极罕见）返回错误，
// 不退化为时间熵——票据是唯一凭证，可预测等于绕过认证
func randomTicket() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成票据随机熵失败: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// memoryTicketStore 进程内存实现：签发与消费必须落在同一实例（单副本语义）
type memoryTicketStore struct {
	mu      sync.Mutex
	tickets map[string]memoryTicketEntry
	ttl     time.Duration
}

type memoryTicketEntry struct {
	payload wsTicketPayload
	expiry  time.Time
}

// NewMemoryTicketStore 内存票据存储（REDIS_ADDR 为空时的默认实现，行为与 R08 前一致）
func NewMemoryTicketStore() TicketStore {
	return newMemoryTicketStoreWithTTL(60 * time.Second)
}

// newMemoryTicketStoreWithTTL 测试用：可注入较短 TTL
func newMemoryTicketStoreWithTTL(ttl time.Duration) *memoryTicketStore {
	return &memoryTicketStore{
		tickets: make(map[string]memoryTicketEntry),
		ttl:     ttl,
	}
}

// Issue 为已认证用户签发一次性票据
func (s *memoryTicketStore) Issue(userID, username, role string) (string, error) {
	ticket, err := randomTicket()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictExpiredLocked()
	s.tickets[ticket] = memoryTicketEntry{
		payload: wsTicketPayload{UserID: userID, Username: username, Role: role},
		expiry:  time.Now().Add(s.ttl),
	}
	return ticket, nil
}

// Consume 消费票据（一次性）：有效则返回用户信息，无效/过期/已用返回 false
func (s *memoryTicketStore) Consume(ticket string) (userID, username, role string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, exists := s.tickets[ticket]
	if !exists {
		return "", "", "", false
	}
	delete(s.tickets, ticket)
	if time.Now().After(entry.expiry) {
		return "", "", "", false
	}
	return entry.payload.UserID, entry.payload.Username, entry.payload.Role, true
}

func (s *memoryTicketStore) evictExpiredLocked() {
	now := time.Now()
	for k, v := range s.tickets {
		if now.After(v.expiry) {
			delete(s.tickets, k)
		}
	}
}
