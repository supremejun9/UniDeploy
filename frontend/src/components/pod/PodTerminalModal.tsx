import { useEffect, useMemo, useRef, useState } from 'react'
import { Modal, Select, Space, Typography } from 'antd'
import '@xterm/xterm/css/xterm.css'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { buildExecWebSocketUrl, fetchWsTicket } from '../../api/pods'
import type { PodSummary } from '../../types/pod'
import { fontMono, terminal } from '../../theme/tokens'

interface PodTerminalModalProps {
  applicationId: string
  pod: PodSummary | null
  onClose: () => void
}

type TerminalStatus = 'connecting' | 'connected' | 'reconnecting' | 'failed' | 'closed'

// 心跳巡检周期：每 15 秒检查一次链路活跃度
const HEARTBEAT_INTERVAL_MS = 15_000
// 距最近一次应用层 pong/输出超过 90 秒即判定链路假死（浏览器不暴露协议层 Pong，靠应用层 ping/pong 探活）
const IDLE_TIMEOUT_MS = 90_000
// 重连退避：初始 1 秒，指数翻倍，上限 30 秒
const RECONNECT_BASE_MS = 1_000
const RECONNECT_MAX_MS = 30_000
// 连续重连超过 10 次则停止并置为失败态
const MAX_RECONNECT_ATTEMPTS = 10

/**
 * Pod 交互式终端（xterm.js + WebSocket exec）：
 * - 二进制帧：终端输入/输出
 * - 文本帧：{"type":"resize","cols":N,"rows":N}；{"type":"ping"}/{"type":"pong"} 应用层探活
 * - 心跳保活：每 15 秒发 ping，收到 pong/输出刷新活跃时间，假死时按指数退避自动重连
 */
export default function PodTerminalModal({ applicationId, pod, onClose }: PodTerminalModalProps) {
  const hostRef = useRef<HTMLDivElement | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const termRef = useRef<Terminal | null>(null)
  // 重连定时器与退避状态放 ref，避免 StrictMode 双挂载/依赖变化时产生闭包旧值与重复调度
  const reconnectTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const heartbeatTimerRef = useRef<ReturnType<typeof setInterval> | null>(null)
  const lastActiveAtRef = useRef(0)
  const backoffMsRef = useRef(RECONNECT_BASE_MS)
  const attemptRef = useRef(0)
  const [container, setContainer] = useState<string>('')
  const [status, setStatus] = useState<TerminalStatus>('connecting')
  const [reconnectAttempt, setReconnectAttempt] = useState(0)

  // 为当前 pod 派生合法容器名：切 Pod 首帧立即落到新 Pod 容器，避免旧容器名发起无效握手竞态
  const activeContainer = useMemo(() => {
    if (!pod) return ''
    if (container && pod.containers.some((c) => c.name === container)) return container
    return pod.containers[0]?.name ?? ''
  }, [pod, container])

  useEffect(() => {
    if (pod) {
      setContainer(pod.containers[0]?.name ?? '')
      setStatus('connecting')
    }
  }, [pod])

  useEffect(() => {
    if (!pod || !activeContainer) return
    // disposed 表示本 effect 已清理（组件卸载 / 切换 Pod / 切换容器），
    // StrictMode 双挂载时第一次挂载被清理后不会残留定时器或旧连接
    let disposed = false
    let currentWs: WebSocket | null = null
    const term = new Terminal({
      fontSize: 13,
      fontFamily: fontMono,
      cursorBlink: true,
      theme: {
        background: terminal.background,
        foreground: terminal.foreground,
      },
      scrollback: 5000,
    })
    const fitAddon = new FitAddon()
    term.loadAddon(fitAddon)
    termRef.current = term
    const host = hostRef.current
    if (host) {
      host.innerHTML = ''
      term.open(host)
      try {
        fitAddon.fit()
      } catch {
        // 容器尺寸未就绪时忽略
      }
    }
    term.writeln('正在连接 Pod 终端…')

    // 新一轮连接会话：重置退避与重连计数
    attemptRef.current = 0
    backoffMsRef.current = RECONNECT_BASE_MS
    setStatus('connecting')
    setReconnectAttempt(0)

    const clearTimers = () => {
      if (heartbeatTimerRef.current !== null) {
        clearInterval(heartbeatTimerRef.current)
        heartbeatTimerRef.current = null
      }
      if (reconnectTimerRef.current !== null) {
        clearTimeout(reconnectTimerRef.current)
        reconnectTimerRef.current = null
      }
    }

    const markActive = () => {
      lastActiveAtRef.current = Date.now()
    }

    // 彻底摘除事件并关闭旧 WS 实例，避免多次重连后旧连接泄漏
    const teardownSocket = () => {
      if (!currentWs) return
      currentWs.onopen = null
      currentWs.onmessage = null
      currentWs.onerror = null
      currentWs.onclose = null
      try {
        currentWs.close()
      } catch {
        // 已关闭时忽略
      }
      currentWs = null
      wsRef.current = null
    }

    // 安排一次退避重连；组件已卸载或超过次数上限则停止
    const scheduleReconnect = () => {
      if (disposed) return
      if (reconnectTimerRef.current !== null) return
      if (attemptRef.current >= MAX_RECONNECT_ATTEMPTS) {
        setStatus('failed')
        term.writeln(`\r\n\x1b[31m连续重连 ${MAX_RECONNECT_ATTEMPTS} 次失败，请关闭后重试\x1b[0m`)
        return
      }
      attemptRef.current += 1
      setReconnectAttempt(attemptRef.current)
      setStatus('reconnecting')
      // 指数退避 + 随机抖动，避免大量终端同时重连造成服务端压力
      const jitter = Math.random() * 0.3 * backoffMsRef.current
      const delay = Math.min(backoffMsRef.current + jitter, RECONNECT_MAX_MS)
      backoffMsRef.current = Math.min(backoffMsRef.current * 2, RECONNECT_MAX_MS)
      term.writeln(
        `\r\n\x1b[33m连接已断开，${Math.round(delay / 1000)} 秒后进行第 ${attemptRef.current} 次重连…\x1b[0m`,
      )
      reconnectTimerRef.current = setTimeout(connect, delay)
    }

    const connect = () => {
      if (disposed) return
      reconnectTimerRef.current = null
      // 清掉上一次的 WS 实例（正常情况下已为空，防御性兜底）
      teardownSocket()
      // 两步握手：先换取 60 秒一次性连接票据，再携票据发起 WebSocket（URL 不携带长期凭证）
      void fetchWsTicket()
        .then((ticket) => {
          if (disposed) return
          openSocket(ticket)
        })
        .catch((err) => {
          if (disposed) return
          const detail = err instanceof Error ? err.message : String(err)
          setStatus('failed')
          term.writeln(`\r\n\x1b[31m获取终端连接票据失败：${detail}\x1b[0m`)
        })
    }

    const openSocket = (ticket: string) => {
      const ws = new WebSocket(buildExecWebSocketUrl(applicationId, pod.namespace, pod.name, {
        container: activeContainer || undefined,
        environment: pod.environment,
        ticket,
      }))
      ws.binaryType = 'arraybuffer'
      currentWs = ws
      wsRef.current = ws
      markActive()

      ws.onopen = () => {
        // 重连成功：重置退避与计数
        attemptRef.current = 0
        backoffMsRef.current = RECONNECT_BASE_MS
        setReconnectAttempt(0)
        setStatus('connected')
        // 重连不清屏：保留断线前滚动缓冲，便于对照上下文
        term.focus()
        // 同步初始终端尺寸到远端 PTY
        try {
          fitAddon.fit()
        } catch {
          // ignore
        }
        ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
      }
      ws.onmessage = (event) => {
        // 有数据流动（含应用层 pong）说明链路活着
        markActive()
        if (typeof event.data === 'string') {
          // 应用层 pong 是控制帧，不写入终端；其余文本按终端输出渲染
          try {
            const ctrl = JSON.parse(event.data) as { type?: string }
            if (ctrl && ctrl.type === 'pong') return
          } catch {
            // 非 JSON 文本照常输出
          }
          term.write(event.data)
          return
        }
        term.write(new Uint8Array(event.data))
      }
      ws.onerror = () => {
        // onerror 后必然跟随 onclose，重连统一由 onclose 触发，避免重复调度
        term.writeln('\r\n\x1b[31m终端连接出错\x1b[0m')
      }
      ws.onclose = (event) => {
        if (disposed) return
        if (event.wasClean && event.code === 1000) {
          // 服务端正常关闭（如 exec 会话结束），不重连
          setStatus('closed')
          term.writeln(
            `\r\n\x1b[33m连接已关闭${event.reason ? `（${event.reason}）` : ''}\x1b[0m`,
          )
          return
        }
        scheduleReconnect()
      }
    }

    // 心跳巡检：每 15 秒发应用层 ping；超过 IDLE_TIMEOUT_MS 未收到 pong/输出即主动关闭并重连
    heartbeatTimerRef.current = setInterval(() => {
      const ws = currentWs
      if (!ws || ws.readyState !== WebSocket.OPEN) return
      const idleMs = Date.now() - lastActiveAtRef.current
      if (idleMs > IDLE_TIMEOUT_MS) {
        term.writeln('\r\n\x1b[33m超过 90 秒未收到链路响应，判定连接假死，正在重建…\x1b[0m')
        // 摘掉 onclose 避免 close 事件与这里的显式重连重复调度
        ws.onclose = null
        try {
          ws.close()
        } catch {
          // ignore
        }
        teardownSocket()
        scheduleReconnect()
        return
      }
      try {
        ws.send(JSON.stringify({ type: 'ping' }))
      } catch {
        // 发送失败交由 onclose 触发重连
      }
    }, HEARTBEAT_INTERVAL_MS)

    connect()

    // 终端输入 → WebSocket（绑定到 currentWs，重连后自动作用于新连接）
    const inputDisposable = term.onData((data) => {
      if (currentWs && currentWs.readyState === WebSocket.OPEN) {
        currentWs.send(new TextEncoder().encode(data))
      }
    })

    // 容器/窗口尺寸变化 → RAF 去抖 fit，仅在 cols/rows 真正变化时由 term.onResize 发送单帧 resize
    let resizeRaf = 0
    const resizeDisposable = term.onResize(({ cols, rows }) => {
      if (currentWs && currentWs.readyState === WebSocket.OPEN) {
        currentWs.send(JSON.stringify({ type: 'resize', cols, rows }))
      }
    })
    const scheduleFit = () => {
      cancelAnimationFrame(resizeRaf)
      resizeRaf = requestAnimationFrame(() => {
        if (disposed) return
        try {
          fitAddon.fit()
        } catch {
          // ignore
        }
      })
    }
    window.addEventListener('resize', scheduleFit)
    const resizeObserver = host ? new ResizeObserver(scheduleFit) : null
    if (host && resizeObserver) resizeObserver.observe(host)

    return () => {
      disposed = true
      cancelAnimationFrame(resizeRaf)
      clearTimers()
      teardownSocket()
      inputDisposable.dispose()
      resizeDisposable.dispose()
      window.removeEventListener('resize', scheduleFit)
      resizeObserver?.disconnect()
      term.dispose()
      termRef.current = null
    }
  }, [pod, activeContainer, applicationId])

  const containerOptions = pod?.containers.map((c) => ({ value: c.name, label: c.name })) ?? []

  return (
    <Modal
      title={
        <Space size="small" wrap>
          <Typography.Text strong>终端</Typography.Text>
          <Typography.Text code>{pod?.name}</Typography.Text>
          {pod && <Typography.Text type="secondary">[{pod.environment}]</Typography.Text>}
          <Typography.Text
            type={
              status === 'connected'
                ? 'success'
                : status === 'reconnecting' || status === 'failed'
                  ? 'warning'
                  : 'secondary'
            }
            style={{ fontSize: 12 }}
          >
            {status === 'connected'
              ? '已连接'
              : status === 'connecting'
                ? '连接中…'
                : status === 'reconnecting'
                  ? `重连中（第 ${reconnectAttempt} 次）…`
                  : status === 'failed'
                    ? '重连失败'
                    : '已断开'}
          </Typography.Text>
        </Space>
      }
      open={!!pod}
      onCancel={onClose}
      footer={
        <Space>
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
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            kubectl exec 交互式终端
          </Typography.Text>
        </Space>
      }
      width="min(860px, 94vw)"
      destroyOnHidden
    >
      <div
        ref={hostRef}
        style={{ background: terminal.background, borderRadius: 8, height: '60vh', padding: 4 }}
      />
    </Modal>
  )
}
