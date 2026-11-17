import { createContext, useContext, memo, useEffect, useState, type MouseEvent, type ReactNode } from 'react'
import { Handle, Position } from '@xyflow/react'
import { FileTextOutlined, LoadingOutlined, RedoOutlined } from '@ant-design/icons'
import { Tooltip, Typography } from 'antd'
import { NODE_STATUS_STYLE, NODE_HEIGHT, NODE_WIDTH, metaOfNode, nodeSummary } from '../dagMeta'
import { dagHandleStyle, nodeCardShell, nodeIconBadge } from '../nodeCardStyle'
import { getNodeApproval } from '../../../api/pipelines'
import { amber, colors, hexToRgba, rose, slate } from '../../../theme/tokens'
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

/** failed 浅红高亮 / aborted 琥珀边：按状态覆盖卡片底色与投影 */
const statusAccent: Partial<Record<PipelineNodeRunStatus, { shadow: string; bg?: string }>> = {
  failed: {
    shadow: `0 4px 14px ${hexToRgba(colors.error, 0.12)}`,
    bg: hexToRgba(colors.error, 0.04),
  },
  aborted: {
    shadow: `0 4px 14px ${hexToRgba(colors.warning, 0.12)}`,
  },
}

/** 节点卡片右上角快捷操作（hover 浮现）：毛玻璃小胶囊内紧凑图标键 */
function HoverAction({
  icon,
  label,
  color,
  background,
  onClick,
}: {
  icon: ReactNode
  label: string
  color: string
  background?: string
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
          background: background ?? slate[100],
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

/** 运行视图自定义节点：状态驱动配色（pending 灰 / running 蓝+转圈 / success 绿 /
 * failed 浅红高亮+ERR 原因 / skipped 降透明度灰虚线 / aborted 琥珀边）。
 * memo：配合画布层引用保持，状态推送只重渲染状态变化的节点。 */
function RunNode({ id, data, selected }: { id?: string; data: RunNodeData; selected?: boolean }) {
  const [hovered, setHovered] = useState(false)
  const status = NODE_STATUS_STYLE[data.status] ?? NODE_STATUS_STYLE.pending
  const meta = metaOfNode(data.nodeType, data.config)
  const Icon = meta.icon
  const summary = data.config ? nodeSummary(data.nodeType, data.config) : undefined
  const accent = statusAccent[data.status]
  const isFailed = data.status === 'failed'
  const isSkipped = data.status === 'skipped'
  const actions = useContext(RunNodeActionsContext)
  const errText = isFailed && data.failureDetail?.summary ? `ERR: ${data.failureDetail.summary}` : undefined
  // 审批挂起：approval 节点 running 即视为等待人工审批（引擎内无其它 running 语义），
  // 黄色呼吸灯 + 摘要区倒计时让“卡在哪、还剩多久”在画布上直接可读
  const approvalWaiting = data.nodeType === 'approval' && data.status === 'running'
  const { pending: approvalPending, expiresAt, now } = useApprovalPending(data.runId, id, approvalWaiting)
  const countdown = approvalPending && expiresAt ? approvalCountdownText(expiresAt, now) : null
  const stop = (fn: () => void) => (e: MouseEvent) => {
    e.stopPropagation()
    fn()
  }
  return (
    <div
      data-testid="dag-run-node"
      data-status={data.status}
      data-approval-pending={approvalPending ? 'true' : undefined}
      className={approvalPending ? 'ud-approval-pulse' : status.breathing ? 'ud-status-breathe' : undefined}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      style={{
        position: 'relative',
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        ...nodeCardShell(status.color, selected ?? false, {
          dashed: status.dashed,
          background: data.status === 'running' ? status.softBg : (accent?.bg ?? (isSkipped ? 'rgba(255, 255, 255, 0.8)' : undefined)),
        }),
        ...(approvalPending ? { borderColor: colors.warning } : {}),
        boxShadow: selected
          ? `0 0 0 3px ${status.color}22`
          : (accent?.shadow ?? '0 3px 16px rgba(0, 0, 0, 0.05)'),
        display: 'flex',
        alignItems: 'center',
        gap: 10,
        padding: '0 12px',
        cursor: 'pointer',
        transition: 'border-color 150ms ease, background 150ms ease, box-shadow 150ms ease',
        overflow: 'hidden',
        opacity: isSkipped ? 0.6 : 1,
      }}
    >
      {/* 顶部状态条：一眼识别该节点当前状态色 */}
      <span
        data-testid="run-node-status-bar"
        style={{
          position: 'absolute',
          top: 0,
          left: 0,
          right: 0,
          height: 4,
          background: status.color,
          opacity: data.status === 'pending' ? 0.35 : 0.9,
        }}
      />
      <span style={nodeIconBadge(status.color)}>
        {status.spinning ? <LoadingOutlined spin /> : <Icon />}
      </span>
      <div style={{ minWidth: 0, flex: 1 }}>
        <Typography.Text strong ellipsis style={{ display: 'block', fontSize: 13, lineHeight: '18px' }}>
          {data.nodeName}
        </Typography.Text>
        {errText ? (
          <Typography.Text
            ellipsis
            style={{
              display: 'block',
              maxWidth: '100%',
              width: 'fit-content',
              fontSize: 10,
              lineHeight: '15px',
              padding: '0 6px',
              borderRadius: 6,
              color: rose[700],
              background: 'rgba(255, 241, 242, 0.6)',
              border: '1px solid rgba(254, 205, 211, 0.6)',
              fontFamily: 'JetBrains Mono, SF Mono, Consolas, monospace',
            }}
          >
            {errText}
          </Typography.Text>
        ) : countdown ? (
          <span
            data-testid="approval-countdown"
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 4,
              width: 'fit-content',
              maxWidth: '100%',
              fontSize: 10,
              lineHeight: '15px',
              padding: '0 6px',
              borderRadius: 6,
              color: amber[800],
              background: 'rgba(255, 251, 235, 0.85)',
              border: '1px solid rgba(253, 230, 138, 0.8)',
              fontWeight: 600,
            }}
          >
            ⏳ {countdown}
          </span>
        ) : (
          <Typography.Text type="secondary" ellipsis style={{ display: 'block', fontSize: 11, lineHeight: '15px' }}>
            {summary ?? (
              <>
                {status.text}
                {typeof data.durationSeconds === 'number' && data.durationSeconds > 0
                  ? ` · ${data.durationSeconds}s`
                  : ''}
              </>
            )}
          </Typography.Text>
        )}
      </div>
      <span
        style={{
          flexShrink: 0,
          fontSize: 10,
          lineHeight: '16px',
          padding: '0 7px',
          borderRadius: 999,
          color: isSkipped ? slate[400] : status.color,
          background: isSkipped ? hexToRgba(slate[400], 0.14) : `${status.color}14`,
          fontWeight: 600,
        }}
      >
        {data.status}
      </span>
      {/* 悬停快捷操作：右上角毛玻璃胶囊优雅浮现 */}
      <div
        className="ud-run-node-actions"
        style={{
          position: 'absolute',
          top: 7,
          right: 7,
          display: 'flex',
          gap: 3,
          padding: 2,
          borderRadius: 8,
          background: 'rgba(255, 255, 255, 0.92)',
          backdropFilter: 'blur(4px)',
          border: '1px solid rgba(226, 232, 240, 0.9)',
          boxShadow: '0 1px 4px rgba(15, 23, 42, 0.08)',
          opacity: hovered ? 1 : 0,
          transform: hovered ? 'translateY(0)' : 'translateY(-2px)',
          transition: 'opacity 150ms ease, transform 150ms ease',
          zIndex: 5,
        }}
      >
        <HoverAction
          icon={<FileTextOutlined />}
          label="查看日志"
          color={isFailed ? rose[700] : slate[700]}
          background={isFailed ? 'rgba(255, 241, 242, 1)' : undefined}
          onClick={stop(() => actions.openLog(id ?? ''))}
        />
        {isFailed && actions.canRetry && (
          <HoverAction
            icon={<RedoOutlined />}
            label="重试（断点续跑）"
            color={colors.primary}
            background="rgba(239, 246, 255, 1)"
            onClick={stop(actions.retryRun)}
          />
        )}
      </div>
      <Handle type="target" position={Position.Left} style={dagHandleStyle(status.color)} />
      <Handle type="source" position={Position.Right} style={dagHandleStyle(status.color)} />
    </div>
  )
}

export default memo(RunNode)
