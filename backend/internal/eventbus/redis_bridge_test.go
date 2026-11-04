package eventbus

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	"github.com/unideploy/unideploy/internal/metrics"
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
	bridgeA.Close()
	bridgeB.Close()
	<-bridgeA.publisherDone()
	<-bridgeB.publisherDone()
}

// TestRedisSSEBridgePublishAsyncNonBlocking Publish 异步化：并发高频调用快速
// 返回不互相阻塞（分发器 worker / DAG 日志热路径不被 Redis 往返反压），
// publisher 串行消费后订阅端最终收到（race 模式下验证并发安全）
func TestRedisSSEBridgePublishAsyncNonBlocking(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	hubA := NewSSEHub()
	bridgeA := NewRedisSSEBridge(hubA, rdb, "replica-a")
	hubA.SetPublisher(bridgeA.Publish)
	defer func() {
		bridgeA.Close()
		<-bridgeA.publisherDone()
	}()

	hubB := NewSSEHub()
	bridgeB := NewRedisSSEBridge(hubB, rdb, "replica-b")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go bridgeB.Start(ctx)
	_, chB := hubB.Subscribe(nil)

	const total = 1000
	start := time.Now()
	var wg sync.WaitGroup
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < total/10; i++ {
				bridgeA.Publish(Event{ID: "evt", Topic: model.TopicDeploymentSucceeded})
			}
		}(g)
	}
	wg.Wait()
	// 宽松计时：只防回归到同步阻塞实现（含超时重试路径），不测精确吞吐
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("并发 Publish 应快速返回不阻塞，实际耗时 %v", elapsed)
	}

	// 订阅端最终收到至少一条（ publisher 串行消费队列广播），确认链路 alive
	select {
	case got := <-chB:
		if got.Topic != model.TopicDeploymentSucceeded {
			t.Fatalf("跨副本事件失真: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("publisher 未消费队列广播到订阅端")
	}
}

// TestRedisSSEBridgeQueueFullDrop 队满丢弃：publisher 停止消费后灌满队列，
// 后续 Publish 立即返回且丢弃计数递增（不阻塞调用方，60s 兜底轮询补偿）
func TestRedisSSEBridgeQueueFullDrop(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	bridge := NewRedisSSEBridge(NewSSEHub(), rdb, "replica-a")
	bridge.Close()
	<-bridge.publisherDone() // 消费者退出：队列只进不出

	evt := Event{ID: "evt", Topic: model.TopicDeploymentSucceeded}
	before := testutil.ToFloat64(metrics.SSEEventsDroppedTotal)
	// 先排空队列容量（256），第 257 条起应丢弃
	for i := 0; i < redisPublishQueueSize; i++ {
		bridge.Publish(evt)
	}
	for i := 0; i < 10; i++ {
		done := make(chan struct{})
		go func() {
			defer close(done)
			bridge.Publish(evt)
		}()
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			t.Fatal("队满 Publish 不应阻塞")
		}
	}
	dropped := testutil.ToFloat64(metrics.SSEEventsDroppedTotal) - before
	if dropped != 10 {
		t.Fatalf("队满丢弃计数应 +10，实际 %+v", dropped)
	}
}

// TestRedisSSEBridgeCloseFlush Close 语义：等待退出（flush 残余队列）后关闭，
// Close 前入队的事件在 flush 阶段广播到订阅端，不因关闭而静默丢失
func TestRedisSSEBridgeCloseFlush(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	hubA := NewSSEHub()
	bridgeA := NewRedisSSEBridge(hubA, rdb, "replica-a")
	hubA.SetPublisher(bridgeA.Publish)

	hubB := NewSSEHub()
	bridgeB := NewRedisSSEBridge(hubB, rdb, "replica-b")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go bridgeB.Start(ctx)
	_, chB := hubB.Subscribe(nil)

	evt := Event{ID: "evt-flush", Topic: model.TopicDeploymentSucceeded}
	// 先用探针事件确认副本 B 订阅已建立（Redis Pub/Sub 确认前广播无法补送）：
	// publisher 存活期间重试发布探针，收到即订阅确认
	probe := Event{ID: "probe", Topic: model.TopicDeploymentSucceeded}
	overall := time.After(5 * time.Second)
	for confirmed := false; !confirmed; {
		hubA.OnEvent(context.Background(), probe) // 本地 fanout + 异步入队广播
		select {
		case <-chB:
			confirmed = true
		case <-time.After(200 * time.Millisecond):
			// 订阅未建立，重发探针
		case <-overall:
			t.Fatal("探针事件未到达副本 B，订阅未建立")
		}
	}

	// 订阅确认后入队目标事件并立即 Close：flush 阶段必须广播出去
	bridgeA.Publish(evt)
	bridgeA.Close()
	var got Event
	select {
	case got = <-chB:
	case <-time.After(2 * time.Second):
		t.Fatal("Close flush 未把入队事件广播到订阅端")
	}
	if got.ID != evt.ID {
		t.Fatalf("flush 事件失真: %+v", got)
	}
	<-bridgeA.publisherDone()

	// Close 幂等：重复调用不 panic
	bridgeA.Close()
	// Close 后 Publish 仍安全（队列无人消费，事件滞留不泄漏 goroutine）
	bridgeA.Publish(Event{ID: "after-close", Topic: model.TopicDeploymentSucceeded})
}
