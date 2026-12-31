package pipeline

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
)

// engine Engine 接口的默认实现：只做加载校验、执行器注册表与取消注册表管理，
// 调度细节内聚在 scheduler。
type engine struct {
	store RunStore
	sink  RunEventSink
	lease LeaseConfig

	mu        sync.RWMutex
	executors map[string]TaskExecutor
	cancels   map[uuid.UUID]context.CancelFunc // 活跃运行 → 一键取消函数

	// releaser 工作区回收通道（19e）：对象存储未配置时为 nil
	releaser WorkspaceReleaser
}

// 租约生产默认值：心跳 10s、TTL 30s（≈可容忍 2 个心跳周期 DB 故障）、
// 连续 2 次续租失败即失租自杀。真实双副本演练确认前不调整
const (
	defaultHeartbeatInterval = 10 * time.Second
	defaultLeaseTTL          = 30 * time.Second
	defaultMaxMissed         = 2
)

// NewEngine 构造调度引擎；store 与 sink 由接线层提供（repository / eventbus 适配）。
// leaseCfg.Owner 留空时按引擎实例生成随机 UUID（每实例 = 一执行者身份，
// 满足跨进程唯一即可，不依赖主机名）
func NewEngine(store RunStore, sink RunEventSink, leaseCfg LeaseConfig) Engine {
	if leaseCfg.Owner == "" {
		leaseCfg.Owner = uuid.NewString()
	}
	if leaseCfg.HeartbeatInterval <= 0 {
		leaseCfg.HeartbeatInterval = defaultHeartbeatInterval
	}
	if leaseCfg.LeaseTTL <= 0 {
		leaseCfg.LeaseTTL = defaultLeaseTTL
	}
	if leaseCfg.MaxMissedHeartbeats <= 0 {
		leaseCfg.MaxMissedHeartbeats = defaultMaxMissed
	}
	return &engine{
		store:     store,
		sink:      sink,
		lease:     leaseCfg,
		executors: make(map[string]TaskExecutor),
		cancels:   make(map[uuid.UUID]context.CancelFunc),
	}
}

// SetWorkspaceReleaser 注入工作区回收通道（19e）；nil 表示对象存储未启用
func (e *engine) SetWorkspaceReleaser(releaser WorkspaceReleaser) {
	e.mu.Lock()
	e.releaser = releaser
	e.mu.Unlock()
}

// RegisterExecutor 按 Type() 注册执行器，后注册覆盖先注册
func (e *engine) RegisterExecutor(executor TaskExecutor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.executors[executor.Type()] = executor
}

func (e *engine) Run(ctx context.Context, runID uuid.UUID) error {
	// 本地执行权占位与重入拒绝同一临界区：二次 Run 不覆盖、不注销首次的取消句柄
	e.mu.Lock()
	if _, dup := e.cancels[runID]; dup {
		e.mu.Unlock()
		return fmt.Errorf("%w: run %s", ErrRunAlreadyRunning, runID)
	}
	runCtx, cancel := context.WithCancel(ctx)
	e.cancels[runID] = cancel
	executors := make(map[string]TaskExecutor, len(e.executors))
	maps.Copy(executors, e.executors) // Run 期注册表快照，调度器无锁读
	releaser := e.releaser
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		delete(e.cancels, runID)
		e.mu.Unlock()
	}()

	// Read the authoritative node/attempt snapshot only after fencing out the previous owner.
	lease, err := e.store.ClaimRun(ctx, runID, e.lease.Owner, e.lease.LeaseTTL)
	if err != nil {
		return err
	}
	run, defs, runNodes, err := e.store.LoadRunGraph(ctx, runID)
	if errors.Is(err, ErrApprovalHistoryUnverified) || errors.Is(err, ErrRunNotRunnable) || errors.Is(err, ErrRunSnapshotIncomplete) {
		if _, finishErr := e.store.FinishRun(context.WithoutCancel(ctx), runID, model.PipelineRunStatusFailed, lease); finishErr != nil {
			return errors.Join(err, finishErr)
		}
	}
	if err != nil {
		return err
	}
	if run.CancelRequested || (run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning) {
		_, err := e.store.FinishRun(context.WithoutCancel(ctx), runID, model.PipelineRunStatusAborted, lease)
		return err
	}

	graph, err := BuildGraph(defs)
	if err != nil {
		// 图非法（触发前预检被绕过）：落终态防止 run 悬挂，错误原样上抛
		_, _ = e.store.FinishRun(context.WithoutCancel(ctx), runID, model.PipelineRunStatusFailed, lease)
		return err
	}
	if err := e.store.MarkRunStarted(ctx, runID, time.Now(), lease); err != nil {
		if errors.Is(err, ErrRunCancellationRequested) {
			_, err = e.store.FinishRun(context.WithoutCancel(ctx), runID, model.PipelineRunStatusAborted, lease)
		}
		return err
	}

	// 心跳守护：续租 + 观察持久化取消。失租（他人接管 / 连续续租失败达阈值）
	// 即取消 runCtx 自杀——停止调度新节点，在跑节点收敛，落库凭 fencing 由接管方裁决
	go e.heartbeatLoop(runCtx, runID, lease)

	s := newScheduler(e.store, e.sink, executors, run, graph, runNodes, runCtx, cancel, lease, releaser)
	return s.runLoop()
}

// heartbeatLoop 周期续租：renewed=false（他人接管）或持久化取消请求 → 取消 runCtx；
// DB 错误按连续失败计数，达 MaxMissedHeartbeats 视同失租自杀（DB 不可用期间
// 绝不绕过所有权继续调度外部任务）。runCtx 结束即退出
func (e *engine) heartbeatLoop(runCtx context.Context, runID uuid.UUID, lease RunLease) {
	ticker := time.NewTicker(e.lease.HeartbeatInterval)
	defer ticker.Stop()
	misses := 0
	for {
		select {
		case <-runCtx.Done():
			return
		case <-ticker.C:
		}
		renewCtx, renewCancel := context.WithTimeout(runCtx, e.lease.HeartbeatInterval)
		renewed, cancelRequested, err := e.store.RenewRunLease(renewCtx, runID, lease, e.lease.LeaseTTL)
		renewCancel()
		switch {
		case err != nil:
			// DB 错误与「失租」区别对待：计数容忍短故障，达阈值视同失租自杀
			misses++
			if misses >= e.lease.MaxMissedHeartbeats {
				e.cancelRun(runID)
				return
			}
		case !renewed:
			// 失租：他人已接管，本实例立即退出调度
			e.cancelRun(runID)
			return
		case cancelRequested:
			// 持久化取消请求（可能来自其他副本）：取消运行，引擎以 aborted 收敛，
			// FinishRun 时清 cancel_requested 位
			e.cancelRun(runID)
			return
		default:
			misses = 0
		}
	}
}

// lookupCancel / cancelRun 经注册表触发 run 取消（心跳守护不直接持有 cancel 闭包：
// 注册表是唯一事实源，Run 退出时的 defer delete 与此天然互斥）
func (e *engine) lookupCancel(runID uuid.UUID) (context.CancelFunc, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	cancel, ok := e.cancels[runID]
	return cancel, ok
}

func (e *engine) cancelRun(runID uuid.UUID) {
	if cancel, ok := e.lookupCancel(runID); ok {
		cancel()
	}
}

// Cancel 请求取消运行：在跑节点经 ctx 传递转 aborted，未跑节点级联 skipped。
// 异步生效，Run 自行收尾聚合；运行不在本实例进行中时返回 ErrRunNotFound
// （跨副本取消由持久化 cancel_requested + owner 心跳观察承担，不经此路径）
func (e *engine) Cancel(_ context.Context, runID uuid.UUID) error {
	cancel, ok := e.lookupCancel(runID)
	if !ok {
		return fmt.Errorf("%w: run %s 未在运行", ErrRunNotFound, runID)
	}
	cancel()
	return nil
}

// maxConcurrentNodes 单 run 同时在跑节点上限：无节流时根层/宽层会瞬时拉起
// 大量并发 Job 压垮集群与 API Server，超出部分在信号量上排队
const maxConcurrentNodes = 8

// 节点状态/产出落库重试：DB 是恢复真相源，瞬时抖动重试消化，持续失败走 failpath
const (
	nodePersistAttempts      = 3
	nodePersistRetryInterval = 100 * time.Millisecond
)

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
	lease     RunLease          // 租约凭据：全部落库经它 fencing，失租即 0 行
	sem       chan struct{}     // 并发在跑节点上限

	mu         sync.Mutex
	indegree   map[string]int           // 运行态入度（Graph.Indegree 的拷贝）
	nodeStatus map[string]string        // node_name → 内存状态
	outputs    map[string]model.JSONMap // 已成功节点的产出，供后继 Variables 合并
	hasFailed  bool
	hasAborted bool

	// logMu/logBufs 节点日志缓冲（独立锁：高频写日志不与调度状态互斥）
	logMu   sync.Mutex
	logBufs map[uuid.UUID]*logBuf

	// restoredSkips 恢复即失败场景下需落库 skipped 的节点（构造期收集，runLoop 开头落库）
	restoredSkips []string

	// restoredExternal 重启前处于 running 的节点（watch goroutine 已随进程消亡，
	// 其拉起的外部资源成孤儿）：不可恢复执行器的行收集进此列表，
	// runLoop 开头凭落库 ExternalRef 统一回收
	restoredExternal []*model.PipelineRunNode

	// resumedRefs 可恢复执行器（ResourceResumer）的 running 节点：
	// node_name → 落库 ExternalRef，重跑时携入 TaskContext.ResumeRef
	//（部署记录不能回收，复用原记录继续等待终态）
	resumedRefs map[string]string

	// releaser 工作区回收通道（19e）：成功终态即时回收，失败/中止保留重试窗口
	releaser WorkspaceReleaser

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
	lease RunLease,
	releaser WorkspaceReleaser,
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
	outputs := make(map[string]model.JSONMap)
	// 恢复重放（进程重启 / running 重入）：run_nodes 已有终态为事实源——
	// success 复用产出并递减后继入度；failed/aborted 标记聚合终态；
	// skipped 保持；pending/running（重启前在跑或未跑）重置 pending 重跑
	restoredFailed := false
	restoredAborted := false
	var restoredExternal []*model.PipelineRunNode
	var resumedRefs map[string]string
	for _, rn := range runNodes {
		name := rn.NodeName
		switch rn.Status {
		case model.NodeStatusSuccess, model.NodeStatusWarning:
			status[name] = rn.Status
			if len(rn.Outputs) > 0 {
				out := model.JSONMap{}
				for k, v := range rn.Outputs {
					out[k] = v
				}
				outputs[name] = out
			}
			for _, succ := range graph.Children[name] {
				indegree[succ]--
			}
		case model.NodeStatusFailed:
			status[name] = model.NodeStatusFailed
			restoredFailed = true
		case model.NodeStatusAborted:
			status[name] = model.NodeStatusAborted
			restoredAborted = true
		case model.NodeStatusSkipped:
			status[name] = model.NodeStatusSkipped
			if mode, _ := rn.Outputs["__skip_mode"].(string); mode == "pass_through" {
				for _, succ := range graph.Children[name] {
					indegree[succ]--
				}
			}
		case model.NodeStatusRunning:
			// 重启前在跑：按执行器恢复能力分流——可恢复执行器（部署类，
			// 外部资源不能回收重跑）携 ResumeRef 重跑复用原资源；
			// 其余（Job 类）回收孤儿外部资源后重跑
			status[name] = model.NodeStatusPending
			if rn.ExternalRef != "" && executorResumable(executors, rn.NodeType) {
				if resumedRefs == nil {
					resumedRefs = make(map[string]string)
				}
				resumedRefs[name] = rn.ExternalRef
			} else {
				restoredExternal = append(restoredExternal, rn)
			}
		default:
			status[name] = model.NodeStatusPending
		}
	}
	s := &scheduler{
		store:            store,
		sink:             sink,
		executors:        executors,
		run:              run,
		graph:            graph,
		nodeRun:          nodeRun,
		runID:            runID,
		nodeRunID:        nodeRunID,
		baseVars:         baseVars,
		lease:            lease,
		sem:              make(chan struct{}, maxConcurrentNodes),
		indegree:         indegree,
		nodeStatus:       status,
		outputs:          outputs,
		logBufs:          make(map[uuid.UUID]*logBuf),
		restoredExternal: restoredExternal,
		resumedRefs:      resumedRefs,
		releaser:         releaser,
		runCtx:           runCtx,
		cancel:           cancel,
	}
	// 恢复时已有失败/中止：fail-fast 语义下 run 注定失败收敛，
	// 不再启动任何新节点——剩余 pending 全部级联 skip 并落库
	if restoredFailed || restoredAborted {
		s.hasFailed = restoredFailed
		s.hasAborted = restoredAborted
		s.restoredSkips = s.collectRestoredSkipsLocked()
	}
	return s
}

// executorResumable 节点类型的执行器是否支持凭 ResumeRef 恢复
// （未注册或未实现 ResourceResumer 一律按不可恢复处理）
func executorResumable(executors map[string]TaskExecutor, nodeType string) bool {
	exec, ok := executors[nodeType]
	if !ok {
		return false
	}
	resumer, ok := exec.(ResourceResumer)
	return ok && resumer.Resumable()
}

// cancelRestoredExternal 恢复重放前置：凭落库 ExternalRef 经执行器统一 Cancel
// 接口回收重启前拉起的孤儿外部资源。执行器未注册或未实现接口时静默跳过
// （资源由 TTL/Deadline 兜底回收）；回收动作经 WriteLog 进节点日志留痕
func (s *scheduler) cancelRestoredExternal(ctx context.Context) {
	for _, rn := range s.restoredExternal {
		if rn.ExternalRef == "" {
			continue
		}
		node, _ := s.graph.Node(rn.NodeName)
		if node == nil {
			continue
		}
		exec, ok := s.executors[node.NodeType]
		if !ok {
			continue
		}
		canceler, ok := exec.(ResourceCanceler)
		if !ok {
			continue
		}
		nodeRunID := s.nodeRunID[rn.NodeName]
		canceler.CancelExternal(ctx, &TaskContext{
			RunID:     s.runID,
			NodeRunID: nodeRunID,
			Node:      node,
			WriteLog:  s.writeLogFunc(nodeRunID),
		}, rn.ExternalRef)
	}
}

// collectRestoredSkipsLocked 恢复即失败场景：BFS 收集全部仍 pending 的节点置 skipped。
// 与运行期不同，这里不限失败节点的下游——进程重启前 fail-fast 已掐断全图，
// 独立分支的在跑节点同样死掉了，没有值得继续执行的分支。调用方持有 s.mu
func (s *scheduler) collectRestoredSkipsLocked() []string {
	skipped := make([]string, 0)
	for _, node := range s.graph.Nodes {
		if s.nodeStatus[node.NodeName] != model.NodeStatusPending {
			continue
		}
		s.nodeStatus[node.NodeName] = model.NodeStatusSkipped
		skipped = append(skipped, node.NodeName)
	}
	return skipped
}

// runLoop 调度主循环：播下根节点 → 等全部节点终态 → 聚合 run 终态
func (s *scheduler) runLoop() error {
	// 收尾 I/O 不随外部取消中断：日志与终态落库用不可取消的派生 ctx
	ctx := context.WithoutCancel(s.runCtx)
	// 恢复前置：重启前 running 节点的孤儿外部资源先统一回收（4.3），
	// 再进入收敛或重跑路径
	s.cancelRestoredExternal(ctx)
	// 恢复即失败：重启前 run 已被 fail-fast 掐断，直接收敛，不再启动新节点
	if s.hasFailed || s.hasAborted {
		now := time.Now()
		s.mu.Lock()
		restored := append([]string(nil), s.restoredSkips...)
		s.mu.Unlock()
		for _, name := range restored {
			id := s.nodeRunID[name]
			_ = s.store.UpdateNodeStatus(ctx, id, model.NodeStatusSkipped, nil, &now, "", s.lease)
		}
		final := model.PipelineRunStatusAborted
		if s.hasFailed {
			final = model.PipelineRunStatusFailed
		}
		_, err := s.store.FinishRun(ctx, s.runID, final, s.lease)
		return err
	}

	s.mu.Lock()
	for _, root := range s.graph.Roots {
		// 重试/恢复场景下根节点可能已 success/skipped，仅播仍 pending 的
		if s.nodeStatus[root.NodeName] == model.NodeStatusPending {
			s.spawnLocked(root.NodeName)
		}
	}
	// 恢复场景：非根节点的入度可能因上游 success 恢复而已归零，
	// 但它们不在 Roots 里——补扫一次防漏调度
	for _, node := range s.graph.Nodes {
		if s.nodeStatus[node.NodeName] == model.NodeStatusPending && s.indegree[node.NodeName] == 0 {
			s.spawnLocked(node.NodeName)
		}
	}
	s.mu.Unlock()

	s.wg.Wait()

	s.mu.Lock()
	final := model.PipelineRunStatusSuccess
	switch {
	case s.hasFailed:
		final = model.PipelineRunStatusFailed
	case s.hasAborted || s.runCtx.Err() != nil:
		final = model.PipelineRunStatusAborted
	}
	s.mu.Unlock()
	committed, err := s.store.FinishRun(ctx, s.runID, final, s.lease)
	if err != nil {
		return err
	}
	if committed == model.PipelineRunStatusSuccess {
		s.releaseWorkspace()
	}
	return nil
}

// releaseWorkspace 成功终态即时回收工作区对象（19e）：成功 run 不可重试，
// 上游产出已无消费者。失败/中止不在此回收——重试会复用成功 git_clone 节点的
// 产出（source=upstream 构建需重新下载 ws.tar.gz），保留至补偿 GC 的重试窗口结束。
// 回收失败只记日志（对象成为孤儿，周期 GC 按 finished_at 重试），不影响 run 终态
func (s *scheduler) releaseWorkspace() {
	if s.releaser == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.runCtx), 30*time.Second)
	defer cancel()
	if err := s.releaser.ReleaseWorkspace(ctx, s.runID); err != nil {
		logger.L.Warn("运行成功但工作区回收失败，等待补偿 GC 重试",
			zap.String("run_id", s.runID.String()), zap.Error(err))
	}
}

// spawnLocked 就绪节点转 running 并起 goroutine；调用方必须持有 s.mu。
// 内存置 running 后调度入口即关闭：该节点不会再被 skip，只能经执行返回转终态
func (s *scheduler) spawnLocked(name string) {
	s.nodeStatus[name] = model.NodeStatusRunning
	s.wg.Add(1)
	go s.executeNode(name)
}

// ParamBuildOnly 组合发版单「先构建再按波次发」模式注入的触发参数键。
// 当值为 "true" 时，DAG 引擎跳过部署节点（argocd_deploy / ssh_deploy）及下游审批/通知节点，
// 仅产出镜像制品（如 buildkit 的 IMAGE_REF），由组合发版单按波次统一创建部署记录。
const ParamBuildOnly = "UNIDEPLOY_BUILD_ONLY"

func (s *scheduler) isBuildOnlyMode() bool {
	return strings.EqualFold(strings.TrimSpace(s.baseVars[ParamBuildOnly]), "true")
}

func (s *scheduler) hasDownstreamNodeType(startName, targetType string) bool {
	if s.graph == nil {
		return false
	}
	visited := make(map[string]struct{})
	queue := append([]string(nil), s.graph.Children[startName]...)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if _, seen := visited[cur]; seen {
			continue
		}
		visited[cur] = struct{}{}
		if n, ok := s.graph.Node(cur); ok && n != nil && n.NodeType == targetType {
			return true
		}
		queue = append(queue, s.graph.Children[cur]...)
	}
	return false
}

func (s *scheduler) shouldSkipInBuildOnly(node *model.PipelineNode) bool {
	if !s.isBuildOnlyMode() || node == nil {
		return false
	}
	switch node.NodeType {
	case model.NodeTypeArgoCDDeploy, model.NodeTypeSSHDeploy,
		model.NodeTypeMurphySecScan, model.NodeTypeCodeQLScan, model.NodeTypeSonarQubeScan:
		return true
	case model.NodeTypeApproval:
		// 仅跳过构建后、部署前的审批节点；若审批之后仍有 buildkit 构建节点则保留
		return !s.hasDownstreamNodeType(node.NodeName, model.NodeTypeBuildKit)
	default:
		return false
	}
}

func (s *scheduler) executeNode(name string) {
	defer s.wg.Done()
	// 并发节流：超过 maxConcurrentNodes 的就绪节点在信号量排队
	s.sem <- struct{}{}
	defer func() { <-s.sem }()

	node, _ := s.graph.Node(name)
	nodeRunID := s.nodeRunID[name]
	startedAt := time.Now()
	ctx := context.WithoutCancel(s.runCtx)
	if s.runCtx.Err() != nil {
		// spawnLocked 已把内存态置 running，但取消先于本 goroutine 落库：
		// 仍按 aborted 落库，避免 DB 停留 pending 与内存语义不一致，
		// 也防止恢复扫描把已被 fail-fast 掐断的节点当成未执行重跑
		now := time.Now()
		_ = s.persistNodeStatus(ctx, nodeRunID, model.NodeStatusAborted, nil, &now, "")
		return
	}

	if s.shouldSkipInBuildOnly(node) {
		finishedAt := time.Now()
		s.bufferNodeLog(nodeRunID, "[仅构建模式] 组合发版单构建阶段自动跳过部署/审批节点，构建产物将由发版单按波次统一发布")
		s.flushNodeLog(ctx, nodeRunID)
		if err := s.persistNodeStatus(ctx, nodeRunID, model.NodeStatusSkipped, nil, &finishedAt, ""); err != nil {
			if isFencedNodeWrite(err) {
				s.cancel()
				return
			}
			s.failNodeBeforeExecute(name, nodeRunID, ctx, startedAt,
				fmt.Errorf("仅构建模式跳过节点状态落库失败: %w", err))
			return
		}
		s.mu.Lock()
		s.nodeStatus[name] = model.NodeStatusSkipped
		toSkip := s.collectSkippableLocked(name)
		s.mu.Unlock()
		for _, skipped := range toSkip {
			_ = s.store.UpdateNodeStatus(ctx, s.nodeRunID[skipped], model.NodeStatusSkipped, nil, &finishedAt, "", s.lease)
		}
		return
	}

	// 条件直通跳过（pass-through skip）：在置 running 前判定（如未开启 CodeQL 或紧急跳过安全扫描），
	// 原子置 skipped 并放行下游节点入度，使汇合节点（如 SonarQube）不被级联阻塞
	if node != nil {
		if condVars, varErr := s.buildVariables(node); varErr == nil {
			if skip, reason := evaluateNodeSkipCondition(node, condVars); skip {
				finishedAt := time.Now()
				line := fmt.Sprintf("[%s] [条件跳过] %s", finishedAt.Format("2006-01-02 15:04:05Z07:00"), RedactLine(reason))
				s.sink.LogAppended(ctx, s.runID, nodeRunID, line)
				s.bufferNodeLog(nodeRunID, line)
				s.flushNodeLog(ctx, nodeRunID)
				if err := s.persistSkipPassThrough(ctx, nodeRunID, reason, finishedAt); err != nil {
					if isFencedNodeWrite(err) {
						s.cancel()
						return
					}
					s.failNodeBeforeExecute(name, nodeRunID, ctx, startedAt,
						fmt.Errorf("条件跳过节点状态落库失败: %w", err))
					return
				}
				s.mu.Lock()
				s.nodeStatus[name] = model.NodeStatusSkipped
				s.outputs[name] = model.JSONMap{
					"__skip_mode":   "pass_through",
					"__skip_reason": reason,
				}
				for _, succ := range s.graph.Children[name] {
					if isTerminal(s.nodeStatus[succ]) {
						continue
					}
					s.indegree[succ]--
					if s.indegree[succ] == 0 {
						s.spawnLocked(succ)
					}
				}
				s.mu.Unlock()
				return
			}
		}
	}

	// 状态落库失败即拒绝执行：DB 是恢复的真相源，跟踪断裂时执行副作用节点，
	// 重启恢复会重跑已执行节点（如重复 deploy）；恢复侧以 DB 态为准
	if err := s.persistNodeStatus(ctx, nodeRunID, model.NodeStatusRunning, &startedAt, nil, ""); err != nil {
		if isFencedNodeWrite(err) {
			s.cancel()
		} else {
			s.failNodeBeforeExecute(name, nodeRunID, ctx, startedAt,
				fmt.Errorf("节点状态落库失败，拒绝执行: %w", err))
		}
		return
	}

	// 节点级超时：config.timeout_seconds > 0 时生效；留空由执行器各自默认兜底
	execCtx := s.runCtx
	if node != nil && node.TimeoutSeconds != nil && *node.TimeoutSeconds > 0 {
		var timeoutCancel context.CancelFunc
		execCtx, timeoutCancel = context.WithTimeout(s.runCtx, time.Duration(*node.TimeoutSeconds)*time.Second)
		defer timeoutCancel()
	}

	execErr, externalRef, outputs := s.runExecutorSafe(node, nodeRunID, execCtx)

	status := s.resolveTerminal(execErr)
	finishedAt := time.Now()
	// 告警放行节点把脱敏后的告警详情写入内部元数据键 __warning_reason（__ 前缀自动跳过上游变量冲突检测），
	// 供运行检查器直接展示具体告警原因而无需人工翻日志
	if status == model.NodeStatusWarning && execErr != nil {
		if outputs == nil {
			outputs = model.JSONMap{}
		}
		outputs["__warning_reason"] = RedactLine(execErr.Error())
	}
	// 先存产出后落终态：产出写失败时节点落 failed（DB 可重置重跑、产出可再生成），
	// 若顺序颠倒则 DB 已 success/warning 而产出缺失，重试将跳过本节点、下游变量静默为空
	if (status == model.NodeStatusSuccess || status == model.NodeStatusWarning) && len(outputs) > 0 {
		if err := s.persistNodeOutputs(ctx, nodeRunID, outputs); err != nil {
			if isFencedNodeWrite(err) {
				s.cancel()
				s.flushNodeLog(ctx, nodeRunID)
				return
			}
			execErr = fmt.Errorf("节点产出落库失败: %w", err)
			status = model.NodeStatusFailed
		}
	}
	persistErr := s.persistNodeStatus(ctx, nodeRunID, status, &startedAt, &finishedAt, externalRef)
	if isFencedNodeWrite(persistErr) {
		// FinishRun reads the committed decision; never replace it with a local failure.
		s.cancel()
		s.flushNodeLog(ctx, nodeRunID)
		return
	}
	if persistErr != nil {
		execErr = fmt.Errorf("节点终态落库失败: %w", persistErr)
		status = model.NodeStatusFailed
	}
	if status == model.NodeStatusFailed && execErr != nil {
		s.bufferNodeLog(nodeRunID, RedactLine("[失败] "+execErr.Error()))
	} else if status == model.NodeStatusWarning && execErr != nil {
		line := fmt.Sprintf("[%s] %s", finishedAt.Format("2006-01-02 15:04:05Z07:00"), RedactLine("[告警] "+execErr.Error()))
		s.sink.LogAppended(ctx, s.runID, nodeRunID, line)
		s.bufferNodeLog(nodeRunID, line)
	}
	s.flushNodeLog(ctx, nodeRunID)

	var toSkip []string
	s.mu.Lock()
	s.nodeStatus[name] = status
	switch status {
	case model.NodeStatusSuccess, model.NodeStatusWarning:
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

	for _, skipped := range toSkip {
		_ = s.store.UpdateNodeStatus(ctx, s.nodeRunID[skipped], model.NodeStatusSkipped, nil, &finishedAt, "", s.lease)
	}
}

func isFencedNodeWrite(err error) bool {
	return errors.Is(err, ErrLeaseLost) || errors.Is(err, ErrRunCancellationRequested) || errors.Is(err, ErrNodeStateChanged)
}

// persistNodeStatus 带重试落节点状态：DB 是恢复的真相源，瞬时抖动重试消化，
// 持续失败上抛由调用方走 failpath 显式暴露
func (s *scheduler) persistNodeStatus(ctx context.Context, nodeRunID uuid.UUID, status string, startedAt, finishedAt *time.Time, externalRef string) error {
	var err error
	for i := 0; i < nodePersistAttempts; i++ {
		if err = s.store.UpdateNodeStatus(ctx, nodeRunID, status, startedAt, finishedAt, externalRef, s.lease); err == nil {
			return nil
		}
		if isFencedNodeWrite(err) || i == nodePersistAttempts-1 {
			return err
		}
		select {
		case <-time.After(nodePersistRetryInterval):
		case <-s.runCtx.Done():
			return err
		}
	}
	return err
}

// persistNodeOutputs 带重试保存节点产出（与状态同等的恢复真相源）
func (s *scheduler) persistNodeOutputs(ctx context.Context, nodeRunID uuid.UUID, outputs model.JSONMap) error {
	var err error
	for i := 0; i < nodePersistAttempts; i++ {
		if err = s.store.SaveNodeOutputs(ctx, nodeRunID, outputs, s.lease); err == nil {
			return nil
		}
		if isFencedNodeWrite(err) || i == nodePersistAttempts-1 {
			return err
		}
		select {
		case <-time.After(nodePersistRetryInterval):
		case <-s.runCtx.Done():
			return err
		}
	}
	return err
}

// persistSkipPassThrough 带重试落库条件直通跳过状态
func (s *scheduler) persistSkipPassThrough(ctx context.Context, nodeRunID uuid.UUID, reason string, finishedAt time.Time) error {
	var err error
	for i := 0; i < nodePersistAttempts; i++ {
		if err = s.store.SkipNodePassThrough(ctx, nodeRunID, reason, finishedAt, s.lease); err == nil {
			return nil
		}
		if isFencedNodeWrite(err) || i == nodePersistAttempts-1 {
			return err
		}
		select {
		case <-time.After(nodePersistRetryInterval):
		case <-s.runCtx.Done():
			return err
		}
	}
	return err
}

// failNodeBeforeExecute 状态落库失败时的执行前失败收敛：复用既有 failed 簿记
// （fail-fast 取消 + 级联 skip），节点不执行、run 收敛 failed、原因进节点日志
func (s *scheduler) failNodeBeforeExecute(name string, nodeRunID uuid.UUID, ctx context.Context, now time.Time, persistErr error) {
	s.bufferNodeLog(nodeRunID, RedactLine("[失败] "+persistErr.Error()))
	s.flushNodeLog(ctx, nodeRunID)

	var toSkip []string
	s.mu.Lock()
	s.nodeStatus[name] = model.NodeStatusFailed
	s.hasFailed = true
	s.cancel()
	toSkip = s.collectSkippableLocked(name)
	s.mu.Unlock()

	for _, skipped := range toSkip {
		_ = s.store.UpdateNodeStatus(ctx, s.nodeRunID[skipped], model.NodeStatusSkipped, nil, &now, "", s.lease)
	}
}

// runExecutorSafe 带 panic 防护：执行器缺陷转为节点错误，不致崩整个进程
func (s *scheduler) runExecutorSafe(node *model.PipelineNode, nodeRunID uuid.UUID, execCtx context.Context) (execErr error, externalRef string, outputs model.JSONMap) {
	defer func() {
		if r := recover(); r != nil {
			execErr = fmt.Errorf("节点执行器 panic: %v\n%s", r, debug.Stack())
		}
	}()
	return s.runExecutor(node, nodeRunID, execCtx)
}

// runExecutor 定位执行器并运行；未注册类型按 failed 处理。
// execCtx 为节点级执行上下文（已挂 run 取消 + 可选节点超时）
func (s *scheduler) runExecutor(node *model.PipelineNode, nodeRunID uuid.UUID, execCtx context.Context) (execErr error, externalRef string, outputs model.JSONMap) {
	exec, ok := s.executors[node.NodeType]
	if !ok {
		return fmt.Errorf("未注册节点类型 %q 的执行器", node.NodeType), "", nil
	}
	outputs = model.JSONMap{}
	rn := s.nodeRun[node.NodeName]
	attempt := 0
	if rn != nil {
		attempt = rn.Attempt
	}
	vars, varErr := s.buildVariables(node)
	if varErr != nil {
		return varErr, "", nil
	}
	appID := ""
	envID := ""
	if s.run.Pipeline != nil {
		appID = s.run.Pipeline.ApplicationID
		envID = s.run.Pipeline.EnvID()
	}
	taskCtx := &TaskContext{
		RunID:         s.runID,
		NodeRunID:     nodeRunID,
		ApplicationID: appID,
		EnvironmentID: envID,
		Node:          node,
		Variables:     vars,
		ResumeRef:     s.resumedRefs[node.NodeName],
		Attempt:       attempt,
		Lease:         s.lease,
		WriteLog:      s.writeLogFunc(nodeRunID),
		SetExternalRef: func(ref string) {
			externalRef = ref
			if err := s.persistNodeStatus(context.WithoutCancel(s.runCtx), nodeRunID, model.NodeStatusRunning, nil, nil, ref); err != nil && !isFencedNodeWrite(err) {
				logger.L.Warn("节点外部资源引用落库失败，异常重启时将由 K8s TTL 兜底回收",
					zap.String("run_id", s.runID.String()),
					zap.String("node_run_id", nodeRunID.String()),
					zap.String("external_ref", ref),
					zap.Error(err))
			}
		},
		ReportOutput: func(key, value string) { outputs[key] = value },
	}
	return exec.Execute(execCtx, taskCtx), externalRef, outputs
}

// buildVariables 合并变量（生产就绪第 19d 项，优先级从低到高）：
// 全局变量 < 触发参数（两者在 run 创建时已合并进 baseVars）< 全部上游（传递闭包）产出。
// 闭包口径与保存期 ${VAR} 静态校验（collectVarWarnings 的上游可达闭包）一致：
// build → approval → deploy 这类中间插入节点的链路，下游同样能透传 IMAGE_REF。
// 并行上游产出同名键且值不同时显式失败，而不是按依赖顺序静默择一——
// 后者会让下游拿到不可预期的值且无法追溯来源
func (s *scheduler) buildVariables(node *model.PipelineNode) (map[string]string, error) {
	vars := make(map[string]string, len(s.baseVars))
	maps.Copy(vars, s.baseVars)
	ancestors := ancestorNames(s.graph, node.NodeName)
	// 排序保证多上游同名产出时冲突判定的确定性（冲突消息与命中方可复现）
	sort.Strings(ancestors)
	producer := map[string]string{}
	var conflict error
	s.mu.Lock()
	for _, dep := range ancestors {
		for k, v := range s.outputs[dep] {
			// 引擎内部元数据键（如 __skip_mode / __skip_reason）仅用于运行检查器与重启重放，不注入下游 ${VAR}，避免多路跳过前驱同名键冲突
			if strings.HasPrefix(k, "__") {
				continue
			}
			val := fmt.Sprintf("%v", v)
			if prev, ok := producer[k]; ok {
				if vars[k] != val {
					conflict = fmt.Errorf("节点 %s 的上游变量 %s 冲突：%s 与 %s 产出不同值（%q vs %q），请在上游改名",
						node.NodeName, k, prev, dep, vars[k], val)
				}
				continue
			}
			producer[k] = dep
			vars[k] = val
		}
		if conflict != nil {
			break
		}
	}
	s.mu.Unlock()
	if conflict != nil {
		return nil, conflict
	}
	return vars, nil
}

// ancestorNames 返回 nodeName 的全部上游（传递闭包，含间接前驱，不含自身）；
// graph 在运行定义冻结后不可变，无需加锁
func ancestorNames(g *Graph, nodeName string) []string {
	if g == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var walk func(name string)
	walk = func(name string) {
		n, ok := g.Node(name)
		if !ok {
			return
		}
		for _, dep := range n.DependsOn {
			if _, done := seen[dep]; done {
				continue
			}
			seen[dep] = struct{}{}
			walk(dep)
		}
	}
	walk(nodeName)
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	return out
}

// logFlushLines 节点日志缓冲阈值：达到即刷盘一次（终态强制刷盘另计）。
// 写库频率从"每行一 UPDATE"降为"每 N 行一 UPDATE"，避免高频日志打爆 PG
const logFlushLines = 50

// logBuf 单节点日志缓冲
type logBuf struct {
	lines []string
}

func (s *scheduler) writeLogFunc(nodeRunID uuid.UUID) func(content string) {
	return func(content string) {
		ctx := context.WithoutCancel(s.runCtx)
		// 脱敏前置：执行器脚本误打的密码/token 键值对不落库、不进日志流
		// 带时区偏移（如 +08:00 / Z），前端据此统一换算为浏览器本地时间，
		// 避免平台页头本地时间与日志 UTC 时间同屏不一致（B3）
		line := fmt.Sprintf("[%s] %s", time.Now().Format("2006-01-02 15:04:05Z07:00"), RedactLine(content))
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
	_ = s.store.AppendNodeLog(ctx, nodeRunID, batch, s.lease)
}

// resolveTerminal 执行返回值 → 节点终态：nil 即成功；
// run 级取消（含执行器包装的 context.Canceled）即 aborted；
// 节点级超时（DeadlineExceeded）与业务错误即 failed——超时是节点自身配额耗尽，
// 不是 run 被取消，归 failed 才能驱动 fail-fast 与重试
func (s *scheduler) resolveTerminal(execErr error) string {
	if execErr == nil {
		return model.NodeStatusSuccess
	}
	if errors.Is(execErr, context.Canceled) || s.runCtx.Err() != nil {
		return model.NodeStatusAborted
	}
	if _, ok := IsAdvisoryWarning(execErr); ok {
		return model.NodeStatusWarning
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
	case model.NodeStatusSuccess, model.NodeStatusWarning, model.NodeStatusFailed, model.NodeStatusAborted, model.NodeStatusSkipped:
		return true
	}
	return false
}
