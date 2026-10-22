import { apiBaseUrl, client } from './client'
import type { ApiEnvelope } from '../types/api'

/** SSE 推送体（与后端 handler/sse_handler.go sseEventData 对齐） */
export interface SSEEvent {
  id: string
  status?: string
  topic: string
  application_id?: string
  /** 流水线事件携带：run_id 定位运行，node_run_id 定位 DAG 节点 */
  run_id?: string
  node_run_id?: string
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
 *   关闭连接并延迟 3s 换新票据重建
 * - 页面隐藏时主动断开（后台标签页不重连），回到前台立即重建
 * - 引用计数：无订阅者时释放连接
 */

let es: EventSource | null = null
let connecting = false
let reconnectTimer: ReturnType<typeof setTimeout> | null = null
let visibilityHooked = false
const listeners = new Set<SSEListener>()

async function fetchTicket(): Promise<string> {
  const res = await client.get<ApiEnvelope<{ ticket: string }>, ApiEnvelope<{ ticket: string }>>(
    '/v1/ws-ticket',
  )
  return res.data.ticket
}

function streamUrl(ticket: string): string {
  return `${apiBaseUrl}/v1/events/stream?ticket=${encodeURIComponent(ticket)}`
}

function teardown() {
  if (reconnectTimer) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
  if (es) {
    es.close()
    es = null
  }
  connecting = false
}

async function connect() {
  if (es || connecting || listeners.size === 0 || document.hidden) return
  connecting = true
  try {
    const ticket = await fetchTicket()
    const source = new EventSource(streamUrl(ticket))
    for (const name of ['deployment.updated', 'pipeline.updated']) {
      source.addEventListener(name, (e) => {
        try {
          const evt = JSON.parse((e as MessageEvent).data) as SSEEvent
          listeners.forEach((fn) => fn(evt))
        } catch {
          // 单条 data 解析失败忽略：流仍在，由兜底轮询补偿
        }
      })
    }
    source.onerror = () => {
      // 票据已消费：原生重连必然 401，关闭后换新票据重建
      if (es === source) {
        teardown()
        if (!document.hidden && listeners.size > 0) {
          reconnectTimer = setTimeout(() => {
            void connect()
          }, 3000)
        }
      }
    }
    es = source
  } catch {
    // ticket 签发失败：3s 后重试（登录过期等场景由 client 统一处理）
    if (!document.hidden && listeners.size > 0) {
      reconnectTimer = setTimeout(() => {
        void connect()
      }, 3000)
    }
  } finally {
    connecting = false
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
