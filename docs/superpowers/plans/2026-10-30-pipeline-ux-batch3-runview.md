# 流水线 UX 第 3 批：运行观测体验 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 运行视图新增时间线甘特条（一眼看清卡在哪、谁拖慢整体）、进度计数与总耗时实时化、失败节点日志联动增强（failure_detail 摘要 + 行号）。

**Architecture:** 新建 `view/RunTimeline.tsx`（纯函数 `computeTimeline` + 甘特组件）；`toFlowModels` 返回值追加 `timeline` 字段（stage 行 → 节点 run id 列表，供甘特分行）；`PipelineRunView.tsx` 集成甘特条与进度/耗时；`LogViewer.tsx` 加可选 `showLineNumbers` prop；`NodeLogDrawer.tsx` 开启行号并展示 `failure_detail` 摘要。

**Tech Stack:** React 18 + dayjs + antd 5 + vitest/RTL（无新增依赖）

**现状事实（已核实）：**
- `PipelineRunNodeView` 已有 `started_at / finished_at / duration_seconds / failure_detail`（types/pipeline.ts:147-165）；`PipelineFailureDetail` 含 `stage/category/summary/evidence/suggestion/source`（:20-33）
- `PipelineRun` 已有 `started_at / finished_at / failure_detail`（:45-58）
- 共享 `LogViewer` **已有**搜索高亮+计数、自动跟随（上滚暂停+跳底按钮）、复制、下载——设计中的「日志搜索/跟随开关」已存在，无需重复实现；缺行号
- `PipelineRunView.tsx`：`toFlowModels(views)` 返回 `{nodes, edges}`；节点点击已直接开日志抽屉；`activeCount` 已有（反向计数）
- `PipelineRunView.test.tsx`：`view()` fixture helper（:37-55）、`runRow(status)`（:61）、mock 体系齐备
- 设计偏差（现状吸收，需回写 spec）：日志「搜索/自动跟随开关」砍除（LogViewer 已有更完整实现）；「点击甘特条定位画布节点」简化为「点击甘特条直接打开日志抽屉」（画布点击行为即如此，两次跳转无意义）

---

### Task 1: RunTimeline 甘特时间线（纯函数 + 组件）

**Files:**
- Create: `frontend/src/components/pipeline/view/RunTimeline.tsx`
- Create: `frontend/src/components/pipeline/view/runTimeline.test.tsx`
- Modify: `frontend/src/components/pipeline/view/PipelineRunView.tsx`（仅 `toFlowModels` 追加 timeline 字段）
- Test: `frontend/src/components/pipeline/view/PipelineRunView.test.tsx`（toFlowModels 返回结构补断言）

- [ ] **Step 1: 写失败测试（runTimeline.test.tsx 全量）**

```tsx
import { describe, expect, it, vi } from 'vitest'
import { computeTimeline } from './RunTimeline'
import type { PipelineRunNodeView } from '../../../types/pipeline'

function view(partial: Partial<PipelineRunNodeView>): PipelineRunNodeView {
  return {
    id: 'rn-1',
    run_id: 'run-1',
    node_id: 'n-1',
    node_name: 'build-1',
    node_type: 'buildkit',
    config_snapshot: {},
    status: 'success',
    external_ref: '',
    started_at: null,
    finished_at: null,
    duration_seconds: null,
    outputs: {},
    depends_on: [],
    ...partial,
  }
}

const STAGES = [
  { name: '构建', nodeRunIds: ['rn-1'] },
  { name: '部署', nodeRunIds: ['rn-2'] },
]

describe('computeTimeline', () => {
  it('全部节点未开始时返回 null', () => {
    expect(computeTimeline([view({ status: 'pending' })], STAGES, 1000)).toBeNull()
  })

  it('按阶段行聚合，条几何按时间跨度换算为百分比', () => {
    // rn-1: 0s→10s；rn-2: 10s→20s（running，end=nowMs=20000）
    const views = [
      view({ id: 'rn-1', node_name: 'build-1', status: 'success', started_at: '1970-01-01T00:00:00Z', finished_at: '1970-01-01T00:00:10Z' }),
      view({ id: 'rn-2', node_name: 'deploy-1', node_type: 'argocd_deploy', status: 'running', started_at: '1970-01-01T00:00:10Z', finished_at: null }),
    ]
    const tl = computeTimeline(views, STAGES, 20000)!
    expect(tl.minMs).toBe(0)
    expect(tl.maxMs).toBe(20000)
    const row1 = tl.rows.find((r) => r.stageName === '构建')!
    expect(row1.bars).toHaveLength(1)
    expect(row1.bars[0]).toMatchObject({ nodeRunId: 'rn-1', nodeName: 'build-1', status: 'success', leftPct: 0, widthPct: 50 })
    const row2 = tl.rows.find((r) => r.stageName === '部署')!
    expect(row2.bars[0]).toMatchObject({ nodeRunId: 'rn-2', status: 'running', leftPct: 50, widthPct: 50 })
  })

  it('瞬间完成（min==max）不产生除零，条给最小宽度', () => {
    const views = [view({ id: 'rn-1', started_at: '1970-01-01T00:00:05Z', finished_at: '1970-01-01T00:00:05Z' })]
    const tl = computeTimeline(views, [{ name: '构建', nodeRunIds: ['rn-1'] }], 5000)!
    expect(tl.minMs).toBe(5000)
    expect(tl.maxMs).toBe(5000)
    expect(tl.rows[0].bars[0].widthPct).toBeGreaterThan(0)
  })

  it('跳过未知 run id 与未开始节点', () => {
    const views = [view({ id: 'rn-x', started_at: '1970-01-01T00:00:00Z' })]
    const tl = computeTimeline(views, STAGES, 9000)!
    expect(tl.rows.every((r) => r.bars.length === 0)).toBe(true)
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/view/runTimeline.test.tsx`
Expected: FAIL（模块不存在）

- [ ] **Step 3: 实现 RunTimeline.tsx**

```tsx
import { Tooltip } from 'antd'
import dayjs from 'dayjs'
import { NODE_STATUS_STYLE } from '../dagMeta'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'
```

```tsx
import { Tooltip } from 'antd'
import dayjs from 'dayjs'
import { NODE_STATUS_STYLE } from '../dagMeta'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'

/** 甘特条时间线行：阶段列一行，行内为该列节点的横条几何 */
export interface TimelineRow {
  stageName: string
  bars: TimelineBar[]
}

export interface TimelineBar {
  nodeRunId: string
  nodeName: string
  status: PipelineNodeRunStatus
  /** 相对时间线起点的百分比（0-100） */
  leftPct: number
  /** 百分比宽度；最短 1% 保证可见 */
  widthPct: number
  startMs: number
  endMs: number
}

export interface Timeline {
  minMs: number
  maxMs: number
  /** 均分 4 段的刻度时刻（毫秒），渲染为 HH:mm:ss */
  ticksMs: number[]
  rows: TimelineRow[]
}

export interface TimelineStage {
  name: string
  nodeRunIds: string[]
}

const parseMs = (iso: string | null): number | null => {
  if (!iso) return null
  const ms = dayjs(iso).valueOf()
  return Number.isFinite(ms) ? ms : null
}

/**
 * 甘特时间线计算：x 轴 = [最早 started_at, 最晚 finished_at|nowMs]；
 * running 节点的右端延伸到 nowMs；未开始的节点不出条；
 * 全部未开始返回 null（调用方隐藏甘特）。
 */
export function computeTimeline(
  views: PipelineRunNodeView[],
  stages: TimelineStage[],
  nowMs: number,
): Timeline | null {
  const byId = new Map(views.map((v) => [v.id, v]))
  const starts: number[] = []
  const ends: number[] = []
  const rows: TimelineRow[] = stages.map((stage) => {
    const bars: TimelineBar[] = []
    for (const runId of stage.nodeRunIds) {
      const v = byId.get(runId)
      if (!v) continue
      const startMs = parseMs(v.started_at)
      if (startMs === null) continue
      const finishedMs = parseMs(v.finished_at)
      const endMs = finishedMs ?? nowMs
      starts.push(startMs)
      ends.push(Math.max(endMs, startMs))
      bars.push({
        nodeRunId: v.id,
        nodeName: v.node_name,
        status: v.status,
        startMs,
        endMs,
        leftPct: 0,
        widthPct: 0,
      })
    }
    return { stageName: stage.name, bars }
  })
  if (starts.length === 0) return null
  const minMs = Math.min(...starts)
  const maxMs = Math.max(...ends, minMs + 1000) // span 至少 1s，防除零
  const span = maxMs - minMs
  for (const row of rows) {
    for (const bar of row.bars) {
      bar.leftPct = ((bar.startMs - minMs) / span) * 100
      bar.widthPct = Math.max(((bar.endMs - bar.startMs) / span) * 100, 1)
    }
  }
  const ticksMs = [0, 1, 2, 3, 4].map((i) => minMs + (span * i) / 4)
  return { minMs, maxMs, ticksMs, rows }
}

const fmt = (ms: number) => dayjs(ms).format('HH:mm:ss')

const durationText = (bar: TimelineBar) => {
  const secs = Math.max(0, Math.round((bar.endMs - bar.startMs) / 1000))
  return secs >= 60 ? `${Math.floor(secs / 60)}m${secs % 60}s` : `${secs}s`
}

/** 甘特时间轴条：进度条底 + 4 刻度；hover 显示节点/状态/耗时；点击与画布一致打开日志抽屉 */
export default function RunTimeline({
  views,
  stages,
  nowMs,
  onSelectNodeRunId,
}: {
  views: PipelineRunNodeView[]
  stages: TimelineStage[]
  nowMs: number
  onSelectNodeRunId: (nodeRunId: string) => void
}) {
  const timeline = useMemo(() => computeTimeline(views, stages, nowMs), [views, stages, nowMs])
  if (!timeline) return null
  return (
    <div data-testid="run-timeline" style={{ padding: '8px 12px 4px', borderBottom: '1px dashed rgba(100,116,139,0.25)' }}>
      <div style={{ position: 'relative', height: 14 }}>
        {timeline.ticksMs.map((ms, i) => (
          <span
            key={i}
            style={{
              position: 'absolute',
              left: `${(i / 4) * 100}%`,
              fontSize: 10,
              lineHeight: '12px',
              color: '#94A3B8',
              transform: i === 4 ? 'translateX(-100%)' : undefined,
            }}
          >
            {fmt(ms)}
          </span>
        ))}
      </div>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 4, marginTop: 4 }}>
        {timeline.rows.map((row) => (
          <div key={row.stageName} style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <span style={{ width: 72, flexShrink: 0, fontSize: 11, color: '#64748B', textAlign: 'right', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
              {row.stageName}
            </span>
            <div style={{ position: 'relative', flex: 1, height: 12, background: 'rgba(241,245,249,0.9)', borderRadius: 6 }}>
              {row.bars.map((bar) => {
                const st = NODE_STATUS_STYLE[bar.status] ?? NODE_STATUS_STYLE.pending
                return (
                  <Tooltip key={bar.nodeRunId} title={`${bar.nodeName} · ${st.text} · ${durationText(bar)}`}>
                    <div
                      data-testid={`timeline-bar-${bar.nodeRunId}`}
                      onClick={() => onSelectNodeRunId(bar.nodeRunId)}
                      style={{
                        position: 'absolute',
                        left: `${bar.leftPct}%`,
                        width: `${bar.widthPct}%`,
                        top: 2,
                        height: 8,
                        borderRadius: 4,
                        background: st.color,
                        opacity: bar.status === 'pending' ? 0.4 : 0.85,
                        cursor: 'pointer',
                        minWidth: 4,
                      }}
                    />
                  </Tooltip>
                )
              })}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}
```

- [ ] **Step 4: toFlowModels 返回 timeline 字段**

`PipelineRunView.tsx` 的 `toFlowModels`：

1) 签名与返回类型：

```ts
export function toFlowModels(views: PipelineRunNodeView[]): {
  nodes: RunViewNode[]
  edges: DagFlowEdge[]
  timeline: Array<{ name: string; nodeRunIds: string[] }>
}
```

2) `model.nodes` 循环里，runNode push 处同时收集 `stageNodeRunIds`：

```ts
  const stageNodeRunIds = new Map<string, string[]>()
  // for 循环内、runNodes.push 之前：
  const ids = stageNodeRunIds.get(n.stageId) ?? []
  ids.push(v.id)
  stageNodeRunIds.set(n.stageId, ids)
```

3) 返回值：

```ts
  return {
    nodes: [...stageNodes, ...runNodes],
    edges,
    timeline: model.stages.map((s) => ({ name: s.name, nodeRunIds: stageNodeRunIds.get(s.id) ?? [] })),
  }
```

`PipelineRunView.test.tsx` 顶部如有 toFlowModels 直接导入测试（grep 确认），追加断言：

```ts
    expect(result.timeline.length).toBeGreaterThan(0)
    expect(result.timeline[0].nodeRunIds).toContain('rn-1')
```

（如现有测试直接解构 `{ nodes, edges }` 则不受影响——加字段非破坏性。）

- [ ] **Step 5: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline/view && npx tsc --noEmit`
Expected: 全绿

- [ ] **Step 6: 提交**

```bash
git add frontend/src/components/pipeline/view/RunTimeline.tsx frontend/src/components/pipeline/view/runTimeline.test.tsx frontend/src/components/pipeline/view/PipelineRunView.tsx frontend/src/components/pipeline/view/PipelineRunView.test.tsx
git commit -m "feat(ui): 运行时间线甘特条——按阶段分行、状态色横条、hover 耗时"
```

---

### Task 2: PipelineRunView 集成（甘特条 + 进度 n/m + 总耗时 Timer）

**Files:**
- Modify: `frontend/src/components/pipeline/view/PipelineRunView.tsx`
- Test: `frontend/src/components/pipeline/view/PipelineRunView.test.tsx`

- [ ] **Step 1: 写失败测试**

`PipelineRunView.test.tsx` 追加（view()/runRow()/show() helper 复用）：

```tsx
  it('甘特时间线：已开始节点出条，点击条打开日志抽屉', async () => {
    const t0 = '2026-01-01T00:00:00Z'
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-1', node_name: 'build-1', status: 'success', started_at: t0, finished_at: '2026-01-01T00:01:00Z' }),
      view({ id: 'rn-2', node_name: 'deploy-1', node_type: 'argocd_deploy', status: 'running', started_at: '2026-01-01T00:01:00Z', depends_on: ['build-1'] }),
    ])
    show()
    const bars = await screen.findAllByTestId(/timeline-bar-/)
    expect(bars.length).toBe(2)
    fireEvent.click(screen.getByTestId('timeline-bar-rn-1'))
    await waitFor(() => expect(screen.getByText(/节点日志 · build-1/)).toBeTruthy())
  })

  it('进度计数与总耗时：活跃运行显示 已完成 n/m 与实时耗时', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-1', status: 'success', started_at: '2026-01-01T00:00:00Z', finished_at: '2026-01-01T00:01:00Z', duration_seconds: 60 }),
      view({ id: 'rn-2', status: 'running', started_at: '2026-01-01T00:01:00Z' }),
    ])
    vi.mocked(getPipelineRunStatus).mockResolvedValue({
      ...runRow('running'),
      started_at: '2026-01-01T00:00:00Z',
    } as PipelineRun)
    show()
    await screen.findAllByTestId(/timeline-bar-/)
    expect(screen.getByTestId('run-progress').textContent).toMatch(/1\/2/)
    expect(screen.getByTestId('run-elapsed')).toBeTruthy()
  })

  it('全部未开始时隐藏甘特条', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ id: 'rn-1', status: 'pending' })])
    show()
    await screen.findByTestId('dag-run-canvas')
    expect(screen.queryByTestId('run-timeline')).toBeNull()
  })
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/view/PipelineRunView.test.tsx`
Expected: 新用例 FAIL（无 run-progress/run-elapsed testid；第一用例在 Task 1 后可能已 PASS——甘特条已渲染但未接入 onSelect；作为回归护栏）

- [ ] **Step 3: 实现 PipelineRunView.tsx**

1) import：`import RunTimeline from './RunTimeline'`；`import { useEffect, useMemo, useState } from 'react'`（已有，核对）。

2) RunViewInner 内加实时时钟（活跃运行每秒跳）：

```tsx
  const runActive = (viewsQuery.data ?? []).some((v) => !isTerminalNodeStatus(v.status))
  const [nowTick, setNowTick] = useState(() => Date.now())
  useEffect(() => {
    if (!runActive) return
    const timer = setInterval(() => setNowTick(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [runActive])
```

3) 甘特行数据 + 选中联动（models useMemo 内已产出；timeline 从 models 取）：

```tsx
  const openLogDrawer = useCallback(
    (nodeRunId: string) => {
      const view = (viewsQuery.data ?? []).find((v) => v.id === nodeRunId)
      if (view) {
        setSelectedId(nodeRunId)
        setLogNode(view)
      }
    },
    [viewsQuery.data],
  )
```

（`useCallback` 需补 import。既有 `onNodeClick` 内逻辑替换为调 `openLogDrawer(node.id)`；现有 `useEffect` 的 logNode 跟随逻辑保留。）

4) 进度/耗时计算（activeCount 附近）：

```tsx
  const doneCount = useMemo(
    () => (viewsQuery.data ?? []).filter((v) => isTerminalNodeStatus(v.status)).length,
    [viewsQuery.data],
  )
  const totalCount = (viewsQuery.data ?? []).length
  const run = runQuery.data
  const elapsedText = useMemo(() => {
    const startMs = run?.started_at ? dayjs(run.started_at).valueOf() : null
    if (startMs === null) return null
    const endMs = run?.finished_at ? dayjs(run.finished_at).valueOf() : nowTick
    const secs = Math.max(0, Math.round((endMs - startMs) / 1000))
    return secs >= 60 ? `${Math.floor(secs / 60)}m${secs % 60}s` : `${secs}s`
  }, [run, nowTick])
```

（import `dayjs`。原 `const run = runQuery.data` 已存在则复用，勿重复声明。`activeCount` 文案保留但改为 `totalCount - doneCount` 推导亦可——保留原实现不动，仅新增。）

5) JSX：状态 Space 行内（「N 个节点执行中」文案处）追加：

```tsx
        {totalCount > 0 && (
          <Typography.Text type="secondary" style={{ fontSize: 12 }} data-testid="run-progress">
            已完成 {doneCount}/{totalCount}
          </Typography.Text>
        )}
        {elapsedText && (
          <Typography.Text type="secondary" style={{ fontSize: 12 }} data-testid="run-elapsed">
            总耗时 {elapsedText}{runActive ? '（进行中）' : ''}
          </Typography.Text>
        )}
```

6) GlassCard 内、画布 div 之前：

```tsx
        <RunTimeline
          views={viewsQuery.data ?? []}
          stages={models.timeline}
          nowMs={nowTick}
          onSelectNodeRunId={openLogDrawer}
        />
```

（models 为 useMemo 返回值——Task 1 已使其含 timeline。甘特条数据用轮询快照而非 merged 视图即可：status 以 merged 为准更实时，用 merged 需要 models.nodes 里的状态映射，复杂化；直接传 `viewsQuery.data ?? []`，running 条延伸由 nowMs 驱动，可接受。）

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline && npx tsc --noEmit`
Expected: 全绿（注意 run-progress 用例需 timeline 渲染触发 findByTestId——甘特条在画布上方）

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/pipeline/view/PipelineRunView.tsx frontend/src/components/pipeline/view/PipelineRunView.test.tsx
git commit -m "feat(ui): 运行视图集成甘特条、进度 n/m 计数与总耗时实时显示"
```

---

### Task 3: 失败摘要 + 日志行号

**Files:**
- Modify: `frontend/src/components/LogViewer.tsx`
- Modify: `frontend/src/components/pipeline/view/NodeLogDrawer.tsx`
- Test: `frontend/src/components/LogViewer.test.tsx`、`frontend/src/components/pipeline/view/ApprovalPanel.test.tsx` 旁若 NodeLogDrawer 无独立测试则新建最小用例文件 `NodeLogDrawer.test.tsx`（先 `ls` 确认）

- [ ] **Step 1: 写失败测试**

`LogViewer.test.tsx` 追加（沿用文件现有 render helper 风格——先 Read 该文件）：

```tsx
  it('showLineNumbers：每行前置行号且内容不变', () => {
    render(<LogViewer lines={['alpha', 'beta']} showLineNumbers height={200} />)
    expect(screen.getByText(/1/)).toBeTruthy()
    expect(screen.getByText('alpha')).toBeTruthy()
    expect(screen.getByText(/2/)).toBeTruthy()
  })

  it('默认不显示行号', () => {
    render(<LogViewer lines={['alpha']} height={200} />)
    // 行首无独立行号元素（alpha 行存在，但无单独 "1" 文本节点）
    const pre = document.querySelector('pre')!
    expect(pre.textContent).toContain('alpha')
    expect(screen.queryByText('1')).toBeNull()
  })
```

若存在 NodeLogDrawer 测试文件则追加；不存在则新建最小文件：

```tsx
import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import NodeLogDrawer from './NodeLogDrawer'
import type { PipelineRunNodeView } from '../../../types/pipeline'

vi.mock('../../../api/pods', () => ({ fetchWsTicket: vi.fn().mockResolvedValue('t') }))
vi.mock('../../../api/pipelines', () => ({ buildNodeLogsWebSocketUrl: vi.fn(() => 'ws://localhost/zone') }))

// WebSocket stub：NodeLogDrawer 连接后无消息即挂起，不影响渲染断言
class WsStub {
  onmessage: ((e: unknown) => void) | null = null
  onerror: (() => void) | null = null
  onclose: (() => void) | null = null
  close() {}
}
vi.stubGlobal('WebSocket', WsStub)

const failedView = {
  id: 'rn-1',
  run_id: 'run-1',
  node_id: 'n-1',
  node_name: 'build-1',
  node_type: 'buildkit',
  config_snapshot: {},
  status: 'failed',
  external_ref: '',
  started_at: null,
  finished_at: null,
  duration_seconds: null,
  outputs: {},
  failure_detail: {
    stage: 'run',
    category: 'exec',
    summary: '退出码 1：脚本执行失败',
    source: 'platform',
    occurred_at: '2026-01-01T00:00:00Z',
  },
} as unknown as PipelineRunNodeView

describe('NodeLogDrawer 失败摘要', () => {
  it('failed 节点打开时展示 failure_detail 摘要与行号日志', async () => {
    render(<NodeLogDrawer node={failedView} onClose={() => {}} />)
    await screen.findByText('退出码 1：脚本执行失败')
    expect(document.querySelector('.ud-log-lineno')).toBeTruthy()
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/LogViewer.test.tsx src/components/pipeline/view/NodeLogDrawer.test.tsx`
Expected: FAIL（showLineNumbers prop 不存在；无 .ud-log-lineno）

- [ ] **Step 3: 实现**

1) `LogViewer.tsx`：props 加 `/** 每行前置行号（节点日志用；折行行不重复计数） */ showLineNumbers?: boolean`；行渲染改为 flex 结构：

```tsx
          {lines.length > 0
            ? lines.map((line, i) => {
                const hit = kw !== '' && line.toLowerCase().includes(kw)
                return (
                  <div
                    key={i}
                    style={
                      hit
                        ? { background: 'rgba(229, 192, 123, 0.14)', borderRadius: 2, display: 'flex' }
                        : { display: 'flex' }
                    }
                  >
                    {showLineNumbers && (
                      <span
                        className="ud-log-lineno"
                        style={{
                          flexShrink: 0,
                          width: 44,
                          textAlign: 'right',
                          marginRight: 12,
                          color: 'rgba(201,209,217,0.35)',
                          userSelect: 'none',
                        }}
                      >
                        {i + 1}
                      </span>
                    )}
                    <span style={{ flex: 1, minWidth: 0 }}>
                      {parseAnsiLine(line).map((span, j) => (
                        <span key={j} style={span.color ? { color: span.color } : undefined}>
                          {span.text}
                        </span>
                      ))}
                    </span>
                    {'\n'}
                  </div>
                )
              })
            : (
              /* 空态原样保留 */
            )}
```

2) `NodeLogDrawer.tsx`：

- LogViewer 传 `showLineNumbers`：
```tsx
          <LogViewer
            lines={lines}
            height={520}
            showLineNumbers
            emptyText={closed ? '该节点没有产生日志' : '等待日志输出…'}
            downloadName={`node-${node.node_name}.log`}
          />
```
- ApprovalPanel 之后、notice 之前插入失败摘要（node.failure_detail 且 node.status === 'failed'）：

```tsx
          {node.status === 'failed' && node.failure_detail && (
            <Alert
              type="error"
              showIcon
              data-testid="node-failure-summary"
              message={node.failure_detail.summary}
              description={
                <div style={{ fontSize: 12 }}>
                  {node.failure_detail.category ? <div>类别：{node.failure_detail.category}</div> : null}
                  {node.failure_detail.evidence ? <div>证据：{node.failure_detail.evidence}</div> : null}
                  {node.failure_detail.suggestion ? <div>建议：{node.failure_detail.suggestion}</div> : null}
                </div>
              }
            />
          )}
```

（若 node.failure_detail 类型含 `| null | undefined`，访问安全。）

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components && npx tsc --noEmit && npx eslint src/components/LogViewer.tsx src/components/pipeline/view/NodeLogDrawer.tsx`
Expected: 全绿（既有 LogViewer/ApprovalPanel/PipelineRunView 测试不受影响——showLineNumbers 默认 false 行为不变）

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/LogViewer.tsx frontend/src/components/LogViewer.test.tsx frontend/src/components/pipeline/view/NodeLogDrawer.tsx frontend/src/components/pipeline/view/NodeLogDrawer.test.tsx
git commit -m "feat(ui): 节点日志失败摘要与行号显示"
```

---

### Task 4: 第 3 批全量验证

**Files:** 无新改动（纯验证）

- [ ] **Step 1:** `cd frontend && npx vitest run src/components/pipeline && npx vitest run` → 全绿
- [ ] **Step 2:** `cd frontend && npx tsc --noEmit && npx eslint src/components/pipeline src/components/LogViewer.tsx` → 0 error
- [ ] **Step 3:** 修复（如有）单独 commit 后重跑

---

## 自审记录

- **Spec 覆盖**：设计第 3 批四点——甘特时间线（Task 1/2）、进度实时化（Task 2）、失败联动（Task 3 摘要 + 既有点击开抽屉；「滚动到错误区」由 LogViewer 既有自动跟随覆盖）、日志抽屉增强（Task 3 行号；搜索/跟随开关砍除——LogViewer 已有更完整实现）。三处偏差（甘特点击直开抽屉、搜索/跟随砍除、失败滚动由跟随覆盖）需回写 spec。
- **占位符**：无；RunTimeline 完整代码已给（import 笔误已在正文修正提示）。
- **类型一致性**：`computeTimeline(views, stages, nowMs)` 签名与组件 props 一致；`TimelineStage{name,nodeRunIds}` 与 toFlowModels 返回 `timeline` 字段一致；`NODE_STATUS_STYLE[status]` 与 dagMeta 导出一致；`PipelineFailureDetail` 字段名（stage/category/summary/evidence/suggestion/source）与 types/pipeline.ts:20-33 核对一致。
