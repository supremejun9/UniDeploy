package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// fail-fast 时效：并发根节点 a 立即失败，b 长跑 60s，
// b 必须毫秒级收到 ctx.Done() 提前退出，而非睡满全程
func TestEngineFailFastLatency(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell"),
	}
	// 显式同步 b 进入执行体后再让 a 失败，消除高负载下 a 先 cancel 导致 b 从未启动的竞态
	bStarted := make(chan struct{})
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(ctx context.Context, _ *TaskContext) error {
			select {
			case <-bStarted:
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
			return errors.New("boom")
		},
		"b": func(ctx context.Context, tc *TaskContext) error {
			close(bStarted)
			return sleepRun(60 * time.Second)(ctx, tc)
		},
	})

	start := time.Now()
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("Run 耗时 %v：fail-fast 未及时掐断 b（若未取消将 >= 60s）", elapsed)
	}

	bStart, bEnd, ok := f.tr.span("b")
	if !ok {
		t.Fatal("b 时间线缺失")
	}
	if ran := bEnd.Sub(bStart); ran > time.Second {
		t.Errorf("b 实际运行 %v，未在失败后立即退出", ran)
	}

	st := f.store.statusMap(f.runID)
	if st["b"] != model.NodeStatusAborted {
		t.Errorf("b = %q, want aborted", st["b"])
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Errorf("run status = %q, want failed", got)
	}
}

// 级联 skip 到底：a 失败 → 链上 b、c 全部 skipped；
// 无依赖的独立节点 x 不被波及，正常跑完
func TestEngineFailFastDeepSkip(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
		def("c", "shell", "b"),
		def("x", "shell"),
	}
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, _ *TaskContext) error { return errors.New("boom") },
		"x": sleepRun(30 * time.Millisecond),
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	st := f.store.statusMap(f.runID)
	if st["a"] != model.NodeStatusFailed {
		t.Errorf("a = %q, want failed", st["a"])
	}
	for _, name := range []string{"b", "c"} {
		if st[name] != model.NodeStatusSkipped {
			t.Errorf("%s = %q, want skipped（级联到底）", name, st[name])
		}
		if _, _, ok := f.tr.span(name); ok {
			t.Errorf("%s 不应被执行", name)
		}
	}
	if st["x"] != model.NodeStatusAborted {
		// fail-fast 语义（需求原文）：首个失败触发 runCtx.Cancel()，
		// 全局生效——独立分支的在跑节点同样被取消转 aborted；
		// skip 仅级联给 pending 节点。"独立分支继续跑"属 on_failure=continue 扩展位
		t.Errorf("x = %q, want aborted（fail-fast 全局取消在跑节点）", st["x"])
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Errorf("run status = %q, want failed", got)
	}
}

// 失败原因行也必须经统一脱敏（此前 "[失败] "+err 直写缓冲旁路 RedactLine）
func TestEngineFailureLogRedactsSecrets(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, _ *TaskContext) error {
			return errors.New("connect failed password=supersecret https://user:tok@git.example/repo.git")
		},
	})
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	logs := strings.Join(f.store.LogLines(context.Background(), f.nodeRunID("a")), "\n")
	if strings.Contains(logs, "supersecret") || strings.Contains(logs, "user:tok") {
		t.Fatalf("失败日志疑似泄漏凭据: %q", logs)
	}
	if !strings.Contains(logs, "[REDACTED]") {
		t.Fatalf("失败日志应包含脱敏占位: %q", logs)
	}
}
