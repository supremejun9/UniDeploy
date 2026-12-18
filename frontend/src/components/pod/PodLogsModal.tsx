import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { CopyOutlined, DownloadOutlined, ReloadOutlined, SearchOutlined, WarningOutlined } from '@ant-design/icons'
import { Button, Input, Modal, Select, Switch, Typography } from 'antd'
import { getPodEvents, getPodLogs } from '../../api/pods'
import { subscribeEvents } from '../../api/sse'
import { extractErrorMessage } from '../../api/client'
import LogViewer from '../LogViewer'
import type { LogViewerHandle } from '../LogViewer'
import StatusPill from '../ui/StatusPill'
import { colors, fontMono, hexToRgba, ui } from '../../theme/tokens'
import type { PodSummary } from '../../types/pod'
import type { PodEvent } from '../../api/deployments'

interface PodLogsModalProps {
  applicationId: string
  pod: PodSummary | null
  onClose: () => void
}

// 拉取失败类 Pod 状态（诊断框触发条件）：ImagePullBackOff / ErrImagePull / CreateContainerConfigError
const PULL_FAILURE_RE = /(ImagePull|ErrImagePull|PullBackOff|ConfigError)/i
// 诊断事件匹配：K8s 事件 type 不一定为 Warning（BackOff 常见标为 Normal），按 reason/message 关键字取详情
const DIAGNOSTIC_EVENT_RE = /(Failed|BackOff|Back-off|Error|denied|not found|unauthorized)/i
// 容器全部就绪且最近一次诊断事件超过该时长后不再展示红框，避免历史启动期探针失败误导为"正在报错"
const STALE_DIAGNOSTIC_MS = 5 * 60 * 1000

/** 取最近一条镜像拉取失败类事件作为诊断详情（Kubelet 错误消息） */
function pickDiagnosticEvent(events: PodEvent[]): PodEvent | undefined {
  return events.find(
    (e) => e.message && (DIAGNOSTIC_EVENT_RE.test(e.reason) || DIAGNOSTIC_EVENT_RE.test(e.message)),
  ) ?? events.find((e) => e.type === 'Warning' && e.message)
}

/** 诊断框展示判定：拉取失败必显；其余诊断事件在容器未全部就绪或事件未过期时展示 */
// eslint-disable-next-line react-refresh/only-export-components
export function shouldShowDiagnostics(pod: PodSummary | null, diagnosticEvent: PodEvent | undefined): boolean {
  if (!!pod?.reason && PULL_FAILURE_RE.test(pod.reason)) return true
  if (!diagnosticEvent) return false
  const allContainersReady = !!pod && pod.containers.length > 0 && pod.containers.every((c) => c.ready)
  const diagnosticFresh =
    Date.now() - new Date(diagnosticEvent.last_seen).getTime() < STALE_DIAGNOSTIC_MS
  // 已就绪容器的过期启动期探针失败不再展示，避免红框与绿色 Running 徽章并排误导
  return !allContainersReady || diagnosticFresh
}

/**
 * Pod 实时日志大屏弹窗（沉浸式终端）：居中 Modal（80% 宽 × 85% 高）。
 * 所有操作收敛在顶部统一工具栏（容器切换 / 搜索+匹配计数 / 自动滚动开关 / 重新加载 /
 * 复制全部 / 下载日志），黑色终端全出血占满剩余高度（LogViewer toolbar=false）；
 * 每 60 秒轮询最近 30 秒日志窗口，SSE 触发立即刷新；Pod 异常（镜像拉取失败，或存在
 * 未过期的诊断事件且容器未全部就绪）时终端上方展示红底 Kubelet 诊断框。
 */
export default function PodLogsModal({ applicationId, pod, onClose }: PodLogsModalProps) {
  const [container, setContainer] = useState<string>('')
  const [lines, setLines] = useState<string[]>([])
  const [error, setError] = useState<string>('')
  const [follow, setFollow] = useState(true)
  const [searchKw, setSearchKw] = useState('')
  const [fetchedAt, setFetchedAt] = useState<string>('')
  const [reloadKey, setReloadKey] = useState(0)
  const [matchInfo, setMatchInfo] = useState<{ count: number; capped: boolean }>({
    count: 0,
    capped: false,
  })
  const viewerRef = useRef<LogViewerHandle>(null)

  // 为当前 pod 派生合法容器名：切 Pod 首帧避免沿用旧 Pod 的容器名触发 400
  const activeContainer = useMemo(() => {
    if (!pod) return ''
    if (container && pod.containers.some((c) => c.name === container)) return container
    return pod.containers[0]?.name ?? ''
  }, [pod, container])

  useEffect(() => {
    if (pod) {
      setContainer(pod.containers[0]?.name ?? '')
      setLines([])
      setError('')
      setSearchKw('')
      setFollow(true)
    }
  }, [pod])

  useEffect(() => {
    if (!pod) return
    let stopped = false

    const fetchLogs = async () => {
      try {
        const result = await getPodLogs(applicationId, pod.namespace, pod.name, {
          container: activeContainer || undefined,
          environment: pod.environment,
          since: 30,
        })
        if (stopped) return
        setError('')
        setFetchedAt(result.fetched_at)
        const newLines = result.log.length > 0 ? result.log.replace(/\n$/, '').split('\n') : []
        setLines(newLines)
      } catch (err) {
        if (!stopped) setError(extractErrorMessage(err))
      }
    }

    void fetchLogs()
    // 兜底 60s 拉取；仅本应用的部署事件经 SSE 触发立即刷新（无关应用/非部署事件不重拉日志）
    const timer = window.setInterval(fetchLogs, 60000)
    const unsubscribe = subscribeEvents((evt) => {
      if (stopped) return
      if (!evt.topic.startsWith('deployment.') || evt.application_id !== applicationId) return
      void fetchLogs()
    })
    return () => {
      stopped = true
      window.clearInterval(timer)
      unsubscribe()
    }
  }, [pod, activeContainer, applicationId, reloadKey])

  // Kubelet 诊断事件：与日志同频轮询，拉取失败态时驱动红底诊断框
  const { data: events } = useQuery({
    queryKey: ['pod-events', applicationId, pod?.environment, pod?.namespace, pod?.name, reloadKey],
    queryFn: () => getPodEvents(applicationId, pod!.namespace, pod!.name, pod!.environment),
    enabled: !!pod,
    refetchInterval: 15000,
  })

  const diagnosticEvent = useMemo(() => pickDiagnosticEvent(events ?? []), [events])
  const showDiagnostics = shouldShowDiagnostics(pod, diagnosticEvent)

  // 稳定回调 + 值相等时返回原 state，避免 LogViewer 匹配上报触发渲染循环
  const handleMatchCount = useCallback((count: number, capped: boolean) => {
    setMatchInfo((prev) => (prev.count === count && prev.capped === capped ? prev : { count, capped }))
  }, [])

  const containerOptions = pod?.containers.map((c) => ({ value: c.name, label: c.name })) ?? []

  const statusPill = (() => {
    if (!pod) return null
    if (pod.reason) {
      return (
        <StatusPill tone={PULL_FAILURE_RE.test(pod.reason) ? 'error' : 'warning'} pulsing>
          {pod.reason}
        </StatusPill>
      )
    }
    const healthy = pod.status === 'Running' && pod.containers.every((c) => c.ready)
    return (
      <StatusPill tone={healthy ? 'success' : pod.status === 'Running' ? 'running' : 'neutral'}>
        {pod.status}
      </StatusPill>
    )
  })()

  return (
    <Modal
      title={
        <Typography.Text strong style={{ fontSize: 14 }}>
          Pod 日志 · <span className="ud-mono">{pod?.name}</span>
          {statusPill && <span style={{ marginLeft: 12 }}>{statusPill}</span>}
          {pod && (
            <Typography.Text type="secondary" style={{ fontSize: 12, marginLeft: 12 }}>
              ns: <span className="ud-mono">{pod.namespace}</span> · {pod.environment}
            </Typography.Text>
          )}
        </Typography.Text>
      }
      open={!!pod}
      onCancel={onClose}
      centered
      width="80%"
      footer={null}
      destroyOnHidden
      styles={{ body: { padding: 0, height: '85vh', display: 'flex', flexDirection: 'column' } }}
    >
      {pod && (
        <>
          {/* 统一工具栏：全部日志操作收敛于此，终端区不再叠放第二行控件 */}
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: 8,
              flexWrap: 'wrap',
              padding: '10px 16px',
              borderBottom: '1px solid var(--ud-border)',
              flexShrink: 0,
            }}
          >
            {containerOptions.length > 1 && (
              <Select
                size="small"
                style={{ width: 180 }}
                value={activeContainer}
                onChange={setContainer}
                options={containerOptions}
                placeholder="选择容器"
              />
            )}
            <Input
              size="small"
              allowClear
              prefix={<SearchOutlined style={{ color: ui.textTertiary }} />}
              placeholder="搜索日志，Enter 跳转下一条"
              style={{ width: 220 }}
              value={searchKw}
              onChange={(e) => setSearchKw(e.target.value)}
              onPressEnter={() => viewerRef.current?.jumpToNextMatch()}
            />
            {searchKw.trim() !== '' && (
              <span
                style={{
                  fontSize: 12,
                  color: ui.textTertiary,
                  fontFamily: fontMono,
                  whiteSpace: 'nowrap',
                }}
              >
                {matchInfo.count} 行匹配{matchInfo.capped ? '（前 50000 行）' : ''}
              </span>
            )}
            <Typography.Text
              type="secondary"
              style={{ fontSize: 12, display: 'inline-flex', alignItems: 'center', gap: 6 }}
            >
              <Switch size="small" checked={follow} onChange={setFollow} />
              自动滚动
            </Typography.Text>
            <Button size="small" icon={<ReloadOutlined />} onClick={() => setReloadKey((k) => k + 1)}>
              重新加载
            </Button>
            <div style={{ flex: 1 }} />
            <Button
              size="small"
              icon={<CopyOutlined />}
              disabled={lines.length === 0}
              onClick={() => viewerRef.current?.copyAll()}
            >
              复制全部
            </Button>
            <Button
              size="small"
              icon={<DownloadOutlined />}
              disabled={lines.length === 0}
              onClick={() => viewerRef.current?.download()}
            >
              下载日志
            </Button>
          </div>

          {showDiagnostics && (
            <div
              style={{
                margin: '12px 16px 0',
                flexShrink: 0,
                padding: 12,
                background: hexToRgba(colors.error, 0.08),
                border: `1px solid ${hexToRgba(colors.error, 0.3)}`,
                borderRadius: 12,
              }}
            >
              <div style={{ fontWeight: 700, color: ui.dangerText, marginBottom: 4 }}>
                <WarningOutlined /> [Kubelet Error] {pod.reason || diagnosticEvent?.reason}
              </div>
              <div
                className="ud-mono"
                style={{ fontSize: 12, color: ui.dangerText, whiteSpace: 'pre-wrap' }}
              >
                {diagnosticEvent?.message ??
                  '容器镜像拉取失败，Kubelet 将按退避策略自动重试；请核对镜像 Tag 是否存在、仓库凭证（imagePullSecret）是否有效。'}
              </div>
              {diagnosticEvent && (
                <Typography.Text type="secondary" style={{ fontSize: 11 }}>
                  最近发生 {new Date(diagnosticEvent.last_seen).toLocaleString()} · 已出现{' '}
                  {diagnosticEvent.count} 次
                </Typography.Text>
              )}
            </div>
          )}

          {error && !showDiagnostics && (
            <Typography.Text type="danger" style={{ padding: '8px 16px 0', flexShrink: 0 }}>
              {error}
            </Typography.Text>
          )}

          {/* 沉浸式终端：全出血占满剩余高度，无容器留白 */}
          <div style={{ flex: 1, minHeight: 0 }}>
            <LogViewer
              ref={viewerRef}
              lines={lines}
              height="100%"
              toolbar={false}
              keyword={searchKw}
              onMatchCount={handleMatchCount}
              emptyText={error ? '日志加载失败' : '暂无日志输出…'}
              follow={follow}
            />
          </div>

          {/* 底部状态行：与顶部工具栏同侧距对齐 */}
          <div
            style={{
              display: 'flex',
              justifyContent: 'space-between',
              alignItems: 'center',
              gap: 12,
              padding: '8px 16px',
              borderTop: '1px solid var(--ud-border)',
              flexShrink: 0,
            }}
          >
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              每 60 秒刷新最近 30 秒日志，部署事件触发即时刷新
            </Typography.Text>
            <Typography.Text
              type="secondary"
              style={{ fontSize: 12, fontFamily: fontMono, whiteSpace: 'nowrap' }}
            >
              最近更新 {fetchedAt ? new Date(fetchedAt).toLocaleTimeString() : '—'} · 共 {lines.length} 行
            </Typography.Text>
          </div>
        </>
      )}
    </Modal>
  )
}
