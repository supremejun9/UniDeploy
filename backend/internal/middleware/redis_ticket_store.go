package middleware

import (
	"context"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"
)

// redisTicketStore Redis 实现的一次性票据存储（R08 多副本）：
//   - 签发：SET ticket value EX ttl NX——NX 保证随机票据碰撞时签发失败重试而非覆盖；
//   - 消费：GETDEL ticket——原子取出并删除，签发与消费落在任意副本都保证一次性语义。
//
// 单实例 Redis（不做 Cluster/哨兵）；Redis 不可用时 fail-closed：
// 签发报错、消费拒绝（WS 握手失败），HTTP 登录等能力不受影响。
type redisTicketStore struct {
	rdb *redis.Client
	ttl time.Duration
}

// NewRedisTicketStore Redis 票据存储（REDIS_ADDR 非空时启用）
func NewRedisTicketStore(rdb *redis.Client, ttl time.Duration) TicketStore {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	return &redisTicketStore{rdb: rdb, ttl: ttl}
}

// Issue 为已认证用户签发一次性票据；票据由 256 位随机熵构成，
// NX 写入碰撞概率可忽略，碰撞时换票重试（上限 3 次）
func (s *redisTicketStore) Issue(userID, username, role string, tokenVersion int, jti string) (string, error) {
	value, err := json.Marshal(wsTicketPayload{
		UserID: userID, Username: username, Role: role,
		Version: ticketVersionPtr(tokenVersion), JTI: jti,
	})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for range 3 {
		ticket, err := randomTicket()
		if err != nil {
			return "", err
		}
		ok, err := s.rdb.SetNX(ctx, ticketKey(ticket), value, s.ttl).Result()
		if err != nil {
			return "", err
		}
		if ok {
			return ticket, nil
		}
	}
	return "", ErrTicketIssueFailed
}

// Consume 消费票据（一次性）：GETDEL 原子取出并删除，
// 并发/跨副本同时消费同一票据恰好一次成功
func (s *redisTicketStore) Consume(ticket string) (userID, username, role string, tokenVersion int, jti string, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	value, err := s.rdb.GetDel(ctx, ticketKey(ticket)).Result()
	if err != nil {
		// redis.Nil=票据不存在/已消费/已过期；其余为存储故障——一律 fail-closed
		return "", "", "", 0, "", false
	}
	var payload wsTicketPayload
	if err := json.Unmarshal([]byte(value), &payload); err != nil {
		return "", "", "", 0, "", false
	}
	if payload.Version == nil {
		// 旧格式票据（无 v）：60s TTL 下仅为滚动升级窗口内的遗留负载，
		// 不得默认为当前合法版本绕过消费端回查——fail-closed
		return "", "", "", 0, "", false
	}
	return payload.UserID, payload.Username, payload.Role, *payload.Version, payload.JTI, true
}

// ticketKey 票据键前缀：与登录限流键空间隔离
func ticketKey(ticket string) string {
	return "ws-ticket:" + ticket
}
