import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AppstoreOutlined,
  ArrowLeftOutlined,
  CloseCircleFilled,
  CompressOutlined,
  DownOutlined,
  ExpandAltOutlined,
  HistoryOutlined,
  HomeOutlined,
  LockOutlined,
  NodeIndexOutlined,
  OrderedListOutlined,
  QuestionCircleOutlined,
  RedoOutlined,
  SaveOutlined,
  UndoOutlined,
} from '@ant-design/icons'
import { Alert, Button, Dropdown, Result, Spin, Tooltip, message } from 'antd'
import { useAuthStore } from '../../../stores/authStore'
import { PERM, hasPerm } from '../../../auth/permissions'
import { listPipelineNodes, savePipelineNodes } from '../../../api/pipelines'
import { listEnvironments } from '../../../api/environments'
import { queryKeys } from '../../../api/queryKeys'
import { usePlatformFeatures } from '../../../api/features'
import { extractErrorMessage } from '../../../api/client'
import { formatDuration } from '../../../utils/format'
import StatusPill from '../../ui/StatusPill'
import {
  loadStageModel,
  normalizeDeployTargets as normalizeStageDeployTargets,
  toSavePayload,
  type StageModel,
} from './stageModel'
import { computeTopologicalLayers, syncModelToTopologicalStages } from './topologicalFlow'
import { collectUpstreamVariables } from './upstreamVariables'
import { useStagedFlow } from './useStagedFlow'
import PropertiesPanel from './PropertiesPanel'
import { validateEditorNodes } from './nodeValidation'
import { useIsMobile } from '../../../theme/hooks'
import ShortcutsModal from './ShortcutsModal'
import TemplatePickerModal from './TemplatePickerModal'
import SaveAsTemplateModal from './SaveAsTemplateModal'
import { useEditorRuns, RUN_STATUS_LABEL, formatRunTime } from './useEditorRuns'
import EditorRail from './EditorRail'
import TopologicalFlowCanvas from './TopologicalFlowCanvas'
import type { DagFlowNode } from './types'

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
  const queryClient = useQueryClient()
  const flow = useStagedFlow()
  const features = usePlatformFeatures()
  const [messageApi, contextHolder] = message.useMessage()
  const [shortcutsOpen, setShortcutsOpen] = useState(false)
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canTrigger = hasPerm(user, permissions, PERM.PipelinesTrigger)
  const canManageTemplates = hasPerm(user, permissions, PERM.SettingsManage)
  const [templatePickerOpen, setTemplatePickerOpen] = useState(false)
  const [saveAsTemplateOpen, setSaveAsTemplateOpen] = useState(false)
  const savedVersion = useRef<string | null>(null)
  const [saveWarnings, setSaveWarnings] = useState<string[]>([])
  const [ready, setReady] = useState(false)
  const [railCollapsed, setRailCollapsed] = useState(false)
  const [inspectorPinned, setInspectorPinned] = useState(false)
  const [dockTall, setDockTall] = useState(false)
  const [deletedNodeNotice, setDeletedNodeNotice] = useState<string | null>(null)
  const [keyword, setKeyword] = useState('')
  const [surface, setSurface] = useState<'nodes' | 'graph'>('nodes')
  const isMobile = useIsMobile()
  const graphVisible = !isMobile || surface === 'graph'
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
    queryKey: queryKeys.environments.active,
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
    flow.load(loaded.model, loaded.corrected > 0, { autoSelectFirst: false })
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
  const inspectorOpen = Boolean(selected) || inspectorPinned

  const handleRemoveNode = useCallback(
    (nodeId: string) => {
      flow.removeNodeBridging(nodeId)
      setDeletedNodeNotice(nodeId)
    },
    [flow],
  )

  const handleUndo = useCallback(() => {
    flow.undo()
    setDeletedNodeNotice(null)
  }, [flow])

  const { nodes, edgePairs } = flow.model
  const topoLayers = useMemo(
    () => computeTopologicalLayers(nodes, edgePairs),
    [nodes, edgePairs],
  )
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
  const outlineGroups = useMemo(
    () =>
      topoLayers.map((col, idx) => ({
        id: `step-${idx + 1}`,
        name: `步骤 ${idx + 1}${col.length > 1 ? ` · 并行 ×${col.length}` : ''}`,
        items: col.map((node) => ({
          id: node.id,
          name: node.id,
          type: node.nodeType,
          config: node.config,
        })),
      })),
    [topoLayers],
  )

  const scrollNodeIntoView = useCallback((nodeName: string) => {
    const el = document.querySelector(`[data-node-id="${CSS.escape ? CSS.escape(nodeName) : nodeName}"]`)
    if (el && 'scrollIntoView' in el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ behavior: 'smooth', block: 'nearest', inline: 'center' })
    }
  }, [])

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
      else handleUndo()
    },
    [flow, handleUndo],
  )

  const focusNode = useCallback(
    (nodeName: string) => {
      if (!flow.model.nodes.some((node) => node.id === nodeName)) return
      flow.select(nodeName)
      scrollNodeIntoView(nodeName)
    },
    [flow, scrollNodeIntoView],
  )

  const saveMutation = useMutation({
    mutationFn: async (draft: StageModel) => {
      const synced = syncModelToTopologicalStages(draft)
      const { nodes: payloadNodes, droppedStages } = toSavePayload(synced)
      const result = await savePipelineNodes(pipelineId, {
        nodes: payloadNodes,
        expected_updated_at: savedVersion.current ?? undefined,
      })
      return { result, droppedStages }
    },
    onSuccess: ({ result, droppedStages }, submittedDraft) => {
      if (result.updated_at) savedVersion.current = result.updated_at
      void queryClient.invalidateQueries({ queryKey: ['pipeline-nodes', pipelineId] })
      void queryClient.invalidateQueries({ queryKey: ['pipeline-nodes-preview', pipelineId] })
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

  // 选中节点时回到「节点」Tab，并在底部配置坞展开后自动把该任务卡滚入上方画布可视中心（不遮挡卡片）
  useEffect(() => {
    if (!selected?.id) return
    setInspectorTab('node')
    const id = selected.id
    const raf = requestAnimationFrame(() => scrollNodeIntoView(id))
    return () => cancelAnimationFrame(raf)
  }, [selected?.id, scrollNodeIntoView])

  // ESC 键快速收起底部配置坞
  useEffect(() => {
    if (!inspectorOpen) return
    const onEsc = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      if (e.target instanceof Element && e.target.closest('.ant-select-open, .ant-modal-root, .ant-popover')) return
      flow.select(null)
      setInspectorPinned(false)
    }
    window.addEventListener('keydown', onEsc)
    return () => window.removeEventListener('keydown', onEsc)
  }, [inspectorOpen, flow])

  const revealProperties = () => {
    requestAnimationFrame(() => inspectorRef.current?.scrollIntoView?.({ block: 'start' }))
  }
  const selectFromRail = (id: string) => {
    focusNode(id)
    if (isMobile) revealProperties()
  }

  const availableVars = useMemo(
    () => (selected ? collectUpstreamVariables(selected.id, nodes, edgePairs) : []),
    [selected, nodes, edgePairs],
  )

  const propertiesPanel = (
    <PropertiesPanel
      dockMode
      selected={selected ?? null}
      pipelineId={pipelineId}
      fixedAppName={fixedAppName}
      fixedEnvName={lockedEnvName}
      fixedEnvId={fixedEnvId}
      availableVars={availableVars}
      onChange={(patch) => {
        if (!flow.selectedId) return
        flow.updateNode(flow.selectedId, {
          config: patch.config,
          timeoutSeconds: patch.timeoutSeconds,
        })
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
        {latestRun && <div><dt>运行耗时</dt><dd>{latestRun.duration_seconds == null ? '—' : formatDuration(latestRun.duration_seconds)}</dd></div>}
        <div><dt>节点 / 步骤</dt><dd>{nodes.length} / {topoLayers.length}</dd></div>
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
        <div><dt>步骤数</dt><dd>{topoLayers.length}</dd></div>
        <div><dt>节点</dt><dd>{nodes.length}</dd></div>
        <div><dt>依赖</dt><dd>{edgePairs.length}</dd></div>
      </dl>
      <div className="ud-dag-stage-list">
        {topoLayers.map((col, idx) => (
          <div key={`step-${idx + 1}`} className="ud-dag-stage-list-row">
            <span>步骤 {idx + 1}</span>
            <small>{col.map((n) => n.id).join(' / ')}</small>
          </div>
        ))}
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
            <Button type="text" size="small" data-testid="editor-back" icon={<ArrowLeftOutlined />} onClick={onBack} aria-label="返回" />
          )}
          <Tooltip title="返回仪表盘首页">
            <Button
              type="text"
              size="small"
              data-testid="editor-home"
              aria-label="返回首页"
              icon={<HomeOutlined />}
              onClick={() => onGoHome?.()}
            />
          </Tooltip>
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
              : flow.dirty ? '有未保存的修改' : `已保存 · ${topoLayers.length} 步 · ${nodes.length} 节点`}
          </span>
          <button
            type="button"
            className="ud-dag-pill-trigger"
            disabled={issuesByNode.size === 0}
            onClick={() => {
              const first = issuesByNode.keys().next().value
              if (first) focusNode(first)
            }}
            title={issuesByNode.size > 0 ? '点击定位首个待完善节点' : undefined}
          >
            <StatusPill tone={validation.tone} dot={false}>{validation.text}</StatusPill>
          </button>
          {/* S8：将部署目标锁定提示收敛为顶栏单行胶囊，释放画布纵向空间 */}
          {lockedEnvName && !fixedEnvUnavailable && (
            <Tooltip title="部署节点只能发布到进入时的应用与环境；如需发布其他目标，请返回对应环境页签重新进入。">
              <span className="ud-dag-lock-pill" data-testid="dag-context">
                <LockOutlined aria-hidden="true" /> 来源：{fixedAppName ?? '当前应用'} / {lockedEnvName}
              </span>
            </Tooltip>
          )}
        </div>
        <div className="ud-dag-actions">
          <span className="ud-dag-undo-group">
            <Button
              type="text"
              size="small"
              data-testid="undo"
              aria-label="撤销"
              title="撤销（Ctrl/Cmd+Z）"
              icon={<UndoOutlined />}
              disabled={!flow.canUndo}
              onClick={handleUndo}
            />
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
          </span>
          <Dropdown
            trigger={['click']}
            menu={{
              items: [
                {
                  key: 'template-pick',
                  icon: <AppstoreOutlined />,
                  label: '从模板开始…',
                  disabled: !ready || fixedEnvUnavailable,
                  onClick: () => setTemplatePickerOpen(true),
                },
                ...(canManageTemplates && nodes.length > 0
                  ? [
                      {
                        key: 'template-save',
                        icon: <SaveOutlined />,
                        label: flow.dirty ? '另存为模板（需先保存草稿）' : '另存为模板…',
                        disabled: !ready || flow.dirty,
                        onClick: () => setSaveAsTemplateOpen(true),
                      },
                    ]
                  : []),
                { type: 'divider' as const },
                {
                  key: 'shortcuts',
                  icon: <QuestionCircleOutlined />,
                  label: '快捷键速查（?）',
                  onClick: () => setShortcutsOpen(true),
                },
              ],
            }}
          >
            <Button size="small" data-testid="open-template-picker">
              模板与更多 <DownOutlined style={{ fontSize: 10 }} />
            </Button>
          </Dropdown>
          <Button size="small" data-testid="open-last-run" loading={lastRunLoading} onClick={() => void openLastRun()}>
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

      {deletedNodeNotice && flow.canUndo && (
        <div className="ud-dag-slim-bar is-undo" role="status" data-testid="node-undo-banner">
          <span className="ud-dag-slim-title">
            <UndoOutlined aria-hidden="true" /> 已移除节点「{deletedNodeNotice}」，上下游依赖已自动桥接
          </span>
          <div className="ud-dag-slim-items">
            <button
              type="button"
              className="ud-dag-slim-locate"
              onClick={handleUndo}
            >
              撤销删除
            </button>
            <button
              type="button"
              className="ud-dag-slim-close"
              aria-label="关闭移除提示"
              onClick={() => setDeletedNodeNotice(null)}
            >
              ×
            </button>
          </div>
        </div>
      )}

      {ready && nodeIssues.length > 0 && (
        <div className="ud-dag-slim-bar is-warning" role="alert" data-testid="node-config-issues">
          <span className="ud-dag-slim-title">
            <i className="ud-dag-issue-dot" aria-hidden="true" />
            <span>待完善（{nodeIssues.length}）</span>
          </span>
          <div className="ud-dag-slim-items">
            {Array.from(issuesByNode.entries()).map(([nodeName, issues]) => (
              <span key={nodeName} className="ud-dag-slim-chip">
                <b>{nodeName}</b>
                <span className="ud-dag-slim-desc">{issues.join('；')}</span>
                <button
                  type="button"
                  className="ud-dag-slim-locate"
                  data-testid={`issue-locate-${nodeName}`}
                  onClick={() => focusNode(nodeName)}
                >
                  定位 →
                </button>
              </span>
            ))}
          </div>
        </div>
      )}

      {saveWarnings.length > 0 && (
        <div className="ud-dag-slim-bar is-warning" role="alert" data-testid="save-warnings">
          <span className="ud-dag-slim-title">
            <i className="ud-dag-issue-dot" aria-hidden="true" />
            <span>变量引用警告（{saveWarnings.length}）</span>
          </span>
          <div className="ud-dag-slim-items">
            {saveWarnings.map((w, i) => {
              const nodeName = extractNodeFromWarning(w)
              return (
                <span key={i} className="ud-dag-slim-chip">
                  <span className="ud-dag-slim-desc">{w}</span>
                  {nodeName && (
                    <button
                      type="button"
                      className="ud-dag-slim-locate"
                      data-testid={`warning-locate-${nodeName}`}
                      onClick={() => focusNode(nodeName)}
                    >
                      定位
                    </button>
                  )}
                </span>
              )
            })}
            <button
              type="button"
              className="ud-dag-slim-close"
              aria-label="关闭警告"
              onClick={() => setSaveWarnings([])}
            >
              ×
            </button>
          </div>
        </div>
      )}

      {triggerError && (
        <div className="ud-dag-slim-bar is-error" role="alert" data-testid="trigger-error">
          <span className="ud-dag-slim-title"><CloseCircleFilled aria-hidden="true" /> 触发失败</span>
          <div className="ud-dag-slim-items">
            <span className="ud-dag-slim-desc">{triggerError}</span>
            <button
              type="button"
              className="ud-dag-slim-close"
              aria-label="关闭触发错误"
              onClick={() => setTriggerError(null)}
            >
              ×
            </button>
          </div>
        </div>
      )}
      {lastRunError && (
        <div className="ud-dag-slim-bar is-error" role="alert" data-testid="last-run-error">
          <span className="ud-dag-slim-title"><CloseCircleFilled aria-hidden="true" /> 最近运行加载失败</span>
          <div className="ud-dag-slim-items">
            <span className="ud-dag-slim-desc">{lastRunError}</span>
            <button
              type="button"
              className="ud-dag-slim-close"
              aria-label="关闭错误"
              onClick={() => setLastRunError(null)}
            >
              ×
            </button>
          </div>
        </div>
      )}
      {fixedEnvUnavailable && (
        <div className="ud-dag-slim-bar is-error" role="alert" data-testid="fixed-env-error">
          <span className="ud-dag-slim-title"><CloseCircleFilled aria-hidden="true" /> 无法确认进入时的环境，已禁用保存与触发</span>
          <span className="ud-dag-slim-desc">该环境可能已停用、删除或加载失败，请返回环境页签后重试。</span>
        </div>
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
        <div
          className="ud-dag-workbench"
          data-rail-collapsed={!isMobile && railCollapsed ? 'true' : undefined}
        >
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
            sshDeployEnabled={features.ssh_deploy_enabled}
            lastLayerIndex={topoLayers.length - 1}
          />
          <div className="ud-dag-editor-stage">
            <TopologicalFlowCanvas
              flow={flow}
              isMobile={isMobile}
              graphVisible={graphVisible}
              railCollapsed={railCollapsed}
              setRailCollapsed={setRailCollapsed}
              inspectorCollapsed={!inspectorOpen}
              onExpandInspector={() => {
                setInspectorPinned(true)
                if (!selected) setInspectorTab('run')
              }}
              onRemoveNode={handleRemoveNode}
              sshDeployEnabled={features.ssh_deploy_enabled}
              issuesByNode={issuesByNode}
              onCanvasKeyDown={onCanvasKeyDown}
              onOpenTemplates={() => setTemplatePickerOpen(true)}
              revealProperties={revealProperties}
            />
            <section
              className="ud-dag-bottom-dock"
              aria-label="节点参数与运行面板"
              data-testid="dag-bottom-dock"
              data-open={inspectorOpen ? 'true' : 'false'}
              data-tall={dockTall ? 'true' : undefined}
              ref={inspectorRef}
            >
              <div className="ud-dag-bottom-dock-bar">
                <div className="ud-dag-bottom-dock-left">
                  {selected && (
                    <span className="ud-dag-bottom-node-chip">
                      {selected.id}
                    </span>
                  )}
                  <div className="ud-dag-inspector-tabbar" role="tablist" aria-label="检查器" style={{ borderBottom: 0 }}>
                    {([['node', '节点参数'], ['run', '最近运行'], ['pipeline', '编排概览']] as const).map(([key, label]) => (
                      <button
                        key={key}
                        type="button"
                        role="tab"
                        aria-selected={inspectorTab === key}
                        data-testid={`inspector-tab-${key}`}
                        className={inspectorTab === key ? 'ud-dag-inspector-tab is-active' : 'ud-dag-inspector-tab'}
                        onClick={() => {
                          setInspectorPinned(true)
                          setInspectorTab(key)
                        }}
                      >
                        {label}
                      </button>
                    ))}
                  </div>
                </div>
                <div className="ud-dag-bottom-dock-right">
                  {inspectorTab === 'node' && selected && (
                    <>
                      <Button size="small" onClick={() => scrollNodeIntoView(selected.id)}>
                        在画布中定位
                      </Button>
                      <Button size="small" danger onClick={() => handleRemoveNode(selected.id)}>
                        删除节点
                      </Button>
                    </>
                  )}
                  {!isMobile && (
                    <Tooltip title={dockTall ? '还原标准面板高度' : '拉高配置面板'}>
                      <Button
                        type="text"
                        size="small"
                        icon={dockTall ? <CompressOutlined /> : <ExpandAltOutlined />}
                        aria-label={dockTall ? '还原高度' : '拉高面板'}
                        onClick={() => setDockTall((v) => !v)}
                      />
                    </Tooltip>
                  )}
                  <Button
                    type="text"
                    size="small"
                    icon={<DownOutlined />}
                    data-testid="close-bottom-dock"
                    onClick={() => {
                      flow.select(null)
                      setInspectorPinned(false)
                    }}
                  >
                    收起
                  </Button>
                </div>
              </div>
              <div className="ud-dag-bottom-dock-body">
                {inspectorTab === 'node' && propertiesPanel}
                {inspectorTab === 'run' && runPanel}
                {inspectorTab === 'pipeline' && pipelinePanel}
              </div>
            </section>
          </div>
        </div>
      </>
      )}
      <ShortcutsModal open={shortcutsOpen} onClose={() => setShortcutsOpen(false)} />
      <TemplatePickerModal
        open={templatePickerOpen}
        pipelineId={pipelineId}
        envType={lockedEnvType}
        defaultTemplateId={lockedEnvObj?.default_pipeline_template_id}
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
          flow.load(loaded.model, loaded.corrected > 0, { autoSelectFirst: false })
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
  return <EditorInner key={props.pipelineId} {...props} />
}
