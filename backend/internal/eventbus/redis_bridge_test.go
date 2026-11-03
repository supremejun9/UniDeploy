package eventbus

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/unideploy/unideploy/internal/model"
)

// TestRedisSSEBridgeCrossReplica 跨副本广播（批次 3.4）：
// 副本 A hub 经 SetPublisher 发布的事件到达副本 B hub 本地订阅者；
// origin 相同的事件不回环（发布者已本地投递）；Redis 断开时 Publish 不 panic 仅告警
func TestRedisSSEBridgeCrossReplica(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	hubA := NewSSEHub()
	hubB := NewSSEHub()
	bridgeA := NewRedisSSEBridge(hubA, rdb, "replica-a")
	bridgeB := NewRedisSSEBridge(hubB, rdb, "replica-b")
	hubA.SetPublisher(bridgeA.Publish)
	hubB.SetPublisher(bridgeB.Publish)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go bridgeA.Start(ctx)
	go bridgeB.Start(ctx)

	_, chA := hubA.Subscribe(nil)
	_, chB := hubB.Subscribe(nil)

	// Payload 含嵌套 map + CreatedAt：验证 JSON 序列化/反序列化往返保真
	now := time.Now().Truncate(time.Millisecond)
	evt := Event{
		ID:            "evt-1",
		Topic:         model.TopicDeploymentSucceeded,
		AggregateType: model.AggregateDeployment,
		AggregateID:   "dep-1",
		Payload: model.JSONValue{
			"application_id": "app-1",
			"status":         "success",
			"nested":         map[string]any{"k": "v"},
		},
		CreatedAt: now,
	}

	// 重试发布直到副本 B 收到——启动窗口内对端订阅未确认时首条广播可能丢失；
	// 每轮先排空 chA 本地投递（OnEvent 本地 fanout，不等 Redis 往返）
	gotB := Event{}
	overall := time.After(5 * time.Second)
	for received := false; !received; {
		hubA.OnEvent(context.Background(), evt)
		select {
		case got := <-chA:
			if got.ID != evt.ID || got.Topic != evt.Topic {
				t.Fatalf("副本 A 本地事件字段失真: %+v", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("副本 A 本地订阅者未收到事件")
		}
		select {
		case got := <-chB:
			gotB = got
			received = true
		case <-time.After(300 * time.Millisecond):
			// 对端订阅可能尚未建立，重试发布
		case <-overall:
			t.Fatal("副本 B 未收到跨副本广播事件")
		}
	}

	// 副本 B 收到广播，Event 字段（含 Payload 嵌套值与 CreatedAt）保真
	if gotB.ID != evt.ID || gotB.Topic != evt.Topic || gotB.AggregateType != evt.AggregateType || gotB.AggregateID != evt.AggregateID {
		t.Fatalf("副本 B 跨副本事件字段失真: %+v", gotB)
	}
	if !gotB.CreatedAt.Equal(now) {
		t.Fatalf("CreatedAt 往返失真: want %v got %v", now, gotB.CreatedAt)
	}
	if gotB.Payload["application_id"] != "app-1" || gotB.Payload["status"] != "success" {
		t.Fatalf("Payload 往返失真: %+v", gotB.Payload)
	}
	nested, _ := gotB.Payload["nested"].(map[string]any)
	if nested == nil || nested["k"] != "v" {
		t.Fatalf("Payload 嵌套值往返失真: %+v", gotB.Payload["nested"])
	}

	// origin 去重防回环：副本 A 已本地投递，等待窗口内不出现 Redis 回环的第二条
	select {
	case extra := <-chA:
		t.Fatalf("副本 A 不应收到自己 origin 的回环事件: %+v", extra)
	case <-time.After(300 * time.Millisecond):
	}

	// Redis 断开：Publish 失败仅告警，不 panic（兜底轮询补偿的退化语义）
	mr.Close()
	hubA.OnEvent(context.Background(), Event{
		ID:      "evt-2",
		Topic:   model.TopicDeploymentSucceeded,
		Payload: model.JSONValue{"application_id": "app-1"},
	})
}
