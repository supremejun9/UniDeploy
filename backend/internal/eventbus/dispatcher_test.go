package eventbus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// fakeEventStore eventStore 测试替身：预置领取结果，记录确认调用
type fakeEventStore struct {
	mu      sync.Mutex
	claimed []model.PlatformEvent
	sent    []string
	failed  map[string]string
}

func newFakeEventStore(rows ...model.PlatformEvent) *fakeEventStore {
	return &fakeEventStore{claimed: rows, failed: map[string]string{}}
}

func (f *fakeEventStore) Backlog(context.Context) (int64, float64, error) { return 0, 0, nil }

func (f *fakeEventStore) ClaimPending(context.Context, int) ([]model.PlatformEvent, error) {
	return f.claimed, nil
}

func (f *fakeEventStore) MarkSent(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, id)
	return nil
}

func (f *fakeEventStore) MarkFailed(_ context.Context, id string, _ int, msg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed[id] = msg
	return nil
}

func (f *fakeEventStore) sentIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func (f *fakeEventStore) failureOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed[id]
}

// fakeSubscriber 可编程订阅者
type fakeSubscriber struct {
	name string
	fn   func(ctx context.Context, evt Event) error
}

func (f *fakeSubscriber) Name() string { return f.name }

func (f *fakeSubscriber) OnEvent(ctx context.Context, evt Event) error { return f.fn(ctx, evt) }

func testRows(n int) []model.PlatformEvent {
	rows := make([]model.PlatformEvent, n)
	for i := range rows {
		rows[i] = model.PlatformEvent{ID: string(rune('A' + i)), Topic: "t"}
	}
	return rows
}

// 快订阅不被慢订阅拖住：慢订阅逐条 sleep，快订阅收齐整批的时刻不受影响
func TestDispatchParallelFastSubscriberNotBlocked(t *testing.T) {
	rows := testRows(4)
	store := newFakeEventStore(rows...)
	slow := &fakeSubscriber{name: "slow", fn: func(ctx context.Context, evt Event) error {
		time.Sleep(150 * time.Millisecond)
		return nil
	}}
	fastDone := make(chan time.Time, 1)
	fast := &fakeSubscriber{name: "fast", fn: func(ctx context.Context, evt Event) error {
		if evt.ID == rows[len(rows)-1].ID {
			fastDone <- time.Now()
		}
		return nil
	}}
	d := NewDispatcher(store, slow, fast)
	start := time.Now()
	d.ProcessOnce(context.Background()) // 慢订阅整批 ~600ms，返回即全部完成
	select {
	case fastAt := <-fastDone:
		// 快订阅应远早于慢订阅收齐整批（毫秒级完成，阈值 100ms 留调度余量）
		if elapsed := fastAt.Sub(start); elapsed > 100*time.Millisecond {
			t.Fatalf("快订阅被慢订阅拖住：收齐整批耗时 %v（应 <100ms）", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("快订阅未收到全部事件")
	}
}

// 同一订阅者的事件严格保序（单订阅者内部串行）
func TestDispatchPreservesOrderPerSubscriber(t *testing.T) {
	rows := testRows(5)
	store := newFakeEventStore(rows...)
	var mu sync.Mutex
	var got []string
	sub := &fakeSubscriber{name: "s", fn: func(ctx context.Context, evt Event) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, evt.ID)
		return nil
	}}
	d := NewDispatcher(store, sub)
	d.ProcessOnce(context.Background())
	want := make([]string, len(rows))
	for i := range rows {
		want[i] = rows[i].ID
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != len(want) {
		t.Fatalf("事件数量不符：got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("订阅者事件乱序：got=%v want=%v", got, want)
		}
	}
}

// 单订阅者 panic 不炸分发循环：事件按失败退避，其他订阅者不受影响
func TestDispatchPanicIsolation(t *testing.T) {
	rows := testRows(2)
	store := newFakeEventStore(rows...)
	panicky := &fakeSubscriber{name: "panic-sub", fn: func(ctx context.Context, evt Event) error {
		if evt.ID == rows[0].ID {
			panic("boom")
		}
		return nil
	}}
	var healthy int
	healthySub := &fakeSubscriber{name: "healthy", fn: func(ctx context.Context, evt Event) error {
		healthy++
		return nil
	}}
	d := NewDispatcher(store, panicky, healthySub)
	d.ProcessOnce(context.Background()) // 不应 panic 逃逸
	if healthy != len(rows) {
		t.Fatalf("健康订阅者应正常收齐事件，实际 %d/%d", healthy, len(rows))
	}
	if msg := store.failureOf(rows[0].ID); msg == "" {
		t.Fatal("panic 事件应按失败退避重试（MarkFailed）")
	}
	for _, id := range store.sentIDs() {
		if id == rows[0].ID {
			t.Fatal("panic 事件不应被标记 sent")
		}
	}
}

// 订阅者返回 error → 整条退避重试（原语义回归）；其余事件正常 sent
func TestDispatchFailureMarksRetry(t *testing.T) {
	rows := testRows(3)
	store := newFakeEventStore(rows...)
	boom := &fakeSubscriber{name: "boom", fn: func(ctx context.Context, evt Event) error {
		if evt.ID == rows[1].ID {
			return errors.New("downstream unavailable")
		}
		return nil
	}}
	d := NewDispatcher(store, boom)
	d.ProcessOnce(context.Background())
	sent := store.sentIDs()
	if len(sent) != 2 {
		t.Fatalf("应标记 2 条 sent，实际 %v", sent)
	}
	if msg := store.failureOf(rows[1].ID); msg == "" {
		t.Fatal("失败事件应 MarkFailed 退避重试")
	}
}

// GracefulStop 等待在途投递完成：慢订阅的当前事件处理完毕后才返回
func TestGracefulStopWaitsInFlight(t *testing.T) {
	rows := testRows(1)
	store := newFakeEventStore(rows...)
	started := make(chan struct{})
	finished := make(chan time.Time, 1)
	slow := &fakeSubscriber{name: "slow", fn: func(ctx context.Context, evt Event) error {
		close(started)
		time.Sleep(300 * time.Millisecond)
		finished <- time.Now()
		return nil
	}}
	d := NewDispatcher(store, slow)
	d.interval = 20 * time.Millisecond // 同包测试：缩短轮询间隔，立即进入首轮分发
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.Start(ctx)
	<-started // 慢投递进入在途
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer stopCancel()
	d.GracefulStop(stopCtx)
	select {
	case finishAt := <-finished:
		if finishAt.IsZero() {
			t.Fatal("在途投递完成时刻未记录")
		}
	default:
		t.Fatal("GracefulStop 返回时在途投递未完成")
	}
}

// ctx 取消：未收齐订阅者结果的事件不确认，保持 sending 由停滞回收重投
func TestDispatchContextCancelKeepsSending(t *testing.T) {
	rows := testRows(1)
	store := newFakeEventStore(rows...)
	release := make(chan struct{})
	slow := &fakeSubscriber{name: "slow", fn: func(ctx context.Context, evt Event) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	fast := &fakeSubscriber{name: "fast", fn: func(context.Context, Event) error { return nil }}
	d := NewDispatcher(store, slow, fast)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	d.ProcessOnce(ctx)
	close(release)
	if len(store.sentIDs()) != 0 {
		t.Fatal("ctx 取消后不应确认事件")
	}
	if msg := store.failureOf(rows[0].ID); msg != "" {
		t.Fatal("ctx 取消后不应标记失败")
	}
}
