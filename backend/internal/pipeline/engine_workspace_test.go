package pipeline

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// recordingReleaser 记录工作区回收调用
type recordingReleaser struct {
	mu  sync.Mutex
	ids []uuid.UUID
	err error
}

func (r *recordingReleaser) ReleaseWorkspace(_ context.Context, runID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, runID)
	return r.err
}

func (r *recordingReleaser) snapshot() []uuid.UUID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]uuid.UUID(nil), r.ids...)
}

// 成功终态即时回收工作区（19e 正常路径）
func TestEngineReleasesWorkspaceOnSuccess(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newFixture(defs, nil)
	rel := &recordingReleaser{}
	f.engine.SetWorkspaceReleaser(rel)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	got := rel.snapshot()
	if len(got) != 1 || got[0] != f.runID {
		t.Fatalf("成功终态应回收一次工作区, got %v", got)
	}
}

// 失败/取消不即时回收：保留重试窗口（source=upstream 构建复用成功 git_clone 产出）
func TestEngineKeepsWorkspaceOnFailureAndCancel(t *testing.T) {
	failed := newFixture([]*model.PipelineNode{def("a", "shell")},
		map[string]func(ctx context.Context, tc *TaskContext) error{
			"a": func(context.Context, *TaskContext) error { return errors.New("boom") },
		})
	rel := &recordingReleaser{}
	failed.engine.SetWorkspaceReleaser(rel)
	if err := failed.engine.Run(context.Background(), failed.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := rel.snapshot(); len(got) != 0 {
		t.Fatalf("失败终态不得即时回收（重试窗口）, got %v", got)
	}

	aborted := newFixture([]*model.PipelineNode{def("a", "shell")},
		map[string]func(ctx context.Context, tc *TaskContext) error{"a": sleepRun(10 * time.Second)})
	rel2 := &recordingReleaser{}
	aborted.engine.SetWorkspaceReleaser(rel2)
	done := make(chan error, 1)
	go func() { done <- aborted.engine.Run(context.Background(), aborted.runID) }()
	aborted.store.waitForStatus(t, aborted.nodeRunID("a"), model.NodeStatusRunning)
	if err := aborted.engine.Cancel(context.Background(), aborted.runID); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := rel2.snapshot(); len(got) != 0 {
		t.Fatalf("中止终态不得即时回收（重试窗口）, got %v", got)
	}
}

// 失败重试成功后回收：首次失败保留、最终成功才删除（19e 重试路径）
func TestEngineReleasesWorkspaceAfterRetrySuccess(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	attempts := 0
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(context.Context, *TaskContext) error {
			attempts++
			if attempts == 1 {
				return errors.New("first attempt fails")
			}
			return nil
		},
	})
	rel := &recordingReleaser{}
	f.engine.SetWorkspaceReleaser(rel)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("首次 Run() error = %v", err)
	}
	if got := rel.snapshot(); len(got) != 0 {
		t.Fatalf("首次失败不应回收, got %v", got)
	}
	if ok, err := f.store.PrepareRunRetry(context.Background(), f.runID); err != nil || !ok {
		t.Fatalf("PrepareRunRetry = (%v, %v)", ok, err)
	}
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("重试 Run() error = %v", err)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusSuccess {
		t.Fatalf("重试后 run status = %q, want success", got)
	}
	if got := rel.snapshot(); len(got) != 1 {
		t.Fatalf("重试成功应回收一次, got %v", got)
	}
}

// 回收失败不影响 run 终态（留给补偿 GC 重试）
func TestEngineWorkspaceReleaseErrorIgnored(t *testing.T) {
	f := newFixture([]*model.PipelineNode{def("a", "shell")}, nil)
	f.engine.SetWorkspaceReleaser(&recordingReleaser{err: errors.New("s3 down")})
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusSuccess {
		t.Errorf("回收失败不得改变 run 终态, got %q", got)
	}
}
