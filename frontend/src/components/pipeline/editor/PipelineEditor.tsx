import { useCallback, useEffect, useMemo, useRef } from 'react'
import {
  Background,
  BackgroundVariant,
  Controls,
  Panel,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  type Connection,
  type FinalConnectionState,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { useMutation, useQuery } from '@tanstack/react-query'
import { ArrowLeftOutlined, BgColorsOutlined, PlusOutlined, SaveOutlined } from '@ant-design/icons'
import { Button, Popconfirm, Space, Spin, Tag, Typography, message } from 'antd'
import { listPipelineNodes, savePipelineNodes } from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import { checkStageConnection, loadStageModel, toSavePayload } from './stageModel'
import { COL_WIDTH, xOfStage } from './stageModel'
import { useStagedFlow } from './useStagedFlow'
import { StagedFlowProvider } from './StagedFlowProvider'
import CanvasNode from './CanvasNode'
import StageNode from './StageNode'
import NodePalette from './NodePalette'
import PropertiesPanel from './PropertiesPanel'
import type { DagFlowNode } from './types'
import type { PipelineNodeType } from '../../../types/pipeline'

const nodeTypes = { dagNode: CanvasNode, stage: StageNode }

interface PipelineEditorProps {
  pipelineId: string
  applicationName?: string
  onBack?: () => void
}

/**
 * DAG 编排画布（编辑态，泳道/阶段化布局）：
 * 左节点库 / 中 React Flow 泳道画布（stage group 列 + 业务节点）/ 右属性面板。
 * 业务节点通过 parentId 挂在阶段列下，坐标全部由布局函数派生；
 * 保存时 toSavePayload 把列名快照写入 config.stage_name、列序/行序写入坐标。
 */
function EditorInner({ pipelineId, applicationName, onBack }: PipelineEditorProps) {
  const flow = useStagedFlow()
  const wrapperRef = useRef<HTMLDivElement>(null)
  const { screenToFlowPosition, fitView } = useReactFlow()
  const [messageApi, contextHolder] = message.useMessage()
  const pendingDropped = useRef<string[]>([])

  const defsQuery = useQuery({
    queryKey: ['pipeline-nodes', pipelineId],
    queryFn: () => listPipelineNodes(pipelineId),
  })

  // 加载编排：stage_name 聚合阶段列 + position_x 恢复列序 + position_y 恢复行序；
  // 旧数据无 stage_name 时整体落「默认阶段」单列
  useEffect(() => {
    const defs = defsQuery.data
    if (!defs) return
    flow.load(loadStageModel(defs))
    window.setTimeout(() => fitView({ padding: 0.15, duration: 200 }), 50)
    // eslint-disable-next-line react-hooks/exhaustive-deps -- 仅在数据到达时初始化一次
  }, [defsQuery.data])

  const selected = useMemo(
    () => flow.flowNodes.find((n) => n.id === flow.selectedId && n.type === 'dagNode') as DagFlowNode | undefined,
    [flow.flowNodes, flow.selectedId],
  )

  const { stages, nodes } = flow.model

  // 拖线松手但未落在目标节点手柄上：明确提示，避免"以为连上了"
  const onConnectEnd = useCallback(
    (_: MouseEvent | TouchEvent, state: FinalConnectionState) => {
      if (!state.isValid) messageApi.info('连线未建立：请从节点右侧圆点拖到目标节点左侧圆点')
    },
    [messageApi],
  )

  // 连线校验（泳道语义）：只允许自左向右跨阶段；同列即并行，禁止连线
  const onConnect = useCallback(
    (connection: Connection) => {
      const { source, target } = connection
      if (!source || !target) return
      const err = checkStageConnection(stages, nodes, source, target)
      if (err === 'self') {
        messageApi.warning('节点不能依赖自己')
        return
      }
      if (err === 'same_stage') {
        messageApi.warning('同一阶段内的节点为并行执行，不能相互连线')
        return
      }
      if (err === 'right_to_left') {
        messageApi.warning('依赖方向必须自左向右：只能从上游阶段连向下游阶段')
        return
      }
      if (!flow.connect(source, target)) messageApi.warning('两个节点之间已有一条连线')
    },
    [stages, nodes, flow, messageApi],
  )

  // 节点库拖入：按落点命中阶段列（列 x 区间），未命中落第一列；变体预设随 preset key 还原
  const onDrop = useCallback(
    (event: React.DragEvent) => {
      event.preventDefault()
      const type = event.dataTransfer.getData('application/unideploy-node-type') as PipelineNodeType
      const presetKey = event.dataTransfer.getData('application/unideploy-node-preset')
      if (!type || !stages.length) return
      const pos = screenToFlowPosition({ x: event.clientX, y: event.clientY })
      const hit = stages.findIndex((_, i) => pos.x >= xOfStage(i) && pos.x < xOfStage(i) + COL_WIDTH)
      const stageId = stages[hit >= 0 ? hit : 0].id
      const name = flow.addNodeToStage(stageId, { type, presetKey: presetKey || undefined })
      if (name) flow.select(name)
    },
    [stages, screenToFlowPosition, flow],
  )

  // 松手提交：列节点→按 x 重排列序；业务节点→行吸附/跨列归列，列外弹回
  const onNodeDragStop = useCallback(
    (
      _: MouseEvent | TouchEvent,
      node: { type?: string; id: string; position: { x: number; y: number }; parentId?: string | null },
    ) => {
      if (node.type === 'stage') {
        flow.commitStageDrop(node.id, node.position.x)
      } else if (node.type === 'dagNode') {
        if (flow.commitNodeDrop(node) === 'escape') {
          messageApi.info('节点已弹回原位：请拖入某个阶段列内')
        }
      }
      flow.endDrag()
    },
    [flow, messageApi],
  )

  const saveMutation = useMutation({
    mutationFn: () => {
      const { nodes: payloadNodes, droppedStages } = toSavePayload(flow.model)
      pendingDropped.current = droppedStages
      if (payloadNodes.length === 0) {
        return Promise.reject(new Error('画布为空：至少添加一个节点'))
      }
      return savePipelineNodes(pipelineId, { nodes: payloadNodes })
    },
    onSuccess: () => {
      if (pendingDropped.current.length > 0) {
        messageApi.info(`空阶段不会被保存（已忽略）：${pendingDropped.current.join('、')}`)
      }
      messageApi.success('编排已保存')
    },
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
            icon={<PlusOutlined />}
            data-testid="add-stage"
            onClick={() => flow.addStage()}
          >
            添加阶段
          </Button>
          <Button
            icon={<BgColorsOutlined />}
            data-testid="auto-layout"
            onClick={() => {
              flow.reorderRowsByDeps()
              window.setTimeout(() => fitView({ padding: 0.15, duration: 200 }), 50)
            }}
          >
            列内排序
          </Button>
          <Popconfirm
            title="以画布当前内容全量保存编排？"
            description="阶段名写入节点配置；空阶段不会被保存；删除的节点若已被运行引用将归档保留"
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
            <StagedFlowProvider value={flow}>
              <ReactFlow
                nodes={flow.flowNodes}
                edges={flow.flowEdges}
                onNodesChange={flow.onNodesChange}
                onEdgesChange={flow.onEdgesChange}
                onNodesDelete={flow.onNodesDelete}
                onConnect={onConnect}
                onConnectEnd={onConnectEnd}
                onDrop={onDrop}
                onDragOver={(e) => {
                  e.preventDefault()
                  e.dataTransfer.dropEffect = 'move'
                }}
                onNodeClick={(_, node) => flow.select(node.type === 'dagNode' ? node.id : null)}
                onNodeDragStop={onNodeDragStop}
                onPaneClick={() => flow.select(null)}
                nodeTypes={nodeTypes}
                fitView
                deleteKeyCode={['Backspace', 'Delete']}
                defaultEdgeOptions={{ type: 'smoothstep' }}
              >
                <Background variant={BackgroundVariant.Dots} gap={18} size={1} />
                <Controls showInteractive={false} />
                <Panel position="bottom-center">
                  <Typography.Text type="secondary" style={{ fontSize: 11 }}>
                    连线：从节点右侧圆点拖到目标节点左侧圆点（仅限自左向右跨阶段）· 同列节点即并行 ·
                    双击阶段名重命名 · 拖动列头换位 · 删除：点选后按 Delete
                  </Typography.Text>
                </Panel>
              </ReactFlow>
            </StagedFlowProvider>
          )}
        </div>
        <PropertiesPanel
          selected={selected ?? null}
          onChange={(patch) => {
            if (!flow.selectedId) return
            flow.updateNode(flow.selectedId, {
              config: patch.config,
              timeoutSeconds: patch.timeoutSeconds,
            })
          }}
          stages={stages}
          stageId={selected ? nodes.find((n) => n.id === selected.id)?.stageId ?? null : null}
          onStageChange={(stageId) => flow.selectedId && flow.assignToStage(flow.selectedId, stageId)}
        />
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
