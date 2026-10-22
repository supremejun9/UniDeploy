import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  addEdge,
  Background,
  BackgroundVariant,
  Controls,
  ReactFlow,
  ReactFlowProvider,
  useEdgesState,
  useNodesState,
  useReactFlow,
  type Connection,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { useMutation, useQuery } from '@tanstack/react-query'
import { ArrowLeftOutlined, BgColorsOutlined, SaveOutlined } from '@ant-design/icons'
import { Button, Popconfirm, Space, Spin, Tag, Typography, message } from 'antd'
import { listPipelineNodes, savePipelineNodes } from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import { NODE_TYPE_META, NODE_WIDTH, nextNodeName } from '../dagMeta'
import { autoLayout } from './layout'
import CanvasNode from './CanvasNode'
import NodePalette from './NodePalette'
import PropertiesPanel from './PropertiesPanel'
import type { DagFlowEdge, DagFlowNode, DagNodeData } from './types'
import type { PipelineNodeType } from '../../../types/pipeline'

const nodeTypes = { dagNode: CanvasNode }

/** 依赖边统一视觉：直角平滑折线（方向自上而下即依赖方向） */
const makeEdge = (source: string, target: string): DagFlowEdge => ({
  id: `${source}->${target}`,
  source,
  target,
  type: 'smoothstep',
  style: { strokeWidth: 1.8 },
})

interface PipelineEditorProps {
  pipelineId: string
  applicationName?: string
  onBack?: () => void
}

/**
 * DAG 编排画布（编辑态）：左节点库 / 中 React Flow 画布 / 右属性面板。
 * 画布节点 id = node_name（后端 depends_on 以节点名关联，编辑全程天然一致）；
 * 保存时把 nodes/edges 转换为 { nodes: [{node_name, node_type, config, depends_on, 坐标}] }。
 */
function EditorInner({ pipelineId, applicationName, onBack }: PipelineEditorProps) {
  const [nodes, setNodes, onNodesChange] = useNodesState<DagFlowNode>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<DagFlowEdge>([])
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const wrapperRef = useRef<HTMLDivElement>(null)
  const { screenToFlowPosition } = useReactFlow()
  const [messageApi, contextHolder] = message.useMessage()

  const defsQuery = useQuery({
    queryKey: ['pipeline-nodes', pipelineId],
    queryFn: () => listPipelineNodes(pipelineId),
  })

  // 加载编排：已有坐标按原样落位；缺失坐标的画布先自动排版再进入
  useEffect(() => {
    const defs = defsQuery.data
    if (!defs) return
    const flowNodes: DagFlowNode[] = defs.map((d) => ({
      id: d.node_name,
      type: 'dagNode',
      position: { x: d.position_x ?? 0, y: d.position_y ?? 0 },
      data: {
        nodeName: d.node_name,
        nodeType: d.node_type,
        config: d.config ?? {},
        timeoutSeconds: d.timeout_seconds ?? null,
      },
    }))
    const flowEdges: DagFlowEdge[] = defs.flatMap((d) =>
      (d.depends_on ?? []).map((dep) => makeEdge(dep, d.node_name)),
    )
    const needLayout = defs.some((d) => d.position_x == null || d.position_y == null)
    setNodes(needLayout ? autoLayout(flowNodes, flowEdges) : flowNodes)
    setEdges(flowEdges)
  }, [defsQuery.data, setNodes, setEdges])

  const selected = useMemo(
    () => nodes.find((n) => n.id === selectedId) ?? null,
    [nodes, selectedId],
  )

  const onConnect = useCallback(
    (connection: Connection) => {
      if (connection.source === connection.target) return
      setEdges((eds) => {
        const dup = eds.some(
          (e) => e.source === connection.source && e.target === connection.target,
        )
        if (dup || !connection.source || !connection.target) return eds
        return addEdge(makeEdge(connection.source, connection.target), eds)
      })
    },
    [setEdges],
  )

  const onDrop = useCallback(
    (event: React.DragEvent) => {
      event.preventDefault()
      const type = event.dataTransfer.getData('application/unideploy-node-type') as PipelineNodeType
      if (!type || !NODE_TYPE_META[type]) return
      const position = screenToFlowPosition({ x: event.clientX, y: event.clientY })
      const name = nextNodeName(nodes.map((n) => n.id), type)
      const node: DagFlowNode = {
        id: name,
        type: 'dagNode',
        position: { x: position.x - NODE_WIDTH / 2, y: position.y - 32 },
        data: {
          nodeName: name,
          nodeType: type,
          config: { ...NODE_TYPE_META[type].defaultConfig },
          timeoutSeconds: null,
        },
      }
      setNodes((nds) => [...nds, node])
      setSelectedId(name)
    },
    [nodes, screenToFlowPosition, setNodes],
  )

  // 属性面板回写：只更新目标节点 data，保持其余节点引用稳定（渲染性能）
  const patchSelected = useCallback(
    (patch: Partial<DagNodeData>) => {
      if (!selectedId) return
      setNodes((nds) =>
        nds.map((n) => (n.id === selectedId ? { ...n, data: { ...n.data, ...patch } } : n)),
      )
    },
    [selectedId, setNodes],
  )

  const saveMutation = useMutation({
    mutationFn: () => {
      const payloadNodes = nodes.map((n) => ({
        node_name: n.data.nodeName,
        node_type: n.data.nodeType,
        config: n.data.config,
        depends_on: edges.filter((e) => e.target === n.id).map((e) => e.source),
        timeout_seconds: n.data.timeoutSeconds ?? null,
        position_x: Math.round(n.position.x),
        position_y: Math.round(n.position.y),
      }))
      if (payloadNodes.length === 0) {
        return Promise.reject(new Error('画布为空：至少添加一个节点'))
      }
      return savePipelineNodes(pipelineId, { nodes: payloadNodes })
    },
    onSuccess: () => messageApi.success('编排已保存'),
    onError: (err) => messageApi.error(extractErrorMessage(err)),
  })

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      {contextHolder}
      <Space style={{ justifyContent: 'space-between', width: '100%' }}>
        <Space>
          {onBack && (
            <Button icon={<ArrowLeftOutlined />} onClick={onBack}>
              返回
            </Button>
          )}
          <Typography.Title level={4} style={{ margin: 0 }}>
            编排画布
            {applicationName ? <Tag style={{ marginLeft: 8 }}>{applicationName}</Tag> : null}
          </Typography.Title>
        </Space>
        <Space>
          <Button
            icon={<BgColorsOutlined />}
            data-testid="auto-layout"
            onClick={() => setNodes((nds) => autoLayout(nds, edges))}
          >
            自动排版
          </Button>
          <Popconfirm
            title="以画布当前内容全量保存编排？"
            description="同名节点沿用原身份；删除的节点若已被运行引用将归档保留"
            onConfirm={() => saveMutation.mutate()}
          >
            <Button
              type="primary"
              icon={<SaveOutlined />}
              loading={saveMutation.isPending}
              data-testid="save-pipeline"
            >
              保存编排
            </Button>
          </Popconfirm>
        </Space>
      </Space>

      <div style={{ display: 'flex', gap: 12, alignItems: 'stretch' }}>
        <NodePalette />
        <div
          ref={wrapperRef}
          data-testid="dag-canvas"
          style={{
            flex: 1,
            height: 620,
            border: '1px solid rgba(0,0,0,0.08)',
            borderRadius: 12,
            overflow: 'hidden',
            background: 'rgba(255,255,255,0.55)',
          }}
        >
          {defsQuery.isLoading ? (
            <div style={{ display: 'flex', height: '100%', alignItems: 'center', justifyContent: 'center' }}>
              <Spin />
            </div>
          ) : (
            <ReactFlow
              nodes={nodes}
              edges={edges}
              onNodesChange={onNodesChange}
              onEdgesChange={onEdgesChange}
              onConnect={onConnect}
              onDrop={onDrop}
              onDragOver={(e) => {
                e.preventDefault()
                e.dataTransfer.dropEffect = 'move'
              }}
              onNodeClick={(_, node) => setSelectedId(node.id)}
              onPaneClick={() => setSelectedId(null)}
              nodeTypes={nodeTypes}
              fitView
              deleteKeyCode={['Backspace', 'Delete']}
              defaultEdgeOptions={{ type: 'smoothstep' }}
            >
              <Background variant={BackgroundVariant.Dots} gap={18} size={1} />
              <Controls showInteractive={false} />
            </ReactFlow>
          )}
        </div>
        <PropertiesPanel selected={selected} onChange={patchSelected} />
      </div>
    </div>
  )
}

export default function PipelineEditor(props: PipelineEditorProps) {
  return (
    <ReactFlowProvider>
      <EditorInner {...props} />
    </ReactFlowProvider>
  )
}
