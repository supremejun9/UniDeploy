package pipeline

import (
	"context"
	"sync"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

// T5/A6 恢复分流：重启前 running 节点按执行器恢复能力分流——
// 可恢复执行器（ResourceResumer）凭落库 ExternalRef 携 ResumeRef 重跑
// （不回收外部资源：部署记录不能被删），不可恢复执行器维持既有
// cancelRestoredExternal 回收后重跑语义

// resumableProbe 记录恢复路径行为的探针执行器
type resumableProbe struct {
	mockExecutor
	resumable bool
	mu        sync.Mutex
	cancels   []string
	resumeRef string
	attempt   int
}

func (p *resumableProbe) Resumable() bool { return p.resumable }

func (p *resumableProbe) CancelExternal(_ context.Context, _ *TaskContext, ref string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cancels = append(p.cancels, ref)
}

func (p *resumableProbe) recordResume(tc *TaskContext) {
	p.mu.Lock()
	p.resumeRef = tc.ResumeRef
	p.attempt = tc.Attempt
	p.mu.Unlock()
}

func (p *resumableProbe) snapshot() (cancels []string, resumeRef string, attempt int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.cancels...), p.resumeRef, p.attempt
}

// newResumableFixture 重启现场：run=running、节点 a=running 且带外部引用
func newResumableFixture(t *testing.T, probe *resumableProbe) *fixture {
	t.Helper()
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newFixture(defs, nil)
	f.store.runs[f.runID].Status = model.PipelineRunStatusRunning
	rn := f.store.runNodes[f.runID][0]
	rn.Status = model.NodeStatusRunning
	rn.ExternalRef = "deploy-123"
	f.engine.RegisterExecutor(probe)
	return f
}

// 可恢复执行器：不触发恢复回收，重跑携带 ResumeRef
func TestEngineResumeResumableCarriesResumeRef(t *testing.T) {
	var probe *resumableProbe
	probe = &resumableProbe{mockExecutor: mockExecutor{typ: "shell", tr: &trace{},
		run: func(_ context.Context, tc *TaskContext) error {
			probe.recordResume(tc)
			return nil
		}}, resumable: true}
	f := newResumableFixture(t, probe)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	cancels, resumeRef, _ := probe.snapshot()
	if len(cancels) != 0 {
		t.Errorf("可恢复执行器不应被恢复回收（部署记录不能删）, got %v", cancels)
	}
	if resumeRef != "deploy-123" {
		t.Errorf("重跑 ResumeRef = %q, want deploy-123（凭原引用恢复）", resumeRef)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusSuccess {
		t.Errorf("run status = %q, want success", got)
	}
}

// 不可恢复执行器（Job 类）：维持回收后重跑，ResumeRef 为空
func TestEngineResumeNonResumableStillCancels(t *testing.T) {
	var probe *resumableProbe
	probe = &resumableProbe{mockExecutor: mockExecutor{typ: "shell", tr: &trace{},
		run: func(_ context.Context, tc *TaskContext) error {
			probe.recordResume(tc)
			return nil
		}}, resumable: false}
	f := newResumableFixture(t, probe)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	cancels, resumeRef, _ := probe.snapshot()
	if len(cancels) != 1 || cancels[0] != "deploy-123" {
		t.Fatalf("不可恢复执行器应回收孤儿引用, got %v", cancels)
	}
	if resumeRef != "" {
		t.Errorf("回收后重跑 ResumeRef = %q, want 空", resumeRef)
	}
}

// 重试代次：PrepareRunRetry 重置节点时 attempt+1，重跑 TaskContext.Attempt 递增
// （部署幂等键含代次，重试不复用上一代失败部署）
func TestEngineRetryBumpsAttempt(t *testing.T) {
	var mu sync.Mutex
	var attempts []int
	probe := &resumableProbe{mockExecutor: mockExecutor{typ: "shell", tr: &trace{},
		run: func(_ context.Context, tc *TaskContext) error {
			mu.Lock()
			attempts = append(attempts, tc.Attempt)
			first := len(attempts) == 1
			mu.Unlock()
			if first {
				return context.DeadlineExceeded // 首跑失败（超时=业务失败，非取消）
			}
			return nil
		}}, resumable: false}
	f := newFixture([]*model.PipelineNode{def("a", "shell")}, nil)
	f.engine.RegisterExecutor(probe)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("首跑 Run() error = %v", err)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Fatalf("首跑 status = %q, want failed", got)
	}
	if ok, err := f.store.PrepareRunRetry(context.Background(), f.runID); err != nil || !ok {
		t.Fatalf("PrepareRunRetry = (%v, %v)", ok, err)
	}
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("重试 Run() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != 2 || attempts[0] != 0 || attempts[1] != 1 {
		t.Errorf("重试代次 = %v, want [0 1]（幂等键随代次变化）", attempts)
	}
}

// 首跑（全新节点）Attempt 为 0
func TestEngineFreshRunAttemptZero(t *testing.T) {
	var got int = -1
	probe := &resumableProbe{mockExecutor: mockExecutor{typ: "shell", tr: &trace{},
		run: func(_ context.Context, tc *TaskContext) error {
			got = tc.Attempt
			return nil
		}}, resumable: false}
	f := newFixture([]*model.PipelineNode{def("a", "shell")}, nil)
	f.engine.RegisterExecutor(probe)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got != 0 {
		t.Errorf("全新节点 Attempt = %d, want 0", got)
	}
}
