import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Background,
  BackgroundVariant,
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
  AppstoreOutlined,
  ArrowLeftOutlined,
  BgColorsOutlined,
  BulbOutlined,
  CloseOutlined,
  CodeSandboxOutlined,
  EditOutlined,
  HistoryOutlined,
  InfoCircleOutlined,
  NodeIndexOutlined,
  OrderedListOutlined,
  PlusOutlined,
  QuestionOutlined,
  RedoOutlined,
  RocketOutlined,
  SaveOutlined,
  UndoOutlined,
} from '@ant-design/icons'
import { Alert, Button, Modal, Result, Spin, Tag, message } from 'antd'
import {
  listPipelineNodes,
  listPipelineRuns,
  savePipelineNodes,
  triggerPipelineBuild,
} from '../../../api/pipelines'
import { listEnvironments } from '../../../api/environments'
import { extractErrorMessage } from '../../../api/client'
import EmptyState from '../../EmptyState'
import {
  checkStageConnection,
  loadStageModel,
  normalizeDeployTargets as normalizeStageDeployTargets,
  toSavePayload,
  COL_WIDTH,
  xOfStage,
  type StageModel,
} from './stageModel'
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
import { metaOfNode, type PaletteItem } from '../dagMeta'
import DagOutline from '../DagOutline'
import DagCanvasTools from '../DagCanvasTools'
import { DAG_MIN_ZOOM, useDagViewport } from '../useDagViewport'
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
  /** 写死 argocd_deploy 目标应用：当前流水线所属应用（从应用详情进入时由宿主传入） */
  fixedAppName?: string
  /** 写死 argocd_deploy 目标环境：进入流水线的环境页签 ID，编辑器内解析为环境名 */
  fixedEnvId?: string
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
  fixedAppName,
  fixedEnvId,
  onBack,
  onDirtyChange,
  onTriggered,
  onOpenRun,
}: PipelineEditorProps) {
  const flow = useStagedFlow()
  const { screenToFlowPosition, setCenter, getZoom } = useReactFlow()
  const [messageApi, contextHolder] = message.useMessage()
  const [shortcutsOpen, setShortcutsOpen] = useState(false)
  // 画布右下帮助浮窗（默认收起为悬浮按钮，替代原常驻横幅释放画布空间）
  const [helpOpen, setHelpOpen] = useState(false)
  const savedVersion = useRef<string | null>(null)
  const [saveConfirmOpen, setSaveConfirmOpen] = useState(false)
  const [saveWarnings, setSaveWarnings] = useState<string[]>([])
  const [ready, setReady] = useState(false)
  const [railMode, setRailMode] = useState<'outline' | 'library'>('outline')
  const [keyword, setKeyword] = useState('')
  const [surface, setSurface] = useState<'nodes' | 'graph'>('nodes')
  const isMobile = useIsMobile()
  const graphVisible = !isMobile || surface === 'graph'
  const { focusNode: focusViewport, fitGraph } = useDagViewport(graphVisible)
  const inspectorRef = useRef<HTMLDivElement>(null)
  // 已应用过的写死目标快照：固定环境名异步解析完成后只补一次，避免重复提示/undo 噪声
  const normalizedTargetsRef = useRef<string | null>(null)

  const defsQuery = useQuery({
    queryKey: ['pipeline-nodes', pipelineId],
    queryFn: () => listPipelineNodes(pipelineId),
    refetchOnMount: 'always',
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })

  // 写死目标环境：把进入时的环境页签 ID 解析为环境名，传给属性面板锁定 deploy 节点目标
  const fixedEnvQuery = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: !!fixedEnvId,
    staleTime: 60_000,
  })
  const fixedEnvName = fixedEnvId
    ? fixedEnvQuery.data?.find((e) => e.id === fixedEnvId)?.name
    : undefined
  // 进入时指定的环境解析失败（停用/删除/查询失败）：无法确认写死目标，fail closed 禁止保存/触发
  const fixedEnvUnavailable = !!fixedEnvId && !fixedEnvName && !fixedEnvQuery.isFetching

  // After initialization the canvas owns the draft, even if the query cache changes.
  useEffect(() => {
    if (ready || defsQuery.isFetching || defsQuery.isError || !defsQuery.data) return
    const loaded = normalizeStageDeployTargets(
      loadStageModel(defsQuery.data),
      fixedAppName,
      fixedEnvName,
    )
    flow.load(loaded.model, loaded.corrected > 0)
    normalizedTargetsRef.current = `${fixedAppName ?? ''}|${fixedEnvName ?? ''}`
    setReady(true)
    if (loaded.corrected > 0) {
      messageApi.info(`已将 ${loaded.corrected} 个部署节点的目标纠正为当前应用/环境，保存后生效`)
    }
  }, [ready, defsQuery.isFetching, defsQuery.isError, defsQuery.data, flow, fixedAppName, fixedEnvName, messageApi])

  // 固定环境名是异步解析的：解析完成后补一次全量纠正，覆盖加载时只有应用名的场景
  useEffect(() => {
    if (!ready || (!fixedAppName && !fixedEnvName)) return
    const key = `${fixedAppName ?? ''}|${fixedEnvName ?? ''}`
    if (normalizedTargetsRef.current === key) return
    normalizedTargetsRef.current = key
    const { corrected } = flow.normalizeDeployTargets(fixedAppName, fixedEnvName)
    if (corrected > 0) {
      messageApi.info(`已将 ${corrected} 个部署节点的目标纠正为当前应用/环境，保存后生效`)
    }
  }, [ready, fixedAppName, fixedEnvName, flow, messageApi])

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
  const selectedStageId = nodes.find((node) => node.id === selected?.id)?.stageId
  const outlineGroups = useMemo(() => stages.map((stage) => ({
    id: stage.id,
    name: stage.name,
    items: nodes.filter((node) => node.stageId === stage.id).map((node) => ({
      id: node.id, name: node.id, type: node.nodeType, config: node.config,
    })),
  })), [stages, nodes])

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
      if ((e.target as HTMLElement).closest('input, textarea, [contenteditable="true"]')) return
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

  const focusNode = useCallback((nodeName: string) => {
    if (!flow.model.nodes.some((node) => node.id === nodeName)) return
    flow.select(nodeName)
    focusViewport(nodeName)
  }, [flow, focusViewport])

  const saveMutation = useMutation({
    mutationFn: async (draft: StageModel) => {
      const { nodes: payloadNodes, droppedStages } = toSavePayload(draft)
      const result = await savePipelineNodes(pipelineId, {
        nodes: payloadNodes,
        expected_updated_at: savedVersion.current ?? undefined,
      })
      return { result, droppedStages }
    },
    onSuccess: ({ result, droppedStages }, submittedDraft) => {
      if (result.updated_at) savedVersion.current = result.updated_at
      if (droppedStages.length > 0) {
        messageApi.info(`空阶段不会被保存（已忽略）：${droppedStages.join('、')}`)
      }
      const warnings = result.warnings ?? []
      setSaveWarnings(warnings)
      if (flow.model !== submittedDraft) {
        messageApi.info('提交的版本已保存，保存期间的修改仍在草稿中')
      } else {
        flow.clearDirty()
        if (warnings.length > 0) {
          messageApi.warning(`编排已保存，存在 ${warnings.length} 条变量引用警告`)
        } else {
          messageApi.success('编排已保存')
        }
      }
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

  const revealProperties = () => {
    requestAnimationFrame(() => inspectorRef.current?.scrollIntoView?.({ block: 'start' }))
  }
  const selectFromRail = (id: string) => {
    focusNode(id)
    if (isMobile) revealProperties()
  }
  const addFromLibrary = (stageId: string, item: PaletteItem) => {
    const id = flow.addNodeToStage(stageId, { type: item.type, presetKey: item.key })
    if (!id) return
    setRailMode('outline')
    setKeyword('')
    flow.select(id)
    focusViewport(id)
    if (isMobile) revealProperties()
  }

  const propertiesPanel = (
    <PropertiesPanel
      selected={selected ?? null}
      pipelineId={pipelineId}
      fixedAppName={fixedAppName}
      fixedEnvName={fixedEnvName}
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
    <div className="ud-dag-page ud-dag-editor">
      {contextHolder}
      <header className="ud-dag-page-head">
        <div>
          <p className="ud-dag-kicker">流水线工作台</p>
          <h1>{applicationName || 'DAG 编排'}{applicationName && <Tag>DAG 编排</Tag>}</h1>
          <p>按阶段组织节点与依赖，选择节点即可配置参数。</p>
        </div>
        {onBack && <Button data-testid="editor-back" icon={<ArrowLeftOutlined />} onClick={onBack}>返回</Button>}
      </header>
      <section className="ud-dag-summary" aria-label="编排摘要">
        <div className="ud-dag-summary-main">
          <span className="ud-dag-summary-icon" aria-hidden="true"><EditOutlined /></span>
          <div>
            <strong>编排草稿</strong>
            <small data-testid="editor-draft-status" role="status">
              {!ready ? defsQuery.isError ? '加载失败' : '加载中' : flow.dirty ? '有未保存的修改' : '与已保存编排一致'}
            </small>
          </div>
          <span className="ud-dag-summary-meta">{stages.length} 个阶段 · {nodes.length} 个节点</span>
        </div>
        <div className="ud-dag-actions">
          <Button icon={<HistoryOutlined />} data-testid="open-last-run" loading={lastRunLoading} onClick={() => void openLastRun()}>
            最近运行
          </Button>
          <Button
            icon={<RocketOutlined />}
            data-testid="trigger-build"
            loading={triggerMutation.isPending}
            disabled={!ready || !nodes.length || flow.dirty || saveMutation.isPending || fixedEnvUnavailable}
            title={
              fixedEnvUnavailable
                ? '无法确认进入时的环境，已禁用触发'
                : flow.dirty
                  ? '有未保存的修改，请先保存编排再触发'
                  : '以服务端已保存的编排触发一次运行'
            }
            onClick={() => triggerMutation.mutate()}
          >
            触发构建
          </Button>
          <Button
            type="primary"
            icon={<SaveOutlined />}
            loading={saveMutation.isPending}
            disabled={!ready || !nodes.length || fixedEnvUnavailable}
            title={fixedEnvUnavailable ? '无法确认进入时的环境，已禁用保存' : undefined}
            data-testid="save-pipeline"
            aria-haspopup="dialog"
            onClick={() => {
              const { corrected } = flow.normalizeDeployTargets(fixedAppName, fixedEnvName)
              if (corrected > 0) {
                messageApi.info(`已将 ${corrected} 个部署节点的目标纠正为当前应用/环境，确认后保存`)
              }
              setSaveConfirmOpen(true)
            }}
          >
            保存编排
          </Button>
        </div>
      </section>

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
      {fixedEnvUnavailable && (
        <Alert
          type="error"
          showIcon
          data-testid="fixed-env-error"
          message="无法确认进入时的环境，已禁用保存与触发"
          description="该环境可能已停用、删除或加载失败。为避免把部署节点写死到错误环境，请返回环境页签后重试。"
        />
      )}
      {(fixedAppName || fixedEnvName) && !fixedEnvUnavailable && (
        <Alert
          type="info"
          showIcon
          data-testid="dag-context"
          message={
            <span>
              来源：{fixedAppName ?? '当前应用'}
              {fixedEnvName ? ` / ${fixedEnvName}` : ''}，部署目标已锁定
            </span>
          }
          description="部署节点只能发布到进入时的应用与环境；如需发布其他目标，请返回对应环境页签重新进入。"
        />
      )}

      {!ready ? (
        <div className="ud-dag-load" aria-busy={!defsQuery.isError}>
          {defsQuery.isError ? (
            <Result status="warning" title="编排加载失败" extra={
              <Button type="primary" loading={defsQuery.isFetching} onClick={() => void defsQuery.refetch()}>重新加载</Button>
            } />
          ) : <Spin />}
        </div>
      ) : (
      <>
        <div className="ud-dag-worktools" aria-label="编排工具">
          <Button type="text" icon={<UndoOutlined />} disabled={!flow.canUndo} data-testid="undo" title="撤销（Ctrl+Z）" onClick={flow.undo}>撤销</Button>
          <Button type="text" icon={<RedoOutlined />} disabled={!flow.canRedo} data-testid="redo" title="重做（Ctrl+Shift+Z / Ctrl+Y）" onClick={flow.redo}>重做</Button>
          <Button type="text" icon={<PlusOutlined />} data-testid="add-stage" onClick={() => flow.addStage()}>添加阶段</Button>
          <Button
            type="text" icon={<BgColorsOutlined />} data-testid="auto-layout" disabled={!nodes.length}
            title="按依赖深度整理各阶段列内行序"
            onClick={() => {
              flow.reorderRowsByDeps()
              if (graphVisible) fitGraph()
            }}
          >整理布局</Button>
          <Button type="text" icon={<CodeSandboxOutlined />} data-testid="specify-image" onClick={openSpecifyImage}>指定镜像</Button>
        </div>
        {isMobile && (
          <div className="ud-dag-switch ud-dag-surface" role="group" aria-label="窄屏编排视图">
            <button type="button" aria-pressed={surface === 'nodes'} onClick={() => setSurface('nodes')}><OrderedListOutlined aria-hidden="true" /> 节点导航</button>
            <button type="button" aria-pressed={surface === 'graph'} onClick={() => setSurface('graph')}><NodeIndexOutlined aria-hidden="true" /> 依赖画布</button>
          </div>
        )}
        <div className="ud-dag-workbench">
          <aside className="ud-dag-rail" aria-label="节点导航" hidden={isMobile && graphVisible}>
            <div className="ud-dag-panel-head">
              <div className="ud-dag-switch" role="group" aria-label="编排导航">
                <button type="button" aria-pressed={railMode === 'outline'} onClick={() => setRailMode('outline')}><OrderedListOutlined aria-hidden="true" /> 编排大纲</button>
                <button type="button" aria-pressed={railMode === 'library'} onClick={() => setRailMode('library')}><AppstoreOutlined aria-hidden="true" /> 节点库</button>
              </div>
            </div>
            {railMode === 'outline' ? (
              <DagOutline groups={outlineGroups} selectedId={flow.selectedId} keyword={keyword} onSearch={setKeyword}
                onSelect={selectFromRail} emptyText="添加阶段后，可从节点库添加节点。" />
            ) : <NodePalette stages={stages} selectedStageId={selectedStageId} touch={isMobile} onAdd={addFromLibrary} />}
          </aside>
          <section className="ud-dag-center" aria-label="编辑依赖画布" hidden={!graphVisible}>
            <div className="ud-dag-panel-head">
              <h2><NodeIndexOutlined aria-hidden="true" /> 依赖画布</h2>
              <span className="ud-dag-panel-hint">{flow.model.edgePairs.length} 条依赖</span>
            </div>
            <div
              data-testid="dag-canvas"
              className="ud-dag-viewport ud-dag-editor-viewport"
              tabIndex={0}
              aria-label="编排画布，按问号查看快捷键"
              onKeyDown={onCanvasKeyDown}
              onDoubleClick={onCanvasDoubleClick}
            >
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
                    <EmptyState description="先添加阶段，再从节点库点击或拖入第一个节点。" kind="dag" />
                  </div>
                )}
                <ReactFlow
                  nodes={flow.flowNodes}
                  edges={flow.flowEdges}
                  onNodesChange={flow.onNodesChange}
                  onEdgesChange={flow.onEdgesChange}
                  onDelete={flow.onDelete}
                  onConnect={onConnect}
                  onConnectEnd={onConnectEnd}
                  onDrop={onDrop}
                  onDragOver={(e) => {
                    e.preventDefault()
                    e.dataTransfer.dropEffect = 'move'
                  }}
                  onNodeClick={(_, node) => {
                    flow.select(node.type === 'dagNode' ? node.id : null)
                    if (isMobile && node.type === 'dagNode') revealProperties()
                  }}
                  multiSelectionKeyCode={null}
                  selectionKeyCode={null}
                  onNodeDragStop={onNodeDragStop}
                  onPaneClick={() => flow.select(null)}
                  nodeTypes={nodeTypes}
                  minZoom={DAG_MIN_ZOOM}
                  connectionRadius={48}
                  // 禁用内置双击缩放，双击空白行为统一由 setCenter 接管
                  zoomOnDoubleClick={false}
                  deleteKeyCode={['Backspace', 'Delete']}
                  defaultEdgeOptions={{ type: 'smoothstep' }}
                >
                  <Background variant={BackgroundVariant.Dots} gap={20} size={1} color="var(--ud-border-strong)" />
                  {!isMobile && nodes.length > MINIMAP_MIN_NODES && (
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
                          <span><BulbOutlined /> 连线与操作</span>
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
            </div>
            <div className="ud-dag-canvas-footer">
              <span><InfoCircleOutlined aria-hidden="true" /> 同阶段并行 · 跨阶段依赖</span>
              <DagCanvasTools disabled={!stages.length} onFit={fitGraph} />
            </div>
          </section>
          <div className="ud-dag-inspector" ref={inspectorRef}>{propertiesPanel}</div>
        </div>
      </>
      )}
      <Modal
        open={saveConfirmOpen}
        centered
        title="以画布当前内容全量保存编排？"
        okText="确认保存"
        cancelText="取消"
        onCancel={() => setSaveConfirmOpen(false)}
        onOk={() => {
          // 防御：固定环境在弹窗打开期间才解析完成时，确认保存前再归一化一次
          const { corrected, model: draft } = flow.normalizeDeployTargets(fixedAppName, fixedEnvName)
          if (corrected > 0) {
            messageApi.info(`已将 ${corrected} 个部署节点的目标纠正为当前应用/环境`)
          }
          if (!draft.nodes.length) return
          setSaveConfirmOpen(false)
          saveMutation.mutate(draft)
        }}
      >
        阶段名写入节点配置；空阶段不会被保存；删除的节点若已被运行引用将归档保留。
      </Modal>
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
    <ReactFlowProvider key={props.pipelineId}>
      <EditorInner {...props} />
    </ReactFlowProvider>
  )
}
