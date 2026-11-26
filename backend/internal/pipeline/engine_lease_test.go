package pipeline

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// T5 DAG 单执行者：本地重入拒绝、跨副本取消（持久化 cancel_requested + 心跳观察）、
// 失租/DB 故障自杀、双引擎认领冲突（调度权唯一）
//
// 心跳节拍统一压到 20ms（仅测试），生产默认 10s/TTL 30s 不在此验证范围

const leaseTestHeartbeat = 20 * time.Millisecond

// newLeaseFixture 自定义 LeaseConfig 的引擎组装（其余与 newFixture 一致）
func newLeaseFixture(t *testing.T, defs []*model.PipelineNode, cfg LeaseConfig, execByNode map[string]func(ctx context.Context, tc *TaskContext) error) *fixture {
	t.Helper()
	f := &fixture{store: newMemStore(defs), sink: &memSink{}, tr: &trace{}}
	f.engine = NewEngine(f.store, f.sink, cfg)
	f.engine.RegisterExecutor(&mockExecutor{typ: "shell", tr: f.tr, run: func(ctx context.Context, tc *TaskContext) error {
		if fn, ok := execByNode[tc.Node.NodeName]; ok {
			return fn(ctx, tc)
		}
		return nil
	}})
	for id := range f.store.runs {
		f.runID = id
	}
	return f
}

// runInBackground 异步跑 Run，结果经 channel 回收
func runInBackground(f *fixture) chan error {
	done := make(chan error, 1)
	go func() { done <- f.engine.Run(context.Background(), f.runID) }()
	return done
}

// 验收用例 2：同引擎二次 Run（本地重入）→ ErrRunAlreadyRunning，
// 首次运行不受影响（取消句柄不被覆盖、注销）
func TestEngineRun_DuplicateLocalRejected(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newLeaseFixture(t, defs, LeaseConfig{
		HeartbeatInterval: leaseTestHeartbeat,
	}, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": sleepRun(2 * time.Second), // 长跑保持首次 Run 在途
	})

	done := runInBackground(f)
	f.store.waitForStatus(t, f.nodeRunID("a"), model.NodeStatusRunning)

	if err := f.engine.Run(context.Background(), f.runID); !errors.Is(err, ErrRunAlreadyRunning) {
		t.Errorf("二次 Run error = %v, want ErrRunAlreadyRunning", err)
	}

	if err := f.engine.Cancel(context.Background(), f.runID); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("首次 Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("首次 Run 未收尾")
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusAborted {
		t.Errorf("run status = %q, want aborted（首次运行被取消正常收敛）", got)
	}
	if st := f.store.statusMap(f.runID)["a"]; st != model.NodeStatusAborted {
		t.Errorf("a = %q, want aborted", st)
	}
}

// 验收用例 5：跨副本取消——其他副本落持久化 cancel_requested，本副本 owner
// 心跳观察到即取消运行、以 aborted 收敛，FinishRun 消费清位
func TestDAGCancel_CrossReplica(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newLeaseFixture(t, defs, LeaseConfig{
		HeartbeatInterval: leaseTestHeartbeat,
	}, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": sleepRun(10 * time.Second), // 长跑等心跳观察
	})

	var cancelRequested atomic.Bool
	f.store.mu.Lock()
	f.store.renewHook = func() (bool, bool, error) {
		return true, cancelRequested.Load(), nil
	}
	f.store.mu.Unlock()

	done := runInBackground(f)
	f.store.waitForStatus(t, f.nodeRunID("a"), model.NodeStatusRunning)
	// 模拟另一副本的 CancelDAGRun：仅落持久化标志，不触碰本进程取消注册表
	cancelRequested.Store(true)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("心跳未在取消请求后收敛运行")
	}

	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusAborted {
		t.Errorf("run status = %q, want aborted（跨副本取消生效）", got)
	}
	if st := f.store.statusMap(f.runID)["a"]; st != model.NodeStatusAborted {
		t.Errorf("a = %q, want aborted（在跑节点随取消收敛）", st)
	}
	f.store.mu.Lock()
	cleared := !f.store.runs[f.runID].CancelRequested
	f.store.mu.Unlock()
	if !cleared {
		t.Error("FinishRun 应消费取消请求（CancelRequested 清 false）")
	}
}

// 失租自杀：续租返回 renewed=false（他人已接管）→ 心跳立即取消 runCtx，
// 运行以 aborted 收敛，不再调度新节点
func TestEngineLeaseLossSuicide(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
	}
	f := newLeaseFixture(t, defs, LeaseConfig{
		HeartbeatInterval: leaseTestHeartbeat,
	}, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": sleepRun(10 * time.Second), // 长跑，等失租信号
	})

	f.store.mu.Lock()
	f.store.renewHook = func() (bool, bool, error) { return false, false, nil }
	f.store.mu.Unlock()

	done := runInBackground(f)
	f.store.waitForStatus(t, f.nodeRunID("a"), model.NodeStatusRunning)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("失租后未自杀收敛")
	}

	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusAborted {
		t.Errorf("run status = %q, want aborted（失租后停止调度）", got)
	}
	if _, _, ok := f.tr.span("b"); ok {
		t.Error("失租后 b 不应被调度（接管方裁决执行权）")
	}
}

// DB 错误自杀：续租持续报错，连续失败达 MaxMissedHeartbeats 视同失租自杀
// （DB 不可用期间绝不绕过所有权继续调度）
func TestEngineLeaseDBErrorSuicide(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
	}
	f := newLeaseFixture(t, defs, LeaseConfig{
		HeartbeatInterval:   leaseTestHeartbeat,
		MaxMissedHeartbeats: 2,
	}, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(ctx context.Context, tc *TaskContext) error {
			// 首个心跳周期内 a 已在跑；b 在 a 成功后才可能被调度，
			// 而两次心跳失败（≈40ms）远早于 a 的 10s 睡眠结束
			return sleepRun(10*time.Second)(ctx, tc)
		},
	})

	f.store.mu.Lock()
	f.store.renewHook = func() (bool, bool, error) { return true, false, errors.New("db down") }
	f.store.mu.Unlock()

	done := runInBackground(f)
	f.store.waitForStatus(t, f.nodeRunID("a"), model.NodeStatusRunning)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DB 错误达阈值后未自杀收敛")
	}

	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusAborted {
		t.Errorf("run status = %q, want aborted（续租持续失败视同失租）", got)
	}
	if _, _, ok := f.tr.span("b"); ok {
		t.Error("b 不应被调度")
	}
}

// 双引擎认领冲突：A 在跑持有租约时 B.Run → ErrLeaseHeld，
// B 不调度任何节点、不产生副作用（单执行者总闸）
func TestEngineRun_ClaimConflictSecondEngineRejected(t *testing.T) {
	var mu sync.Mutex
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newLeaseFixture(t, defs, LeaseConfig{
		HeartbeatInterval: leaseTestHeartbeat,
	}, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": sleepRun(2 * time.Second), // 长跑保持 A 租约在握
	})

	done := runInBackground(f)
	f.store.waitForStatus(t, f.nodeRunID("a"), model.NodeStatusRunning)

	// B：独立引擎实例（不同 owner = 模拟另一副本），共享同一 store
	engineB := NewEngine(f.store, f.sink, LeaseConfig{HeartbeatInterval: leaseTestHeartbeat})
	var bExec atomic.Int32
	engineB.RegisterExecutor(&mockExecutor{typ: "shell", tr: f.tr, run: func(_ context.Context, _ *TaskContext) error {
		bExec.Add(1)
		return nil
	}})
	if err := engineB.Run(context.Background(), f.runID); !errors.Is(err, ErrLeaseHeld) {
		t.Errorf("B Run error = %v, want ErrLeaseHeld", err)
	}
	if bExec.Load() != 0 {
		t.Error("B 认领失败时不得调度任何节点")
	}

	if err := f.engine.Cancel(context.Background(), f.runID); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("A Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("A Run 未收尾")
	}
	mu.Lock()
	defer mu.Unlock()
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusAborted {
		t.Errorf("run status = %q, want aborted", got)
	}
}
