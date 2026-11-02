import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Alert, Badge, Drawer, Space, Typography } from 'antd'
import {
  buildRunLogsWebSocketUrl,
  getPipelineRunLogs,
  getPipelineRunStatus,
  type RunLogFrame,
} from '../../api/pipelines'
import { fetchWsTicket } from '../../api/pods'
import { extractErrorMessage } from '../../api/client'
import { isSSEHealthy } from '../../api/sse'
import LogViewer from '../LogViewer'
import PipelineStages from './PipelineStages'
import StatusPill from '../ui/StatusPill'
import type { PillTone } from '../ui/StatusPill'
import { colors } from '../../theme/tokens'
import type { PipelineRun, PipelineRunStatus } from '../../types/pipeline'

const runStatusTone: Record<PipelineRunStatus, PillTone> = {
  pending: 'neutral',
  running: 'running',
  success: 'success',
  failed: 'error',
  aborted: 'warning',
}

const runStatusText: Record<PipelineRunStatus, string> = {
  pending: '排队中',
  running: '构建中',
  success: '成功',
  failed: '失败',
  aborted: '已中止',
}

export interface BuildLogDrawerProps {
  run: PipelineRun
  onClose: () => void
  onRunUpdate: (run: PipelineRun) => void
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

export default function BuildLogDrawer({ run, onClose, onRunUpdate }: BuildLogDrawerProps) {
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
  const [lines, setLines] = useState<string[]>([])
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
          setLines(result.lines)
        } else {
          setLines((prev) => [...prev, ...result.lines])
          offsetRef.current = result.next
        }
      }
      if (result.status !== status) {
        setStatus(result.status)
        onRunUpdate({ ...run, status: result.status })
      }
    } catch (error) {
      setFetchError(extractErrorMessage(error))
    } finally {
      pollingRef.current = false
    }
  }, [run, status, onRunUpdate])

  useEffect(() => {
    offsetRef.current = 0
    setLines([])
    setWsFailed(false)
    setDiagnostics(run.failure_detail ? formatFailureLines(run.failure_detail, run.id) : [])
    setStatus(run.status)
    void poll()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [run.id])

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
                setLines((prev) => [...prev, frame.content as string])
              }
              break
            case 'status':
              if (frame.status) {
                setStatus(frame.status)
                onRunUpdate({ ...run, status: frame.status })
              }
              break
            case 'done':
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
              fallback()
              socket?.close()
              break
          }
        }
        socket.onerror = () => {
          fallback()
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

  const meta = runStatusTone[currentRun.status]
  const detail = currentRun.failure_detail
  // 复制全部：失败诊断 + 追踪编号 + 构建日志
  const copyText = [...diagnostics, ...lines].join('\n')

  return (
    <Drawer
      title={
        <Space>
          <span>构建详情 · {currentRun.provider === 'dag' ? 'DAG 运行' : currentRun.jenkins_build_id > 0 ? `#${currentRun.jenkins_build_id}` : '未创建构建'}</span>
          <StatusPill tone={meta} pulsing={meta === 'running'}>
            {runStatusText[currentRun.status]}
          </StatusPill>
          {!isActiveRun && <span style={{ fontSize: 12, color: colors.textTertiary }}>已结束（日志快照）</span>}
          {isActiveRun && currentRun.provider !== 'native' && (
            <span style={{ fontSize: 12, color: colors.textTertiary }}>每 2s 自动刷新</span>
          )}
        </Space>
      }
      extra={liveBadge}
      open
      onClose={onClose}
      width="min(1100px, 95vw)"
      destroyOnClose
    >
      {runQuery.isError && <Alert type="warning" message={extractErrorMessage(runQuery.error)} />}
      <PipelineStages key={run.id} runId={run.id} active={isActiveRun} hasBuild={currentRun.jenkins_build_id > 0} provider={currentRun.provider} />
      <Typography.Title level={5}>完整构建日志</Typography.Title>
      {detail && (
        <Alert
          type="error"
          showIcon
          style={{ marginBottom: 12 }}
          message={detail.summary || '构建失败'}
          description={
            <Space direction="vertical" size={2}>
              <span>失败阶段：{detail.stage}</span>
              <span>
                原因来源：{detail.source === 'jenkins' ? 'Jenkins 原文' : '平台推断'}
                {detail.upstream_status ? `（HTTP ${detail.upstream_status}）` : ''}
                {detail.method && detail.path ? ` · ${detail.method} ${detail.path}` : ''}
              </span>
              {detail.suggestion && <span>建议：{detail.suggestion}</span>}
              {detail.request_id && <span style={{ fontSize: 12 }}>追踪编号：request_id={detail.request_id} run_id={run.id}</span>}
            </Space>
          }
        />
      )}
      {fetchError && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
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
            marginBottom: 12,
          }}
        >
          {diagnostics.join('\n')}
        </pre>
      )}
      <LogViewer lines={lines} copyText={copyText} height="calc(100vh - 160px)" />
    </Drawer>
  )
}
