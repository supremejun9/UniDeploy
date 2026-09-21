// Package eventbus 平台事件总线（R27）：
// 业务写路径在自身事务内 Publish 事件到 platform_events，分发循环
// （SKIP LOCKED，多副本安全）领取后投递给订阅者（通知转写 / 出站 Webhook / SSE）。
// 分发失败按退避重试；事件 payload 不含任何密钥字段。
package eventbus

import (
	"context"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// Event 分发给订阅者的事件视图
type Event struct {
	ID            string
	Topic         string
	AggregateType string
	AggregateID   string
	Payload       model.JSONValue
	CreatedAt     time.Time
}

// Subscriber 事件订阅者：返回 error 触发整条事件退避重试；
// 进程内 fanout 类订阅者（SSE）永不返回 error（无重试语义）
type Subscriber interface {
	Name() string
	OnEvent(ctx context.Context, evt Event) error
}
