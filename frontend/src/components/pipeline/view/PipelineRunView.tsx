import { useEffect, useMemo, useState } from 'react'
import {
  Background,
  BackgroundVariant,
  Controls,
  ReactFlow,
  ReactFlowProvider,
  useEdgesState,
  useNodesState,
  type Node,
  type EdgeTypes,
  type NodeTypes,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { useQuery } from '@tanstack/react-query'
import { ArrowLeftOutlined } from '@ant-design/icons'
import { Button, Space, Spin, Tag, Typography } from 'antd'
import { getPipelineRunNodes, getPipelineRunStatus } from '../../../api/pipelines'
import { subscribeEvents } from '../../../api/sse'
import { autoLayout } from '../editor/layout'
import { makeDagEdge } from '../dagMeta'
import DagStatusEdge from './DagStatusEdge'
import RunNode, { type RunNodeData } from './RunNode'
import NodeLogDrawer from './NodeLogDrawer'
import GlassCard from '../../ui/GlassCard'
import { BUILD_STATUS_TEXT } from '../../StatusTag'
import type { DagFlowEdge } from '../editor/types'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'

const nodeTypes: NodeTypes = { runNode: RunNode }
const edgeTypes: EdgeTypes = { statusEdge: DagStatusEdge }

type RunFlowNode = Node<RunNodeData>

const isTerminalNodeStatus = (s: PipelineNodeRunStatus): boolean =>
  s === 'success' || s === 'failed' || s === 'skipped' || s === 'aborted'

/** 运行节点视图 → React Flow 模型：节点 id = node_run_id（SSE 定位与 WS 日志共用），边按 node_name 关联 */
export function toFlowModels(views: PipelineRunNodeView[]): { nodes: RunFlowNode[]; edges: DagFlowEdge[] } {
  const byName = new Map(views.map((v) => [v.node_name, v]))
  const nodes: RunFlowNode[] = views.map((v) => ({
    id: v.id,
    type: 'runNode' as const,
    position: { x: v.position_x ?? 0, y: v.position_y ?? 0 },
    data: {
      nodeName: v.node_name,
      nodeType: v.node_type,
      status: v.status,
      durationSeconds: v.duration_seconds,
      config: v.config_snapshot,
    },
  }))
  const edges: DagFlowEdge[] = []
  for (const v of views) {
    for (const dep of v.depends_on ?? []) {
      const upstream = byName.get(dep)
      if (!upstream) continue // 依赖已被归档/更名：跳过该边，画布仍可读
      // 边携带下游状态：中点圆点随 SSE 实时变色
      edges.push({
        ...makeDagEdge(`${upstream.id}->${v.id}`, upstream.id, v.id),
        type: 'statusEdge',
        data: { targetStatus: v.status },
      })
    }
  }
  return { nodes, edges }
}

interface PipelineRunViewProps {
  runId: string
  onBack?: () => void
}

/**
 * DAG 运行视图（只读画布）：节点配色随状态实时变化。
 * 状态主通道为 SSE（pipeline.node_status 携带 run_id/node_run_id），
 * 活跃运行 10s 轮询兜底（断线/丢推送补偿）；点击节点弹出日志抽屉（节点 WS）。
 */
function RunViewInner({ runId, onBack }: PipelineRunViewProps) {
  const [nodes, setNodes, onNodesChange] = useNodesState<RunFlowNode>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<DagFlowEdge>([])
  const [logNode, setLogNode] = useState<PipelineRunNodeView | null>(null)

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

  // 初始落位：有坐标按定义，缺失则 dagre 自动排版
  useEffect(() => {
    const views = viewsQuery.data
    if (!views) return
    const { nodes: flowNodes, edges: flowEdges } = toFlowModels(views)
    const needLayout = views.some((v) => v.position_x == null || v.position_y == null)
    setNodes(needLayout ? autoLayout(flowNodes, flowEdges) : flowNodes)
    setEdges(flowEdges)
  }, [viewsQuery.data, setNodes, setEdges])

  // SSE 节点状态实时同步：pipeline.node_status 事件按 node_run_id 定位
  useEffect(
    () =>
      subscribeEvents((evt) => {
        if (evt.run_id !== runId || evt.topic !== 'pipeline.node_status' || !evt.node_run_id) return
        setNodes((nds) =>
          nds.map((n) =>
            n.id === evt.node_run_id
              ? { ...n, data: { ...n.data, status: (evt.status ?? 'pending') as PipelineNodeRunStatus } }
              : n,
          ),
        )
      }),
    [runId, setNodes],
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
              nodes={nodes}
              edges={edges}
              onNodesChange={onNodesChange}
              onEdgesChange={onEdgesChange}
              nodeTypes={nodeTypes}
              edgeTypes={edgeTypes}
              onNodeClick={(_, node) => {
                const view = (viewsQuery.data ?? []).find((v) => v.id === node.id)
                if (view) setLogNode(view)
              }}
              nodesDraggable={false}
              nodesConnectable={false}
              elementsSelectable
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
