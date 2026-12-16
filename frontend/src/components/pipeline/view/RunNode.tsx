import { createContext, useContext, memo, useEffect, useState, type MouseEvent, type ReactNode } from 'react'
import { Handle, Position } from '@xyflow/react'
import { FileTextOutlined, LoadingOutlined, RedoOutlined } from '@ant-design/icons'
import { Tooltip } from 'antd'
import { NODE_STATUS_STYLE, RUN_NODE_HEIGHT, RUN_NODE_WIDTH, metaOfNode, nodeSummary } from '../dagMeta'
import { dagHandleStyle, nodeCardShell } from '../nodeCardStyle'
import { getNodeApproval } from '../../../api/pipelines'
import { colors, hexToRgba } from '../../../theme/tokens'
import type { PipelineFailureDetail, PipelineNodeRunStatus, PipelineNodeType } from '../../../types/pipeline'

export interface RunNodeData extends Record<string, unknown> {
  nodeName: string
  nodeType: PipelineNodeType
  status: PipelineNodeRunStatus
  /** 所属运行 id：approval 挂起时拉取审批单倒计时用 */
  runId?: string
  durationSeconds?: number | null
  /** 定义快照：节点卡片摘要从中提取 */
  config?: Record<string, unknown>
  /** 失败诊断摘要：failed 节点卡片第二行展示 ERR 原因 */
  failureDetail?: PipelineFailureDetail | null
}

/** 节点卡片快捷操作（hover 浮现）：打开日志 / 运行级重试。Provider 缺省 no-op，单测可直接渲染 */
export interface RunNodeActions {
  openLog: (nodeRunId: string) => void
  retryRun: () => void
  canRetry: boolean
}

const NOOP_ACTIONS: RunNodeActions = { openLog: () => {}, retryRun: () => {}, canRetry: false }

// eslint-disable-next-line react-refresh/only-export-components
export const RunNodeActionsContext = createContext<RunNodeActions>(NOOP_ACTIONS)

/** 审批单剩余时间文案：分钟粒度，超 1 小时带小时段，已过期为明确提示 */
// eslint-disable-next-line react-refresh/only-export-components
export function approvalCountdownText(expiresAt: string, now: number): string {
  const diff = new Date(expiresAt).getTime() - now
  if (!Number.isFinite(diff)) return ''
  if (diff <= 0) return '审批已超时'
  const mins = Math.floor(diff / 60000)
  if (mins >= 60) return `剩余 ${Math.floor(mins / 60)} 小时 ${mins % 60} 分钟`
  return `剩余 ${mins} 分钟`
}

/**
 * 审批挂起状态钩子：approval 节点 running 时拉取审批单（pending 10s 轮询兜底），
 * 返回 pending 标记与截止时间；pending 时 30s tick 刷新剩余时间文案。
 * 不走 react-query：RunNode 在多处测试/宿主裸渲染，避免 QueryClient 依赖。
 */
function useApprovalPending(runId: string | undefined, nodeRunId: string | undefined, enabled: boolean) {
  const [approvalState, setApprovalState] = useState<string | null>(null)
  const [expiresAt, setExpiresAt] = useState<string | null>(null)
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    if (!enabled || !runId || !nodeRunId) return
    let disposed = false
    let timer: ReturnType<typeof setTimeout> | null = null
    const load = async () => {
      try {
        const approval = await getNodeApproval(runId, nodeRunId)
        if (disposed) return
        setApprovalState(approval.status)
        setExpiresAt(approval.expires_at)
        setNow(Date.now())
        if (approval.status === 'pending') timer = setTimeout(load, 10000)
      } catch {
        // 审批单尚未创建（节点排队）：稍后重试
        if (!disposed) timer = setTimeout(load, 10000)
      }
    }
    void load()
    return () => {
      disposed = true
      if (timer) clearTimeout(timer)
    }
  }, [enabled, runId, nodeRunId])

  useEffect(() => {
    if (approvalState !== 'pending') return
    const timer = setInterval(() => setNow(Date.now()), 30000)
    return () => clearInterval(timer)
  }, [approvalState])

  const pending = enabled && approvalState === 'pending'
  return { pending, expiresAt, now }
}

/** failed 浅红高亮 / aborted 琥珀边：按状态覆盖卡片投影 */
const statusAccent: Partial<Record<PipelineNodeRunStatus, string>> = {
  failed: `0 0 0 3px ${hexToRgba(colors.error, 0.10)}`,
  aborted: `0 0 0 3px ${hexToRgba(colors.warning, 0.10)}`,
}

/** 节点卡片右上角快捷操作（hover 浮现）：毛玻璃小胶囊内紧凑图标键 */
function HoverAction({
  icon,
  label,
  color,
  onClick,
}: {
  icon: ReactNode
  label: string
  color: string
  onClick: (e: MouseEvent) => void
}) {
  return (
    <Tooltip title={label} mouseEnterDelay={0.3}>
      <button
        type="button"
        aria-label={label}
        className="nodrag nowheel"
        onClick={onClick}
        style={{
          height: 20,
          borderRadius: 6,
          border: 'none',
          background: 'var(--ud-chip-bg)',
          color,
          fontSize: 11,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          cursor: 'pointer',
          padding: '0 5px',
        }}
      >
        {icon}
      </button>
    </Tooltip>
  )
}

/**
 * 运行视图自定义节点：横向紧凑卡片（字母徽标 + 名称/类型 + 状态胶囊 + 耗时）。
 * 状态驱动边框色：pending 灰 / running 蓝+转圈 / success 绿 / failed 红 / skipped 虚线灰。
 * memo：配合画布层引用保持，状态推送只重渲染状态变化的节点。
 */
function RunNode({ id, data, selected }: { id?: string; data: RunNodeData; selected?: boolean }) {
  const status = NODE_STATUS_STYLE[data.status] ?? NODE_STATUS_STYLE.pending
  const meta = metaOfNode(data.nodeType, data.config)
  const summary = data.config ? nodeSummary(data.nodeType, data.config) : undefined
  const accent = statusAccent[data.status]
  const isFailed = data.status === 'failed'
  const isSkipped = data.status === 'skipped'
  const actions = useContext(RunNodeActionsContext)
  const letter = (data.nodeName.trim()[0] ?? '?').toUpperCase()
  const errText = isFailed && data.failureDetail?.summary ? `ERR: ${data.failureDetail.summary}` : undefined
  const approvalWaiting = data.nodeType === 'approval' && data.status === 'running'
  const { pending: approvalPending, expiresAt, now } = useApprovalPending(data.runId, id, approvalWaiting)
  const countdown = approvalPending && expiresAt ? approvalCountdownText(expiresAt, now) : null
  const durationText = data.durationSeconds != null ? `${data.durationSeconds} 秒` : undefined
  const stop = (fn: () => void) => (e: MouseEvent) => {
    e.stopPropagation()
    fn()
  }
  return (
    <div
      data-testid="dag-run-node"
      data-status={data.status}
      data-approval-pending={approvalPending ? 'true' : undefined}
      className={`ud-run-card ud-dag-card${approvalPending ? ' ud-approval-pulse' : status.breathing ? ' ud-status-breathe' : ''}`}
      style={{
        position: 'relative',
        width: RUN_NODE_WIDTH,
        height: RUN_NODE_HEIGHT,
        ...nodeCardShell(status.color, selected ?? false, {
          dashed: status.dashed,
          background: data.status === 'running' || isFailed
            ? `color-mix(in srgb, ${status.color} 6%, var(--ud-glass-bg))` : undefined,
        }),
        ...(approvalPending ? { borderColor: colors.warning } : {}),
        ...(!selected && accent ? { boxShadow: accent } : {}),
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'flex-start',
        gap: 3,
        padding: '10px 10px',
        cursor: 'pointer',
        transition: 'border-color 150ms ease, background 150ms ease, box-shadow 150ms ease',
        overflow: 'hidden',
        opacity: isSkipped ? 0.6 : 1,
      }}
    >
      <div className="ud-dag-card-head">
        <span className="ud-dag-node-badge" style={{ background: `${meta.color}14`, color: meta.color }}>
          {status.spinning ? <LoadingOutlined spin /> : letter}
        </span>
        <div className="ud-dag-card-copy">
          <strong title={data.nodeName}>{data.nodeName}</strong>
          <small title={meta.label}>{meta.label}</small>
        </div>
      </div>
      <div className="ud-dag-card-meta ud-run-card-meta">
        <span className="ud-dag-status ud-run-node-badge" data-testid="run-node-status" data-status={data.status}>{status.text}</span>
        {errText ? <span className="ud-run-card-err ud-run-card-meta-text" data-testid="run-node-err" title={errText}>{errText}</span>
          : countdown ? <span className="ud-run-card-countdown ud-run-card-meta-text" data-testid="approval-countdown" title={countdown}>⏳ {countdown}</span>
            : <span className="ud-run-card-meta-text">{durationText ?? summary ?? '—'}</span>}
      </div>
      {!isSkipped && (
        <div className="ud-run-node-actions">
          <HoverAction
            icon={<FileTextOutlined />}
            label="查看日志"
            color="var(--ud-text-secondary-hover)"
            onClick={stop(() => actions.openLog(id ?? ''))}
          />
          {isFailed && actions.canRetry && (
            <HoverAction
              icon={<RedoOutlined />}
              label="重试（断点续跑）"
              color="var(--ud-text-secondary-hover)"
              onClick={stop(() => actions.retryRun())}
            />
          )}
        </div>
      )}
      <Handle type="target" position={Position.Left} style={{ ...dagHandleStyle(status.color), opacity: 0 }} />
      <Handle type="source" position={Position.Right} style={{ ...dagHandleStyle(status.color), opacity: 0 }} />
    </div>
  )
}

export default memo(RunNode)
