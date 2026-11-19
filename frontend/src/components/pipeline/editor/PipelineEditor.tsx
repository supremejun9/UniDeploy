import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Background,
  BackgroundVariant,
  Controls,
  MiniMap,
  Panel,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  type Connection,
  type FinalConnectionState,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  ArrowLeftOutlined,
  BgColorsOutlined,
  CloseOutlined,
  CodeSandboxOutlined,
  HistoryOutlined,
  PlusOutlined,
  QuestionOutlined,
  RedoOutlined,
  RocketOutlined,
  SaveOutlined,
  UndoOutlined,
} from '@ant-design/icons'
import { Alert, Button, Drawer, Popconfirm, Space, Spin, Tag, message } from 'antd'
import {
  listPipelineNodes,
  listPipelineRuns,
  savePipelineNodes,
  triggerPipelineBuild,
} from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import EmptyState from '../../EmptyState'
import { checkStageConnection, loadStageModel, toSavePayload } from './stageModel'
import { COL_WIDTH, xOfStage } from './stageModel'
import { useStagedFlow } from './useStagedFlow'
import { StagedFlowProvider } from './StagedFlowProvider'
import CanvasNode from './CanvasNode'
import StageNode from './StageNode'
import NodePalette from './NodePalette'
import PropertiesPanel from './PropertiesPanel'
import { hexToRgba, slate } from '../../../theme/tokens'
import { useIsMobile } from '../../../theme/hooks'
import ShortcutsModal from './ShortcutsModal'
import SpecifyImageModal, { type ImageTagTarget } from './SpecifyImageModal'
import { metaOfNode } from '../dagMeta'
import type { DagFlowNode } from './types'
import type { PipelineNodeType } from '../../../types/pipeline'

const nodeTypes = { dagNode: CanvasNode, stage: StageNode }

/** MiniMap 显示阈值：节点数超过才渲染缩略导航，小画布不占右上空间 */
const MINIMAP_MIN_NODES = 8

/** 从后端保存警告文本提取节点名（格式固定：节点 %s 引用了不可达变量 ${%s}…），不匹配返回 null */
// eslint-disable-next-line react-refresh/only-export-components -- 保存警告定位用纯函数，随组件导出便于单测
export function extractNodeFromWarning(w: string): string | null {
  const m = /节点 (\S+?) 引用了不可达变量/.exec(w)
  return m ? m[1] : null
}

export interface PipelineEditorProps {
  pipelineId: string
  applicationName?: string
  onBack?: () => void
  /** dirty 状态上抛：宿主页据此做路由离开拦截（useBlocker） */
  onDirtyChange?: (dirty: boolean) => void
  /** 触发成功回调（宿主跳转运行详情页） */
  onTriggered?: (runId: string) => void
  /** 查看某次运行回调（宿主跳转运行详情页） */
  onOpenRun?: (runId: string) => void
}

/**
 * DAG 编排画布（编辑态，泳道/阶段化布局）：
 * 左节点库 / 中 React Flow 泳道画布（stage group 列 + 业务节点）/ 右属性面板。
 * 业务节点通过 parentId 挂在阶段列下，坐标全部由布局函数派生；
 * 保存时 toSavePayload 把列名快照写入 config.stage_name、列序/行序写入坐标。
 */
function EditorInner({
  pipelineId,
  applicationName,
  onBack,
  onDirtyChange,
  onTriggered,
  onOpenRun,
}: PipelineEditorProps) {
  const flow = useStagedFlow()
  const wrapperRef = useRef<HTMLDivElement>(null)
  const { screenToFlowPosition, fitView, setCenter, getZoom } = useReactFlow()
  const [messageApi, contextHolder] = message.useMessage()
  const [shortcutsOpen, setShortcutsOpen] = useState(false)
  // 画布右下帮助浮窗（默认收起为悬浮按钮，替代原常驻横幅释放画布空间）
  const [helpOpen, setHelpOpen] = useState(false)
  const pendingDropped = useRef<string[]>([])
  // 乐观锁版本记忆：编辑页数据源无 pipeline 级 updated_at，首次保存不带版本，成功后从响应记忆
  const savedVersion = useRef<string | null>(null)
  // 保存返回的变量引用警告：警告条逐条列出并可点击定位（后端文本格式见 extractNodeFromWarning）
  const [saveWarnings, setSaveWarnings] = useState<string[]>([])
  // 窄屏：节点库/属性面板收进抽屉（mask=false，画布保持可交互且支持跨抽屉拖放节点）
  const isMobile = useIsMobile()
  const [paletteOpen, setPaletteOpen] = useState(false)
  const [propsOpen, setPropsOpen] = useState(false)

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

  // dirty 状态上抛宿主页（路由拦截），并挂 beforeunload 兜底（刷新/关页提示）
  useEffect(() => {
    onDirtyChange?.(flow.dirty)
  }, [flow.dirty, onDirtyChange])
  useEffect(() => {
    if (!flow.dirty) return
    const handler = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', handler)
    return () => window.removeEventListener('beforeunload', handler)
  }, [flow.dirty])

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

  // 双击画布空白：以点击点为中心平移视口（pane 是 viewport 的父容器，节点/阶段列双击会冒泡经过，
  // 必须判定 target 就是 pane 本身才触发——节点/列头上的双击如重命名等交互优先）
  const onCanvasDoubleClick = useCallback(
    (e: React.MouseEvent) => {
      if (!(e.target as HTMLElement).classList.contains('react-flow__pane')) return
      const pos = screenToFlowPosition({ x: e.clientX, y: e.clientY })
      setCenter(pos.x, pos.y, { zoom: getZoom(), duration: 300 })
    },
    [screenToFlowPosition, setCenter, getZoom],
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

  // 松手提交：列节点→按 x 重排列序；业务节点→行吸附/跨列归列，列外弹回、方向冲突拒绝
  const onNodeDragStop = useCallback(
    (
      _: MouseEvent | TouchEvent,
      node: { type?: string; id: string; position: { x: number; y: number }; parentId?: string | null },
    ) => {
      if (node.type === 'stage') {
        flow.commitStageDrop(node.id, node.position.x)
      } else if (node.type === 'dagNode') {
        const result = flow.commitNodeDrop(node)
        if (result === 'escape') {
          messageApi.info('节点已弹回原位：请拖入某个阶段列内')
        } else if (result === 'blocked') {
          messageApi.warning(`节点 ${node.id} 移动后与既有连线方向冲突`)
        }
      }
      flow.endDrag()
    },
    [flow, messageApi],
  )

  // undo/redo 快捷键（画布聚焦时生效）：Ctrl/Cmd+Z 撤销，Ctrl/Cmd+Shift+Z 或 Ctrl+Y 重做
  const onCanvasKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      if (e.key === '?' || e.key === '？') {
        e.preventDefault()
        setShortcutsOpen(true)
        return
      }
      const mod = e.ctrlKey || e.metaKey
      if (!mod) return
      const key = e.key.toLowerCase()
      if (key !== 'z' && key !== 'y') return
      e.preventDefault()
      if (key === 'y' || e.shiftKey) flow.redo()
      else flow.undo()
    },
    [flow],
  )

  // 保存警告定位：选中目标节点并把视口动画聚焦到它（xyflow fitView 支持 nodes 过滤，免手算坐标）
  const focusNode = useCallback(
    (nodeName: string) => {
      flow.select(nodeName)
      void fitView({ nodes: [{ id: nodeName }], duration: 300, maxZoom: 1.2, padding: 0.4 })
    },
    [flow, fitView],
  )

  const saveMutation = useMutation({
    mutationFn: () => {
      const { nodes: payloadNodes, droppedStages } = toSavePayload(flow.model)
      pendingDropped.current = droppedStages
      if (payloadNodes.length === 0) {
        return Promise.reject(new Error('画布为空：至少添加一个节点'))
      }
      return savePipelineNodes(pipelineId, {
        nodes: payloadNodes,
        expected_updated_at: savedVersion.current ?? undefined,
      })
    },
    onSuccess: (result) => {
      // 记忆新版本号，后续保存携带做乐观锁；后端 409 冲突时文案经 extractErrorMessage 展示
      if (result.updated_at) savedVersion.current = result.updated_at
      if (pendingDropped.current.length > 0) {
        messageApi.info(`空阶段不会被保存（已忽略）：${pendingDropped.current.join('、')}`)
      }
      const warnings = result.warnings ?? []
      setSaveWarnings(warnings)
      if (warnings.length > 0) {
        messageApi.warning(`编排已保存，存在 ${warnings.length} 条变量引用警告，可在保存按钮下方逐条定位`)
      } else {
        messageApi.success('编排已保存')
      }
      flow.clearDirty()
    },
    onError: (err) => messageApi.error(extractErrorMessage(err)),
  })

  // 触发构建：成功回调宿主跳运行详情；失败信息落 Alert（如未配编排节点/成环/幽灵依赖的后端 400）
  const [triggerError, setTriggerError] = useState<string | null>(null)
  const triggerMutation = useMutation({
    mutationFn: () => triggerPipelineBuild(pipelineId),
    onSuccess: (run) => {
      setTriggerError(null)
      messageApi.success('已触发运行，即将打开运行视图')
      onTriggered?.(run.id)
    },
    onError: (err) => setTriggerError(extractErrorMessage(err)),
  })

  // 查看最近运行：点击时手动查询（避免挂载即拉数据），无记录用 message 提示，查询失败落 Alert；
  // in-flight 守卫防连点重复请求
  const [lastRunError, setLastRunError] = useState<string | null>(null)
  const [lastRunLoading, setLastRunLoading] = useState(false)
  const openLastRun = useCallback(async () => {
    if (lastRunLoading) return
    setLastRunLoading(true)
    setLastRunError(null)
    try {
      const res = await listPipelineRuns({ pipeline_id: pipelineId, page_size: 1 })
      const latest = res.items[0]
      if (!latest) {
        messageApi.info('该流水线还没有运行记录，先触发一次构建吧')
        return
      }
      onOpenRun?.(latest.id)
    } catch (err) {
      setLastRunError(extractErrorMessage(err))
    } finally {
      setLastRunLoading(false)
    }
  }, [lastRunLoading, pipelineId, onOpenRun, messageApi])

  // 指定镜像：面向画布上全部 buildkit 节点的镜像 Tag 批量/逐个回写（image_tag 写入节点 config）
  const [specifyImageOpen, setSpecifyImageOpen] = useState(false)
  const imageTargets = useMemo<ImageTagTarget[]>(
    () =>
      nodes
        .filter((n) => n.nodeType === 'buildkit')
        .map((n) => ({ nodeName: n.id, imageTag: typeof n.config.image_tag === 'string' ? n.config.image_tag : '' })),
    [nodes],
  )
  const applyImageTag = useCallback(
    (nodeName: string, imageTag: string) => {
      const node = nodes.find((n) => n.id === nodeName)
      if (!node) return
      flow.updateNode(nodeName, { config: { ...node.config, image_tag: imageTag } })
    },
    [nodes, flow],
  )
  const openSpecifyImage = useCallback(() => {
    if (imageTargets.length === 0) {
      messageApi.info('画布上暂无镜像构建（BuildKit）节点：先从左侧节点库拖入一个')
      return
    }
    setSpecifyImageOpen(true)
  }, [imageTargets.length, messageApi])

  const propertiesPanel = (
    <PropertiesPanel
      selected={selected ?? null}
      pipelineId={pipelineId}
      onChange={(patch) => {
        if (!flow.selectedId) return
        flow.updateNode(flow.selectedId, {
          config: patch.config,
          timeoutSeconds: patch.timeoutSeconds,
        })
      }}
      stages={stages}
      stageId={selected ? nodes.find((n) => n.id === selected.id)?.stageId ?? null : null}
      onStageChange={(stageId) => {
        if (!flow.selectedId) return
        const ok = flow.assignToStage(flow.selectedId, stageId)
        if (!ok) messageApi.warning(`节点 ${flow.selectedId} 移动后与既有连线方向冲突`)
      }}
      onRename={(newName) => {
        if (!flow.selectedId) return false
        const ok = flow.renameNode(flow.selectedId, newName)
        if (ok) messageApi.success(`节点已重命名为 ${newName}`)
        else messageApi.warning('节点名需以字母或数字开头，仅含字母/数字/._-，长度不超过 64，且不与其他节点重名')
        return ok
      }}
    />
  )

  return (
    <div className="ud-editor-page">
      {contextHolder}
      <div className="ud-editor-toolbar">
        <div className="ud-editor-toolbar-left">
          {onBack && (
            <Button className="ud-editor-btn" data-testid="editor-back" icon={<ArrowLeftOutlined />} onClick={onBack}>
              返回
            </Button>
          )}
          <div>
            <div className="ud-editor-title">
              编排画布
              {applicationName ? <Tag style={{ marginLeft: 8 }}>{applicationName}</Tag> : null}
            </div>
            <div className="ud-editor-subtitle">拖拽节点、连线依赖，配置参数后全量保存</div>
          </div>
          <div className="ud-toolbar-divider" />
          <Space size={4} wrap>
          <Button
            className="ud-editor-btn"
            icon={<UndoOutlined />}
            disabled={!flow.canUndo}
            data-testid="undo"
            title="撤销（Ctrl+Z）"
            onClick={flow.undo}
          >
            撤销
          </Button>
          <Button
            className="ud-editor-btn"
            icon={<RedoOutlined />}
            disabled={!flow.canRedo}
            data-testid="redo"
            title="重做（Ctrl+Shift+Z / Ctrl+Y）"
            onClick={flow.redo}
          >
            重做
          </Button>
          <div className="ud-toolbar-divider" />
          <Button
            className="ud-editor-btn"
            icon={<PlusOutlined />}
            data-testid="add-stage"
            onClick={() => flow.addStage()}
          >
            添加阶段
          </Button>
          <Button
            className="ud-editor-btn"
            icon={<BgColorsOutlined />}
            data-testid="auto-layout"
            title="按依赖深度整理各阶段列内行序"
            onClick={() => {
              flow.reorderRowsByDeps()
              window.setTimeout(() => fitView({ padding: 0.15, duration: 200 }), 50)
            }}
          >
            整理布局
          </Button>
          <Button
            className="ud-editor-btn"
            icon={<CodeSandboxOutlined />}
            data-testid="specify-image"
            title="批量设置画布上 BuildKit 节点的镜像 Tag"
            onClick={openSpecifyImage}
          >
            指定镜像
          </Button>
          </Space>
        </div>
        <Space size={8} wrap>
          <Button
            className="ud-editor-btn"
            icon={<HistoryOutlined />}
            data-testid="open-last-run"
            loading={lastRunLoading}
            disabled={lastRunLoading}
            onClick={() => void openLastRun()}
          >
            最近运行
          </Button>
          <Button
            type="primary"
            ghost
            icon={<RocketOutlined />}
            data-testid="trigger-build"
            loading={triggerMutation.isPending}
            disabled={flow.dirty}
            title={flow.dirty ? '有未保存的修改，请先保存编排再触发' : '以服务端已保存的编排触发一次运行'}
            onClick={() => triggerMutation.mutate()}
          >
            触发构建
          </Button>
          <Popconfirm
            title="以画布当前内容全量保存编排？"
            description="阶段名写入节点配置；空阶段不会被保存；删除的节点若已被运行引用将归档保留"
            okButtonProps={{ loading: saveMutation.isPending }}
            onConfirm={() => saveMutation.mutateAsync().catch(() => undefined)}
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
      </div>

      {saveWarnings.length > 0 && (
        <Alert
          type="warning"
          showIcon
          closable
          data-testid="save-warnings"
          message="变量引用警告：以下引用在编排内不可达，运行时将解析为空"
          description={
            <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
              {saveWarnings.map((w, i) => {
                const nodeName = extractNodeFromWarning(w)
                return (
                  <div key={i} style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <span style={{ fontSize: 12 }}>{w}</span>
                    {nodeName && (
                      <Button
                        type="link"
                        size="small"
                        data-testid={`warning-locate-${nodeName}`}
                        style={{ padding: 0, height: 'auto' }}
                        onClick={() => focusNode(nodeName)}
                      >
                        定位节点
                      </Button>
                    )}
                  </div>
                )
              })}
            </div>
          }
        />
      )}

      {triggerError && (
        <Alert
          type="error"
          showIcon
          closable
          data-testid="trigger-error"
          message={triggerError}
          onClose={() => setTriggerError(null)}
        />
      )}
      {lastRunError && (
        <Alert
          type="error"
          showIcon
          closable
          data-testid="last-run-error"
          message={lastRunError}
          onClose={() => setLastRunError(null)}
        />
      )}

      <div className="ud-editor-main">
        {!isMobile && <NodePalette />}
        <div
          ref={wrapperRef}
          data-testid="dag-canvas"
          className="ud-editor-canvas"
          tabIndex={0}
          onKeyDown={onCanvasKeyDown}
          onDoubleClick={onCanvasDoubleClick}
        >
          {defsQuery.isLoading ? (
            <div style={{ display: 'flex', height: '100%', alignItems: 'center', justifyContent: 'center' }}>
              <Spin />
            </div>
          ) : (
            <StagedFlowProvider value={flow}>
              <div style={{ position: 'relative', height: '100%' }}>
                {stages.length === 0 && (
                  <div
                    data-testid="canvas-empty-guide"
                    style={{
                      position: 'absolute',
                      inset: 0,
                      display: 'flex',
                      alignItems: 'center',
                      justifyContent: 'center',
                      pointerEvents: 'none',
                      zIndex: 5,
                    }}
                  >
                    <EmptyState description="从左侧面板拖入第一个节点，或在「添加阶段」后于阶段列内添加节点" />
                  </div>
                )}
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
                  connectionRadius={48}
                  // 禁用内置双击缩放，双击空白行为统一由 setCenter 接管
                  zoomOnDoubleClick={false}
                  deleteKeyCode={['Backspace', 'Delete']}
                  defaultEdgeOptions={{ type: 'smoothstep' }}
                >
                  <Background variant={BackgroundVariant.Dots} gap={24} size={1} color={slate[300]} />
                  <Controls showInteractive={false} className="ud-canvas-controls" />
                  {isMobile && (
                    <Panel position="top-center">
                      <Space size={8}>
                        <Button icon={<PlusOutlined />} onClick={() => setPaletteOpen(true)}>
                          节点库
                        </Button>
                        <Button onClick={() => setPropsOpen(true)}>属性</Button>
                      </Space>
                    </Panel>
                  )}
                  {nodes.length > MINIMAP_MIN_NODES && (
                    <MiniMap
                      position="top-right"
                      pannable
                      zoomable
                      bgColor={hexToRgba(slate[100], 0.85)}
                      maskColor={hexToRgba(slate[200], 0.55)}
                      nodeColor={(n) =>
                        n.type === 'dagNode'
                          ? metaOfNode((n.data as DagFlowNode['data']).nodeType, (n.data as DagFlowNode['data']).config)
                              .color
                          : slate[200]
                      }
                      nodeStrokeWidth={2}
                    />
                  )}
                  <Panel position="bottom-right">
                    {helpOpen ? (
                      <div className="ud-canvas-help" data-testid="canvas-help">
                        <div className="ud-canvas-help-head">
                          <span>💡 连线与操作</span>
                          <Button
                            type="text"
                            size="small"
                            icon={<CloseOutlined />}
                            data-testid="canvas-help-close"
                            onClick={() => setHelpOpen(false)}
                          />
                        </div>
                        <p>从节点右侧圆点拖到目标节点左侧圆点连线（仅限自左向右）；选中连线按 Delete 断开；双击空白处将视口居中到该点。</p>
                        <Button
                          type="link"
                          size="small"
                          data-testid="open-shortcuts"
                          onClick={() => setShortcutsOpen(true)}
                          style={{ padding: 0, height: 'auto' }}
                        >
                          查看全部快捷键（?）
                        </Button>
                      </div>
                    ) : (
                      <button
                        type="button"
                        className="ud-canvas-help-fab"
                        data-testid="canvas-help-toggle"
                        title="连线与操作提示"
                        onClick={() => setHelpOpen(true)}
                      >
                        <QuestionOutlined />
                      </button>
                    )}
                  </Panel>
                </ReactFlow>
              </div>
            </StagedFlowProvider>
          )}
        </div>
        {!isMobile && propertiesPanel}
      </div>
      {isMobile && (
        <>
          <Drawer
            title="节点库"
            placement="left"
            open={paletteOpen}
            onClose={() => setPaletteOpen(false)}
            width={288}
            mask={false}
          >
            <NodePalette />
          </Drawer>
          <Drawer
            title="属性配置"
            placement="right"
            open={propsOpen}
            onClose={() => setPropsOpen(false)}
            width="85%"
            mask={false}
          >
            {propertiesPanel}
          </Drawer>
        </>
      )}
      <ShortcutsModal open={shortcutsOpen} onClose={() => setShortcutsOpen(false)} />
      <SpecifyImageModal
        open={specifyImageOpen}
        targets={imageTargets}
        onCancel={() => setSpecifyImageOpen(false)}
        onApply={(nodeName, imageTag) => {
          applyImageTag(nodeName, imageTag)
          messageApi.success(`已更新节点 ${nodeName} 的镜像 Tag`)
        }}
      />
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
