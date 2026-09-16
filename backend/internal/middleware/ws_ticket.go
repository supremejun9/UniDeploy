package middleware

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// WSTicketStore WebSocket 一次性连接票据：
// 浏览器 WebSocket 无法携带 Authorization 头，此前把长期 JWT 放 URL 查询参数，
// token 会泄漏到访问日志/代理日志/浏览器历史。改为两步握手：
// 1) 前端先经普通认证接口换取 60 秒一次性 ticket；
// 2) WS 握手带 ticket，消费即作废。
//
// 票据存于进程内存：签发与消费必须落在同一实例，
// 因此控制面当前版本为单实例架构（deploy/k8s/backend-deployment.yaml replicas=1）；
// 扩多副本前须先将票据迁移到共享存储（如 Redis）。
// 票据无效/过期时由 AuthWS（auth.go）返回标准 JSON 错误
// （ErrorEnvelope：code + message），不会挂断或返回空白错误。
type WSTicketStore struct {
	mu      sync.Mutex
	tickets map[string]wsTicketEntry
	ttl     time.Duration
}

type wsTicketEntry struct {
	userID   string
	username string
	role     string
	expiry   time.Time
}

func NewWSTicketStore() *WSTicketStore {
	return &WSTicketStore{
		tickets: make(map[string]wsTicketEntry),
		ttl:     60 * time.Second,
	}
}

// Issue 为已认证用户签发一次性票据
func (s *WSTicketStore) Issue(userID, username, role string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败极罕见；退化为时间熵，仍保证唯一性
		b = []byte(time.Now().Format("20060102150405.000000000") + userID)
	}
	ticket := hex.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictExpiredLocked()
	s.tickets[ticket] = wsTicketEntry{
		userID:   userID,
		username: username,
		role:     role,
		expiry:   time.Now().Add(s.ttl),
	}
	return ticket
}

// Consume 消费票据（一次性）：有效则返回用户信息，无效/过期/已用返回 false
func (s *WSTicketStore) Consume(ticket string) (userID, username, role string, ok bool) {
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
	return entry.userID, entry.username, entry.role, true
}

func (s *WSTicketStore) evictExpiredLocked() {
	now := time.Now()
	for k, v := range s.tickets {
		if now.After(v.expiry) {
			delete(s.tickets, k)
		}
	}
}
