package eventbus

import (
	"context"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// RedisSSEChannel 跨副本 SSE 事件广播频道
const RedisSSEChannel = "unideploy:sse:events"

// redisSSEMessage 广播消息体：Origin 标识发布副本，接收端跳过同 origin 消息防回环
// （发布者 OnEvent 已完成本地 fanout，再投递即重复）
type redisSSEMessage struct {
	Origin string `json:"origin"`
	Event  Event  `json:"event"`
}

// RedisSSEBridge 跨副本 SSE 广播桥（批次 3.4）：leader 分发器把事件投给本副本
// hub 后，经 Redis Pub/Sub 广播至全部副本；非 leader 副本 hub 收到后仅本地
// fanout，连非 leader 副本的 SSE 客户端实时可收。Redis 不可用时 Publish 失败
// 仅告警不 panic，退化为 leader-only 推送 + 前端 60s 兜底轮询（现行为）
type RedisSSEBridge struct {
	hub    *SSEHub
	rdb    *redis.Client
	origin string
}

func NewRedisSSEBridge(hub *SSEHub, rdb *redis.Client, origin string) *RedisSSEBridge {
	return &RedisSSEBridge{hub: hub, rdb: rdb, origin: origin}
}

// Publish 广播事件到 Redis（2s 超时独立 ctx，失败 Warn 不 panic——尽力而为，
// 60s 兜底轮询补偿），由 SSEHub.SetPublisher 装配为跨副本发布钩子
func (b *RedisSSEBridge) Publish(evt Event) {
	msg, err := json.Marshal(redisSSEMessage{Origin: b.origin, Event: evt})
	if err != nil {
		logger.L.Warn("SSE 跨副本事件序列化失败", zap.String("event", evt.ID), zap.Error(err))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := b.rdb.Publish(ctx, RedisSSEChannel, msg).Err(); err != nil {
		logger.L.Warn("SSE 跨副本广播失败（退化为 leader-only 推送）",
			zap.String("event", evt.ID), zap.Error(err))
	}
}

// Start 阻塞订阅循环（调用方以 safego.Go 启动，ctx 取消即退出）：
// 连接断开 5s 重连，重连窗口内丢失的广播由前端 60s 兜底轮询补偿
// （SSE 客户端连接未断，不会触发 Last-Event-ID 重放）
func (b *RedisSSEBridge) Start(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		if b.subscribeOnce(ctx) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// subscribeOnce 单轮订阅：返回 true 表示 ctx 取消（不再重连），false 表示连接
// 异常需重试。同 origin 消息跳过；远端事件仅本地 fanout，不再转发回 Redis
func (b *RedisSSEBridge) subscribeOnce(ctx context.Context) bool {
	sub := b.rdb.Subscribe(ctx, RedisSSEChannel)
	defer func() { _ = sub.Close() }()
	// sub.Receive 确认订阅后再进入消息循环：确认前的广播无法补送（Redis
	// Pub/Sub 无离线队列，丢失由上述 60s 轮询兜底），确认后消息保证进入本地 fanout
	if _, err := sub.Receive(ctx); err != nil {
		logger.L.Warn("SSE 跨副本订阅失败，5s 后重试", zap.Error(err))
		return false
	}
	msgs := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return true
		case msg, ok := <-msgs:
			if !ok {
				logger.L.Warn("SSE 跨副本订阅连接断开，5s 后重连")
				return false
			}
			var m redisSSEMessage
			if err := json.Unmarshal([]byte(msg.Payload), &m); err != nil {
				logger.L.Warn("SSE 跨副本消息解析失败", zap.Error(err))
				continue
			}
			if m.Origin == b.origin {
				continue
			}
			b.hub.LocalFanout(m.Event)
		}
	}
}
