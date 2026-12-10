import { apiBaseUrl, client } from './client'
import { useAuthStore } from '../stores/authStore'
import type { ApiEnvelope } from '../types/api'

/** SSE 推送体（与后端 handler/sse_handler.go 全量透传的事件 payload 对齐） */
export interface SSEEvent {
  id: string
  status?: string
  topic: string
  application_id?: string
  /** 流水线事件携带：run_id 定位运行，node_run_id 定位 DAG 节点 */
  run_id?: string
  node_run_id?: string
  /** 批次 4.14：deployment 事件 payload 全量透传字段（行内 patch 数据源） */
  deployment_id?: string
  image_tag?: string
  operator?: string
  namespace?: string
  rollback_from?: string
}

type SSEListener = (evt: SSEEvent) => void

/**
 * SSE 事件推送（R31）：部署/流水线状态经 /api/v1/events/stream 推送，
 * 替代页面 2~8s 高频轮询；轮询保留 60s 兜底（断线/多副本丢推送时补偿）。
 *
 * 多副本行为（与后端禁区声明一致）：不做跨副本广播，客户端可能收不到
 * 其他副本的推送，靠兜底轮询补偿。
 *
 * 连接管理：
 * - 浏览器 EventSource 无法自定义请求头，走 /ws-ticket 换一次性票据（与 WS 终端同款）
 * - 票据一次性，原生自动重连会复用已消费的票据导致 401 循环——onerror 时
 *   关闭连接并按指数退避换新票据重建（3s 起，倍增至上限 60s，成功后复位）
 * - 未登录（authStore.user 为空）不连接：/ws-ticket 在鉴权组内，未登录必 401，
 *   避免登录页 401 循环；登录后自动恢复，登出主动断开并停止重试
 * - 页面隐藏时主动断开（后台标签页不重连），回到前台立即重建
 * - 引用计数：无订阅者时释放连接
 */

/** 重试退避：初始 3s，每次失败倍增，上限 60s；连接成功后复位 */
const RETRY_BASE_MS = 3000
const RETRY_MAX_MS = 60000

let es: EventSource | null = null
let connecting = false
// 连接代次：页面隐藏/恢复或退订会使仍在取票的旧请求失效，避免覆盖新连接
let connectGeneration = 0
let reconnectTimer: ReturnType<typeof setTimeout> | null = null
let visibilityHooked = false
let retryDelay = RETRY_BASE_MS
const listeners = new Set<SSEListener>()

/** 连接状态外露：运行视图据此显示「断线重连中」横幅（P1-1） */
export type SSEConnectionStatus = 'connected' | 'reconnecting' | 'disconnected'

let connectionStatus: SSEConnectionStatus = 'disconnected'
const statusListeners = new Set<(s: SSEConnectionStatus) => void>()

function setConnectionStatus(next: SSEConnectionStatus) {
  if (next === connectionStatus) return
  connectionStatus = next
  statusListeners.forEach((fn) => fn(next))
}

export function getSSEConnectionStatus(): SSEConnectionStatus {
  return connectionStatus
}

export function subscribeSSEStatus(fn: (s: SSEConnectionStatus) => void): () => void {
  statusListeners.add(fn)
  return () => {
    statusListeners.delete(fn)
  }
}

/**
 * 客户端已跟踪的最后事件 ID（来自 MessageEvent.lastEventId）：重建 EventSource
 * 时拼到连接 query（last_event_id=）传回服务端触发窗口重放——换票据新建实例
 * 后浏览器不会自动回传 Last-Event-ID 头，query 是唯一的重放触发通道；
 * 空串表示从未收到事件（不拼参数）。teardown 不清空，重连续传
 */
let lastEventId = ''

/** 断开后近该窗口内收到过消息仍视为健康（供兜底轮询降频判定） */
const SSE_HEALTHY_WINDOW_MS = 30_000

let lastEventAt = 0

async function fetchTicket(): Promise<string> {
  const res = await client.get<ApiEnvelope<{ ticket: string }>, ApiEnvelope<{ ticket: string }>>(
    '/v1/ws-ticket',
  )
  return res.data.ticket
}

function streamUrl(ticket: string): string {
  const q = new URLSearchParams({ ticket: ticket })
  if (lastEventId) q.set('last_event_id', lastEventId)
  return `${apiBaseUrl}/v1/events/stream?${q.toString()}`
}

function teardown(resetRetry = true) {
  connectGeneration += 1
  if (reconnectTimer) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
  if (es) {
    es.close()
    es = null
  }
  connecting = false
  // 只有主动断开（页面隐藏、退订、登出）才重置退避；
  // 错误重连必须保留递增延迟，否则连续失败会退化成固定 3s 重试
  if (resetRetry) retryDelay = RETRY_BASE_MS
  setConnectionStatus('disconnected')
}

/** 失败后按当前退避延迟安排重连，并立即翻倍（封顶上限）；登出时不排程 */
function scheduleReconnect() {
  if (reconnectTimer) return
  if (!useAuthStore.getState().user) return
  setConnectionStatus('reconnecting')
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null
    void connect()
  }, retryDelay)
  retryDelay = Math.min(retryDelay * 2, RETRY_MAX_MS)
}

async function connect() {
  if (es || connecting || listeners.size === 0 || document.hidden) return
  // 未登录不连接：票据接口必 401，且会触发 client 全局登出逻辑
  if (!useAuthStore.getState().user) return
  const generation = ++connectGeneration
  connecting = true
  try {
    const ticket = await fetchTicket()
    // 取票期间可能已隐藏、退订、登出或发起新连接：旧代次不得再创建流
    if (generation !== connectGeneration || document.hidden || listeners.size === 0 || !useAuthStore.getState().user) return
    const source = new EventSource(streamUrl(ticket))
    for (const name of ['deployment.updated', 'pipeline.updated']) {
      source.addEventListener(name, (e) => {
        lastEventAt = Date.now()
        // 推进重放锚点：服务端 id: 行的值，重建连接时经 query 回传触发断点续传
        const msg = e as MessageEvent
        if (msg.lastEventId) lastEventId = msg.lastEventId
        try {
          const evt = JSON.parse(msg.data) as SSEEvent
          listeners.forEach((fn) => fn(evt))
        } catch {
          // 单条 data 解析失败忽略：流仍在，由兜底轮询补偿
        }
      })
    }
    source.onopen = () => {
      if (es !== source) return
      // 只有真正建连成功才复位；新建实例但尚未 open 时不能重置失败退避
      retryDelay = RETRY_BASE_MS
      setConnectionStatus('connected')
    }
    source.onerror = () => {
      // 票据已消费：原生重连必然 401，关闭后换新票据重建
      if (es === source) {
        teardown(false)
        if (!document.hidden && listeners.size > 0) {
          scheduleReconnect()
        }
      }
    }
    es = source
  } catch {
    // ticket 签发失败：指数退避后重试（登录过期等场景由 client 统一处理）
    if (generation === connectGeneration && !document.hidden && listeners.size > 0) {
      scheduleReconnect()
    }
  } finally {
    // 旧请求结束不能提前解除新请求的 connecting 锁
    if (generation === connectGeneration) connecting = false
  }
}

function ensureVisibilityHook() {
  if (visibilityHooked) return
  visibilityHooked = true
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      teardown()
    } else if (listeners.size > 0) {
      void connect()
    }
  })
}

// 登录态变化：登出（user→null）主动断开并停止重试；登录（null→user）自动恢复连接
useAuthStore.subscribe((state, prev) => {
  if (!state.user && prev.user) {
    teardown()
  } else if (state.user && !prev.user && listeners.size > 0 && !document.hidden) {
    void connect()
  }
})

/**
 * SSE 是否健康：连接就绪或近 30s 内收到过消息
 * （调用方据此降低兜底轮询频率：健康 15s，异常维持原高频）
 */
export function isSSEHealthy(): boolean {
  if (es && es.readyState === EventSource.OPEN) return true
  return Date.now() - lastEventAt < SSE_HEALTHY_WINDOW_MS
}

/**
 * 订阅 SSE 推送；返回取消订阅函数。
 * 首个订阅者触发连接建立，最后一个取消订阅者触发释放
 */
export function subscribeEvents(listener: SSEListener): () => void {
  listeners.add(listener)
  ensureVisibilityHook()
  void connect()
  return () => {
    listeners.delete(listener)
    if (listeners.size === 0) teardown()
  }
}
