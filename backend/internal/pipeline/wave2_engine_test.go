package pipeline

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
)

type snapshotIncompleteStore struct {
	*memStore
	finishCalled atomic.Bool
	finishStatus string
}

func (s *snapshotIncompleteStore) LoadRunGraph(ctx context.Context, runID uuid.UUID) (*model.PipelineRun, []*model.PipelineNode, []*model.PipelineRunNode, error) {
	return nil, nil, nil, ErrRunSnapshotIncomplete
}

func (s *snapshotIncompleteStore) FinishRun(ctx context.Context, runID uuid.UUID, status string, lease RunLease) (string, error) {
	s.finishCalled.Store(true)
	s.finishStatus = status
	return s.memStore.FinishRun(ctx, runID, status, lease)
}

// P1-6: LoadRunGraph 返回 ErrRunSnapshotIncomplete 时显式将 Run 标记 failed 收口而非静默挂起
func TestEngineRun_SnapshotIncompleteFinishesFailed(t *testing.T) {
	base := newMemStore([]*model.PipelineNode{def("a", "shell")})
	store := &snapshotIncompleteStore{memStore: base}
	var runID uuid.UUID
	for id := range base.runs {
		runID = id
	}
	eng := NewEngine(store, &memSink{}, LeaseConfig{HeartbeatInterval: leaseTestHeartbeat})
	err := eng.Run(context.Background(), runID)
	if !errors.Is(err, ErrRunSnapshotIncomplete) {
		t.Fatalf("Run error = %v, want ErrRunSnapshotIncomplete", err)
	}
	if !store.finishCalled.Load() || store.finishStatus != model.PipelineRunStatusFailed {
		t.Fatalf("期望 FinishRun(failed)，实际 called=%v status=%q", store.finishCalled.Load(), store.finishStatus)
	}
}

type renewDeadlineStore struct {
	*memStore
	sawDeadline atomic.Bool
}

func (s *renewDeadlineStore) RenewRunLease(ctx context.Context, runID uuid.UUID, lease RunLease, ttl time.Duration) (bool, bool, error) {
	if _, ok := ctx.Deadline(); ok {
		s.sawDeadline.Store(true)
	}
	return s.memStore.RenewRunLease(ctx, runID, lease, ttl)
}

// P1-6 & P1-5: heartbeatLoop 续租携带 HeartbeatInterval 超时 ctx；TaskContext 携带 EnvironmentID
func TestEngineRun_RenewLeaseHasDeadlineAndTaskContextHasEnvID(t *testing.T) {
	envID := uuid.New().String()
	base := newMemStore([]*model.PipelineNode{def("a", "shell")})
	var runID uuid.UUID
	for id, run := range base.runs {
		runID = id
		run.Pipeline = &model.Pipeline{
			ID:            run.PipelineID,
			ApplicationID: uuid.New().String(),
			EnvironmentID: &envID,
		}
	}
	store := &renewDeadlineStore{memStore: base}
	eng := NewEngine(store, &memSink{}, LeaseConfig{HeartbeatInterval: 15 * time.Millisecond})
	var gotEnvID string
	eng.RegisterExecutor(&mockExecutor{
		typ: "shell",
		tr:  &trace{},
		run: func(ctx context.Context, tc *TaskContext) error {
			gotEnvID = tc.EnvironmentID
			time.Sleep(45 * time.Millisecond)
			return nil
		},
	})
	if err := eng.Run(context.Background(), runID); err != nil {
		t.Fatalf("Run 失败: %v", err)
	}
	if gotEnvID != envID {
		t.Fatalf("TaskContext.EnvironmentID = %q, want %q", gotEnvID, envID)
	}
	if !store.sawDeadline.Load() {
		t.Fatal("RenewRunLease 调用必须携带带超时上限的 context")
	}
}
