package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// blockingReplayEngine 重放生命周期测试桩：Run 记录收到的 ctx/runID 后阻塞，
// 直至该 ctx 取消（模拟引擎在途运行被 leader ctx 取消收敛）
type blockingReplayEngine struct {
	mu        sync.Mutex
	runCtxs   []context.Context
	runIDs    []uuid.UUID
	started   chan struct{}
	startOnce sync.Once
}

func (e *blockingReplayEngine) Run(ctx context.Context, runID uuid.UUID) error {
	e.mu.Lock()
	e.runCtxs = append(e.runCtxs, ctx)
	e.runIDs = append(e.runIDs, runID)
	e.mu.Unlock()
	e.startOnce.Do(func() { close(e.started) })
	<-ctx.Done()
	// 真实引擎取消后收敛 aborted 终态返回 nil；桩保持同语义避免误报错误日志
	return nil
}

func (e *blockingReplayEngine) RegisterExecutor(pipeline.TaskExecutor) {}

func (e *blockingReplayEngine) SetWorkspaceReleaser(pipeline.WorkspaceReleaser) {}
func (e *blockingReplayEngine) Cancel(context.Context, uuid.UUID) error         { return nil }

// TestStartReplayDAGRun 恢复重放生命周期：重放 goroutine 使用调用方注入的 ctx
// （leader 任期派生），ctx 取消后 goroutine 退出、DrainReplays 归零；
// ctx 未取消时排空等待不误放行
func TestStartReplayDAGRun(t *testing.T) {
	svc := NewPipelineService(nil, nil, nil)
	eng := &blockingReplayEngine{started: make(chan struct{})}
	svc.SetDAGEngine(eng)

	leaderCtx, loseLeadership := context.WithCancel(context.Background())
	svc.startReplayDAGRun(leaderCtx, uuid.New())
	<-eng.started

	// leader 在任：重放在途，100ms 排空窗口内不得归零
	inFlightDone := make(chan struct{})
	go func() {
		drainCtx, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer stop()
		svc.DrainReplays(drainCtx)
		close(inFlightDone)
	}()
	select {
	case <-inFlightDone:
	case <-time.After(2 * time.Second):
		t.Fatal("在途重放下 DrainReplays 100ms 内应超时返回")
	}

	// 失主取消：引擎 Run 收到取消信号，goroutine 退出，DrainReplays 立即归零
	loseLeadership()
	drained := make(chan struct{})
	go func() {
		svc.DrainReplays(context.Background())
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("leader ctx 取消后重放 goroutine 应退出，DrainReplays 应归零")
	}
	eng.mu.Lock()
	defer eng.mu.Unlock()
	if len(eng.runCtxs) != 1 {
		t.Fatalf("Run 应被调用一次，实际 %d", len(eng.runCtxs))
	}
	if err := eng.runCtxs[0].Err(); err == nil {
		t.Fatal("重放收到的 ctx 应已随 leader 取消")
	}
}

// TestRecoverActiveRunsReplayCtx 恢复接线路径：RecoverActiveRuns 扫描与重放
// ctx 分离——重放 goroutine 绑定 replayCtx（leader 任期派生），取消后归零；
// run 状态保持 pending 交引擎重放，不被恢复路径误收敛
func TestRecoverActiveRunsReplayCtx(t *testing.T) {
	_, svc, run := seedDAGRunFixture(t, model.PipelineRunStatusPending)
	eng := &blockingReplayEngine{started: make(chan struct{})}
	svc.SetDAGEngine(eng)

	replayCtx, loseLeadership := context.WithCancel(context.Background())
	if _, _, err := svc.RecoverActiveRuns(context.Background(), replayCtx); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	<-eng.started

	loseLeadership()
	drained := make(chan struct{})
	go func() {
		svc.DrainReplays(context.Background())
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("replayCtx 取消后重放应退出并归零")
	}
	eng.mu.Lock()
	defer eng.mu.Unlock()
	// 测试库共享（其他用例遗留 pending 运行也会被扫到重放）：按 runID 定位本 fixture
	idx := -1
	for i, id := range eng.runIDs {
		if id.String() == run.ID {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("本 fixture 的 run %s 应被重放，实际重放 %d 条", run.ID, len(eng.runIDs))
	}
	if err := eng.runCtxs[idx].Err(); err == nil {
		t.Fatal("重放应收到 replayCtx（已取消），而非扫描 ctx 或 Background")
	}
}
