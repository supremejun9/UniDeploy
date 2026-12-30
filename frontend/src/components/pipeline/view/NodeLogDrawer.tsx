import { useEffect, useRef, useState } from 'react'
import { ExclamationCircleFilled, InfoCircleFilled, WarningFilled } from '@ant-design/icons'
import { Tooltip } from 'antd'
import { buildNodeLogsWebSocketUrl, type NodeLogFrame } from '../../../api/pipelines'
import { fetchWsTicket } from '../../../api/pods'
import { extractErrorMessage } from '../../../api/client'
import BuildLogModal from '../../BuildLogModal'
import { translateFailureCategory } from '../../ui/statusMeta'
import { NODE_STATUS_STYLE, metaOfNode } from '../dagMeta'
import { formatDuration } from '../../../utils/format'
import { useBatchedLogLines } from '../../../utils/useBatchedLogLines'
import type { PipelineRunNodeView } from '../../../types/pipeline'

interface NodeLogDrawerProps {
  node: PipelineRunNodeView | null
  onClose: () => void
  /** 画布选中了另一节点时提示显式切换日志，避免误触断开当前 WebSocket */
  pendingSwitchNode?: PipelineRunNodeView | null
  onSwitchNode?: (nodeRunId: string) => void
  onOpenDeployment?: (deploymentId: string) => void
  /** 上游/下游节点名，用于 Dock 底部链路提示 */
  upstream?: Array<{ node_name: string }>
  downstream?: Array<{ node_name: string }>
  expanded?: boolean
  onToggleExpand?: () => void
}

const RECONNECT_DELAY_MS = 3000
/** 错误行高亮关键词：常量引用，避免日志流式更新时重复扫描 */
const ERROR_KEYWORDS = ['error', 'failed', '失败', '异常', 'exception', 'traceback', 'fatal']
const TERMINAL_STATUSES = new Set(['success', 'warning', 'failed', 'aborted', 'skipped'])

/**
 * 节点日志面板：在运行页右侧 Dock 内展示，统一走节点 WS（后端对终态节点回放 log_snapshot，
 * 活跃节点流式跟随容器）。ws_unsupported（argocd 等无 K8s Job 类型）与
 * missing_external_ref（Job 尚未拉起）显示明确提示，后者自动延迟重连。
 */
export default function NodeLogDrawer({
  node,
  onClose,
  pendingSwitchNode,
  onSwitchNode,
  onOpenDeployment,
  upstream = [],
  downstream = [],
  expanded,
  onToggleExpand,
}: NodeLogDrawerProps) {
  const { lines, appendLines, resetLines, flushLines } = useBatchedLogLines()
  const [notice, setNotice] = useState<{ text: string; tone: 'info' | 'warning' | 'error' } | null>(null)
  const [closed, setClosed] = useState(false)
  const wsRef = useRef<WebSocket | null>(null)
  const retryRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  const nodeRunId = node?.id
  const externalRef = node?.external_ref
  useEffect(() => {
    if (!nodeRunId) return
    let disposed = false
    let finished = false
    resetLines()
    setNotice(null)
    setClosed(false)

    const clearRetry = () => {
      if (retryRef.current) {
        clearTimeout(retryRef.current)
        retryRef.current = null
      }
    }
    const scheduleRetry = () => {
      if (disposed || finished) return
      clearRetry()
      retryRef.current = setTimeout(() => {
        retryRef.current = null
        if (!disposed) void connect()
      }, RECONNECT_DELAY_MS)
    }

    const connect = async () => {
      try {
        const ticket = await fetchWsTicket()
        if (disposed) return
        const ws = new WebSocket(buildNodeLogsWebSocketUrl(nodeRunId, ticket))
        wsRef.current = ws
        ws.onopen = () => {
          if (!disposed) setNotice(null)
        }
        ws.onmessage = (e) => {
          if (disposed) return
          try {
            const frame = JSON.parse(e.data as string) as NodeLogFrame
            if (frame.type === 'log' && frame.content) {
              appendLines(frame.content as string)
            } else if (frame.type === 'error') {
              if (frame.reason === 'ws_unsupported') {
                finished = true
                setNotice({
                  text: '该节点类型无 K8s 日志流（部署走部署记录链路），可在部署详情追踪进度',
                  tone: 'info',
                })
              } else if (frame.reason === 'missing_external_ref') {
                setNotice({
                  text: '节点任务尚未拉起（排队/调度中），稍后自动重试…',
                  tone: 'warning',
                })
                scheduleRetry()
              } else {
                finished = true
                setNotice({ text: `日志流错误：${frame.reason}`, tone: 'error' })
              }
              ws.close()
            } else if (frame.type === 'done') {
              finished = true
              flushLines()
              setClosed(true)
              ws.close()
            }
          } catch {
            // 单帧解析失败忽略，流继续
          }
        }
        ws.onerror = () => {
          if (!disposed) setNotice({ text: '日志连接异常，请稍后重试', tone: 'error' })
        }
        ws.onclose = () => {
          if (wsRef.current === ws) wsRef.current = null
          if (disposed || finished) return
          // 非主动关闭：保留已收日志并延迟重连（后端对终态节点回放快照，重连可补齐缺帧）
          setNotice({ text: '日志连接已断开，正在重连…', tone: 'warning' })
          scheduleRetry()
        }
      } catch (err) {
        if (!disposed) {
          setNotice({ text: extractErrorMessage(err), tone: 'error' })
          scheduleRetry()
        }
      }
    }

    void connect()
    return () => {
      disposed = true
      clearRetry()
      wsRef.current?.close()
      wsRef.current = null
    }
  }, [nodeRunId, externalRef, appendLines, resetLines, flushLines])

  const statusStyle = node ? (NODE_STATUS_STYLE[node.status] ?? NODE_STATUS_STYLE.pending) : null
  const nodeMeta = node ? metaOfNode(node.node_type, node.config_snapshot) : null
  const ended = !!node && TERMINAL_STATUSES.has(node.status)
  const dockSubject = node
    ? `${node.node_name}${node.duration_seconds != null ? ` · ${formatDuration(node.duration_seconds)}` : ''}`
    : undefined
  const isDeployNode = node?.node_type === 'argocd_deploy'
  const dockMeta = node ? (
    <>
      {nodeMeta && (
        <Tooltip title={node.external_ref ? `内部任务 ID：${node.external_ref}` : undefined}>
          <span>{nodeMeta.label}</span>
        </Tooltip>
      )}
      {ended && <span>已结束 · 快照</span>}
    </>
  ) : undefined

  return (
    <BuildLogModal
      key={node?.id ?? 'closed'}
      isOpen={!!node}
      onClose={onClose}
      title="节点日志"
      status={node?.status ?? 'pending'}
      statusText={statusStyle?.text}
      logs={lines}
      banner={
        notice || (pendingSwitchNode && onSwitchNode) ? (
          <>
            {notice && (
              <div
                className={`ud-log-slim-notice is-${notice.tone}`}
                role={notice.tone === 'error' ? 'alert' : 'status'}
                data-testid="node-log-notice"
              >
                {notice.tone === 'error' ? (
                  <ExclamationCircleFilled aria-hidden="true" />
                ) : notice.tone === 'warning' ? (
                  <WarningFilled aria-hidden="true" />
                ) : (
                  <InfoCircleFilled aria-hidden="true" />
                )}
                <span>{notice.text}</span>
                {isDeployNode && node?.external_ref && onOpenDeployment && (
                  <button
                    type="button"
                    className="ud-log-pin-switch"
                    onClick={() => onOpenDeployment(node.external_ref!)}
                  >
                    查看部署详情 →
                  </button>
                )}
              </div>
            )}
            {pendingSwitchNode && onSwitchNode && (
              <div className="ud-log-slim-notice is-info" role="status" data-testid="node-log-switch-hint">
                <InfoCircleFilled aria-hidden="true" />
                <span>画布已选中「{pendingSwitchNode.node_name}」，当前日志流保持锁定</span>
                <button
                  type="button"
                  className="ud-log-pin-switch"
                  onClick={() => onSwitchNode(pendingSwitchNode.id)}
                >
                  切换日志到此节点
                </button>
              </div>
            )}
          </>
        ) : undefined
      }
      showLineNumbers
      emptyText={closed ? '该节点没有产生日志' : '等待日志输出…'}
      downloadName={`node-${node?.node_name ?? 'node'}.log`}
      variant="dock"
      errorKeywords={ERROR_KEYWORDS}
      dockSubject={dockSubject}
      dockMeta={dockMeta}
      dockExpanded={expanded}
      onToggleDockExpand={onToggleExpand}
      footer={
        <div className="ud-log-dock-foot-row">
          <span>上游 {upstream.length ? upstream.map((n) => n.node_name).join(' / ') : '—'}</span>
          <span>下游 {downstream.length ? downstream.map((n) => n.node_name).join(' / ') : '—'}</span>
          <span className="ud-log-dock-hint">ESC 或点击遮罩关闭 · 支持搜索与仅看错误</span>
        </div>
      }
    >
      {node && node.status === 'failed' && node.failure_detail && (
        <Tooltip
          title={[
            node.failure_detail.summary,
            node.failure_detail.evidence ? `证据：${node.failure_detail.evidence}` : null,
            node.failure_detail.suggestion ? `建议：${node.failure_detail.suggestion}` : null,
          ]
            .filter(Boolean)
            .join(' · ')}
        >
          <div className="ud-log-slim-notice is-error" role="alert" data-testid="node-failure-summary">
            <ExclamationCircleFilled aria-hidden="true" />
            <strong className="ud-log-slim-summary">{node.failure_detail.summary}</strong>
            {node.failure_detail.category && (
              <span className="ud-log-slim-tag">
                {translateFailureCategory(node.failure_detail.category)}
              </span>
            )}
          </div>
        </Tooltip>
      )}
    </BuildLogModal>
  )
}
