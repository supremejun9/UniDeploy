# 体验提升批次 2 · 流畅度（前端性能）实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 消除大数据量与高频事件下的前端卡顿：日志渲染 O(n²)、DAG 画布全量重渲染、拖拽重渲染、每秒全树渲染、Dashboard 失效风暴、无谓高频轮询。

**Architecture:** 全部为前端改动，无新依赖（虚拟滚动自实现 windowing，不引 react-window）。性能项用 React.Profiler onRender 渲染计数断言写入测试。Spec: `docs/superpowers/specs/2026-11-02-platform-ux-overhaul-design.md` 批次 2。

**验证基线**：`cd frontend && npx vitest run && npx tsc --noEmit && npx eslint src --max-warnings 3`（3 个既有 warning 不得新增）。

**任务顺序**：先易后难（Task 1-3 低风险 → Task 4-5 画布 → Task 6 日志虚拟化最难）。

---

### Task 1: nowTick 下沉叶子组件（S）

**Files:** Modify `frontend/src/components/pipeline/view/PipelineRunView.tsx:229-234,252-259`（顶层 state 与 elapsedText）、RunTimeline 的 nowMs 传参（约 360 行）

**现状**：runActive 时顶层 `setNowTick(Date.now())` 每秒触发，整个 RunViewInner 子树（含 ReactFlow、RunTimeline）每秒重渲染，只为更新一个耗时文本。

**做法**：
1. 删顶层 `nowTick` state 与 interval；删 elapsedText 的 nowTick 依赖
2. 新建叶子组件（同文件内即可）：
```tsx
/** 每秒自 tick 的运行耗时文本：隔离 1s 重渲染到叶子，避免整页每秒重绘 */
function ElapsedTicker({ startedAt, finishedAt }: { startedAt?: string; finishedAt?: string }) {
  const [, setTick] = useState(0)
  const active = !finishedAt
  useEffect(() => {
    if (!active || !startedAt) return
    const timer = setInterval(() => setTick((t) => t + 1), 1000)
    return () => clearInterval(timer)
  }, [active, startedAt])
  const startMs = startedAt ? dayjs(startedAt).valueOf() : NaN
  const endMs = finishedAt ? dayjs(finishedAt).valueOf() : Date.now()
  if (!Number.isFinite(startMs) || !Number.isFinite(endMs)) return null
  const secs = Math.max(0, Math.round((endMs - startMs) / 1000))
  return <>{secs >= 60 ? `${Math.floor(secs / 60)}m${secs % 60}s` : `${secs}s`}</>
}
```
3. 原显示 elapsedText 处换 `<ElapsedTicker startedAt={run?.started_at} finishedAt={run?.finished_at} />`；RunTimeline 的 `nowMs` prop 同理处理（读 RunTimeline.tsx 确认 nowMs 用途：若用于活跃行耗时显示，把按秒刷新下沉到 RunTimeline 内部的活跃行，非活跃行不吃 tick——文件内有 runTimeline.test.tsx 可参考行为基线）
4. 测试：既有 PipelineRunView.test.tsx / runTimeline.test.tsx 全过；新增断言（可选用 React.Profiler 计数顶层渲染 ≤2 次/3 秒——若 Profiler 在测试树中不好挂，改为人工验证记录在报告中）

**Commit**: `perf(ux): 运行耗时每秒 tick 下沉叶子组件，运行页不再整页每秒重渲染`

---

### Task 2: Dashboard 失效去抖（M）

**Files:** Modify `frontend/src/api/useSSEInvalidation.ts`

**现状**：每条 `deployment.*` 事件失效 dashboard-overview/activity/trends/dora 四个聚合 key；一次部署生命周期 5-8 事件 → Dashboard 30 天聚合接口被反复重拉。

**做法**：dashboard-* 四 key 的失效加 10s 去抖窗口（窗口内多事件合并一次失效）：

```tsx
// 模块级（hook 外）：
let dashboardDebounceTimer: ReturnType<typeof setTimeout> | null = null
const invalidateDashboardDebounced = (queryClient: QueryClient) => {
  if (dashboardDebounceTimer) return // 窗口内已有待执行失效，合并
  dashboardDebounceTimer = setTimeout(() => {
    dashboardDebounceTimer = null
    for (const key of ['dashboard-overview', 'dashboard-activity', 'dashboard-trends', 'dashboard-dora']) {
      void queryClient.invalidateQueries({ queryKey: [key] })
    }
  }, 10_000)
}
```
deployment.* 分支中四行 invalidate 替换为 `invalidateDashboardDebounced(queryClient)`；其余 key 保持即时。

**测试**（useSSEInvalidation 无专属测试文件，新建 `useSSEInvalidation.test.tsx`）：
- renderHook 挂 hook + mock subscribeEvents 捕获回调 + mock QueryClient
- 连续 3 条 deployment.updated → invalidateQueries 对 dashboard-overview 仅 1 次调用（vi.useFakeTimers advance 10s 后）
- deployment.created 不触发精确 key 但触发 dashboard 去抖路径
- pipeline.* 路径不受影响

**Commit**: `perf(ux): dashboard 聚合失效 10s 去抖——批量发布不再请求风暴`

---

### Task 3: 轮询降频与条件化（S）

**Files:**
- `frontend/src/pages/DeploymentHistory.tsx:112-122`、`frontend/src/pages/PipelineConsole.tsx:54-58`（active 时 3000 → SSE 健康时降频）
- `frontend/src/components/pipeline/BuildLogDrawer.tsx:140-144`（2000 → 同上）
- `frontend/src/components/pipeline/PipelineStages.tsx:37,45`（active ? 3000）
- `frontend/src/pages/takeover/TakeoverHistory.tsx:20`（无条件 15000 → 有 running 才轮询）

**做法**：读 `frontend/src/api/sse.ts` 现有连接状态暴露方式（订阅回调/状态字段）。若无现成「最近 N 秒有事件/心跳」判定，在 sse.ts 加：
```ts
/** SSE 是否健康：已连接或近 30s 内收到过事件/心跳（用于调用方降级轮询频率） */
export function isSSEHealthy(): boolean { ... }
```
（实现读该文件既有重连/心跳时间戳；若无心跳时间记录则补一个模块级 lastEventAt，在收到任何消息时更新。）

各轮询点改：
```tsx
refetchInterval: (query) => {
  const hasActive = /* 既有判定不变 */
  if (!hasActive) return false
  return isSSEHealthy() ? 15000 : 3000
}
```
TakeoverHistory 改条件轮询：`refetchInterval: (q) => (q.state.data?.tasks ?? []).some((r) => running 判定) ? 15000 : false`（读文件确认数据形状）。

**测试**：sse.test.ts 补 isSSEHealthy 用例（连接中/断开超 30s/刚收到事件）；DeploymentHistory.test 若断言 refetchInterval 行为需适配。

**Commit**: `perf(ux): SSE 健康时兜底轮询降为 15s；接管历史按需轮询`

---

### Task 4: PipelineRunView 引用保持 + 节点 memo（M）

**Files:** Modify `frontend/src/components/pipeline/view/PipelineRunView.tsx:196-213`（models useMemo）、`frontend/src/components/pipeline/view/RunNode.tsx:19`（加 memo；StageNode 若存在同改）

**现状**：models useMemo 依赖 statusOverride/selectedId/selectedEdgeId，任一变化重跑 toFlowModels：所有节点 push 新对象、data 新建字面量 → 全部节点重渲染；SSE 每条推送都触发。

**做法**：
1. selectedId/selectedEdgeId 移出 models 依赖——选中态交给 xyflow 内置 `selected`（onNodeClick 处用 `setNodes`/受控 nodes 的 selected 更新，或改用 useNodesState 模式；读组件当前 ReactFlow 挂载方式决定最小改法，保持点击弹日志行为不变）
2. merge 时引用保持：`views.map` 里无覆盖/覆盖不生效时返回原对象 `v`（现状已如此 ✓），确认 `toFlowModels` 内部对未变化 view 也返回稳定 node 对象——若 toFlowModels 每次新建 node/data，改为对上一版 models 按 id 复用：入参带上一次结果（useMemo 里用 ref 存上一次 Map），id 相同且 view 引用相同 → 复用上一版 node 对象
3. RunNode/StageNode 包 `React.memo`（data 引用稳定后 memo 才有效）
4. statusOverride 的 SSE 回调保持现状（merge 层保证未命中节点引用稳定）

**测试**：既有 PipelineRunView.test.tsx / RunNode.test.tsx 全过；新增渲染计数用例：React.Profiler 包 RunNode（或以 vi.fn 渲染探针），推送一条 node_status 后断言仅目标节点组件重渲染、其余节点不重渲染（Profiler onRender 收集 id 比对）。若 xyflow 内部 wrapper 阻碍 Profiler 直测，退而断言 toFlowModels 输出的 nodes 数组中未变化节点的对象引用相等（引用稳定性单测，直接可测）。

**Commit**: `perf(ux): DAG 运行视图状态推送引用保持——未变化节点不再重渲染`

---

### Task 5: 编辑器拖拽引用稳定（M）

**Files:** Modify `frontend/src/components/pipeline/editor/useStagedFlow.ts:86-136`

**现状**：flowNodes useMemo 依赖 dragTick，拖动中每个 mousemove 重建全部节点对象与 data 字面量 → 全部 CanvasNode 重渲染。

**做法**：拖动中仅替换被拖节点：
```tsx
const applyDragPositions = (prev: EditorFlowNode[]): EditorFlowNode[] => {
  if (dragPositions.current.size === 0) return prev
  let changed = false
  const next = prev.map((n) => {
    const pos = dragPositions.current.get(n.id)
    if (!pos) return n
    if (n.position.x === pos.x && n.position.y === pos.y) return n
    changed = true
    return { ...n, position: pos } // data 引用保持
  })
  return changed ? next : prev
}
// flowNodes 不再依赖 dragTick 触发全量重建：
const flowNodes = useMemo(
  () => applyDragPositions(baseNodes),  // baseNodes 依赖 stages/nodes/selectedId
  [stages, nodes, selectedId],
)
// onNodesChange 里 position change 时不再 bumpDrag 全量，改为：
//   setFlowNodes((prev) => applyDragPositions(prev)) —— flowNodes 从 useMemo 改为 state（或保留 memo + dragTick 但仅对被拖节点换引用）
```
推荐最小改法：`flowNodes` 从 useMemo 改为 `useState<EditorFlowNode[]>`，由「模型派生 effect + 拖动增量更新」双源写入（effect 里 `setFlowNodes(computeBase())`，onNodesChange 里 `setFlowNodes((prev) => applyDragPositions(prev))`）。data 字面量仅在模型变化时新建。endDrag 提交模型后 dragPositions 清空触发 effect 重算（读 endDrag 现状 138-139 行确认）。

**测试**：useStagedFlow.test.tsx 全过（该文件已有 undo/redo/dirty 行为基线）；补断言：同一节点连续两次 onNodesChange 后，未拖动节点的对象引用保持相等；模型提交（endDrag）后节点对象与 data 重建、坐标一致。

**Commit**: `perf(ux): 编辑器拖拽仅更新被拖节点引用——大编排拖动不再全画布重渲染`

---

### Task 6: LogViewer 虚拟化 + ANSI 缓存 + 增量渲染（M~L，本批最难）

**Files:**
- Modify `frontend/src/components/LogViewer.tsx`（渲染核心重写为 windowing）
- Modify `frontend/src/utils/ansi.ts`（导出带缓存的解析；保持 parseAnsiLine 纯函数不变）
- 调用方 `BuildLogDrawer.tsx`、`NodeLogDrawer.tsx`（props 不变则零改动；若 lines 传递模式需调整再动）

**设计**（保留旧 DOM 结构约定：行 div + `.ud-log-lineno` + span 段，测试与样式依赖它）：

1. **ANSI 解析缓存**（`utils/ansi.ts` 加导出，行内容不可变 → Map 缓存）：
```ts
const parseCache = new Map<string, AnsiSpan[]>()
const PARSE_CACHE_MAX = 20000
/** 带缓存的行解析：日志行内容不可变，同串永不重算；超限整体清空（简单防膨胀） */
export function parseAnsiLineCached(line: string): AnsiSpan[] {
  const hit = parseCache.get(line)
  if (hit) return hit
  const parsed = parseAnsiLine(line)
  if (parseCache.size >= PARSE_CACHE_MAX) parseCache.clear()
  parseCache.set(line, parsed)
  return parsed
}
```
2. **行渲染组件 memo**：`const LogRow = React.memo(function LogRow({ line, index, hit, showLineNumbers }) {...})`——hit 变化仅影响匹配行。
3. **Windowing**（自实现，pre 容器保留）：
   - 行高：等高估算 `LINE_HEIGHT = Math.round(12 * 1.7) = 20px`（fontSize 12 × lineHeight 1.7）；`whiteSpace: pre-wrap` 折行使实际行高不等——**处理**：长行折行是日志查看器的常态，等高 windowing 会错位。方案：改为 `whiteSpace: 'pre'` + 横向滚动（overflow: auto，行内 nowrap），日志查看器普遍采用（终端语义、行号对齐依赖等高）。这是行为变更（长行不再折行），在报告与 UI 提示中注明；行号列 sticky。
   - 容器 `onScroll` 记录 scrollTop；可见区间 `[floor(scrollTop/20) - overscan, ceil((scrollTop+clientHeight)/20) + overscan]`（overscan=10）
   - 渲染：占位 div（总高 lines.length×20）内绝对定位可见行（`position:absolute; top: idx*20`）
   - 自动滚动到底部：followRef 时 `scrollTop = scrollHeight`（仅 lines 数组长度变化时执行一次，移出每次 render）
4. **搜索**：keyword 输入 200ms debounce（useDeferredValue 或 useEffect+timeout）；matchCount 计算封顶前 50000 行（超大日志计数不再全扫，显示「前 50000 行内 N 行匹配」——matchCount 显示逻辑保持「N 行匹配」，超限时附注）
5. **调用方增量**：BuildLogDrawer 的 `setLines(prev => [...prev, content])` 不变（React 18 数组展开在万行级是可接受的一次性成本，瓶颈在渲染层）；2s 轮询全量替换路径（BuildLogDrawer 110-113）保持（windowing 下全量替换也只渲染可见行）

**测试**（LogViewer.test.tsx 既有用例必须全过；不兼容断言允许按新 DOM 结构适配并注明）：
- 既有：搜索计数、复制、下载、空态、自动滚动跟随/手动上滚暂停
- 新增：renderProperties 3 万行时实际渲染 DOM 行数 ≤ 可见+2×overscan（`container.querySelectorAll('[data-log-row]').length` 上限断言）
- 新增：parseAnsiLineCached 同输入二次调用返回同一引用（缓存命中）
- 新增：追加行后 follow 模式滚动位置到底；向上滚动后出现「滚动到底部」
- 长行不折行行为变更：补一条水平滚动可见性断言

**Commit**: `perf(ux): LogViewer 虚拟滚动+ANSI 解析缓存——万行级日志实时流不再卡顿`

---

### Task 7: 批次回归与收尾

- [ ] 全量：`cd frontend && npx vitest run && npx tsc --noEmit && npx eslint src --max-warnings 3`
- [ ] 渲染计数断言清单核对（Task 1/4/6 的新增用例在列表中）
- [ ] 手动冒烟（npm run dev + 真实长日志/多节点 DAG 可用则验证；否则记录为部署后验证项）
- [ ] 执行记录追加到本文件尾部（同批次 1 格式），commit

### 批次间依赖与风险

- Task 6 的「长行不折行」是唯一用户可感知的行为变更（等高 windowing 前提）；若不可接受，备选方案是放弃自实现、引入 virtua（~2KB）支持动态行高——执行时先按不折行实现，报告里显著标注。
- Task 4/5 都改 xyflow 数据流，先做 4（读多写少）再做 5（高频拖拽），两者测试互相保护。
- Task 2 的 10s 去抖窗口意味着 SSE 驱动的 Dashboard 更新延迟最多 10s——可感知度低（聚合图表本就 60s 级），记录在执行记录。

---

## 执行记录（2026-11-02 完成）

10 commits（1c97632c..cfaa7abe），全部通过合并审查 + 整批终审（除收尾文档外 READY）。
验证：vitest 444/444、tsc 0 错、eslint 0 error / 3 既有 warning（无新增）。

### 超出 plan 的正确增强
- StagedFlow context value getter 稳定壳（ref 快照）：审查发现 context 广播击穿 memo，已修并双向变异验证（67843567）
- structuralSharing 性能前提固化为显式用例（1184ef4e）
- RunNode memo 断言修正（原断言验证 React bailout 而非 memo，变异自检红→绿）
- 日志视口 ResizeObserver + 行号 sticky（cfaa7abe）
- pipeline-runs-all keepPreviousData、标题归因修正（随批次 1 Task 6 修复带入）

### 用户可感知行为变更（部署后验证重点）
- **日志长行不再折行**：`white-space: pre` + 横向滚动（等高虚拟滚动前提）；行号恒可见（sticky）
- **虚拟滚动限制**：鼠标选区复制仅覆盖可视窗口行，全量复制用「复制全部」按钮（组件注释已标注）
- Dashboard 聚合 SSE 驱动更新延迟最多 10s（去抖窗口）；SSE 断开时走 60s 兜底
- SSE 健康时兜底轮询 2-3s → 15s（断线自动恢复 2-3s 高频）

### 遗留（非阻塞）
1. BuildLogDrawer 轮询频率为 effect 建立时快照，抽屉存续期内 SSE 健康翻转不重判（刷新恢复）
2. TakeoverHistory 漏 `sync_status === 'pending'` 轮询判定（方向保守：少轮询，待同步推进需手动刷新）
3. timeline 数组未享引用保持（RunTimeline 行数少，代价可忽略）
4. DagStatusEdge 未包 memo（xyflow v12 per-edge 订阅已隔离，一致性可选）

### 部署后手动验证清单（jsdom 无法覆盖）
1. 大 DAG（15+ 节点）运行页 ReactDevTools Highlight：SSE 推送仅点亮变化节点
2. 大编排（50+ 节点）拖动帧率；松手吸附/弹回/blocked 动画
3. 万行 ANSI 日志：打开流畅度、长行横向滚动、行号 sticky 对齐、实时流 CPU 占用
4. SSE 断线→恢复：兜底轮询 2s↔15s 真实切换
5. 批量发布：Dashboard 聚合 10s 窗口后仅一次重拉
6. 抽屉拉伸/窗口缩放后日志视口重算（ResizeObserver 真实布局）
7. BuildLogDrawer 全程：运行中→终态轮询停止、快照无重复行
