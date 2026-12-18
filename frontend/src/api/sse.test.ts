import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// fetchTicket 走 client 封装 apiGet → mock apiGet 层
vi.mock('./client', () => ({
  apiBaseUrl: '/api',
  apiGet: vi.fn(async () => ({ data: { ticket: 'ticket-1' } })),
  client: {
    get: vi.fn(async () => ({ data: { ticket: 'ticket-1' } })),
  },
}))

// 登录态可控的 authStore mock：user 可置空/赋值，subscribe 收集回调供测试触发
type MockAuthState = { user: { id: string } | null }
let authUser: { id: string } | null = null
const authSubscribers = new Set<(state: MockAuthState, prev: MockAuthState) => void>()
vi.mock('../stores/authStore', () => ({
  useAuthStore: {
    getState: () => ({ user: authUser }),
    subscribe: (fn: (state: MockAuthState, prev: MockAuthState) => void) => {
      authSubscribers.add(fn)
      return () => authSubscribers.delete(fn)
    },
  },
}))

function notifyAuthChange(next: { id: string } | null) {
  const prev = authUser
  authUser = next
  authSubscribers.forEach((fn) => fn({ user: next }, { user: prev }))
}

class MockEventSource {
  static OPEN = 1
  static instances: MockEventSource[] = []
  url: string
  closed = false
  readyState = 0
  handlers = new Map<string, (e: unknown) => void>()
  onerror: (() => void) | null = null
  onopen: (() => void) | null = null
  constructor(url: string) {
    this.url = url
    MockEventSource.instances.push(this)
  }
  addEventListener(name: string, handler: (e: unknown) => void) {
    this.handlers.set(name, handler)
  }
  close() {
    this.closed = true
  }
  emit(name: string, data: unknown, lastEventId?: string) {
    this.handlers.get(name)?.({ data: JSON.stringify(data), lastEventId })
  }
}

describe('sse', () => {
  let originalES: typeof EventSource | undefined
  beforeEach(() => {
    vi.resetModules()
    MockEventSource.instances = []
    authUser = { id: 'u1' }
    authSubscribers.clear()
    originalES = globalThis.EventSource
    globalThis.EventSource = MockEventSource as unknown as typeof EventSource
  })
  afterEach(() => {
    globalThis.EventSource = originalES as unknown as typeof EventSource
    vi.restoreAllMocks()
  })

  it('首个订阅者建立连接，最后一个退订释放', async () => {
    const { subscribeEvents: sub } = await import('./sse')
    const off1 = sub(() => {})
    await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
    const off2 = sub(() => {})
    // 第二个订阅者复用同一连接
    await new Promise((r) => setTimeout(r, 10))
    expect(MockEventSource.instances).toHaveLength(1)
    off1()
    off2()
    expect(MockEventSource.instances[0].closed).toBe(true)
  })

  it('事件分发给全部订阅者', async () => {
    const { subscribeEvents: sub } = await import('./sse')
    const got: unknown[] = []
    sub((e) => got.push(e))
    await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
    MockEventSource.instances[0].emit('deployment.updated', {
      id: 'dep-1',
      status: 'success',
      topic: 'deployment.succeeded',
    })
    expect(got).toEqual([
      { id: 'dep-1', status: 'success', topic: 'deployment.succeeded' },
    ])
  })

  it('连接地址携带一次性 ticket', async () => {
    const { subscribeEvents: sub } = await import('./sse')
    sub(() => {})
    await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
    expect(MockEventSource.instances[0].url).toBe(
      '/api/v1/events/stream?ticket=ticket-1',
    )
  })

  it('收到事件后重建连接携带 last_event_id 触发服务端重放', async () => {
    vi.useFakeTimers()
    try {
      const { subscribeEvents: sub } = await import('./sse')
      const off = sub(() => {})
      await vi.advanceTimersByTimeAsync(0)
      const first = MockEventSource.instances[0]
      // 收到携带 id: 行的事件（MessageEvent.lastEventId），客户端记录重放锚点
      first.emit('deployment.updated', { id: 'dep-1', topic: 'deployment.succeeded' }, 'evt-42')
      first.onerror?.()
      await vi.advanceTimersByTimeAsync(3000) // 退避 3s 后换票据重建
      expect(MockEventSource.instances).toHaveLength(2)
      expect(MockEventSource.instances[1].url).toBe(
        '/api/v1/events/stream?ticket=ticket-1&last_event_id=evt-42',
      )
      off()
    } finally {
      vi.useRealTimers()
    }
  })

  it('未收到任何事件时重建连接不携带 last_event_id', async () => {
    vi.useFakeTimers()
    try {
      const { subscribeEvents: sub } = await import('./sse')
      const off = sub(() => {})
      await vi.advanceTimersByTimeAsync(0)
      MockEventSource.instances[0].onerror?.()
      await vi.advanceTimersByTimeAsync(3000)
      expect(MockEventSource.instances).toHaveLength(2)
      expect(MockEventSource.instances[1].url).toBe('/api/v1/events/stream?ticket=ticket-1')
      off()
    } finally {
      vi.useRealTimers()
    }
  })

  it('未登录时不发起 ticket 请求也不创建连接', async () => {
    authUser = null
    const { subscribeEvents: sub } = await import('./sse')
    const clientMod = await import('./client')
    const off = sub(() => {})
    await new Promise((r) => setTimeout(r, 10))
    expect(clientMod.apiGet).not.toHaveBeenCalled()
    expect(MockEventSource.instances).toHaveLength(0)
    off()
  })

  it('登录后自动建立连接', async () => {
    authUser = null
    const { subscribeEvents: sub } = await import('./sse')
    const off = sub(() => {})
    await new Promise((r) => setTimeout(r, 10))
    expect(MockEventSource.instances).toHaveLength(0)
    notifyAuthChange({ id: 'u1' })
    await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
    off()
  })

  it('ticket 连续失败时重试间隔指数退避 3s→6s→12s', async () => {
    vi.useFakeTimers()
    try {
      const clientMod = await import('./client')
      vi.mocked(clientMod.apiGet).mockRejectedValue(new Error('boom'))
      const { subscribeEvents: sub } = await import('./sse')
      const off = sub(() => {})
      await vi.advanceTimersByTimeAsync(0)
      expect(clientMod.apiGet).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(2999)
      expect(clientMod.apiGet).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(1)
      expect(clientMod.apiGet).toHaveBeenCalledTimes(2)
      await vi.advanceTimersByTimeAsync(6000)
      expect(clientMod.apiGet).toHaveBeenCalledTimes(3)
      await vi.advanceTimersByTimeAsync(12000)
      expect(clientMod.apiGet).toHaveBeenCalledTimes(4)
      off()
    } finally {
      vi.useRealTimers()
    }
  })

  it('事件流连续失败时重试间隔指数退避 3s→6s→12s', async () => {
    vi.useFakeTimers()
    try {
      const { subscribeEvents: sub } = await import('./sse')
      const off = sub(() => {})
      await vi.advanceTimersByTimeAsync(0)
      const first = MockEventSource.instances[0]
      first.onopen?.()
      first.onerror?.()
      await vi.advanceTimersByTimeAsync(3000)
      expect(MockEventSource.instances).toHaveLength(2)

      // 第二次建连尚未 open 就失败：不能重置为 3s，应继续退避到 6s
      MockEventSource.instances[1].onerror?.()
      await vi.advanceTimersByTimeAsync(3000)
      expect(MockEventSource.instances).toHaveLength(2)
      await vi.advanceTimersByTimeAsync(3000)
      expect(MockEventSource.instances).toHaveLength(3)

      MockEventSource.instances[2].onerror?.()
      await vi.advanceTimersByTimeAsync(12000)
      expect(MockEventSource.instances).toHaveLength(4)
      off()
    } finally {
      vi.useRealTimers()
    }
  })

  it('取票期间快速隐藏再恢复时，旧请求不会创建或覆盖连接', async () => {
    const clientMod = await import('./client')
    let resolveOld!: (value: never) => void
    let resolveCurrent!: (value: never) => void
    const oldTicket = new Promise<never>((resolve) => { resolveOld = resolve })
    const currentTicket = new Promise<never>((resolve) => { resolveCurrent = resolve })
    vi.mocked(clientMod.apiGet)
      .mockImplementationOnce(() => oldTicket)
      .mockImplementationOnce(() => currentTicket)
    let hidden = false
    vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden)

    const { subscribeEvents: sub } = await import('./sse')
    const off = sub(() => {})
    await vi.waitFor(() => expect(clientMod.apiGet).toHaveBeenCalledTimes(1))

    hidden = true
    document.dispatchEvent(new Event('visibilitychange'))
    // 前序用例可能残留 document visibility 监听；恢复可见时先保持登出，
    // 再仅通过当前模块的 auth 订阅触发重连，避免旧模块共享 client mock 造成额外请求
    authUser = null
    hidden = false
    document.dispatchEvent(new Event('visibilitychange'))
    notifyAuthChange({ id: 'u1' })
    await vi.waitFor(() => expect(clientMod.apiGet).toHaveBeenCalledTimes(2))

    // 新请求先完成，建立唯一受控连接
    resolveCurrent({ data: { ticket: 'current' } } as never)
    await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
    expect(MockEventSource.instances[0].url).toContain('ticket=current')

    // 旧请求后完成：不得再创建第二条流，也不得覆盖 current
    resolveOld({ data: { ticket: 'stale' } } as never)
    await new Promise((resolve) => setTimeout(resolve, 10))
    expect(MockEventSource.instances).toHaveLength(1)
    expect(MockEventSource.instances[0].url).toContain('ticket=current')
    off()
  })

  it('登出后关闭连接且不再重试', async () => {
    vi.useFakeTimers()
    try {
      const clientMod = await import('./client')
      const { subscribeEvents: sub } = await import('./sse')
      const off = sub(() => {})
      await vi.advanceTimersByTimeAsync(0)
      expect(MockEventSource.instances).toHaveLength(1)
      // 登出（401 拦截器触发）→ 主动断开
      notifyAuthChange(null)
      expect(MockEventSource.instances[0].closed).toBe(true)
      // 即使此后连接报错也不应再换票据重连
      MockEventSource.instances[0].onerror?.()
      await vi.advanceTimersByTimeAsync(120000)
      expect(clientMod.apiGet).toHaveBeenCalledTimes(1)
      off()
    } finally {
      vi.useRealTimers()
    }
  })

  describe('isSSEHealthy', () => {
    it('连接就绪态 → true', async () => {
      const { subscribeEvents: sub, isSSEHealthy } = await import('./sse')
      const off = sub(() => {})
      await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
      expect(isSSEHealthy()).toBe(false) // readyState=CONNECTING 且无消息记录
      MockEventSource.instances[0].readyState = MockEventSource.OPEN
      expect(isSSEHealthy()).toBe(true)
      off()
    })

    it('断开且 30s 内收到过消息 → true', async () => {
      const { subscribeEvents: sub, isSSEHealthy } = await import('./sse')
      const off = sub(() => {})
      await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
      const es = MockEventSource.instances[0]
      es.readyState = 2 // CLOSED
      expect(isSSEHealthy()).toBe(false)
      es.emit('deployment.updated', { id: 'dep-1', topic: 'deployment.succeeded' })
      expect(isSSEHealthy()).toBe(true)
      off()
    })

    it('断开且超 30s 无消息 → false', async () => {
      vi.useFakeTimers()
      try {
        const { subscribeEvents: sub, isSSEHealthy } = await import('./sse')
        const off = sub(() => {})
        await vi.advanceTimersByTimeAsync(0)
        const es = MockEventSource.instances[0]
        es.readyState = 2 // CLOSED
        es.emit('pipeline.updated', { id: 'r1', topic: 'pipeline.updated' })
        vi.advanceTimersByTime(30_001)
        expect(isSSEHealthy()).toBe(false)
        off()
      } finally {
        vi.useRealTimers()
      }
    })
  })

  describe('连接状态外露（断线重连 UI 数据源）', () => {
    it('初始 disconnected，连接打开 → connected，断线重连 → reconnecting，退订 → disconnected', async () => {
      const { subscribeEvents: sub, getSSEConnectionStatus, subscribeSSEStatus } = await import('./sse')
      expect(getSSEConnectionStatus()).toBe('disconnected')
      const seen: string[] = []
      const offStatus = subscribeSSEStatus((s) => seen.push(s))
      const off = sub(() => {})
      await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
      MockEventSource.instances[0].onopen?.()
      expect(getSSEConnectionStatus()).toBe('connected')
      // 断线：关闭旧连接并安排重连 → reconnecting
      MockEventSource.instances[0].onerror?.()
      expect(getSSEConnectionStatus()).toBe('reconnecting')
      // 退订释放连接 → disconnected
      off()
      expect(getSSEConnectionStatus()).toBe('disconnected')
      // onerror 先 teardown（瞬态 disconnected）再排程重连；横幅只消费 reconnecting，瞬态无影响
      expect(seen).toEqual(['connected', 'disconnected', 'reconnecting', 'disconnected'])
      offStatus()
    })

    it('状态无变化时不重复通知订阅者', async () => {
      const { subscribeEvents: sub, subscribeSSEStatus } = await import('./sse')
      const off = sub(() => {})
      await vi.waitFor(() => expect(MockEventSource.instances).toHaveLength(1))
      const es = MockEventSource.instances[0]
      es.onopen?.()
      const seen: string[] = []
      const offStatus = subscribeSSEStatus((s) => seen.push(s))
      // 重复置 connected（无变化）不通知
      es.onopen?.()
      expect(seen).toEqual([])
      offStatus()
      off()
    })

    it('ticket 失败进入退避 → reconnecting', async () => {
      const clientMod = await import('./client')
      vi.mocked(clientMod.apiGet).mockRejectedValue(new Error('boom'))
      const { subscribeEvents: sub, getSSEConnectionStatus } = await import('./sse')
      const off = sub(() => {})
      await new Promise((r) => setTimeout(r, 10))
      expect(getSSEConnectionStatus()).toBe('reconnecting')
      off()
    })
  })
})
