import { useEffect, useMemo, useState } from 'react'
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
import { useQuery } from '@tanstack/react-query'
import { ArrowLeftOutlined } from '@ant-design/icons'
import { Button, Space, Spin, Tag, Typography } from 'antd'
import { getPipelineRunNodes, getPipelineRunStatus } from '../../../api/pipelines'
import { subscribeEvents } from '../../../api/sse'
import { COL_WIDTH, STAGE_PAD_X, loadStageModel, localYOfRow, stageHeight, xOfStage } from '../editor/stageModel'
import StageNode from '../editor/StageNode'
import { makeDagEdge } from '../dagMeta'
import DagStatusEdge from './DagStatusEdge'
import RunNode, { type RunNodeData } from './RunNode'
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

/**
 * 运行节点视图 → 泳道 React Flow 模型（复用编辑器 stageModel 反序列化）：
 * - stage_name 聚合阶段列 + position_x 恢复列序 + position_y 恢复行序（缺坐标按出现序兜底，无 dagre）；
 * - 节点 id = node_run_id（SSE 定位与 WS 日志共用），边按 node_name 关联；
 * - 完全只读：业务节点/阶段列均不可拖动，交互仅剩点击查看日志。
 */
export function toFlowModels(views: PipelineRunNodeView[]): { nodes: RunViewNode[]; edges: DagFlowEdge[] } {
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
  for (const n of model.nodes) {
    const row = rowOfStage.get(n.stageId) ?? 0
    rowOfStage.set(n.stageId, row + 1)
    const v = byName.get(n.id)
    if (!v) continue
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

  return { nodes: [...stageNodes, ...runNodes], edges }
}

interface PipelineRunViewProps {
  runId: string
  onBack?: () => void
}

/**
 * DAG 运行视图（只读泳道画布）：节点配色随状态实时变化。
 * 状态主通道为 SSE（pipeline.node_status 携带 run_id/node_run_id），
 * 活跃运行 10s 轮询兜底（断线/丢推送补偿）；点击节点弹出日志抽屉（节点 WS）。
 */
function RunViewInner({ runId, onBack }: PipelineRunViewProps) {
  const [logNode, setLogNode] = useState<PipelineRunNodeView | null>(null)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  // SSE 状态推进先于轮询到达时直接生效：node_run_id → 最新状态（覆盖查询快照）
  const [statusOverride, setStatusOverride] = useState<Record<string, PipelineNodeRunStatus>>({})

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
        setStatusOverride((prev) => ({
          ...prev,
          [evt.node_run_id as string]: (evt.status ?? 'pending') as PipelineNodeRunStatus,
        }))
      }),
    [runId],
  )

  // 画布模型派生（查询快照 + SSE 覆盖），坐标全部来自 stageModel 布局函数
  const models = useMemo(() => {
    const views = viewsQuery.data
    if (!views) return { nodes: [], edges: [] }
    const merged = views.map((v) => {
      const status = statusOverride[v.id]
      return status ? { ...v, status } : v
    })
    const { nodes, edges } = toFlowModels(merged)
    return {
      nodes: nodes.map((n) => (n.id === selectedId ? { ...n, selected: true } : n)),
      edges: edges.map((e) => (e.id === selectedEdgeId ? { ...e, selected: true } : e)),
    }
  }, [viewsQuery.data, statusOverride, selectedId, selectedEdgeId])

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

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <Space>
        {onBack && (
          <Button icon={<ArrowLeftOutlined />} onClick={onBack}>
            返回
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
      </Space>

      <GlassCard styles={{ body: { padding: 12 } }}>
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
              nodes={models.nodes}
              edges={models.edges}
              nodeTypes={nodeTypes}
              edgeTypes={edgeTypes}
              onNodeClick={(_, node) => {
                if (node.type !== 'runNode') return
                setSelectedId(node.id)
                const view = (viewsQuery.data ?? []).find((v) => v.id === node.id)
                if (view) setLogNode(view)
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

      <NodeLogDrawer node={logNode} onClose={() => setLogNode(null)} />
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
