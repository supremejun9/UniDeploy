import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Background,
  BackgroundVariant,
  Controls,
  ReactFlow,
  ReactFlowProvider,
  type EdgeTypes,
  type Node,
  type NodeTypes,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { useMutation, useQuery } from '@tanstack/react-query'
import { ArrowLeftOutlined, RedoOutlined, StopOutlined } from '@ant-design/icons'
import { Alert, Button, Popconfirm, Space, Spin, Tag, Typography, message } from 'antd'
import dayjs from 'dayjs'
import {
  cancelPipelineRun,
  getPipelineRunNodes,
  getPipelineRunStatus,
  retryPipelineRun,
} from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import { subscribeEvents } from '../../../api/sse'
import { COL_WIDTH, STAGE_PAD_X, loadStageModel, localYOfRow, stageHeight, xOfStage } from '../editor/stageModel'
import StageNode from '../editor/StageNode'
import { makeDagEdge } from '../dagMeta'
import DagStatusEdge from './DagStatusEdge'
import RunNode, { type RunNodeData } from './RunNode'
import RunTimeline from './RunTimeline'
import NodeLogDrawer from './NodeLogDrawer'
import GlassCard from '../../ui/GlassCard'
import { BUILD_STATUS_TEXT } from '../../StatusTag'
import type { StageFlowNode } from '../editor/types'
import type { DagFlowEdge } from '../editor/types'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'

const nodeTypes: NodeTypes = { runNode: RunNode, stage: StageNode }
const edgeTypes: EdgeTypes = { statusEdge: DagStatusEdge }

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
    if (!ov) return v
    if (pollAt > ov.at) return v
    if (isTerminalNodeStatus(v.status) && !isTerminalNodeStatus(ov.status)) return v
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
    // view 引用未变 → 上版节点对象（含 data）原样复用
    return prevNode && prevSourceById.get(n.id) === v ? prevNode : n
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
    if ((e.selected ?? false) === want) return e
    edgesChanged = true
    return { ...e, selected: want }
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
 * - 完全只读：业务节点/阶段列均不可拖动，交互仅剩点击查看日志。
 */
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
        durationSeconds: v.duration_seconds,
        config: v.config_snapshot,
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

/**
 * DAG 运行视图（只读泳道画布）：节点配色随状态实时变化。
 * 状态主通道为 SSE（pipeline.node_status 携带 run_id/node_run_id），
 * 活跃运行 10s 轮询兜底（断线/丢推送补偿）；点击节点弹出日志抽屉（节点 WS）。
 */
function RunViewInner({ runId, onBack, onOpenEditor }: PipelineRunViewProps) {
  const [logNode, setLogNode] = useState<PipelineRunNodeView | null>(null)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  // SSE 状态推进先于轮询到达时直接生效：node_run_id → { 状态, 接收时刻 }（覆盖查询快照）
  const [statusOverride, setStatusOverride] = useState<Record<string, StatusOverride>>({})

  const runQuery = useQuery({
    queryKey: ['pipeline-run', runId],
    queryFn: () => getPipelineRunStatus(runId),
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
  // 选中态二次应用：与数据派生解耦，选中/取消选中只换选中项引用
  const flowModels = useMemo(
    () => applySelection(models, selectedId, selectedEdgeId),
    [models, selectedId, selectedEdgeId],
  )

  // 日志抽屉持有的节点快照跟随最新视图状态（运行中节点状态推进）
  useEffect(() => {
    if (!logNode || !viewsQuery.data) return
    const fresh = viewsQuery.data.find((v) => v.id === logNode.id)
    if (fresh && fresh !== logNode) setLogNode(fresh)
  }, [viewsQuery.data, logNode])

  const activeCount = useMemo(
    () => (viewsQuery.data ?? []).filter((v) => !isTerminalNodeStatus(v.status)).length,
    [viewsQuery.data],
  )
  const run = runQuery.data

  const runActive = (viewsQuery.data ?? []).some((v) => !isTerminalNodeStatus(v.status))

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

  const doneCount = useMemo(
    () => (viewsQuery.data ?? []).filter((v) => isTerminalNodeStatus(v.status)).length,
    [viewsQuery.data],
  )
  const totalCount = (viewsQuery.data ?? []).length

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
  const canCancel = run?.status === 'running' || run?.status === 'pending'
  const canRetry = run?.status === 'failed' || run?.status === 'aborted'

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <Space>
        {onBack && (
          <Button icon={<ArrowLeftOutlined />} onClick={onBack}>
            返回
          </Button>
        )}
        {run && onOpenEditor && (
          <Button size="small" data-testid="open-editor" onClick={() => onOpenEditor(run.pipeline_id)}>
            查看编排
          </Button>
        )}
        <Typography.Title level={4} style={{ margin: 0 }}>
          运行画布
        </Typography.Title>
        {run && <Tag color={run.status === 'success' ? 'green' : run.status === 'failed' ? 'red' : 'blue'}>{BUILD_STATUS_TEXT[run.status] ?? run.status}</Tag>}
        {activeCount > 0 && (
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {activeCount} 个节点执行中，状态实时同步
          </Typography.Text>
        )}
        {totalCount > 0 && (
          <Typography.Text type="secondary" style={{ fontSize: 12 }} data-testid="run-progress">
            已完成 {doneCount}/{totalCount}
          </Typography.Text>
        )}
        {run?.started_at && (
          <Typography.Text type="secondary" style={{ fontSize: 12 }} data-testid="run-elapsed">
            总耗时 <ElapsedTicker startedAt={run.started_at} finishedAt={run.finished_at} />
            {runActive ? '（进行中）' : ''}
          </Typography.Text>
        )}
        {canCancel && (
          <Popconfirm
            title="取消该运行？"
            description="运行中的节点将被中止，未执行节点标记为跳过"
            okText="确认取消"
            okButtonProps={{ danger: true }}
            onConfirm={() => cancelMutation.mutate()}
          >
            <Button
              danger
              size="small"
              icon={<StopOutlined />}
              loading={cancelMutation.isPending}
              data-testid="run-cancel"
            >
              取消运行
            </Button>
          </Popconfirm>
        )}
      </Space>

      {canRetry && (
        <Alert
          type="warning"
          showIcon
          data-testid="retry-alert"
          message={`该运行已${run?.status === 'aborted' ? '中止' : '失败'}`}
          description="重试将断点续跑：已成功节点复用产出跳过，仅重跑失败/中止节点及其下游"
          action={
            <Button
              size="small"
              icon={<RedoOutlined />}
              loading={retryMutation.isPending}
              data-testid="run-retry"
              onClick={() => retryMutation.mutate()}
            >
              重试
            </Button>
          }
        />
      )}

      <GlassCard styles={{ body: { padding: 12 } }}>
        <RunTimeline
          views={viewsQuery.data ?? []}
          stages={models.timeline}
          onSelectNodeRunId={openLogDrawer}
        />
        <div
          data-testid="dag-run-canvas"
          style={{ height: 560, borderRadius: 10, overflow: 'hidden', background: 'rgba(255,255,255,0.55)' }}
        >
          {viewsQuery.isLoading ? (
            <div style={{ display: 'flex', height: '100%', alignItems: 'center', justifyContent: 'center' }}>
              <Spin />
            </div>
          ) : (viewsQuery.data ?? []).length === 0 ? (
            <div style={{ display: 'flex', height: '100%', alignItems: 'center', justifyContent: 'center' }}>
              <Typography.Text type="secondary">该运行没有 DAG 节点（可能为非编排引擎构建）</Typography.Text>
            </div>
          ) : (
            <ReactFlow
              nodes={flowModels.nodes}
              edges={flowModels.edges}
              nodeTypes={nodeTypes}
              edgeTypes={edgeTypes}
              onNodeClick={(_, node) => {
                if (node.type !== 'runNode') return
                openLogDrawer(node.id)
              }}
              onPaneClick={() => {
                setSelectedId(null)
                setSelectedEdgeId(null)
              }}
              onEdgeClick={(_, edge) => setSelectedEdgeId(edge.id)}
              nodesDraggable={false}
              nodesConnectable={false}
              edgesFocusable={false}
              fitView
            >
              <Background variant={BackgroundVariant.Dots} gap={18} size={1} />
              <Controls showInteractive={false} />
            </ReactFlow>
          )}
        </div>
      </GlassCard>

      <NodeLogDrawer node={logNode} onClose={() => setLogNode(null)} onApprovalChanged={() => void viewsQuery.refetch()} />
    </div>
  )
}

export default function PipelineRunView(props: PipelineRunViewProps) {
  return (
    <ReactFlowProvider>
      <RunViewInner {...props} />
    </ReactFlowProvider>
  )
}
