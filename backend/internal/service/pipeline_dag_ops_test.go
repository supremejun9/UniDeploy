package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
)

// fakeDAGEngine 记录 Cancel/Run 调用的引擎桩
type fakeDAGEngine struct {
	cancelled []uuid.UUID
	runned    []uuid.UUID
	// runCalled 非 nil 时 Run 返回前发信号，供测试与异步 goroutine 同步
	runCalled chan struct{}
}

func (f *fakeDAGEngine) Run(_ context.Context, runID uuid.UUID) error {
	f.runned = append(f.runned, runID)
	if f.runCalled != nil {
		f.runCalled <- struct{}{}
	}
	return nil
}

func (f *fakeDAGEngine) RegisterExecutor(pipeline.TaskExecutor) {}

func (f *fakeDAGEngine) SetWorkspaceReleaser(pipeline.WorkspaceReleaser) {}

func (f *fakeDAGEngine) Cancel(_ context.Context, runID uuid.UUID) error {
	f.cancelled = append(f.cancelled, runID)
	return nil
}

// seedDAGRunFixture 迁移运行表并创建指定状态的 DAG 运行；可变参数覆盖 provider
func seedDAGRunFixture(t *testing.T, status string, provider ...string) (*repository.PipelineRepository, *PipelineService, *model.PipelineRun) {
	t.Helper()
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineRun{}, &model.PipelineRunNode{}); err != nil {
		t.Fatalf("迁移运行表失败: %v", err)
	}
	repo := repository.NewPipelineRepository(db)
	_, pl := seedPipelineFixture(t, db, nil)
	p := model.PipelineProviderDAG
	if len(provider) > 0 {
		p = provider[0]
	}
	run := &model.PipelineRun{
		PipelineID: pl.ID,
		Status:     status,
		Provider:   p,
		Parameters: model.ParamMap{},
	}
	if err := repo.CreateRun(context.Background(), run); err != nil {
		t.Fatalf("创建运行失败: %v", err)
	}
	return repo, NewPipelineService(nil, repo, nil), run
}

func TestCancelDAGRunPending(t *testing.T) {
	_, svc, run := seedDAGRunFixture(t, model.PipelineRunStatusPending)
	engine := &fakeDAGEngine{}
	svc.SetDAGEngine(engine)

	fresh, err := svc.CancelDAGRun(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("取消失败: %v", err)
	}
	if fresh.Status != model.PipelineRunStatusAborted {
		t.Errorf("pending 运行取消后 status = %q, want aborted（引擎未接管直接落终态）", fresh.Status)
	}
}

func TestCancelDAGRunRunning(t *testing.T) {
	_, svc, run := seedDAGRunFixture(t, model.PipelineRunStatusRunning)
	engine := &fakeDAGEngine{}
	svc.SetDAGEngine(engine)

	if _, err := svc.CancelDAGRun(context.Background(), run.ID); err != nil {
		t.Fatalf("取消失败: %v", err)
	}
	if len(engine.cancelled) != 1 || engine.cancelled[0].String() != run.ID {
		t.Errorf("引擎 Cancel 应被调用一次，实际 %v", engine.cancelled)
	}
}

func TestCancelDAGRunFinishedRejected(t *testing.T) {
	_, svc, run := seedDAGRunFixture(t, model.PipelineRunStatusSuccess)
	svc.SetDAGEngine(&fakeDAGEngine{})

	if _, err := svc.CancelDAGRun(context.Background(), run.ID); err == nil {
		t.Fatal("已结束运行取消应报错")
	}
}

func TestCancelDAGRunRejectsNonDAG(t *testing.T) {
	_, svc, run := seedDAGRunFixture(t, model.PipelineRunStatusRunning, model.PipelineProviderJenkins)
	svc.SetDAGEngine(&fakeDAGEngine{})

	if _, err := svc.CancelDAGRun(context.Background(), run.ID); err == nil {
		t.Fatal("非 DAG 运行取消应报错")
	}
}

func TestRetryDAGRunFailed(t *testing.T) {
	_, svc, run := seedDAGRunFixture(t, model.PipelineRunStatusFailed)
	engine := &fakeDAGEngine{runCalled: make(chan struct{}, 1)}
	svc.SetDAGEngine(engine)

	if _, err := svc.RetryDAGRun(context.Background(), run.ID); err != nil {
		t.Fatalf("重试失败: %v", err)
	}
	// safego.Go 异步执行，等 Run 真正被调用再断言
	select {
	case <-engine.runCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("引擎 Run 未被调用")
	}
	if len(engine.runned) != 1 || engine.runned[0].String() != run.ID {
		t.Errorf("引擎 Run 应被调用一次，实际 %v", engine.runned)
	}
}

func TestRetryDAGRunRunningRejected(t *testing.T) {
	_, svc, run := seedDAGRunFixture(t, model.PipelineRunStatusRunning)
	svc.SetDAGEngine(&fakeDAGEngine{})

	if _, err := svc.RetryDAGRun(context.Background(), run.ID); err == nil {
		t.Fatal("运行中重试应报错")
	}
}
