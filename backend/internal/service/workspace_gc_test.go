package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
)

// fakeWorkspaceStore 记录删除键；failKey 命中返回错误（验证单个坏对象不阻塞整批）
type fakeWorkspaceStore struct {
	mu      sync.Mutex
	deleted []string
	failKey string
}

func (f *fakeWorkspaceStore) DeletePrefix(_ context.Context, prefix string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if prefix == f.failKey {
		return errors.New("storage unavailable")
	}
	f.deleted = append(f.deleted, prefix)
	return nil
}

func uuidOf(t *testing.T, id string) uuid.UUID {
	t.Helper()
	u, err := uuid.Parse(id)
	if err != nil {
		t.Fatalf("非法 UUID %q: %v", id, err)
	}
	return u
}

func (f *fakeWorkspaceStore) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

// 工作区补偿 GC（19e）：终态且超过重试窗口的运行删除 ws.tar.gz；
// 未到窗口/非终态的保留；单个删除失败不阻塞同批其余对象
func TestCleanRunWorkspaces(t *testing.T) {
	db := testServiceDB(t)
	_, pl := seedPipelineFixture(t, db, nil)
	repo := repository.NewPipelineRepository(db)
	now := time.Now()
	mk := func(status string, finished time.Time) *model.PipelineRun {
		run := &model.PipelineRun{
			PipelineID: pl.ID, Status: status, Provider: model.PipelineProviderDAG,
			Parameters: model.ParamMap{}, FinishedAt: &finished,
		}
		if err := repo.CreateRun(context.Background(), run); err != nil {
			t.Fatalf("创建运行失败: %v", err)
		}
		return run
	}
	oldSuccess := mk(model.PipelineRunStatusSuccess, now.Add(-30*24*time.Hour))
	oldFailed := mk(model.PipelineRunStatusFailed, now.Add(-30*24*time.Hour))
	freshSuccess := mk(model.PipelineRunStatusSuccess, now.Add(-time.Hour))
	runningOld := mk(model.PipelineRunStatusRunning, now.Add(-30*24*time.Hour))

	svc := NewRetentionService(nil, nil, nil, nil, repo, nil, nil)
	store := &fakeWorkspaceStore{}
	svc.SetWorkspaceStore(store)

	n, err := svc.CleanRunWorkspaces(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("CleanRunWorkspaces error = %v", err)
	}
	if n != 2 {
		t.Fatalf("应回收 2 个过期终态工作区, got %d (%v)", n, store.snapshot())
	}
	keys := map[string]bool{}
	for _, k := range store.snapshot() {
		keys[k] = true
	}
	wantOld := []string{
		pipeline.WorkspaceRunPrefix(uuidOf(t, oldSuccess.ID)),
		pipeline.WorkspaceRunPrefix(uuidOf(t, oldFailed.ID)),
	}
	for _, k := range wantOld {
		if !keys[k] {
			t.Errorf("缺少回收前缀 %s（已回收 %v）", k, keys)
		}
	}
	if keys[pipeline.WorkspaceRunPrefix(uuidOf(t, freshSuccess.ID))] {
		t.Error("未到重试窗口的成功运行不应回收")
	}
	if keys[pipeline.WorkspaceRunPrefix(uuidOf(t, runningOld.ID))] {
		t.Error("running 运行不应回收（可能在用）")
	}

	// 坏对象不阻塞整批：失败的对象保留、其余照删，错误上抛供告警
	store2 := &fakeWorkspaceStore{failKey: wantOld[1]}
	svc.SetWorkspaceStore(store2)
	n2, err2 := svc.CleanRunWorkspaces(context.Background(), 7*24*time.Hour)
	if err2 == nil {
		t.Fatal("单对象删除失败应返回错误（可见性）")
	}
	if n2 != 1 {
		t.Errorf("失败对象不阻塞其余回收, got deleted=%d", n2)
	}
}
