import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// fetchTicket 走 client（axios）→ mock axios 层
vi.mock('./client', () => ({
  apiBaseUrl: '/api',
  client: {
    get: vi.fn(async () => ({ data: { ticket: 'ticket-1' } })),
  },
}))

class MockEventSource {
  static instances: MockEventSource[] = []
  url: string
  closed = false
  handlers = new Map<string, (e: unknown) => void>()
  onerror: (() => void) | null = null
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
  emit(name: string, data: unknown) {
    this.handlers.get(name)?.({ data: JSON.stringify(data) })
  }
}

describe('sse', () => {
  let originalES: typeof EventSource | undefined
  beforeEach(() => {
    vi.resetModules()
    MockEventSource.instances = []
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
})
