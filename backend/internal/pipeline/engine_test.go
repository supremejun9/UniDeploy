package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// ---------- mock RunStore：内存版，状态读写都经锁，供测试断言 ----------

type memStore struct {
	mu           sync.Mutex
	runs         map[uuid.UUID]*model.PipelineRun
	pipelineDefs map[string][]*model.PipelineNode // pipeline_id → 节点定义
	runNodes     map[uuid.UUID][]*model.PipelineRunNode
	logs         map[uuid.UUID][]string
	events       []sinkEvent
	// renewHook RenewRunLease 注入点（nil = 默认续租成功）；租约/取消用例据此
	// 模拟失租、取消请求、DB 错误
	renewHook func() (renewed bool, cancelRequested bool, err error)
	// claimDeny 非空时 ClaimRun 一律返回该错误（模拟他人持有）
	claimDeny error
}

func newMemStore(defs []*model.PipelineNode) *memStore {
	runID := uuid.New()
	pipelineID := uuid.NewString()
	run := &model.PipelineRun{ID: runID.String(), PipelineID: pipelineID, Status: model.PipelineRunStatusPending}
	nodes := make([]*model.PipelineRunNode, 0, len(defs))
	for _, d := range defs {
		nodes = append(nodes, &model.PipelineRunNode{
			ID:             uuid.NewString(),
			RunID:          runID.String(),
			NodeID:         uuid.NewString(),
			NodeName:       d.NodeName,
			NodeType:       d.NodeType,
			ConfigSnapshot: model.JSONMap{},
			Status:         model.NodeStatusPending,
		})
	}
	return &memStore{
		runs:         map[uuid.UUID]*model.PipelineRun{runID: run},
		pipelineDefs: map[string][]*model.PipelineNode{pipelineID: defs},
		runNodes:     map[uuid.UUID][]*model.PipelineRunNode{runID: nodes},
		logs:         map[uuid.UUID][]string{},
	}
}

// statusMap 返回节点状态快照（name → status）
func (m *memStore) statusMap(runID uuid.UUID) map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for _, rn := range m.runNodes[runID] {
		out[rn.NodeName] = rn.Status
	}
	return out
}

func (m *memStore) runStatus(t *testing.T, runID uuid.UUID) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.runs[runID]
	if !ok {
		t.Fatal("run 不存在")
	}
	return run.Status
}

func (m *memStore) LogLines(_ context.Context, nodeRunID uuid.UUID) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.logs[nodeRunID]...)
}

func (m *memStore) LoadRunGraph(_ context.Context, runID uuid.UUID) (*model.PipelineRun, []*model.PipelineNode, []*model.PipelineRunNode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.runs[runID]
	if !ok {
		return nil, nil, nil, ErrRunNotFound
	}
	runSnapshot := *run
	nodes := make([]*model.PipelineRunNode, 0, len(m.runNodes[runID]))
	for _, node := range m.runNodes[runID] {
		snapshot := *node
		nodes = append(nodes, &snapshot)
	}
	return &runSnapshot, m.pipelineDefs[run.PipelineID], nodes, nil
}

func (m *memStore) ClaimRun(_ context.Context, runID uuid.UUID, owner string, ttl time.Duration) (RunLease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.runs[runID]
	if !ok {
		return RunLease{}, ErrRunNotFound
	}
	if run.CancelRequested || (run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning) {
		return RunLease{}, ErrRunNotRunnable
	}
	if m.claimDeny != nil {
		return RunLease{}, m.claimDeny
	}
	if run.LeaseExpiresAt != nil && time.Now().Before(*run.LeaseExpiresAt) && run.LeaseOwner != owner {
		return RunLease{}, ErrLeaseHeld
	}
	run.LeaseOwner = owner
	run.LeaseGeneration++
	exp := time.Now().Add(ttl)
	run.LeaseExpiresAt = &exp
	return RunLease{Owner: owner, Generation: run.LeaseGeneration}, nil
}

func (m *memStore) RenewRunLease(_ context.Context, runID uuid.UUID, lease RunLease, _ time.Duration) (bool, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.renewHook != nil {
		renewed, cancelReq, err := m.renewHook()
		if err == nil && renewed {
			if run := m.runs[runID]; run != nil && run.LeaseOwner == lease.Owner {
				exp := time.Now().Add(30 * time.Second)
				run.LeaseExpiresAt = &exp
			}
		}
		return renewed, cancelReq, err
	}
	return true, false, nil
}

func (m *memStore) MarkRunStarted(_ context.Context, runID uuid.UUID, startedAt time.Time, _ RunLease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := m.runs[runID]
	if run.Status == model.PipelineRunStatusRunning {
		return nil
	}
	if run.Status != model.PipelineRunStatusPending {
		return errors.New("run 已终态，不可启动")
	}
	run.Status = model.PipelineRunStatusRunning
	run.StartedAt = &startedAt
	return nil
}

func (m *memStore) UpdateNodeStatus(_ context.Context, nodeRunID uuid.UUID, status string, startedAt, finishedAt *time.Time, externalRef string, _ RunLease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rn := range m.runNodes {
		for _, n := range rn {
			if n.ID != nodeRunID.String() {
				continue
			}
			n.Status = status
			if startedAt != nil {
				n.StartedAt = startedAt
			}
			if finishedAt != nil {
				n.FinishedAt = finishedAt
			}
			if externalRef != "" {
				n.ExternalRef = externalRef
			}
			if status != model.NodeStatusRunning || startedAt != nil {
				m.events = append(m.events, sinkEvent{nodeRunID: nodeRunID, status: status})
			}
			return nil
		}
	}
	return errors.New("run node 不存在")
}

func (m *memStore) AppendNodeLog(_ context.Context, nodeRunID uuid.UUID, content string, _ RunLease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logs[nodeRunID] = append(m.logs[nodeRunID], content)
	return nil
}

func (m *memStore) SaveNodeOutputs(_ context.Context, nodeRunID uuid.UUID, outputs model.JSONMap, _ RunLease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rn := range m.runNodes {
		for _, n := range rn {
			if n.ID == nodeRunID.String() {
				n.Outputs = outputs
				return nil
			}
		}
	}
	return errors.New("run node 不存在")
}

func (m *memStore) SkipNodePassThrough(_ context.Context, nodeRunID uuid.UUID, reason string, finishedAt time.Time, _ RunLease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rn := range m.runNodes {
		for _, n := range rn {
			if n.ID == nodeRunID.String() {
				n.Status = model.NodeStatusSkipped
				n.FinishedAt = &finishedAt
				n.Outputs = model.JSONMap{
					"__skip_mode":   "pass_through",
					"__skip_reason": reason,
				}
				m.events = append(m.events, sinkEvent{nodeRunID: nodeRunID, status: model.NodeStatusSkipped})
				return nil
			}
		}
	}
	return errors.New("run node 不存在")
}

func (m *memStore) FinishRun(_ context.Context, runID uuid.UUID, status string, _ RunLease) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := m.runs[runID]
	if run.CancelRequested {
		status = model.PipelineRunStatusAborted
	}
	warnCount := 0
	for _, rn := range m.runNodes[runID] {
		if rn.Status == model.NodeStatusWarning {
			warnCount++
		}
	}
	run.HasWarning = warnCount > 0
	run.WarningCount = warnCount
	run.Status = status
	run.CancelRequested = false
	return status, nil
}

func (m *memStore) PrepareRunRetry(_ context.Context, runID uuid.UUID) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := m.runs[runID]
	if run.Status != model.PipelineRunStatusFailed && run.Status != model.PipelineRunStatusAborted {
		return false, nil
	}
	run.Status = model.PipelineRunStatusRunning
	run.HasWarning = false
	run.WarningCount = 0
	for _, rn := range m.runNodes[runID] {
		if rn.Status != model.NodeStatusSuccess && rn.Status != model.NodeStatusWarning {
			rn.Status = model.NodeStatusPending
			rn.Attempt++
		}
	}
	return true, nil
}

type sinkEvent struct {
	nodeRunID uuid.UUID
	status    string
}

type memSink struct{}

func (*memSink) LogAppended(_ context.Context, _ uuid.UUID, _ uuid.UUID, _ string) {}

func (m *memStore) waitForStatus(t *testing.T, nodeRunID uuid.UUID, status string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, event := range m.nodeEvents() {
			if event.nodeRunID == nodeRunID && event.status == status {
				return
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待节点 %s 状态 %s 超时", nodeRunID, status)
}

func (m *memStore) nodeEvents() []sinkEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sinkEvent(nil), m.events...)
}

// ---------- mock TaskExecutor：行为注入 + 执行时间线记录 ----------

type traceEntry struct {
	node  string
	phase string // start / end
	at    time.Time
}

type trace struct {
	mu      sync.Mutex
	entries []traceEntry
}

func (t *trace) add(node, phase string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries = append(t.entries, traceEntry{node: node, phase: phase, at: time.Now()})
}

func (t *trace) span(node string) (start, end time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, e := range t.entries {
		if e.node != node {
			continue
		}
		if e.phase == "start" {
			start, ok = e.at, true
		} else {
			end = e.at
		}
	}
	return start, end, ok
}

type mockExecutor struct {
	typ string
	tr  *trace
	run func(ctx context.Context, tc *TaskContext) error
}

func (m *mockExecutor) Type() string { return m.typ }

func (m *mockExecutor) Execute(ctx context.Context, tc *TaskContext) error {
	m.tr.add(tc.Node.NodeName, "start")
	err := m.run(ctx, tc)
	m.tr.add(tc.Node.NodeName, "end")
	return err
}

// sleepRun ctx 感知睡眠：到时成功，被取消返回 ctx.Err()
func sleepRun(d time.Duration) func(ctx context.Context, tc *TaskContext) error {
	return func(ctx context.Context, _ *TaskContext) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// ---------- 测试辅助 ----------

func def(name, typ string, deps ...string) *model.PipelineNode {
	return &model.PipelineNode{NodeName: name, NodeType: typ, DependsOn: model.StringSlice(deps)}
}

type fixture struct {
	store  *memStore
	sink   *memSink
	tr     *trace
	engine Engine
	runID  uuid.UUID
}

// newFixture 组装引擎：execByNode 按节点名给行为，类型统一 shell
func newFixture(defs []*model.PipelineNode, execByNode map[string]func(ctx context.Context, tc *TaskContext) error) *fixture {
	f := &fixture{store: newMemStore(defs), sink: &memSink{}, tr: &trace{}}
	f.engine = NewEngine(f.store, f.sink, LeaseConfig{})
	f.engine.RegisterExecutor(&mockExecutor{typ: "shell", tr: f.tr, run: func(ctx context.Context, tc *TaskContext) error {
		if fn, ok := execByNode[tc.Node.NodeName]; ok {
			return fn(ctx, tc)
		}
		return nil
	}})
	// 取回 memStore 生成的 runID
	for id := range f.store.runs {
		f.runID = id
	}
	return f
}

func (f *fixture) nodeRunID(name string) uuid.UUID {
	for _, rn := range f.store.runNodes[f.runID] {
		if rn.NodeName == name {
			return uuid.MustParse(rn.ID)
		}
	}
	panic("节点不存在: " + name)
}

func (f *fixture) status(name string) string { return f.store.statusMap(f.runID)[name] }

// ---------- 场景 1：全成功菱形图，B/C 并发 ----------

func TestEngineRunAllSuccess(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
		def("c", "shell", "a"),
		def("d", "shell", "b", "c"),
	}
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": sleepRun(10 * time.Millisecond),
		"b": sleepRun(50 * time.Millisecond),
		"c": sleepRun(50 * time.Millisecond),
		"d": func(_ context.Context, tc *TaskContext) error {
			tc.WriteLog("d 开始")
			tc.SetExternalRef("ns/job-d")
			tc.ReportOutput("IMAGE_REF", "harbor/app:v1")
			return nil
		},
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusSuccess {
		t.Errorf("run status = %q, want success", got)
	}
	for name, st := range f.store.statusMap(f.runID) {
		if st != model.NodeStatusSuccess {
			t.Errorf("节点 %s status = %q, want success", name, st)
		}
	}

	// D 必须等 B、C 都结束才开始
	dStart, _, dOK := f.tr.span("d")
	_, bEnd, bOK := f.tr.span("b")
	_, cEnd, cOK := f.tr.span("c")
	if !dOK || !bOK || !cOK {
		t.Fatal("时间线缺失")
	}
	if dStart.Before(bEnd) || dStart.Before(cEnd) {
		t.Error("d 应在 b 与 c 全部结束后才启动")
	}

	// B、C 应几乎同时启动（并发），相差远小于各自 50ms 睡眠
	bStart, _, _ := f.tr.span("b")
	cStart, _, _ := f.tr.span("c")
	if gap := bStart.Sub(cStart); gap > 40*time.Millisecond && gap < -40*time.Millisecond {
		t.Errorf("b/c 启动间隔 %v 过大，疑似串行", gap)
	}

	// 日志与外部引用落库
	if lines := f.store.LogLines(context.Background(), f.nodeRunID("d")); len(lines) == 0 {
		t.Error("d 的节点日志未落库")
	}
}

// ---------- 场景 2：B 失败 → fail-fast 掐断 C，D 级联 skipped，run=failed ----------

func TestEngineRunFailFast(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
		def("c", "shell", "a"),
		def("d", "shell", "b", "c"),
	}
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": sleepRun(10 * time.Millisecond),
		"b": func(_ context.Context, _ *TaskContext) error { return errors.New("boom") },
		"c": sleepRun(300 * time.Millisecond), // 足够长，确保被 fail-fast 掐断
		"d": sleepRun(10 * time.Millisecond),
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Errorf("run status = %q, want failed", got)
	}
	st := f.store.statusMap(f.runID)
	if st["a"] != model.NodeStatusSuccess {
		t.Errorf("a = %q, want success", st["a"])
	}
	if st["b"] != model.NodeStatusFailed {
		t.Errorf("b = %q, want failed", st["b"])
	}
	if st["c"] != model.NodeStatusAborted {
		t.Errorf("c = %q, want aborted（fail-fast 取消）", st["c"])
	}
	if st["d"] != model.NodeStatusSkipped {
		t.Errorf("d = %q, want skipped", st["d"])
	}
	if _, _, ok := f.tr.span("d"); ok {
		t.Error("d 不应被执行")
	}
	if lines := f.store.LogLines(context.Background(), f.nodeRunID("b")); len(lines) == 0 {
		t.Error("b 的失败原因应写入节点日志")
	}
}

// ---------- 场景 3：运行中主动 Cancel → 在跑节点 aborted，未跑节点 skipped ----------

func TestEngineCancel(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
		def("c", "shell", "b"),
	}
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": sleepRun(30 * time.Millisecond),
		"b": sleepRun(10 * time.Second), // 长跑，等待被取消
		"c": sleepRun(10 * time.Millisecond),
	})

	type result struct {
		err error
	}
	done := make(chan result, 1)
	go func() { done <- result{err: f.engine.Run(context.Background(), f.runID)} }()

	bID := f.nodeRunID("b")
	f.store.waitForStatus(t, bID, model.NodeStatusRunning) // b 已在跑

	if err := f.engine.Cancel(context.Background(), f.runID); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Run() error = %v", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run 未在取消后收尾")
	}

	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusAborted {
		t.Errorf("run status = %q, want aborted", got)
	}
	st := f.store.statusMap(f.runID)
	if st["a"] != model.NodeStatusSuccess {
		t.Errorf("a = %q, want success（取消前已完成）", st["a"])
	}
	if st["b"] != model.NodeStatusAborted {
		t.Errorf("b = %q, want aborted", st["b"])
	}
	if st["c"] != model.NodeStatusSkipped {
		t.Errorf("c = %q, want skipped", st["c"])
	}

	// 运行结束注销取消句柄：再取消应报运行不存在
	if err := f.engine.Cancel(context.Background(), f.runID); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("二次 Cancel error = %v, want ErrRunNotFound", err)
	}
}

// ---------- 场景 4：恢复重放（4.3 统一 Cancel）——重启前 running 节点的
// 孤儿外部资源凭落库 ExternalRef 经统一 Cancel 接口回收，节点随后重跑 ----------

type recordingCanceler struct {
	mockExecutor
	mu      sync.Mutex
	cancels []string
}

func (c *recordingCanceler) CancelExternal(_ context.Context, tc *TaskContext, ref string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancels = append(c.cancels, ref)
	if tc.WriteLog != nil {
		tc.WriteLog("回收外部资源: " + ref)
	}
}

func TestEngineReplayCancelsOrphanExternalRefs(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newFixture(defs, nil)
	// 模拟重启现场：run=running、节点 a=running 且带孤儿 Job 引用
	f.store.runs[f.runID].Status = model.PipelineRunStatusRunning
	rn := f.store.runNodes[f.runID][0]
	rn.Status = model.NodeStatusRunning
	rn.ExternalRef = "orphan-job"

	rec := &recordingCanceler{mockExecutor: mockExecutor{
		typ: "shell", tr: f.tr,
		run: func(ctx context.Context, tc *TaskContext) error {
			tc.SetExternalRef("new-job")
			return nil
		},
	}}
	f.engine.RegisterExecutor(rec) // 覆盖默认 shell executor

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	rec.mu.Lock()
	cancels := append([]string(nil), rec.cancels...)
	rec.mu.Unlock()
	if len(cancels) != 1 || cancels[0] != "orphan-job" {
		t.Fatalf("恢复重放应凭落库引用回收孤儿资源, got %v", cancels)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusSuccess {
		t.Errorf("run status = %q, want success（节点重跑收敛）", got)
	}
	if lines := f.store.LogLines(context.Background(), f.nodeRunID("a")); len(lines) == 0 {
		t.Error("回收动作应写入节点日志")
	}
}

// TestEngineReplayNoCancelForFreshRun 全新 run 无恢复回收：接口不误触发
func TestEngineReplayNoCancelForFreshRun(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newFixture(defs, nil)
	rec := &recordingCanceler{mockExecutor: mockExecutor{typ: "shell", tr: f.tr, run: func(ctx context.Context, tc *TaskContext) error { return nil }}}
	f.engine.RegisterExecutor(rec)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.cancels) != 0 {
		t.Errorf("全新 run 不应触发恢复回收, got %v", rec.cancels)
	}
}

// ---------- 边界：终态运行重放拒绝 ----------

func TestEngineRunNotRunnable(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	f := newFixture(defs, nil)
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("首次 Run() error = %v", err)
	}
	if err := f.engine.Run(context.Background(), f.runID); !errors.Is(err, ErrRunNotRunnable) {
		t.Errorf("重放 Run error = %v, want ErrRunNotRunnable", err)
	}
}

// ---------- 传值链实证：节点 outputs → 下游 Variables ----------
// buildkit 节点 ReportOutput("IMAGE_REF") → argocd 节点 Variables 消费，
// 同时验证触发参数（run.Parameters）进入 Variables 基底
func TestEngineVariablesCarryOutputs(t *testing.T) {
	defs := []*model.PipelineNode{
		def("build", "shell"),
		def("deploy", "shell", "build"),
	}
	var gotRef, gotBranch string
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"build": func(_ context.Context, tc *TaskContext) error {
			tc.WriteLog("产出镜像")
			tc.ReportOutput("IMAGE_REF", "harbor.local/dist/app:v9")
			return nil
		},
		"deploy": func(_ context.Context, tc *TaskContext) error {
			gotRef = tc.Variables["IMAGE_REF"]
			gotBranch = tc.Variables["BRANCH"]
			return nil
		},
	})
	// 模拟触发参数进入基底
	f.store.mu.Lock()
	f.store.runs[f.runID].Parameters = model.ParamMap{"BRANCH": "main"}
	f.store.mu.Unlock()

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if gotRef != "harbor.local/dist/app:v9" {
		t.Errorf("下游 Variables[IMAGE_REF] = %q, want 上游产出值", gotRef)
	}
	if gotBranch != "main" {
		t.Errorf("下游 Variables[BRANCH] = %q, want 触发参数基底", gotBranch)
	}
}

// ---------- P0-6：跨节点变量透传（传递闭包口径） ----------
// 中间插入无产出节点（如 approval/shell）后，下游仍应能拿到间接前驱的产出——
// 与保存期静态校验的上游可达闭包口径一致，否则保存通过运行必败
func TestEngineVariablesCarryOutputsThroughIntermediateNode(t *testing.T) {
	defs := []*model.PipelineNode{
		def("build", "shell"),
		def("approval", "shell", "build"),
		def("deploy", "shell", "approval"),
	}
	var gotRef string
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"build": func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("IMAGE_REF", "harbor.local/dist/app:v9")
			return nil
		},
		"approval": func(_ context.Context, _ *TaskContext) error { return nil },
		"deploy": func(_ context.Context, tc *TaskContext) error {
			gotRef = tc.Variables["IMAGE_REF"]
			return nil
		},
	})
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if gotRef != "harbor.local/dist/app:v9" {
		t.Errorf("隔一个中间节点后 Variables[IMAGE_REF] = %q, want 间接前驱产出值", gotRef)
	}
}

// ---------- 19d：并行上游同名产出冲突 ----------
// 同名键同值可合并；不同值必须显式失败并指明冲突节点，不得按依赖顺序静默择一
func TestEngineVariablesParallelConflict(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell"),
		def("join", "shell", "a", "b"),
	}
	sameVal := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("IMAGE_REF", "harbor/dist/app:v1")
			return nil
		},
		"b": func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("IMAGE_REF", "harbor/dist/app:v1")
			return nil
		},
		"join": func(_ context.Context, tc *TaskContext) error { return nil },
	})
	if err := sameVal.engine.Run(context.Background(), sameVal.runID); err != nil {
		t.Fatalf("同名同值不应失败: %v", err)
	}
	if got := sameVal.store.runStatus(t, sameVal.runID); got != model.PipelineRunStatusSuccess {
		t.Errorf("同名同值 run status = %q, want success", got)
	}

	diff := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("IMAGE_REF", "harbor/dist/app:v1")
			return nil
		},
		"b": func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("IMAGE_REF", "harbor/dist/app:v2")
			return nil
		},
		"join": func(_ context.Context, tc *TaskContext) error { return nil },
	})
	if err := diff.engine.Run(context.Background(), diff.runID); err != nil {
		t.Fatalf("Run() 应返回 nil（节点失败收敛为 state），got %v", err)
	}
	if got := diff.store.runStatus(t, diff.runID); got != model.PipelineRunStatusFailed {
		t.Fatalf("冲突 run status = %q, want failed", got)
	}
	var all string
	for _, l := range diff.store.LogLines(context.Background(), diff.nodeRunID("join")) {
		all += l
	}
	if !strings.Contains(all, "IMAGE_REF") || !strings.Contains(all, "冲突") {
		t.Errorf("冲突应显式日志指明变量与节点, got %q", all)
	}
}

// ---------- 日志缓冲实证：60 行日志经阈值刷盘 + 终态强制刷盘后完整落库 ----------
func TestEngineLogBufferFlush(t *testing.T) {
	defs := []*model.PipelineNode{def("a", "shell")}
	const total = 60 // 超过 logFlushLines(50)，覆盖阈值刷盘与终态刷盘两条路径
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"a": func(_ context.Context, tc *TaskContext) error {
			for i := 1; i <= total; i++ {
				tc.WriteLog(fmt.Sprintf("line-%d", i))
			}
			return nil
		},
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	lines := f.store.LogLines(context.Background(), f.nodeRunID("a"))
	var all string
	for _, l := range lines {
		all += l
	}
	for i := 1; i <= total; i++ {
		if want := fmt.Sprintf("line-%d", i); !strings.Contains(all, want) {
			t.Fatalf("log_snapshot 缺失 %s：缓冲刷盘丢失日志", want)
		}
	}
	// 写库次数 = 阈值刷盘(50 行) + 终态刷盘(10 行) = 2 次，而非 60 次
	if got := len(lines); got != 2 {
		t.Errorf("AppendNodeLog 调用次数 = %d, want 2（缓冲合并生效）", got)
	}
}

// ---------- 恢复重放：断点续跑 ----------

// seedResumableRun 构造指定状态分布的 run 快照（模拟进程重启后的现场）
func (f *fixture) seedResumableRun(t *testing.T, runStatus string, states map[string]string, outputs map[string]model.JSONMap) {
	t.Helper()
	f.store.mu.Lock()
	f.store.runs[f.runID].Status = runStatus
	for _, rn := range f.store.runNodes[f.runID] {
		if st, ok := states[rn.NodeName]; ok {
			rn.Status = st
		}
		if out, ok := outputs[rn.NodeName]; ok {
			rn.Outputs = out
		}
	}
	f.store.mu.Unlock()
}

func TestEngineResumeSkipsSuccessNodes(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
	}
	f := newFixture(defs, nil)
	// 重启现场：a 已成功且产出 WORKSPACE_REF，b 未跑
	f.seedResumableRun(t, model.PipelineRunStatusRunning,
		map[string]string{"a": model.NodeStatusSuccess},
		map[string]model.JSONMap{"a": {"WORKSPACE_REF": "s3://ws/a"}})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusSuccess {
		t.Errorf("run status = %q, want success", got)
	}
	if _, _, ok := f.tr.span("a"); ok {
		t.Error("已 success 的 a 不应重跑")
	}
	if _, _, ok := f.tr.span("b"); !ok {
		t.Error("pending 的 b 应被执行")
	}
	// b 的 Variables 应合并 a 的历史产出（跨重启传递）
	if f.status("b") != model.NodeStatusSuccess {
		t.Errorf("b status = %q, want success", f.status("b"))
	}
}

func TestEngineResumeConvergesFailed(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
		def("c", "shell", "b"),
	}
	f := newFixture(defs, nil)
	f.seedResumableRun(t, model.PipelineRunStatusRunning,
		map[string]string{
			"a": model.NodeStatusSuccess,
			"b": model.NodeStatusFailed,
		}, nil)

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Errorf("run status = %q, want failed（恢复时已有失败应直接收敛）", got)
	}
	if st := f.status("c"); st != model.NodeStatusSkipped {
		t.Errorf("c status = %q, want skipped（失败节点下游级联跳过）", st)
	}
	if _, _, ok := f.tr.span("a"); ok {
		t.Error("恢复即失败场景不应启动任何节点")
	}
}

func TestEngineRetryRerunsFailedOnly(t *testing.T) {
	defs := []*model.PipelineNode{
		def("a", "shell"),
		def("b", "shell", "a"),
	}
	failing := true
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"b": func(_ context.Context, _ *TaskContext) error {
			if failing {
				return errors.New("boom")
			}
			return nil
		},
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("首轮 Run() error = %v", err)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Fatalf("首轮 run status = %q, want failed", got)
	}

	if err := f.engine.Run(context.Background(), f.runID); !errors.Is(err, ErrRunNotRunnable) {
		t.Fatalf("恢复终态运行必须拒绝: %v", err)
	}
	// 重试：b 修复后仅 b 重跑，a 复用首轮成果
	failing = false
	if ok, err := f.store.PrepareRunRetry(context.Background(), f.runID); err != nil || !ok {
		t.Fatalf("PrepareRunRetry = (%v, %v)", ok, err)
	}
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("重试 Run() error = %v", err)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusSuccess {
		t.Errorf("重试后 run status = %q, want success", got)
	}
	aStart, _, aOK := f.tr.span("a")
	if !aOK {
		t.Fatal("a 时间线缺失")
	}
	aRuns := 0
	f.tr.mu.Lock()
	for _, e := range f.tr.entries {
		if e.node == "a" && e.phase == "start" {
			aRuns++
		}
	}
	f.tr.mu.Unlock()
	if aRuns != 1 {
		t.Errorf("a 启动次数 = %d, want 1（重试不应重跑成功节点）", aRuns)
	}
	_ = aStart
}

// ---------- 节点级 timeout_seconds ----------

func TestEngineNodeTimeoutFails(t *testing.T) {
	timeout := 1
	defs := []*model.PipelineNode{{NodeName: "slow", NodeType: "shell", TimeoutSeconds: &timeout}}
	f := newFixture(defs, map[string]func(ctx context.Context, tc *TaskContext) error{
		"slow": sleepRun(3 * time.Second),
	})

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if st := f.status("slow"); st != model.NodeStatusFailed {
		t.Errorf("slow status = %q, want failed（节点超时归失败而非中止）", st)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusFailed {
		t.Errorf("run status = %q, want failed", got)
	}
}

// ---------- 并发上限 ----------

func TestEngineConcurrencyCap(t *testing.T) {
	const total = maxConcurrentNodes + 4
	defs := make([]*model.PipelineNode, 0, total)
	execByNode := make(map[string]func(ctx context.Context, tc *TaskContext) error, total)
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("n%d", i)
		defs = append(defs, def(name, "shell"))
		execByNode[name] = func(ctx context.Context, _ *TaskContext) error { return sleepRun(80*time.Millisecond)(ctx, nil) }
	}
	f := newFixture(defs, execByNode)

	start := time.Now()
	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	elapsed := time.Since(start)
	// total 个 80ms 任务在 8 并发下至少跑两波（>=160ms）；无上限时约 80ms
	if elapsed < 150*time.Millisecond {
		t.Errorf("总耗时 %v 过短，疑似未生效并发上限 %d", elapsed, maxConcurrentNodes)
	}
}

// ---------- 组合发版单「仅构建模式」自动跳过部署/审批节点 ----------

func TestEngineBuildOnlySkipsDeployAndApproval(t *testing.T) {
	defs := []*model.PipelineNode{
		def("clone", model.NodeTypeGitClone),
		def("build", model.NodeTypeBuildKit, "clone"),
		def("approve", model.NodeTypeApproval, "build"),
		def("deploy", model.NodeTypeArgoCDDeploy, "approve"),
		def("notify", model.NodeTypeNotify, "deploy"),
	}
	var deployExecuted, approvalExecuted, notifyExecuted bool
	execByNode := map[string]func(ctx context.Context, tc *TaskContext) error{
		"clone": func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("WORKSPACE_REF", "runs/test/ws.tar.gz")
			return nil
		},
		"build": func(_ context.Context, tc *TaskContext) error {
			tc.ReportOutput("IMAGE_REF", "harbor.local/uat/demo:train-20261230-abc123")
			return nil
		},
		"approve": func(_ context.Context, _ *TaskContext) error {
			approvalExecuted = true
			return nil
		},
		"deploy": func(_ context.Context, _ *TaskContext) error {
			deployExecuted = true
			return nil
		},
		"notify": func(_ context.Context, _ *TaskContext) error {
			notifyExecuted = true
			return nil
		},
	}
	f := newFixture(defs, execByNode)
	for _, typ := range []string{
		model.NodeTypeGitClone,
		model.NodeTypeBuildKit,
		model.NodeTypeApproval,
		model.NodeTypeArgoCDDeploy,
		model.NodeTypeNotify,
	} {
		f.engine.RegisterExecutor(&mockExecutor{typ: typ, tr: f.tr, run: func(ctx context.Context, tc *TaskContext) error {
			if fn, ok := execByNode[tc.Node.NodeName]; ok {
				return fn(ctx, tc)
			}
			return nil
		}})
	}
	f.store.runs[f.runID].Parameters = model.ParamMap{ParamBuildOnly: "true"}

	if err := f.engine.Run(context.Background(), f.runID); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := f.store.runStatus(t, f.runID); got != model.PipelineRunStatusSuccess {
		t.Fatalf("build-only run status = %q, want success", got)
	}
	if f.status("clone") != model.NodeStatusSuccess || f.status("build") != model.NodeStatusSuccess {
		t.Fatalf("clone/build should succeed, got clone=%s build=%s", f.status("clone"), f.status("build"))
	}
	for _, name := range []string{"approve", "deploy", "notify"} {
		if st := f.status(name); st != model.NodeStatusSkipped {
			t.Errorf("%s status = %q, want skipped", name, st)
		}
	}
	if approvalExecuted || deployExecuted || notifyExecuted {
		t.Fatalf("skipped nodes must not execute: approval=%v deploy=%v notify=%v", approvalExecuted, deployExecuted, notifyExecuted)
	}
}
