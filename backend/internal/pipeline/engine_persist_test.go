package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// P0-A 4.7：节点状态落库失败不得静默——DB 是恢复的真相源，
// 状态跟踪断裂时必须显式失败暴露，而非内存/DB 分叉后重启重跑副作用节点

// failPersistStore 包装 memStore，按条件注入状态写库失败（模拟 DB 抖动）
type failPersistStore struct {
	*memStore
	failRunningWrite bool // running 状态写失败
	failTerminal     bool // 终态写失败（running 写放行）
	failOutputs      bool // 产出写失败
}

func (m *failPersistStore) UpdateNodeStatus(ctx context.Context, id uuid.UUID, status string, startedAt, finishedAt *time.Time, ref string, lease RunLease) error {
	if m.failRunningWrite && status == model.NodeStatusRunning && ref == "" {
		return errors.New("db jitter")
	}
	if m.failTerminal && status != model.NodeStatusRunning {
		return errors.New("db jitter")
	}
	return m.memStore.UpdateNodeStatus(ctx, id, status, startedAt, finishedAt, ref, lease)
}

func (m *failPersistStore) SaveNodeOutputs(ctx context.Context, id uuid.UUID, outputs model.JSONMap, lease RunLease) error {
	if m.failOutputs {
		return errors.New("db jitter")
	}
	return m.memStore.SaveNodeOutputs(ctx, id, outputs, lease)
}

func (m *failPersistStore) SkipNodePassThrough(ctx context.Context, id uuid.UUID, reason string, finishedAt time.Time, lease RunLease) error {
	if m.failTerminal {
		return errors.New("db jitter")
	}
	return m.memStore.SkipNodePassThrough(ctx, id, reason, finishedAt, lease)
}

// withStore 用指定 RunStore 重建引擎（执行器接线与 newFixture 一致）
func withStore(f *fixture, store RunStore, execByNode map[string]func(ctx context.Context, tc *TaskContext) error) {
	f.engine = NewEngine(store, f.sink, LeaseConfig{})
	f.engine.RegisterExecutor(&mockExecutor{typ: "shell", tr: f.tr, run: func(ctx context.Context, tc *TaskContext) error {
		if fn, ok := execByNode[tc.Node.NodeName]; ok {
			return fn(ctx, tc)
		}
		return nil
	}})
}

// 场景 1：执行前 running 写失败 → 拒绝执行节点（防副作用后断跟踪），run 收敛 failed
func TestEngineRunningPersistFailureRejectsExecute(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, _ *TaskContext) error { return nil },
	})
	store := &failPersistStore{memStore: f.store, failRunningWrite: true}
	withStore(f, store, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, _ *TaskContext) error { return nil },
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if _, _, ok := f.tr.span("a"); ok {
		t.Error("a 不应被执行（状态落库失败时拒绝执行副作用节点）")
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Errorf("run status = %q, want failed", got)
	}
	logs := strings.Join(f.store.LogLines(context.Background(), f.nodeRunID("a")), "\n")
	if !strings.Contains(logs, "落库失败") {
		t.Errorf("节点日志未暴露落库失败原因: %q", logs)
	}
}

// 场景 2：终态写失败（节点已执行、有副作用）→ run 收敛 failed 并暴露原因；
// DB 侧节点停留在 running，恢复重跑该节点即「以 DB 态为准」
func TestEngineTerminalPersistFailureFailsRun(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	exec := map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, _ *TaskContext) error { return nil },
	}
	f := newFixture(defs, exec)
	store := &failPersistStore{memStore: f.store, failTerminal: true}
	withStore(f, store, exec)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if _, _, ok := f.tr.span("a"); !ok {
		t.Fatal("a 应已执行（失败发生在终态落库阶段）")
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Errorf("run status = %q, want failed（终态落库失败不得静默）", got)
	}
	st := f.store.statusMap(f.runID)
	if st["a"] != model.NodeStatusRunning {
		t.Errorf("a DB 状态 = %q, want running（终态写入失败不应部分更新）", st["a"])
	}
	logs := strings.Join(f.store.LogLines(context.Background(), f.nodeRunID("a")), "\n")
	if !strings.Contains(logs, "落库失败") {
		t.Errorf("节点日志未暴露终态落库失败: %q", logs)
	}
}

// 场景 3：产出写失败 → 下游变量将静默为空，同样按失败收敛
func TestEngineSaveOutputsFailureFailsRun(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	exec := map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("GIT_COMMIT", "abc123")
			return nil
		},
	}
	f := newFixture(defs, exec)
	store := &failPersistStore{memStore: f.store, failOutputs: true}
	withStore(f, store, exec)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Errorf("run status = %q, want failed（产出落库失败不得静默）", got)
	}
	st := f.store.statusMap(f.runID)
	if st["a"] != model.NodeStatusFailed {
		t.Errorf("a DB 状态 = %q, want failed（先存产出后落终态：产出失败→节点落 failed→重试重跑再生产出）", st["a"])
	}
	logs := strings.Join(f.store.LogLines(context.Background(), f.nodeRunID("a")), "\n")
	if !strings.Contains(logs, "产出") || !strings.Contains(logs, "落库失败") {
		t.Errorf("节点日志未暴露产出落库失败: %q", logs)
	}
}

// E5-3 发现 38 回归：终态落库被 fencing 拒绝（失租）时，节点不得对外发布
// failed/skipped 事件——DB 状态归接管方裁决，外部订阅者收不到与 DB 矛盾的假失败
func TestEngineLeaseLostSuppressesTerminalEvents(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell"),
	}
	// a→b 依赖，a 失败时 b 被 skip
	defs[1].DependsOn = []string{"a"}
	exec := map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, _ *TaskContext) error {
			return errors.New("真实业务失败")
		},
	}
	f := newFixture(defs, exec)
	// 失租形态：终态/跳过写一律被 fencing 拒绝，running 写放行
	store := &leaseLostStore{memStore: f.store}
	withStore(f, store, exec)

	if err := f.engine.Run(context.Background(), f.runID); err == nil {
		t.Fatal("失租后 FinishRun 应被 fencing 拒绝并上抛")
	}
	for _, e := range f.store.nodeEvents() {
		if e.status == model.NodeStatusFailed || e.status == model.NodeStatusSkipped {
			t.Fatalf("失租期间不得发布终态事件: node=%s status=%s", e.nodeRunID, e.status)
		}
	}
}

// leaseLostStore 失租形态：非 running 状态写与 FinishRun 一律 ErrLeaseLost
type leaseLostStore struct {
	*memStore
}

func (m *leaseLostStore) UpdateNodeStatus(ctx context.Context, id uuid.UUID, status string, startedAt, finishedAt *time.Time, ref string, lease RunLease) error {
	if status != model.NodeStatusRunning {
		return ErrLeaseLost
	}
	return m.memStore.UpdateNodeStatus(ctx, id, status, startedAt, finishedAt, ref, lease)
}

func (m *leaseLostStore) FinishRun(context.Context, uuid.UUID, string, RunLease) (string, error) {
	return "", ErrLeaseLost
}
