import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ReactFlowProvider, useReactFlow, type Connection, type FinalConnectionState } from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  AppstoreOutlined,
  ArrowLeftOutlined,
  HistoryOutlined,
  HomeOutlined,
  NodeIndexOutlined,
  OrderedListOutlined,
  RedoOutlined,
  SaveOutlined,
  UndoOutlined,
} from '@ant-design/icons'
import { Alert, Button, Result, Spin, message } from 'antd'
import { useAuthStore } from '../../../stores/authStore'
import { PERM, hasPerm } from '../../../auth/permissions'
import { listPipelineNodes, savePipelineNodes } from '../../../api/pipelines'
import { listEnvironments } from '../../../api/environments'
import { usePlatformFeatures } from '../../../api/features'
import { extractErrorMessage } from '../../../api/client'
import StatusPill from '../../ui/StatusPill'
import {
  checkStageConnection,
  createsCycle,
  loadStageModel,
  normalizeDeployTargets as normalizeStageDeployTargets,
  toSavePayload,
  stageLayout,
  type StageModel,
} from './stageModel'
import { useStagedFlow } from './useStagedFlow'
import PropertiesPanel from './PropertiesPanel'
import { validateEditorNodes } from './nodeValidation'
import { useIsMobile } from '../../../theme/hooks'
import ShortcutsModal from './ShortcutsModal'
import TemplatePickerModal from './TemplatePickerModal'
import SaveAsTemplateModal from './SaveAsTemplateModal'
import { useEditorRuns, RUN_STATUS_LABEL, formatRunTime } from './useEditorRuns'
import EditorRail from './EditorRail'
import EditorCanvas from './EditorCanvas'
import { useDagViewport } from '../useDagViewport'
import type { DagFlowNode } from './types'
import type { PipelineNodeType } from '../../../types/pipeline'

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
  /** 写死 argocd_deploy 目标环境名：已知环境名场景直接传（运行详情回跳；与 fixedEnvId 二选一） */
  fixedEnvName?: string
  onBack?: () => void
  /** 面包屑「应用详情」/ 应用名跳转回调 */
  onOpenApps?: () => void
  onOpenApp?: () => void
  /** 焦点模式逃生出口：返回首页（/dashboard） */
  onGoHome?: () => void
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
  fixedEnvName,
  onBack,
  onOpenApps,
  onOpenApp,
  onGoHome,
  onDirtyChange,
  onTriggered,
  onOpenRun,
}: PipelineEditorProps) {
  const flow = useStagedFlow()
  const features = usePlatformFeatures()
  const { screenToFlowPosition, setCenter, getZoom } = useReactFlow()
  const [messageApi, contextHolder] = message.useMessage()
  const [shortcutsOpen, setShortcutsOpen] = useState(false)
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canTrigger = hasPerm(user, permissions, PERM.PipelinesTrigger)
  const canManageTemplates = hasPerm(user, permissions, PERM.SettingsManage)
  const [templatePickerOpen, setTemplatePickerOpen] = useState(false)
  const [saveAsTemplateOpen, setSaveAsTemplateOpen] = useState(false)
  // 画布右下帮助浮窗（默认收起为悬浮按钮，替代原常驻横幅释放画布空间）
  const [helpOpen, setHelpOpen] = useState(false)
  const savedVersion = useRef<string | null>(null)
  const [saveWarnings, setSaveWarnings] = useState<string[]>([])
  const [ready, setReady] = useState(false)
  const [railCollapsed, setRailCollapsed] = useState(false)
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

  // 写死目标环境：宿主直传环境名（fixedEnvName）或给环境页签 ID 由编辑器解析，二选一
  const fixedEnvQuery = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: !!fixedEnvId,
    staleTime: 60_000,
  })
  const lockedEnvObj = fixedEnvId
    ? fixedEnvQuery.data?.find((e) => e.id === fixedEnvId)
    : undefined
  const lockedEnvName = fixedEnvName ?? lockedEnvObj?.name
  const lockedEnvType = lockedEnvObj?.env_type
  // 进入时指定的环境解析失败（停用/删除/查询失败）：无法确认写死目标，fail closed 禁止保存/触发
  const fixedEnvUnavailable = !fixedEnvName && !!fixedEnvId && !lockedEnvName && !fixedEnvQuery.isFetching

  // After initialization the canvas owns the draft, even if the query cache changes.
  useEffect(() => {
    if (ready || defsQuery.isFetching || defsQuery.isError || !defsQuery.data) return
    const loaded = normalizeStageDeployTargets(
      loadStageModel(defsQuery.data),
      fixedAppName,
      lockedEnvName,
    )
    flow.load(loaded.model, loaded.corrected > 0)
    normalizedTargetsRef.current = `${fixedAppName ?? ''}|${lockedEnvName ?? ''}`
    setReady(true)
    if (loaded.corrected > 0) {
      messageApi.info(`已将 ${loaded.corrected} 个部署节点的目标纠正为当前应用/环境，保存后生效`)
    }
  }, [ready, defsQuery.isFetching, defsQuery.isError, defsQuery.data, flow, fixedAppName, lockedEnvName, messageApi])

  // 固定环境名是异步解析的：解析完成后补一次全量纠正，覆盖加载时只有应用名的场景
  useEffect(() => {
    if (!ready || (!fixedAppName && !lockedEnvName)) return
    const key = `${fixedAppName ?? ''}|${lockedEnvName ?? ''}`
    if (normalizedTargetsRef.current === key) return
    normalizedTargetsRef.current = key
    const { corrected } = flow.normalizeDeployTargets(fixedAppName, lockedEnvName)
    if (corrected > 0) {
      messageApi.info(`已将 ${corrected} 个部署节点的目标纠正为当前应用/环境，保存后生效`)
    }
  }, [ready, fixedAppName, lockedEnvName, flow, messageApi])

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
  // 实时汇总各节点必填项/格式问题：顶部校验状态与待完善提示不再写死「校验通过」
  const nodeIssues = useMemo(
    () => (ready
      ? validateEditorNodes(nodes.map((n) => ({ nodeName: n.id, nodeType: n.nodeType, config: n.config })))
      : []),
    [ready, nodes],
  )
  const issuesByNode = useMemo(() => {
    const grouped = new Map<string, string[]>()
    for (const issue of nodeIssues) {
      const list = grouped.get(issue.nodeName) ?? []
      list.push(`${issue.label}：${issue.message}`)
      grouped.set(issue.nodeName, list)
    }
    return grouped
  }, [nodeIssues])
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

  // 连线校验：同阶段内允许连线（串行依赖），跨阶段只允许自左向右，且不能成环
  const onConnect = useCallback(
    (connection: Connection) => {
      const { source, target } = connection
      if (!source || !target) return
      const err = checkStageConnection(stages, nodes, source, target)
      if (err === 'self') {
        messageApi.warning('节点不能依赖自己')
        return
      }
      if (err === 'right_to_left') {
        messageApi.warning('跨阶段依赖必须自左向右：只能从上游阶段连向下游阶段')
        return
      }
      if (createsCycle(flow.model.edgePairs, source, target)) {
        messageApi.warning('该连线会形成循环依赖，已阻止')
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
      const layout = stageLayout(stages, nodes)
      const hit = stages.findIndex((s) => {
        const geo = layout.get(s.id)
        return !!geo && pos.x >= geo.x && pos.x < geo.x + geo.width
      })
      const stageId = stages[hit >= 0 ? hit : 0].id
      const name = flow.addNodeToStage(stageId, { type, presetKey: presetKey || undefined })
      if (name) flow.select(name)
    },
    [stages, nodes, screenToFlowPosition, flow],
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

  // 保存是唯一主操作：按钮与 ⌘S / Ctrl+S 共用同一条入口，直接保存并轻提示 toast（不再弹阻塞确认弹窗）
  const requestSave = useCallback(() => {
    if (!ready || !nodes.length || saveMutation.isPending || fixedEnvUnavailable) return
    const { corrected, model: draft } = flow.normalizeDeployTargets(fixedAppName, lockedEnvName)
    if (corrected > 0) {
      messageApi.info(`已将 ${corrected} 个部署节点的目标纠正为当前应用/环境`)
    }
    if (!draft.nodes.length) return
    saveMutation.mutate(draft)
  }, [ready, nodes.length, saveMutation, fixedEnvUnavailable, flow, fixedAppName, lockedEnvName, messageApi])

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (!(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== 's') return
      event.preventDefault()
      requestSave()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [requestSave])

  const [inspectorTab, setInspectorTab] = useState<'node' | 'run' | 'pipeline'>('node')
  const {
    triggerError,
    setTriggerError,
    triggerMutation,
    lastRunError,
    setLastRunError,
    lastRunLoading,
    latestRun,
    latestRunLoading,
    openLastRun,
  } = useEditorRuns({ pipelineId, messageApi, inspectorTab, onTriggered, onOpenRun })

  // 选中节点时回到「节点」Tab；运行/编排 Tab 不打断画布选择
  useEffect(() => {
    if (selected?.id) setInspectorTab('node')
  }, [selected?.id])

  const revealProperties = () => {
    requestAnimationFrame(() => inspectorRef.current?.scrollIntoView?.({ block: 'start' }))
  }
  const selectFromRail = (id: string) => {
    focusNode(id)
    if (isMobile) revealProperties()
  }

  const propertiesPanel = (
    <PropertiesPanel
      selected={selected ?? null}
      pipelineId={pipelineId}
      fixedAppName={fixedAppName}
      fixedEnvName={lockedEnvName}
      fixedEnvId={fixedEnvId}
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

  const runPanel = (
    <div className="ud-dag-inspector-pane" data-testid="inspector-run">
      <dl className="ud-dag-kv">
        <div><dt>最近运行</dt><dd>{latestRun ? RUN_STATUS_LABEL[latestRun.status] ?? latestRun.status : '暂无记录'}</dd></div>
        {latestRun && <div><dt>开始时间</dt><dd>{formatRunTime(latestRun.started_at)}</dd></div>}
        {latestRun && <div><dt>运行耗时</dt><dd>{latestRun.duration_seconds == null ? '—' : `${latestRun.duration_seconds} 秒`}</dd></div>}
        <div><dt>节点 / 阶段</dt><dd>{nodes.length} / {stages.length}</dd></div>
      </dl>
      {latestRunLoading && <div className="ud-dag-empty">读取最近运行…</div>}
      {lastRunError && <Alert type="error" showIcon message={lastRunError} />}
      {onOpenRun && latestRun ? (
        <Button block icon={<HistoryOutlined />} onClick={() => onOpenRun(latestRun.id)}>打开运行详情</Button>
      ) : (
        <div className="ud-dag-empty">点击「触发运行」发起一次运行，运行结果会出现在这里。</div>
      )}
    </div>
  )

  const pipelinePanel = (
    <div className="ud-dag-inspector-pane" data-testid="inspector-pipeline">
      <dl className="ud-dag-kv">
        <div><dt>应用</dt><dd>{applicationName || '—'}</dd></div>
        <div><dt>环境</dt><dd>{lockedEnvName || '未绑定'}</dd></div>
        <div><dt>阶段</dt><dd>{stages.length}</dd></div>
        <div><dt>节点</dt><dd>{nodes.length}</dd></div>
        <div><dt>依赖</dt><dd>{flow.flowEdges.length}</dd></div>
      </dl>
      <div className="ud-dag-stage-list">
        {stages.map((stage) => {
          const count = nodes.filter((n) => n.stageId === stage.id).length
          return (
            <div key={stage.id} className="ud-dag-stage-list-row">
              <span>{stage.name}</span>
              <small>{count} 节点</small>
            </div>
          )
        })}
      </div>
    </div>
  )

  // 顶部校验状态：空画布待编排；有配置待完善项优先提示；其次变量引用警告；全部通过才显示通过
  const validation: { tone: 'success' | 'warning' | 'neutral'; text: string } =
    !ready || nodes.length === 0
      ? { tone: 'neutral', text: '待编排' }
      : nodeIssues.length > 0
        ? { tone: 'warning', text: `${nodeIssues.length} 项待完善` }
        : saveWarnings.length > 0
          ? { tone: 'warning', text: `${saveWarnings.length} 项警告` }
          : { tone: 'success', text: '校验通过' }

  const handleTriggerRun = async () => {
    if (!ready || !nodes.length || saveMutation.isPending || triggerMutation.isPending || fixedEnvUnavailable || !canTrigger) {
      return
    }
    if (flow.dirty) {
      const { corrected, model: draft } = flow.normalizeDeployTargets(fixedAppName, lockedEnvName)
      if (corrected > 0) {
        messageApi.info(`已将 ${corrected} 个部署节点的目标纠正为当前应用/环境`)
      }
      if (!draft.nodes.length) return
      try {
        await saveMutation.mutateAsync(draft)
      } catch {
        return
      }
    }
    triggerMutation.mutate()
  }

  return (
    <div className="ud-dag-page ud-dag-editor">
      {contextHolder}
      <header className="ud-dag-topbar">
        <div className="ud-dag-topbar-main">
          {onBack && (
            <Button type="text" data-testid="editor-back" icon={<ArrowLeftOutlined />} onClick={onBack} aria-label="返回" />
          )}
          <nav className="ud-dag-breadcrumb" aria-label="面包屑">
            {onOpenApps ? (
              <Button
                type="link"
                size="small"
                style={{ padding: 0, height: 'auto', fontSize: 'inherit' }}
                onClick={onOpenApps}
              >
                应用详情
              </Button>
            ) : (
              <span>应用详情</span>
            )}
            <span className="sep" aria-hidden="true">/</span>
            {applicationName && (
              <>
                {onOpenApp ? (
                  <Button
                    type="link"
                    size="small"
                    style={{ padding: 0, height: 'auto', fontSize: 'inherit' }}
                    onClick={onOpenApp}
                  >
                    {applicationName}
                  </Button>
                ) : (
                  <span>{applicationName}</span>
                )}
                <span className="sep" aria-hidden="true">/</span>
              </>
            )}
            <strong>编排画布</strong>
          </nav>
          <span className="ud-dag-save-state" data-testid="editor-draft-status" role="status" data-dirty={flow.dirty ? 'true' : 'false'}>
            <i aria-hidden="true" />
            {!ready
              ? defsQuery.isError ? '加载失败' : '加载中'
              : flow.dirty ? '有未保存的修改' : `已保存 · ${stages.length} 阶段 · ${nodes.length} 节点`}
          </span>
          <StatusPill tone={validation.tone} dot={false}>{validation.text}</StatusPill>
        </div>
        <div className="ud-dag-actions">
          <Button
            type="text"
            size="small"
            data-testid="undo"
            aria-label="撤销"
            title="撤销（Ctrl/Cmd+Z）"
            icon={<UndoOutlined />}
            disabled={!flow.canUndo}
            onClick={flow.undo}
          >
            撤销
          </Button>
          <Button
            type="text"
            size="small"
            data-testid="redo"
            aria-label="重做"
            title="重做（Ctrl/Cmd+Shift+Z / Ctrl+Y）"
            icon={<RedoOutlined />}
            disabled={!flow.canRedo}
            onClick={flow.redo}
          />
          <Button type="text" size="small" data-testid="editor-home" icon={<HomeOutlined />} onClick={() => onGoHome?.()}>
            返回首页
          </Button>
          <Button
            type="text"
            size="small"
            data-testid="open-template-picker"
            icon={<AppstoreOutlined />}
            disabled={!ready || fixedEnvUnavailable}
            onClick={() => setTemplatePickerOpen(true)}
          >
            从模板开始
          </Button>
          {canManageTemplates && nodes.length > 0 && (
            <Button
              type="text"
              size="small"
              data-testid="save-as-template"
              icon={<SaveOutlined />}
              disabled={!ready || flow.dirty}
              title={flow.dirty ? '请先保存编排再另存为模板' : '将当前编排脱敏后另存为可复用模板'}
              onClick={() => setSaveAsTemplateOpen(true)}
            >
              另存为模板
            </Button>
          )}
          <Button type="text" data-testid="open-last-run" loading={lastRunLoading} onClick={() => void openLastRun()}>
            最近运行
          </Button>
          <Button
            data-testid="trigger-build"
            loading={triggerMutation.isPending || (flow.dirty && saveMutation.isPending)}
            disabled={!ready || !nodes.length || saveMutation.isPending || fixedEnvUnavailable || !canTrigger}
            title={
              !canTrigger
                ? '当前账号无触发权限（pipelines:trigger）'
                : fixedEnvUnavailable
                  ? '无法确认进入时的环境，已禁用触发'
                  : flow.dirty
                    ? '自动保存当前修改并立即触发一次真实运行'
                    : '以当前已保存的编排触发一次真实运行'
            }
            onClick={() => void handleTriggerRun()}
          >
            {flow.dirty ? '保存并运行' : '触发运行'}
          </Button>
          <Button
            type="primary"
            loading={saveMutation.isPending}
            disabled={!ready || !nodes.length || fixedEnvUnavailable}
            title={fixedEnvUnavailable ? '无法确认进入时的环境，已禁用保存' : undefined}
            data-testid="save-pipeline"
            onClick={requestSave}
          >
            保存编排 <kbd className="ud-dag-kbd">⌘S</kbd>
          </Button>
        </div>
      </header>

      {ready && nodeIssues.length > 0 && (
        <Alert
          type="warning"
          showIcon
          data-testid="node-config-issues"
          message={`节点配置待完善（${nodeIssues.length} 项）：以下必填项缺失或格式非法，运行时将失败`}
          description={
            <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
              {Array.from(issuesByNode.entries()).map(([nodeName, issues]) => (
                <div key={nodeName} style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                  <span style={{ fontSize: 12 }}>{`${nodeName}：${issues.join('；')}`}</span>
                  <Button
                    type="link"
                    size="small"
                    data-testid={`issue-locate-${nodeName}`}
                    style={{ padding: 0, height: 'auto' }}
                    onClick={() => focusNode(nodeName)}
                  >
                    定位节点
                  </Button>
                </div>
              ))}
            </div>
          }
        />
      )}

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
      {/* S8：仅当显式锁死单一环境时展示锁定提示；S3 应用级流水线不再误显「部署目标已锁定」 */}
      {lockedEnvName && !fixedEnvUnavailable && (
        <Alert
          type="info"
          showIcon
          data-testid="dag-context"
          message={
            <span>
              来源：{fixedAppName ?? '当前应用'} / {lockedEnvName}，部署目标已锁定
            </span>
          }
          description="部署节点只能发布到进入时的应用与环境；如需发布其他目标，请返回对应环境页签重新进入。"
        />
      )}

      {ready && nodes.length === 0 && !fixedEnvUnavailable && (
        <Alert
          type="info"
          showIcon
          data-testid="empty-template-guide"
          message="当前画布为空：可按发布场景一键套用流水线模板，或在下方拖拽节点自由编排"
          action={
            <Button
              type="primary"
              size="small"
              icon={<AppstoreOutlined />}
              onClick={() => setTemplatePickerOpen(true)}
            >
              按场景选模板
            </Button>
          }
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
        {isMobile && (
          <div className="ud-dag-switch ud-dag-surface" role="group" aria-label="窄屏编排视图">
            <button type="button" aria-pressed={surface === 'nodes'} onClick={() => setSurface('nodes')}><OrderedListOutlined aria-hidden="true" /> 节点导航</button>
            <button type="button" aria-pressed={surface === 'graph'} onClick={() => setSurface('graph')}><NodeIndexOutlined aria-hidden="true" /> 依赖画布</button>
          </div>
        )}
        <div className="ud-dag-workbench" data-rail-collapsed={!isMobile && railCollapsed ? 'true' : undefined}>
          <EditorRail
            flow={flow}
            outlineGroups={outlineGroups}
            keyword={keyword}
            setKeyword={setKeyword}
            selectFromRail={selectFromRail}
            railCollapsed={railCollapsed}
            setRailCollapsed={setRailCollapsed}
            isMobile={isMobile}
            graphVisible={graphVisible}
            focusViewport={focusViewport}
          />
          <EditorCanvas
            flow={flow}
            stageCount={stages.length}
            nodeCount={nodes.length}
            isMobile={isMobile}
            graphVisible={graphVisible}
            railCollapsed={railCollapsed}
            setRailCollapsed={setRailCollapsed}
            features={features}
            helpOpen={helpOpen}
            setHelpOpen={setHelpOpen}
            setShortcutsOpen={setShortcutsOpen}
            onCanvasKeyDown={onCanvasKeyDown}
            onCanvasDoubleClick={onCanvasDoubleClick}
            onConnect={onConnect}
            onConnectEnd={onConnectEnd}
            onDrop={onDrop}
            onNodeDragStop={onNodeDragStop}
            fitGraph={fitGraph}
            revealProperties={revealProperties}
          />
          <div className="ud-dag-inspector ud-dag-inspector-with-tabs" ref={inspectorRef}>
            <div className="ud-dag-inspector-tabbar" role="tablist" aria-label="检查器">
              {([['node', '节点'], ['run', '运行'], ['pipeline', '编排']] as const).map(([key, label]) => (
                <button
                  key={key}
                  type="button"
                  role="tab"
                  aria-selected={inspectorTab === key}
                  data-testid={`inspector-tab-${key}`}
                  className={inspectorTab === key ? 'ud-dag-inspector-tab is-active' : 'ud-dag-inspector-tab'}
                  onClick={() => setInspectorTab(key)}
                >
                  {label}
                </button>
              ))}
            </div>
            <div className="ud-dag-inspector-body">
              {inspectorTab === 'node' && propertiesPanel}
              {inspectorTab === 'run' && runPanel}
              {inspectorTab === 'pipeline' && pipelinePanel}
            </div>
            {inspectorTab === 'node' && selected && (
              <div className="ud-dag-inspector-foot">
                <Button danger onClick={() => flow.removeNode(selected.id)}>删除节点</Button>
                <Button onClick={() => focusViewport(selected.id)}>在画布中定位</Button>
              </div>
            )}
          </div>
        </div>
      </>
      )}
      <ShortcutsModal open={shortcutsOpen} onClose={() => setShortcutsOpen(false)} />
      <TemplatePickerModal
        open={templatePickerOpen}
        pipelineId={pipelineId}
        envType={lockedEnvType}
        hasExistingNodes={nodes.length > 0}
        onClose={() => setTemplatePickerOpen(false)}
        onApplied={(res) => {
          savedVersion.current = res.updated_at || null
          setSaveWarnings(res.warnings ?? [])
          const loaded = normalizeStageDeployTargets(
            loadStageModel(res.nodes),
            fixedAppName,
            lockedEnvName,
          )
          flow.load(loaded.model, false)
          window.requestAnimationFrame(() => fitGraph())
        }}
      />
      <SaveAsTemplateModal
        open={saveAsTemplateOpen}
        pipelineId={pipelineId}
        defaultEnvType={lockedEnvType}
        onClose={() => setSaveAsTemplateOpen(false)}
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
