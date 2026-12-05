import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Background,
  BackgroundVariant,
  ReactFlow,
  ReactFlowProvider,
  type EdgeTypes,
  type Node,
  type NodeTypes,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  AimOutlined, ArrowLeftOutlined, BranchesOutlined, CheckCircleOutlined, ClockCircleOutlined, EditOutlined,
  ExclamationCircleOutlined, NodeIndexOutlined, OrderedListOutlined, PlayCircleOutlined, RedoOutlined, StopOutlined,
} from '@ant-design/icons'
import { Alert, Button, Popconfirm, Result, Spin, message } from 'antd'
import dayjs from 'dayjs'
import {
  cancelPipelineRun,
  getPipelineRunNodes,
  getPipelineRunStatus,
  retryPipelineRun,
} from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import { subscribeEvents } from '../../../api/sse'
import { useSSEStatus } from '../../../api/useSSEStatus'
import { COL_WIDTH, STAGE_PAD_X, loadStageModel, localYOfRow, stageHeight, xOfStage } from '../editor/stageModel'
import StageNode from '../editor/StageNode'
import { makeDagEdge } from '../dagMeta'
import DagStatusEdge from './DagStatusEdge'
import RunNode, { RunNodeActionsContext, type RunNodeData } from './RunNode'
import RunTimeline from './RunTimeline'
import NodeLogDrawer from './NodeLogDrawer'
import RunInspector from './RunInspector'
import DagCanvasTools from '../DagCanvasTools'
import DagOutline from '../DagOutline'
import { DAG_MIN_ZOOM, useDagViewport } from '../useDagViewport'
import ErrorBoundary from '../../ErrorBoundary'
import type { DagFlowEdge, StageFlowNode } from '../editor/types'
import type { PipelineNodeRunStatus, PipelineRunNodeView, PipelineRunStatus } from '../../../types/pipeline'
import { useIsMobile } from '../../../theme/hooks'

const nodeTypes: NodeTypes = { runNode: RunNode, stage: StageNode }
const edgeTypes: EdgeTypes = { statusEdge: DagStatusEdge }
const runLabels: Record<PipelineRunStatus, string> = {
  pending: '等待执行', running: '运行中', success: '运行成功', failed: '运行失败', aborted: '运行已中止',
}
const progressStates = [
  ['success', '成功'], ['failed', '失败'], ['skipped', '跳过'], ['running', '运行中'], ['pending', '等待'], ['aborted', '中止'],
] as const

export type RunFlowNode = Node<RunNodeData, 'runNode'>
export type RunStageFlowNode = StageFlowNode
export type RunViewNode = RunFlowNode | RunStageFlowNode

const isTerminalNodeStatus = (s: PipelineNodeRunStatus): boolean =>
  s === 'success' || s === 'failed' || s === 'skipped' || s === 'aborted'

/** SSE 状态覆盖项：带接收时刻，用于与轮询快照按时间先后裁决 */
export interface StatusOverride {
  status: PipelineNodeRunStatus
  at: number
}

/** 画布派生模型；sourceById 为引用保持缓存（id → 生成该节点的 merged view 引用），供下一版派生比较 */
export interface RunFlowModels {
  nodes: RunViewNode[]
  edges: DagFlowEdge[]
  timeline: Array<{ name: string; nodeRunIds: string[] }>
  sourceById: Map<string, PipelineRunNodeView>
}

const EMPTY_RUN_MODELS: RunFlowModels = { nodes: [], edges: [], timeline: [], sourceById: new Map() }

/**
 * 画布模型派生（查询快照 + SSE 覆盖）：在 toFlowModels 之上做引用保持——
 * merged view 引用与上一版相同的节点复用上版对象（含 data），边按下游状态值相等复用，
 * 使 SSE 单节点推送/点击选中不再触发全画布重渲染（memo 生效前提是 props 引用稳定）。
 * prev 传上一版返回值即可，首次传 null 全量新建。
 */
// eslint-disable-next-line react-refresh/only-export-components -- 供引用保持单测直接验证派生逻辑
export function deriveFlowModels(
  views: PipelineRunNodeView[],
  statusOverride: Record<string, StatusOverride> = {},
  pollAt = 0,
  prev?: RunFlowModels | null,
): RunFlowModels {
  // 覆盖裁决：轮询响应到达时刻（pollAt）晚于 SSE 覆盖接收时刻 → 以轮询为准；
  // 覆盖生效时，轮询已到的终态不被迟到的非终态（running/pending）事件打回。
  const merged = views.map((v) => {
    const ov = statusOverride[v.id]
    if (!ov || pollAt > ov.at || ov.status === v.status) return v
    if (isTerminalNodeStatus(v.status) && !isTerminalNodeStatus(ov.status)) return v
    const previous = prev?.sourceById.get(v.id)
    if (previous?.status === ov.status && Object.keys(previous).length === Object.keys(v).length &&
      Object.keys(v).every((key) => key === 'status' || Object.is(
        v[key as keyof PipelineRunNodeView], previous[key as keyof PipelineRunNodeView],
      ))) return previous
    return { ...v, status: ov.status }
  })
  const fresh = toFlowModels(merged)

  const prevNodeById = new Map<string, RunViewNode>()
  for (const n of prev?.nodes ?? []) prevNodeById.set(n.id, n)
  const prevEdgeById = new Map<string, DagFlowEdge>()
  for (const e of prev?.edges ?? []) prevEdgeById.set(e.id, e)
  const prevSourceById = prev?.sourceById ?? new Map<string, PipelineRunNodeView>()

  const mergedById = new Map(merged.map((v) => [v.id, v]))
  const sourceById = new Map<string, PipelineRunNodeView>()
  const nodes = fresh.nodes.map((n) => {
    if (n.type !== 'runNode') {
      // 阶段列无对应 view：关键字段浅相等即复用（childCount 不变时引用稳定）
      const prevStage = prevNodeById.get(n.id)
      if (
        prevStage &&
        prevStage.type === 'stage' &&
        n.type === 'stage' &&
        prevStage.data.name === n.data.name &&
        prevStage.data.childCount === n.data.childCount &&
        prevStage.data.height === n.data.height &&
        prevStage.position.x === n.position.x &&
        prevStage.position.y === n.position.y
      )
        return prevStage
      return n
    }
    const v = mergedById.get(n.id)
    if (!v) return n
    sourceById.set(n.id, v)
    const prevNode = prevNodeById.get(n.id)
    return prevNode && prevSourceById.get(n.id) === v && prevNode.parentId === n.parentId &&
      prevNode.position.x === n.position.x && prevNode.position.y === n.position.y ? prevNode : n
  })
  // 边内容仅由上下游 id 与下游状态决定，二者均未变即复用（id 作 Map 键已保证）
  const edges = fresh.edges.map((e) => {
    const prevEdge = prevEdgeById.get(e.id)
    return prevEdge && prevEdge.data?.targetStatus === e.data?.targetStatus ? prevEdge : e
  })

  return { nodes, edges, timeline: fresh.timeline, sourceById }
}

/**
 * 选中态脱离数据派生单独应用：仅选中的节点/边换新引用，其余原样返回，
 * selectedId/selectedEdgeId 变化不打破 models 的引用保持，反之数据推送不清选中。
 */
// eslint-disable-next-line react-refresh/only-export-components -- 供选中态独立应用单测直接验证
export function applySelection(
  models: RunFlowModels,
  selectedId: string | null,
  selectedEdgeId: string | null,
): RunFlowModels {
  if (!selectedId && !selectedEdgeId) return models
  let nodesChanged = false
  const nodes = models.nodes.map((n) => {
    if (n.type !== 'runNode') return n
    const want = n.id === selectedId
    if ((n.selected ?? false) === want) return n
    nodesChanged = true
    return { ...n, selected: want }
  })
  let edgesChanged = false
  const edges = models.edges.map((e) => {
    const want = e.id === selectedEdgeId
    const emphasis = selectedId ? (e.source === selectedId || e.target === selectedId ? 'related' : 'muted') : undefined
    if ((e.selected ?? false) === want && e.data?.emphasis === emphasis) return e
    edgesChanged = true
    return { ...e, selected: want, data: { ...e.data, emphasis }, zIndex: want || emphasis === 'related' ? 1 : 0 }
  })
  if (!nodesChanged && !edgesChanged) return models
  return {
    ...models,
    nodes: nodesChanged ? nodes : models.nodes,
    edges: edgesChanged ? edges : models.edges,
  }
}

/**
 * 运行节点视图 → 泳道 React Flow 模型（复用编辑器 stageModel 反序列化）：
 * - stage_name 聚合阶段列 + position_x 恢复列序 + position_y 恢复行序（缺坐标按出现序兜底，无 dagre）；
 * - 节点 id = node_run_id（SSE 定位与 WS 日志共用），边按 node_name 关联；
 * - 运行快照只读：业务节点/阶段列均不可拖动。
 */
// eslint-disable-next-line react-refresh/only-export-components
export function toFlowModels(views: PipelineRunNodeView[]): {
  nodes: RunViewNode[]
  edges: DagFlowEdge[]
  timeline: Array<{ name: string; nodeRunIds: string[] }>
} {
  const model = loadStageModel(
    views.map((v) => ({
      id: v.id,
      pipeline_id: v.run_id,
      node_name: v.node_name,
      node_type: v.node_type,
      config: v.config_snapshot ?? {},
      depends_on: v.depends_on ?? [],
      timeout_seconds: null,
      position_x: v.position_x ?? null,
      position_y: v.position_y ?? null,
      created_at: '',
      updated_at: '',
    })),
  )
  const byName = new Map(views.map((v) => [v.node_name, v]))

  const stageNodes: RunStageFlowNode[] = model.stages.map((stage, i) => {
    const childCount = model.nodes.filter((n) => n.stageId === stage.id).length
    const height = stageHeight(childCount)
    return {
      id: stage.id,
      type: 'stage',
      draggable: false,
      selectable: false,
      position: { x: xOfStage(i), y: 0 },
      data: { name: stage.name, childCount, height },
      style: { width: COL_WIDTH, height },
    }
  })

  const runNodes: RunFlowNode[] = []
  const rowOfStage = new Map<string, number>()
  const stageNodeRunIds = new Map<string, string[]>()
  for (const n of model.nodes) {
    const row = rowOfStage.get(n.stageId) ?? 0
    rowOfStage.set(n.stageId, row + 1)
    const v = byName.get(n.id)
    if (!v) continue
    const ids = stageNodeRunIds.get(n.stageId) ?? []
    ids.push(v.id)
    stageNodeRunIds.set(n.stageId, ids)
    runNodes.push({
      id: v.id,
      type: 'runNode',
      parentId: n.stageId,
      draggable: false,
      connectable: false,
      position: { x: STAGE_PAD_X, y: localYOfRow(row) },
      data: {
        nodeName: v.node_name,
        nodeType: v.node_type,
        status: v.status,
        runId: v.run_id,
        durationSeconds: v.duration_seconds,
        config: v.config_snapshot,
        failureDetail: v.failure_detail ?? null,
      },
    })
  }

  // 边携带下游状态：中点圆点随 SSE 实时变色
  const edges = model.edgePairs
    .map(({ source, target }): DagFlowEdge | null => {
      const upstream = byName.get(source)
      const downstream = byName.get(target)
      if (!upstream || !downstream) return null
      return {
        ...makeDagEdge(`${upstream.id}->${downstream.id}`, upstream.id, downstream.id),
        type: 'statusEdge' as const,
        data: { targetStatus: downstream.status },
      }
    })
    .filter((e): e is DagFlowEdge => e !== null)

  return {
    nodes: [...stageNodes, ...runNodes],
    edges,
    timeline: model.stages.map((s) => ({ name: s.name, nodeRunIds: stageNodeRunIds.get(s.id) ?? [] })),
  }
}

export interface PipelineRunViewProps {
  runId: string
  onBack?: () => void
  /** 查看编排回调（宿主按 run.pipeline_id 组装编辑页路径跳转） */
  onOpenEditor?: (pipelineId: string) => void
}

/**
 * 每秒自 tick 的运行耗时文本（叶子组件）：把 1s 重渲染隔离在自身，
 * 避免运行页整页（含 ReactFlow 画布）每秒重绘。
 */
export function ElapsedTicker({ startedAt, finishedAt }: { startedAt?: string; finishedAt?: string | null }) {
  const [, setTick] = useState(0)
  const active = !finishedAt
  useEffect(() => {
    if (!active || !startedAt) return
    const timer = setInterval(() => setTick((t) => t + 1), 1000)
    return () => clearInterval(timer)
  }, [active, startedAt])
  const startMs = startedAt ? dayjs(startedAt).valueOf() : NaN
  const endMs = finishedAt ? dayjs(finishedAt).valueOf() : Date.now()
  // 非法时间串（NaN）直接不显示，避免渲染 NaNs
  if (!Number.isFinite(startMs) || !Number.isFinite(endMs)) return null
  const secs = Math.max(0, Math.round((endMs - startMs) / 1000))
  return <>{secs >= 60 ? `${Math.floor(secs / 60)}m${secs % 60}s` : `${secs}s`}</>
}

function RunViewInner({ runId, onBack, onOpenEditor }: PipelineRunViewProps) {
  const [logNodeId, setLogNodeId] = useState<string | null>(null)
  const [selection, setSelection] = useState<string | null>()
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  const [keyword, setKeyword] = useState('')
  const [failedOnly, setFailedOnly] = useState(false)
  const [surface, setSurface] = useState<'nodes' | 'graph'>('nodes')
  const isMobile = useIsMobile()
  const graphVisible = !isMobile || surface === 'graph'
  const { focusNode: focusViewport, fitGraph } = useDagViewport(graphVisible)
  const inspectorRef = useRef<HTMLDivElement>(null)
  // SSE 状态推进先于轮询到达时直接生效：node_run_id → { 状态, 接收时刻 }（覆盖查询快照）
  const [statusOverride, setStatusOverride] = useState<Record<string, StatusOverride>>({})
  // 画布 ErrorBoundary 重挂载纪元：渲染异常恢复后从干净状态重建画布子树
  const [boundaryEpoch, setBoundaryEpoch] = useState(0)

  const runQuery = useQuery({
    queryKey: ['pipeline-run', runId],
    queryFn: () => getPipelineRunStatus(runId),
    refetchInterval: (query) => {
      const status = query.state.data?.status
      return status === 'running' || status === 'pending' ? 10000 : false
    },
  })

  const viewsQuery = useQuery({
    queryKey: ['pipeline-run-nodes', runId],
    queryFn: () => getPipelineRunNodes(runId),
    refetchInterval: (query) => {
      const views = query.state.data ?? []
      const hasActive = views.some((v) => !isTerminalNodeStatus(v.status))
      return hasActive ? 10000 : false
    },
  })

  // SSE 节点状态实时同步：pipeline.node_status 事件按 node_run_id 定位
  useEffect(
    () =>
      subscribeEvents((evt) => {
        if (evt.run_id !== runId || evt.topic !== 'pipeline.node_status' || !evt.node_run_id) return
        const status = (evt.status ?? 'pending') as PipelineNodeRunStatus
        setStatusOverride((prev) => ({
          ...prev,
          [evt.node_run_id as string]: { status, at: Date.now() },
        }))
      }),
    [runId],
  )

  // 画布模型派生（查询快照 + SSE 覆盖），坐标全部来自 stageModel 布局函数。
  // 仅依赖数据：SSE 推送只重建状态变化节点（deriveFlowModels 引用保持），未变化节点跳过重渲染。
  const modelsCacheRef = useRef<RunFlowModels | null>(null)
  const models = useMemo(() => {
    const views = viewsQuery.data
    if (!views) return EMPTY_RUN_MODELS
    const next = deriveFlowModels(views, statusOverride, viewsQuery.dataUpdatedAt, modelsCacheRef.current)
    modelsCacheRef.current = next
    return next
  }, [viewsQuery.data, viewsQuery.dataUpdatedAt, statusOverride])
  const views = useMemo(() => Array.from(models.sourceById.values()), [models])
  const firstFailedId = views.find((view) => view.status === 'failed')?.id
  useEffect(() => {
    if (selection === undefined && viewsQuery.data) setSelection(firstFailedId ?? null)
  }, [selection, viewsQuery.data, firstFailedId])
  const selectedId = selection === undefined ? firstFailedId ?? null : selection
  const selectedNode = selectedId ? models.sourceById.get(selectedId) : undefined
  const logNode = logNodeId ? models.sourceById.get(logNodeId) ?? null : null
  const flowModels = useMemo(() => applySelection(models, selectedId, selectedEdgeId), [models, selectedId, selectedEdgeId])
  const outlineGroups = useMemo(() => models.timeline.map((stage) => ({
    id: stage.name,
    name: stage.name,
    items: stage.nodeRunIds.map((id) => {
      const node = models.sourceById.get(id)!
      return { id, name: node.node_name, type: node.node_type, config: node.config_snapshot, status: node.status }
    }),
  })), [models])
  const related = useMemo(() => {
    const upstream: PipelineRunNodeView[] = []
    const downstream: PipelineRunNodeView[] = []
    if (selectedId) {
      for (const edge of models.edges) {
        if (edge.target === selectedId) upstream.push(models.sourceById.get(edge.source)!)
        if (edge.source === selectedId) downstream.push(models.sourceById.get(edge.target)!)
      }
    }
    return { upstream, downstream }
  }, [models, selectedId])
  const run = runQuery.data
  const counts = useMemo(() => {
    const values: Record<PipelineNodeRunStatus, number> = { pending: 0, running: 0, success: 0, failed: 0, skipped: 0, aborted: 0 }
    for (const view of views) values[view.status]++
    return values
  }, [views])
  const commitSha = views.find((view) => typeof view.outputs?.GIT_COMMIT === 'string' && view.outputs.GIT_COMMIT)?.outputs.GIT_COMMIT as string | undefined

  const selectNode = useCallback((id: string) => {
    setSelection(id)
    setSelectedEdgeId(null)
    focusViewport(id)
  }, [focusViewport])
  const selectOnCanvas = (id: string) => {
    setSelection(id)
    setSelectedEdgeId(null)
  }
  const revealInspector = () => requestAnimationFrame(() => inspectorRef.current?.scrollIntoView?.({ block: 'start' }))
  const selectAndReveal = (id: string) => {
    selectNode(id)
    if (isMobile) revealInspector()
  }
  const locateFailure = () => {
    if (!firstFailedId) return
    setKeyword('')
    selectNode(firstFailedId)
    if (isMobile) revealInspector()
  }
  const openLogDrawer = useCallback((id: string) => {
    selectNode(id)
    setLogNodeId(id)
  }, [selectNode])

  // 运行级操作：pending/running 可取消，failed/aborted 可重试；成功后刷新运行与节点状态
  const cancelMutation = useMutation({
    mutationFn: () => cancelPipelineRun(runId),
    onSuccess: () => {
      message.success('已请求取消，运行即将中止')
      void Promise.all([runQuery.refetch(), viewsQuery.refetch()])
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })
  const retryMutation = useMutation({
    mutationFn: () => retryPipelineRun(runId),
    onSuccess: () => {
      message.success('已发起重试，已成功节点将断点续跑')
      void Promise.all([runQuery.refetch(), viewsQuery.refetch()])
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })
  const runActive = run?.status === 'running' || run?.status === 'pending'
  const canCancel = runActive
  const canRetry = run?.status === 'failed' || run?.status === 'aborted'

  // 加载失败兜底：节点列表失败 → 画布区 Result；运行状态失败 → 顶部告警（画布数据不受牵连）
  const viewsError = viewsQuery.isError
  const runError = runQuery.isError
  const sseStatus = useSSEStatus()
  const { refetch: refetchViews } = viewsQuery
  const { refetch: refetchRun } = runQuery
  const reload = useCallback(() => {
    if (viewsError) void refetchViews()
    if (runError) void refetchRun()
  }, [viewsError, runError, refetchViews, refetchRun])

  // 节点卡片快捷操作（hover 悬浮按钮）：引用保持依赖 mutate/openLogDrawer 稳定性，避免画布整体重渲染
  const { mutate: retryRunMutate } = retryMutation
  const nodeActions = useMemo(
    () => ({
      openLog: openLogDrawer,
      retryRun: () => retryRunMutate(),
      canRetry,
    }),
    [openLogDrawer, retryRunMutate, canRetry],
  )

  const runIcon = run?.status === 'failed' ? <ExclamationCircleOutlined /> : run?.status === 'success' ? <CheckCircleOutlined /> : <PlayCircleOutlined />
  const refreshAfterApproval = () => { void Promise.all([refetchViews(), refetchRun()]) }

  return (
    <div className="ud-dag-page ud-dag-run">
      <header className="ud-dag-page-head">
        <div>
          <p className="ud-dag-kicker">流水线工作台</p>
          <h1>
            {(run?.pipeline?.application?.name || run?.application_name)
              ? `${run.pipeline?.application?.name || run.application_name} · `
              : ''}
            DAG 运行详情
          </h1>
          <p>从任务状态定位失败，先看诊断，再按需查看日志。</p>
        </div>
        <div className="ud-dag-actions">
          {onBack && <Button icon={<ArrowLeftOutlined />} onClick={onBack}>返回</Button>}
          {run && onOpenEditor && <Button icon={<EditOutlined />} data-testid="open-editor" onClick={() => onOpenEditor(run.pipeline_id)}>查看编排</Button>}
        </div>
      </header>
      <section className="ud-dag-summary" aria-label="运行摘要">
        <div className="ud-dag-summary-main">
          <span className="ud-dag-summary-icon" data-status={run?.status} aria-hidden="true">{runIcon}</span>
          <div className="ud-dag-summary-identity">
            <strong>{run ? runLabels[run.status] : runError ? '运行状态未知' : '加载运行状态'}</strong>
            <small title={runId} className="ud-mono">{runId.slice(0, 12)}</small>
          </div>
          <div className="ud-dag-summary-meta">
            {commitSha && <span data-testid="run-commit" title={commitSha}><BranchesOutlined aria-hidden="true" /> <span className="ud-mono">{commitSha.slice(0, 8)}</span></span>}
            {run?.started_at && (runActive || run.finished_at || run.duration_seconds != null) && (
              <span data-testid="run-elapsed" title="运行总耗时"><ClockCircleOutlined aria-hidden="true" />
                {run.finished_at || runActive ? <ElapsedTicker startedAt={run.started_at} finishedAt={run.finished_at} /> : `${run.duration_seconds} 秒`}
              </span>
            )}
          </div>
        </div>
        <div className="ud-dag-actions">
          {views.length > 0 && (
            <div className="ud-dag-progress" data-testid="run-progress">
              <span>{counts.success}/{views.length} 成功{progressStates.slice(1).map(([status, label]) => counts[status] > 0 && ` · ${counts[status]} ${label}`)}</span>
              <div className="ud-dag-progress-track" aria-hidden="true">
                {progressStates.map(([status]) => counts[status] > 0 && <i key={status} data-status={status} style={{ flex: counts[status] }} />)}
              </div>
            </div>
          )}
          {firstFailedId && <Button type="primary" icon={<AimOutlined />} data-testid="run-locate-failure" onClick={locateFailure}>定位失败</Button>}
          {canCancel && (
            <Popconfirm title="取消该运行？" description="运行中的节点将被中止，未执行节点标记为跳过"
              okText="确认取消" okButtonProps={{ danger: true }} onConfirm={() => cancelMutation.mutate()}>
              <Button danger icon={<StopOutlined />} loading={cancelMutation.isPending} data-testid="run-cancel">取消运行</Button>
            </Popconfirm>
          )}
        </div>
      </section>

      <RunNodeActionsContext.Provider value={nodeActions}>
        {sseStatus === 'reconnecting' && (
          <Alert
            type="warning"
            showIcon
            data-testid="sse-reconnecting"
            message="实时连接已断开，正在重连…"
            description="状态更新可能延迟，已自动按退避间隔换票重建连接"
            style={{ marginBottom: 12 }}
          />
        )}
        {runError && !viewsError && (
          <Alert
            type="warning"
            showIcon
            data-testid="run-load-error"
            message="运行状态加载失败"
            description="可能是网络波动或后端服务未响应，节点状态暂以最近一次数据展示"
            action={
              <Button size="small" data-testid="run-reload" onClick={reload}>
                重试
              </Button>
            }
          />
        )}
        {canRetry && (
          <Alert
            type="warning" showIcon data-testid="retry-alert" className="ud-dag-retry"
            message={<><strong>断点续跑</strong> · 复用已成功节点的产出，重跑失败或中止节点及其下游</>}
            action={<Button icon={<RedoOutlined />} loading={retryMutation.isPending} data-testid="run-retry" onClick={() => retryMutation.mutate()}>一键重试</Button>}
          />
        )}
        {viewsQuery.isLoading || (viewsError && !viewsQuery.data) || views.length === 0 ? (
          <div className="ud-dag-load" data-testid="dag-run-canvas" aria-busy={viewsQuery.isLoading}>
            {viewsQuery.isLoading ? <Spin /> : viewsError ? (
              <Result status="warning" title="加载失败" subTitle="可能是网络波动或后端服务未响应，请稍后重试"
                extra={<Button type="primary" data-testid="run-reload" loading={viewsQuery.isFetching} onClick={reload}>重试</Button>} />
            ) : '该运行没有 DAG 节点（可能为非编排引擎构建）'}
          </div>
        ) : (
          <>
            {viewsError && <Alert type="warning" showIcon message="节点状态刷新失败，当前展示最近一次数据"
              action={<Button size="small" data-testid="run-reload" onClick={reload}>重试</Button>} />}
            {isMobile && (
              <div className="ud-dag-switch ud-dag-surface" aria-label="窄屏运行视图" role="group">
                <button type="button" aria-pressed={surface === 'nodes'} onClick={() => setSurface('nodes')}><OrderedListOutlined aria-hidden="true" /> 任务列表</button>
                <button type="button" aria-pressed={surface === 'graph'} onClick={() => setSurface('graph')}><NodeIndexOutlined aria-hidden="true" /> 依赖画布</button>
              </div>
            )}
            <div className="ud-dag-workbench">
              <aside className="ud-dag-rail" aria-label="任务大纲" hidden={isMobile && graphVisible}>
                <div className="ud-dag-panel-head">
                  <h2><OrderedListOutlined aria-hidden="true" /> 任务大纲</h2>
                  <span className="ud-dag-panel-hint">{views.length} 个任务</span>
                </div>
                <div className="ud-dag-rail-filters">
                  <div className="ud-dag-switch" role="group" aria-label="任务筛选">
                    <button type="button" aria-pressed={!failedOnly} onClick={() => setFailedOnly(false)}>全部 {views.length}</button>
                    <button type="button" aria-pressed={failedOnly} onClick={() => setFailedOnly(true)}>失败 {counts.failed}</button>
                  </div>
                </div>
                <DagOutline groups={outlineGroups} selectedId={selectedId} keyword={keyword} onSearch={setKeyword}
                  failedOnly={failedOnly} onSelect={selectAndReveal} />
              </aside>
              <section className="ud-dag-center" aria-label="运行依赖画布" hidden={!graphVisible}>
                <ErrorBoundary key={boundaryEpoch} onReset={() => setBoundaryEpoch((epoch) => epoch + 1)} resetLabel="重试画布">
                  <div className="ud-dag-panel-head">
                    <h2><NodeIndexOutlined aria-hidden="true" /> 依赖画布</h2>
                    <div className="ud-dag-legend"><span>依赖</span><span>所选链路</span></div>
                  </div>
                  <div className="ud-dag-viewport" data-testid="dag-run-canvas">
                    <ReactFlow
                      nodes={flowModels.nodes}
                      edges={flowModels.edges}
                      nodeTypes={nodeTypes}
                      edgeTypes={edgeTypes}
                      onNodeClick={(_, node) => {
                        if (node.type !== 'runNode') return
                        selectOnCanvas(node.id)
                        if (isMobile) revealInspector()
                      }}
                      onNodesChange={(changes) => {
                        const next = changes.find((change) => change.type === 'select' && change.selected)
                        if (next?.type === 'select') selectOnCanvas(next.id)
                        else if (changes.some((change) => change.type === 'select' && change.id === selectedId)) setSelection(null)
                      }}
                      onPaneClick={() => { setSelection(null); setSelectedEdgeId(null) }}
                      onEdgeClick={(_, edge) => setSelectedEdgeId(edge.id)}
                      nodesDraggable={false}
                      nodesConnectable={false}
                      edgesFocusable={false}
                      deleteKeyCode={null}
                      multiSelectionKeyCode={null}
                      minZoom={DAG_MIN_ZOOM}
                    >
                      <Background variant={BackgroundVariant.Dots} gap={20} size={1} color="var(--ud-border-strong)" />
                    </ReactFlow>
                  </div>
                  <div className="ud-dag-canvas-footer">
                    <span>选择节点查看诊断</span>
                    <DagCanvasTools onFit={fitGraph} />
                  </div>
                  {graphVisible && <RunTimeline views={views} stages={models.timeline} selectedId={selectedId} onSelectNodeRunId={selectNode} />}
                </ErrorBoundary>
              </section>
              <div className="ud-dag-inspector" ref={inspectorRef}>
                <RunInspector node={selectedNode} upstream={related.upstream} downstream={related.downstream}
                  onSelect={selectAndReveal} onOpenLog={openLogDrawer} onApprovalChanged={refreshAfterApproval} />
              </div>
            </div>
          </>
        )}
      </RunNodeActionsContext.Provider>

      <NodeLogDrawer node={logNode} onClose={() => setLogNodeId(null)} />
    </div>
  )
}

export default function PipelineRunView(props: PipelineRunViewProps) {
  return (
    <ReactFlowProvider key={props.runId}>
      <RunViewInner {...props} />
    </ReactFlowProvider>
  )
}
