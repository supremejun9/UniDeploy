import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Alert, Badge, Button, Space } from 'antd'
import { CloseCircleFilled, ExportOutlined, PartitionOutlined } from '@ant-design/icons'
import {
  buildRunLogsWebSocketUrl,
  getPipelineRunLogs,
  getPipelineRunStatus,
  type RunLogFrame,
} from '../../api/pipelines'
import { fetchWsTicket } from '../../api/pods'
import { extractErrorMessage } from '../../api/client'
import { isSSEHealthy } from '../../api/sse'
import BuildLogModal from '../BuildLogModal'
import PipelineStages from './PipelineStages'
import { BUILD_STATUS_TEXT } from '../ui/statusMeta'
import { useBatchedLogLines } from '../../utils/useBatchedLogLines'
import type { PipelineRun, PipelineRunStatus } from '../../types/pipeline'

export interface BuildLogDrawerProps {
  run: PipelineRun
  onClose: () => void
  onRunUpdate: (run: PipelineRun) => void
  /** S6 形态互通：在独立构建详情页（/builds/:id）打开 */
  onOpenDetailPage?: () => void
  /** S6 形态互通：对 DAG 运行在画布运行页（/pipelines/dag-runs/:id）打开 */
  onOpenDagRun?: () => void
}

// 与后端 FailureDetail.FormatLines 同构：诊断行本地即时渲染，轮询返回后覆盖
function formatFailureLines(
  detail: NonNullable<PipelineRun['failure_detail']>,
  runId: string,
): string[] {
  const lines: string[] = []
  const push = (prefix: string, value?: string) => {
    if (value) lines.push(`${prefix} ${value}`)
  }
  push('[失败原因]', detail.summary)
  push('[失败阶段]', detail.stage)
  push('[原因来源]', detail.source === 'jenkins' ? 'Jenkins 原文' : '平台推断')
  if (detail.method && detail.path) push('[请求信息]', `${detail.method} ${detail.path}`)
  if (detail.upstream_status) push('[返回状态]', `HTTP ${detail.upstream_status}`)
  if (detail.source === 'jenkins') push('[Jenkins 原因]', detail.evidence)
  else push('[推断原因]', detail.evidence)
  push('[处理建议]', detail.suggestion)
  push('[追踪编号]', `request_id=${detail.request_id ?? '-'} run_id=${runId}`)
  return lines
}

export default function BuildLogDrawer({
  run,
  onClose,
  onRunUpdate,
  onOpenDetailPage,
  onOpenDagRun,
}: BuildLogDrawerProps) {
  const runQuery = useQuery({
    queryKey: ['pipeline-run-detail', run.id],
    queryFn: () => getPipelineRunStatus(run.id),
    refetchInterval: (query) => {
      const status = query.state.data?.status ?? run.status
      return status === 'pending' || status === 'running' ? 3000 : false
    },
    retry: false,
  })
  const currentRun = runQuery.data ?? run
  const { lines, appendLines, replaceLines, resetLines, flushLines } = useBatchedLogLines()
  const [status, setStatus] = useState<PipelineRunStatus>(run.status)
  // 诊断信息与引擎日志分开存放：不进字节偏移轮询，避免重复或漏行
  const [diagnostics, setDiagnostics] = useState<string[]>([])
  const [fetchError, setFetchError] = useState<string>('')
  const offsetRef = useRef(0)
  const pollingRef = useRef(false)

  const isActiveRun = currentRun.status === 'pending' || currentRun.status === 'running'
  // native 构建优先走 WS 实时流；失败/降级（ws_unsupported）回退增量轮询
  const [wsFailed, setWsFailed] = useState(false)
  const wsRef = useRef<WebSocket | null>(null)
  const useNativeWS = currentRun.provider === 'native' && isActiveRun && !wsFailed
  // 日志流模式徽标：实时（WS 已接管）/ 轮询中（WS 不可用或已降级）
  const liveBadge =
    currentRun.provider === 'native' && isActiveRun ? (
      wsFailed ? (
        <span>
          <Badge color="gold" text="轮询中" />
        </span>
      ) : (
        <span>
          <Badge color="green" text="实时" />
        </span>
      )
    ) : null

  const statusRef = useRef(status)
  statusRef.current = status

  const poll = useCallback(async () => {
    if (pollingRef.current) return
    pollingRef.current = true
    try {
      const result = await getPipelineRunLogs(run.id, offsetRef.current)
      if (result.diagnostics && result.diagnostics.length > 0) {
        setDiagnostics(result.diagnostics)
      }
      setFetchError(result.log_fetch_error ?? '')
      if (result.lines.length > 0) {
        if (run.provider === 'dag') {
          // DAG 聚合日志非前缀稳定，后端运行中每次全量返回：替换而非追加，
          // 避免节点日志增长导致重复行；终态快照仍走增量
          replaceLines(result.lines)
        } else {
          appendLines(result.lines)
          offsetRef.current = result.next
        }
      }
      if (result.status !== statusRef.current) {
        statusRef.current = result.status
        setStatus(result.status)
        onRunUpdate({ ...run, status: result.status })
      }
    } catch (error) {
      setFetchError(extractErrorMessage(error))
    } finally {
      pollingRef.current = false
    }
  }, [run, onRunUpdate, appendLines, replaceLines])

  useEffect(() => {
    offsetRef.current = 0
    resetLines()
    setWsFailed(false)
    setDiagnostics(run.failure_detail ? formatFailureLines(run.failure_detail, run.id) : [])
    setStatus(run.status)
    void poll()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [run.id, resetLines])

  useEffect(() => {
    if (!isActiveRun || useNativeWS) return
    // SSE 主导时降频兜底轮询，异常时维持原频率补偿
    const interval = isSSEHealthy() ? 15000 : 2000
    const timer = window.setInterval(() => void poll(), interval)
    return () => window.clearInterval(timer)
  }, [isActiveRun, useNativeWS, poll])

  // native 构建的 WS 实时日志：log 帧追加、status 帧同步状态、done 帧补取
  // 快照与诊断后关闭；握手失败/收到 error 帧一律回退轮询（jenkins 降级同路径）
  useEffect(() => {
    if (!useNativeWS) return
    let disposed = false
    let finished = false
    let socket: WebSocket | null = null
    const fallback = () => {
      if (!disposed) setWsFailed(true)
    }
    ;(async () => {
      try {
        const ticket = await fetchWsTicket()
        if (disposed) return
        socket = new WebSocket(buildRunLogsWebSocketUrl(run.id, ticket))
        wsRef.current = socket
        socket.onmessage = (event) => {
          let frame: RunLogFrame
          try {
            frame = JSON.parse(event.data as string) as RunLogFrame
          } catch {
            return
          }
          switch (frame.type) {
            case 'log':
              if (frame.content !== undefined && frame.content !== '') {
                appendLines(frame.content as string)
              }
              break
            case 'status':
              if (frame.status) {
                setStatus(frame.status)
                onRunUpdate({ ...run, status: frame.status })
              }
              break
            case 'done':
              finished = true
              flushLines()
              if (frame.status) {
                setStatus(frame.status)
                onRunUpdate({ ...run, status: frame.status })
              }
              if (frame.status !== 'success' && frame.status !== 'failed' && frame.status !== 'aborted') {
                // done 但未收敛终态（如容器流提前结束）：降级轮询兜底，黄点“轮询中”
                setWsFailed(true)
              }
              void poll() // 终态补取日志快照与失败诊断
              socket?.close()
              break
            case 'error':
              finished = true
              fallback()
              socket?.close()
              break
          }
        }
        socket.onerror = () => {
          fallback()
        }
        socket.onclose = () => {
          if (wsRef.current === socket) wsRef.current = null
          // 非预期断开（后端重启/网络抖动）：保留已收日志并回退增量轮询补齐
          if (!disposed && !finished) fallback()
        }
      } catch {
        fallback()
      }
    })()
    return () => {
      disposed = true
      wsRef.current = null
      if (socket && socket.readyState <= WebSocket.OPEN) socket.close()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [useNativeWS, run.id])

  useEffect(() => {
    if (!isActiveRun) void poll()
    // 终态到达时补取最后一段日志。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isActiveRun])

  const detail = currentRun.failure_detail
  // 复制全部：失败诊断 + 追踪编号 + 构建日志
  const copyText = [...diagnostics, ...lines].join('\n')

  return (
    <BuildLogModal
      isOpen
      onClose={onClose}
      title={`构建详情 · ${currentRun.provider === 'dag' ? 'DAG 运行' : currentRun.jenkins_build_id > 0 ? `#${currentRun.jenkins_build_id}` : '未创建构建'}`}
      status={currentRun.status}
      statusText={BUILD_STATUS_TEXT[currentRun.status]}
      liveBadge={liveBadge}
      headerExtra={
        (onOpenDetailPage || (currentRun.provider === 'dag' && onOpenDagRun)) ? (
          <Space size={4}>
            {currentRun.provider === 'dag' && onOpenDagRun && (
              <Button size="small" icon={<PartitionOutlined />} onClick={onOpenDagRun}>
                DAG 画布
              </Button>
            )}
            {onOpenDetailPage && (
              <Button size="small" icon={<ExportOutlined />} onClick={onOpenDetailPage}>
                独立页打开
              </Button>
            )}
          </Space>
        ) : undefined
      }
      logs={lines}
      copyText={copyText}
    >
      {runQuery.isError && <Alert type="warning" message={extractErrorMessage(runQuery.error)} />}
      <PipelineStages key={run.id} runId={run.id} active={isActiveRun} hasBuild={currentRun.jenkins_build_id > 0} provider={currentRun.provider} />
      {detail && (
        <div className="ud-build-failure is-flush" role="alert">
          <CloseCircleFilled />
          <div className="ud-build-failure-body">
            <div className="ud-build-failure-summary" title={detail.summary || '构建失败'}>
              {detail.summary || '构建失败'}
            </div>
            <div className="ud-build-failure-meta">
              {detail.stage && <span>失败阶段：{detail.stage}</span>}
              <span>
                来源：{detail.source === 'jenkins' ? 'Jenkins 原文' : '平台推断'}
                {detail.upstream_status ? `（HTTP ${detail.upstream_status}）` : ''}
                {detail.method && detail.path ? ` · ${detail.method} ${detail.path}` : ''}
              </span>
            </div>
            {detail.suggestion && (
              <div className="ud-build-failure-tip" title={detail.suggestion}>
                建议：{detail.suggestion}
              </div>
            )}
            {detail.request_id && (
              <div
                className="ud-build-failure-trace ud-mono"
                title={`request_id=${detail.request_id} run_id=${run.id}`}
              >
                追踪编号：request_id={detail.request_id} run_id={run.id}
              </div>
            )}
          </div>
        </div>
      )}
      {fetchError && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 0 }}
          message={`拉取构建日志失败：${fetchError}`}
        />
      )}
      {diagnostics.length > 0 && (
        <pre
          style={{
            background: 'color-mix(in srgb, var(--ud-error) 6%, transparent)',
            border: '1px solid color-mix(in srgb, var(--ud-error) 25%, transparent)',
            borderRadius: 6,
            padding: '8px 12px',
            fontSize: 12,
            whiteSpace: 'pre-wrap',
            wordBreak: 'break-all',
            margin: 0,
          }}
        >
          {diagnostics.join('\n')}
        </pre>
      )}
    </BuildLogModal>
  )
}
