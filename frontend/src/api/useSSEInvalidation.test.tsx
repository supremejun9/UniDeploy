import { act, renderHook } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useSSEInvalidation } from './useSSEInvalidation'

// 假订阅器：绕开 EventSource，测试里直接向回调投递事件
const sseHandlers = vi.hoisted(() => new Set<(evt: { topic: string; id?: string }) => void>())
vi.mock('./sse', () => ({
  subscribeEvents: (fn: (evt: { topic: string; id?: string }) => void) => {
    sseHandlers.add(fn)
    return () => {
      sseHandlers.delete(fn)
    }
  },
}))

function emit(topic: string, id = 'dep-1'): void {
  sseHandlers.forEach((fn) => fn({ topic, id }))
}

function setup() {
  const queryClient = new QueryClient()
  const spy = vi.spyOn(queryClient, 'invalidateQueries')
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  )
  const { unmount } = renderHook(() => useSSEInvalidation(), { wrapper })
  return { spy, unmount }
}

function countCalls(
  spy: ReturnType<typeof vi.spyOn>,
  key: string,
): number {
  return spy.mock.calls.filter((args) => {
    const filters = args[0] as { queryKey?: unknown[] } | undefined
    return filters?.queryKey?.[0] === key
  }).length
}

describe('useSSEInvalidation dashboard 去抖', () => {
  beforeEach(() => {
    sseHandlers.clear()
    vi.useFakeTimers()
  })
  afterEach(() => {
    // 冲掉可能残留的模块级 pending timer，避免窗口状态污染下一个用例
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('连发 3 条 deployment.updated 合并为一次 dashboard 失效，其余 key 即时失效', () => {
    const { spy, unmount } = setup()
    emit('deployment.updated')
    emit('deployment.updated')
    emit('deployment.updated')
    expect(countCalls(spy, 'deployments')).toBe(3)
    expect(countCalls(spy, 'dashboard-overview')).toBe(0)
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    expect(countCalls(spy, 'dashboard-overview')).toBe(1)
    unmount()
  })

  it('窗口结算后新事件重启新窗口', () => {
    const { spy, unmount } = setup()
    emit('deployment.created')
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    expect(countCalls(spy, 'dashboard-overview')).toBe(1)
    emit('deployment.updated')
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    expect(countCalls(spy, 'dashboard-overview')).toBe(2)
    unmount()
  })

  it('pipeline 事件不触发 dashboard 失效', () => {
    const { spy, unmount } = setup()
    emit('pipeline.updated')
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    expect(countCalls(spy, 'dashboard-overview')).toBe(0)
    expect(countCalls(spy, 'pipeline-runs')).toBe(1)
    unmount()
  })

  it('unmount 后去抖窗口照常结算：queryClient 是全局单例，invalidate 只标记 stale，无挂载 observer 时不产生重拉', () => {
    const { spy, unmount } = setup()
    emit('deployment.updated')
    unmount()
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    expect(countCalls(spy, 'dashboard-overview')).toBe(1)
  })
})
