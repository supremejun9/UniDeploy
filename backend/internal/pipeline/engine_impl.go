package pipeline

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// engine Engine 接口的默认实现：只做加载校验、执行器注册表与取消注册表管理，
// 调度细节内聚在 scheduler。
type engine struct {
	store RunStore
	sink  RunEventSink

	mu        sync.RWMutex
	executors map[string]TaskExecutor
	cancels   map[uuid.UUID]context.CancelFunc // 活跃运行 → 一键取消函数
}

// NewEngine 构造调度引擎；store 与 sink 由接线层提供（repository / eventbus 适配）
func NewEngine(store RunStore, sink RunEventSink) Engine {
	return &engine{
		store:     store,
		sink:      sink,
		executors: make(map[string]TaskExecutor),
		cancels:   make(map[uuid.UUID]context.CancelFunc),
	}
}

// RegisterExecutor 按 Type() 注册执行器，后注册覆盖先注册
func (e *engine) RegisterExecutor(executor TaskExecutor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.executors[executor.Type()] = executor
}

func (e *engine) Run(ctx context.Context, runID uuid.UUID) error {
	run, defs, runNodes, err := e.store.LoadRunGraph(ctx, runID)
	if err != nil {
		return err
	}
	// 仅 pending（首次执行）与 running（重放恢复）可跑
	if run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning {
		return fmt.Errorf("%w: run %s 状态为 %q", ErrRunNotRunnable, runID, run.Status)
	}
	graph, err := BuildGraph(defs)
	if err != nil {
		// 图非法（触发前预检被绕过）：落终态防止 run 悬挂，错误原样上抛
		_ = e.store.FinishRun(context.WithoutCancel(ctx), runID, model.PipelineRunStatusFailed)
		return err
	}
	if run.Status == model.PipelineRunStatusPending {
		if err := e.store.MarkRunStarted(ctx, runID, time.Now()); err != nil {
			return err
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	e.mu.Lock()
	e.cancels[runID] = cancel
	executors := make(map[string]TaskExecutor, len(e.executors))
	maps.Copy(executors, e.executors) // Run 期注册表快照，调度器无锁读
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		delete(e.cancels, runID)
		e.mu.Unlock()
	}()

	s := newScheduler(e.store, e.sink, executors, run, graph, runNodes, runCtx, cancel)
	return s.runLoop()
}

// Cancel 请求取消运行：在跑节点经 ctx 传递转 aborted，未跑节点级联 skipped。
// 异步生效，Run 自行收尾聚合；运行不在进行中时返回 ErrRunNotFound
func (e *engine) Cancel(_ context.Context, runID uuid.UUID) error {
	e.mu.RLock()
	cancel, ok := e.cancels[runID]
	e.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: run %s 未在运行", ErrRunNotFound, runID)
	}
	cancel()
	return nil
}

// scheduler 单次运行的调度状态机：内存态是唯一真相源，落库跟随内存态。
// 持锁约定：mu 保护 indegree/nodeStatus/outputs/终态标记与 spawn；
// 所有 store/sink I/O 一律在锁外执行
type scheduler struct {
	store     RunStore
	sink      RunEventSink
	executors map[string]TaskExecutor
	run       *model.PipelineRun
	graph     *Graph
	nodeRun   map[string]*model.PipelineRunNode // node_name → 运行时行
	runID     uuid.UUID
	nodeRunID map[string]uuid.UUID
	baseVars  map[string]string // run.Parameters（含 pipeline.variables 合并结果）

	mu         sync.Mutex
	indegree   map[string]int           // 运行态入度（Graph.Indegree 的拷贝）
	nodeStatus map[string]string        // node_name → 内存状态
	outputs    map[string]model.JSONMap // 已成功节点的产出，供后继 Variables 合并
	hasFailed  bool
	hasAborted bool

	// logMu/logBufs 节点日志缓冲（独立锁：高频写日志不与调度状态互斥）
	logMu   sync.Mutex
	logBufs map[uuid.UUID]*logBuf

	wg     sync.WaitGroup
	runCtx context.Context
	cancel context.CancelFunc
}

func newScheduler(
	store RunStore,
	sink RunEventSink,
	executors map[string]TaskExecutor,
	run *model.PipelineRun,
	graph *Graph,
	runNodes []*model.PipelineRunNode,
	runCtx context.Context,
	cancel context.CancelFunc,
) *scheduler {
	runID := uuid.MustParse(run.ID)
	nodeRun := make(map[string]*model.PipelineRunNode, len(runNodes))
	nodeRunID := make(map[string]uuid.UUID, len(runNodes))
	for _, rn := range runNodes {
		nodeRun[rn.NodeName] = rn
		nodeRunID[rn.NodeName] = uuid.MustParse(rn.ID)
	}
	baseVars := make(map[string]string, len(run.Parameters))
	for k, v := range run.Parameters {
		baseVars[k] = v
	}
	indegree := make(map[string]int, len(graph.Indegree))
	maps.Copy(indegree, graph.Indegree)
	status := make(map[string]string, len(runNodes))
	for _, rn := range runNodes {
		status[rn.NodeName] = model.NodeStatusPending
	}
	return &scheduler{
		store:      store,
		sink:       sink,
		executors:  executors,
		run:        run,
		graph:      graph,
		nodeRun:    nodeRun,
		runID:      runID,
		nodeRunID:  nodeRunID,
		baseVars:   baseVars,
		indegree:   indegree,
		nodeStatus: status,
		outputs:    make(map[string]model.JSONMap),
		logBufs:    make(map[uuid.UUID]*logBuf),
		runCtx:     runCtx,
		cancel:     cancel,
	}
}

// runLoop 调度主循环：播下根节点 → 等全部节点终态 → 聚合 run 终态
func (s *scheduler) runLoop() error {
	// 收尾 I/O 不随外部取消中断：日志与终态落库用不可取消的派生 ctx
	s.mu.Lock()
	for _, root := range s.graph.Roots {
		s.spawnLocked(root.NodeName)
	}
	s.mu.Unlock()

	s.wg.Wait()

	s.mu.Lock()
	final := model.PipelineRunStatusSuccess
	switch {
	case s.hasFailed:
		final = model.PipelineRunStatusFailed
	case s.hasAborted:
		final = model.PipelineRunStatusAborted
	}
	s.mu.Unlock()
	return s.store.FinishRun(context.WithoutCancel(s.runCtx), s.runID, final)
}

// spawnLocked 就绪节点转 running 并起 goroutine；调用方必须持有 s.mu。
// 内存置 running 后调度入口即关闭：该节点不会再被 skip，只能经执行返回转终态
func (s *scheduler) spawnLocked(name string) {
	s.nodeStatus[name] = model.NodeStatusRunning
	s.wg.Add(1)
	go s.executeNode(name)
}

func (s *scheduler) executeNode(name string) {
	defer s.wg.Done()
	node, _ := s.graph.Node(name)
	nodeRunID := s.nodeRunID[name]
	startedAt := time.Now()
	ctx := context.WithoutCancel(s.runCtx)

	_ = s.store.UpdateNodeStatus(ctx, nodeRunID, model.NodeStatusRunning, &startedAt, nil, "")
	s.sink.NodeStatusChanged(ctx, s.runID, nodeRunID, model.NodeStatusRunning)

	execErr, externalRef, outputs := s.runExecutor(node, nodeRunID)

	status := s.resolveTerminal(execErr)
	finishedAt := time.Now()
	_ = s.store.UpdateNodeStatus(ctx, nodeRunID, status, &startedAt, &finishedAt, externalRef)
	if status == model.NodeStatusSuccess && len(outputs) > 0 {
		_ = s.store.SaveNodeOutputs(ctx, nodeRunID, outputs)
	}
	if status == model.NodeStatusFailed && execErr != nil {
		// 失败原因进节点日志（独立日志流可回看）；FailureDetail 落库归 repository 阶段
		s.bufferNodeLog(nodeRunID, "[失败] "+execErr.Error())
	}
	// 终态强制刷盘：缓冲日志一次 UPDATE 落库，历史回看完整
	s.flushNodeLog(ctx, nodeRunID)
	s.sink.NodeStatusChanged(ctx, s.runID, nodeRunID, status)

	var toSkip []string
	s.mu.Lock()
	s.nodeStatus[name] = status
	switch status {
	case model.NodeStatusSuccess:
		if len(outputs) > 0 {
			s.outputs[name] = outputs
		}
		// 后继入度递减，归零即调度；已被 skip/abort 波及的后继不再动
		for _, succ := range s.graph.Children[name] {
			if isTerminal(s.nodeStatus[succ]) {
				continue
			}
			s.indegree[succ]--
			if s.indegree[succ] == 0 {
				s.spawnLocked(succ)
			}
		}
	case model.NodeStatusFailed:
		s.hasFailed = true
		s.cancel() // fail-fast：掐断其余在跑节点
		toSkip = s.collectSkippableLocked(name)
	case model.NodeStatusAborted:
		s.hasAborted = true
		toSkip = s.collectSkippableLocked(name)
	}
	s.mu.Unlock()

	// 状态在锁内已定死，此处仅持久化广播，无竞态
	for _, skipped := range toSkip {
		id := s.nodeRunID[skipped]
		now := finishedAt
		_ = s.store.UpdateNodeStatus(ctx, id, model.NodeStatusSkipped, nil, &now, "")
		s.sink.NodeStatusChanged(ctx, s.runID, id, model.NodeStatusSkipped)
	}
}

// runExecutor 定位执行器并运行；未注册类型按 failed 处理
func (s *scheduler) runExecutor(node *model.PipelineNode, nodeRunID uuid.UUID) (execErr error, externalRef string, outputs model.JSONMap) {
	exec, ok := s.executors[node.NodeType]
	if !ok {
		return fmt.Errorf("未注册节点类型 %q 的执行器", node.NodeType), "", nil
	}
	outputs = model.JSONMap{}
	taskCtx := &TaskContext{
		RunID:        s.runID,
		NodeRunID:    nodeRunID,
		Node:         node,
		Variables:    s.buildVariables(node),
		ReportStatus: s.reportStatusFunc(nodeRunID),
		WriteLog:     s.writeLogFunc(nodeRunID),
		SetExternalRef: func(ref string) {
			externalRef = ref
			_ = s.store.UpdateNodeStatus(context.WithoutCancel(s.runCtx), nodeRunID, model.NodeStatusRunning, nil, nil, ref)
		},
		ReportOutput: func(key, value string) { outputs[key] = value },
	}
	return exec.Execute(s.runCtx, taskCtx), externalRef, outputs
}

// buildVariables 合并变量：基底（全局变量+触发参数）→ 直接前置 outputs（覆盖同名键）
func (s *scheduler) buildVariables(node *model.PipelineNode) map[string]string {
	vars := make(map[string]string, len(s.baseVars))
	maps.Copy(vars, s.baseVars)
	s.mu.Lock()
	for _, dep := range node.DependsOn {
		for k, v := range s.outputs[dep] {
			vars[k] = fmt.Sprintf("%v", v)
		}
	}
	s.mu.Unlock()
	return vars
}

// logFlushLines 节点日志缓冲阈值：达到即刷盘一次（终态强制刷盘另计）。
// 写库频率从"每行一 UPDATE"降为"每 N 行一 UPDATE"，避免高频日志打爆 PG
const logFlushLines = 50

// logBuf 单节点日志缓冲
type logBuf struct {
	lines []string
}

func (s *scheduler) reportStatusFunc(nodeRunID uuid.UUID) func(status string) {
	return func(status string) {
		ctx := context.WithoutCancel(s.runCtx)
		_ = s.store.UpdateNodeStatus(ctx, nodeRunID, status, nil, nil, "")
		s.sink.NodeStatusChanged(ctx, s.runID, nodeRunID, status)
	}
}

func (s *scheduler) writeLogFunc(nodeRunID uuid.UUID) func(content string) {
	return func(content string) {
		ctx := context.WithoutCancel(s.runCtx)
		line := fmt.Sprintf("[%s] %s", time.Now().Format("2006-01-02 15:04:05"), content)
		// SSE 实时推送不缓冲（前端日志流实时性优先）；落库走缓冲合并刷盘，
		// 历史回看由终态强制 flush 兜底完整
		s.sink.LogAppended(ctx, s.runID, nodeRunID, line)
		if s.bufferNodeLog(nodeRunID, line) {
			s.flushNodeLog(ctx, nodeRunID)
		}
	}
}

// bufferNodeLog 追加一行到节点日志缓冲；返回是否达到刷盘阈值
func (s *scheduler) bufferNodeLog(nodeRunID uuid.UUID, line string) bool {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	buf := s.logBufs[nodeRunID]
	if buf == nil {
		buf = &logBuf{}
		s.logBufs[nodeRunID] = buf
	}
	buf.lines = append(buf.lines, line)
	return len(buf.lines) >= logFlushLines
}

// flushNodeLog 将缓冲批次拼段一次 UPDATE 落库（批次自带换行结尾）；
// 空缓冲幂等。与调度锁分离：高频写日志不与 spawn/终态互斥
func (s *scheduler) flushNodeLog(ctx context.Context, nodeRunID uuid.UUID) {
	s.logMu.Lock()
	buf := s.logBufs[nodeRunID]
	if buf == nil || len(buf.lines) == 0 {
		s.logMu.Unlock()
		return
	}
	batch := strings.Join(buf.lines, "\n") + "\n"
	buf.lines = buf.lines[:0]
	s.logMu.Unlock()
	_ = s.store.AppendNodeLog(ctx, nodeRunID, batch)
}

// resolveTerminal 执行返回值 → 节点终态：nil 即成功；
// 取消（含执行器包装的 context.Canceled 与外部父 ctx 超时）即 aborted，其余 failed
func (s *scheduler) resolveTerminal(execErr error) string {
	if execErr == nil {
		return model.NodeStatusSuccess
	}
	if errors.Is(execErr, context.Canceled) || s.runCtx.Err() != nil {
		return model.NodeStatusAborted
	}
	return model.NodeStatusFailed
}

// collectSkippableLocked 级联收集下游可跳过节点：仅内存态 pending 的会标 skipped；
// running 的交给取消路径转 aborted，终态的不动。调用方必须持有 s.mu
func (s *scheduler) collectSkippableLocked(from string) []string {
	queue := append([]string(nil), s.graph.Children[from]...)
	skipped := make([]string, 0)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if s.nodeStatus[name] != model.NodeStatusPending {
			continue
		}
		s.nodeStatus[name] = model.NodeStatusSkipped
		skipped = append(skipped, name)
		queue = append(queue, s.graph.Children[name]...)
	}
	return skipped
}

func isTerminal(status string) bool {
	switch status {
	case model.NodeStatusSuccess, model.NodeStatusFailed, model.NodeStatusAborted, model.NodeStatusSkipped:
		return true
	}
	return false
}
