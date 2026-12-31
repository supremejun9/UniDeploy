package eventbus

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

// TestReplayToConnFillsThenRejects 重放与实时共用 32 容量连接通道：未满入队
// 返回 true；灌满后返回 false 不入队——调用方（handler）据此停止本连接重放，
// 客户端 lastEventId 停在最后送达事件，下次重连续传（尽力而为语义）
func TestReplayToConnFillsThenRejects(t *testing.T) {
	hub := NewSSEHub()
	conn, ch := hub.Subscribe(nil)

	evt := func(id string) Event {
		return Event{ID: id, Topic: model.TopicDeploymentSucceeded, Payload: model.JSONValue{"application_id": "app-1"}}
	}

	// 未满：入队成功
	if !hub.ReplayToConn(conn, evt("r-1")) {
		t.Fatal("通道未满时重放应入队成功")
	}
	if got := <-ch; got.ID != "r-1" {
		t.Fatalf("重放事件未送达: %+v", got)
	}

	// 灌满通道容量 32 后：重放返回 false，不再入队
	for i := 0; len(conn.ch) < cap(conn.ch); i++ {
		if !hub.ReplayToConn(conn, evt("fill")) {
			t.Fatalf("灌满前不应拒绝（第 %d 条）", i)
		}
	}
	if hub.ReplayToConn(conn, evt("overflow")) {
		t.Fatal("通道满时重放应返回 false")
	}
	if len(conn.ch) != cap(conn.ch) {
		t.Fatalf("通道长度应维持容量，实际 %d", len(conn.ch))
	}

	// 不可见事件跳过仍返回 true（已处理语义），不占用通道
	hidden, _ := hub.Subscribe(map[string]struct{}{"other-app": {}})
	if !hub.ReplayToConn(hidden, evt("invisible")) {
		t.Fatal("不可见跳过应视为已处理返回 true")
	}
}

func TestSSEHubForwardsReleaseTrainEvents(t *testing.T) {
	hub := NewSSEHub()
	adminConn, adminCh := hub.Subscribe(nil)
	defer hub.Unsubscribe(adminConn)
	memberConn, memberCh := hub.Subscribe(map[string]struct{}{"app-1": {}})
	defer hub.Unsubscribe(memberConn)

	evt := Event{
		ID:            "evt-rt-1",
		Topic:         model.TopicReleaseTrainUpdated,
		AggregateType: model.AggregateReleaseTrain,
		AggregateID:   "train-1",
		Payload:       model.JSONValue{"train_id": "train-1", "status": "running"},
	}
	if err := hub.OnEvent(context.Background(), evt); err != nil {
		t.Fatalf("OnEvent failed: %v", err)
	}
	select {
	case got := <-adminCh:
		if got.Topic != model.TopicReleaseTrainUpdated || got.AggregateID != "train-1" {
			t.Fatalf("unexpected admin event: %+v", got)
		}
	default:
		t.Fatal("admin SSE connection did not receive release_train.updated")
	}
	select {
	case got := <-memberCh:
		if got.Topic != model.TopicReleaseTrainUpdated || got.AggregateID != "train-1" {
			t.Fatalf("unexpected member event: %+v", got)
		}
	default:
		t.Fatal("member SSE connection did not receive platform-global release_train.updated")
	}
}
