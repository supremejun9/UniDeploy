import { act, renderHook } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useSSEInvalidation } from './useSSEInvalidation'

// 假订阅器：绕开 EventSource，测试里直接向回调投递事件
const sseHandlers = vi.hoisted(() => new Set<(evt: { topic: string; id?: string; run_id?: string }) => void>())
vi.mock('./sse', () => ({
  subscribeEvents: (fn: (evt: { topic: string; id?: string; run_id?: string }) => void) => {
    sseHandlers.add(fn)
    return () => {
      sseHandlers.delete(fn)
    }
  },
}))

function emit(topic: string, id = 'dep-1', runId?: string): void {
  sseHandlers.forEach((fn) => fn({ topic, id, run_id: runId }))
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

  it('pipeline.node_log 被跳过：不触发任何失效（日志流走 WS，SSE 失效纯属开销）', () => {
    const { spy, unmount } = setup()
    emit('pipeline.node_log', 'dep-1', 'run-1')
    expect(spy).not.toHaveBeenCalled()
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    expect(spy).not.toHaveBeenCalled()
    unmount()
  })

  it('pipeline 粗 key 走 10s 去抖：连发节点状态事件合并为一次失效', () => {
    const { spy, unmount } = setup()
    emit('pipeline.node_status', 'dep-1', 'run-1')
    emit('pipeline.node_status', 'dep-1', 'run-2')
    emit('pipeline.node_status', 'dep-1', 'run-3')
    expect(countCalls(spy, 'pipeline-runs')).toBe(0)
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    expect(countCalls(spy, 'pipeline-runs')).toBe(1)
    expect(countCalls(spy, 'pipeline')).toBe(1)
    unmount()
  })

  it('事件携带 run_id 时 run 级查询即时失效，不等待去抖窗口', () => {
    const { spy, unmount } = setup()
    emit('pipeline.node_status', 'dep-1', 'run-9')
    expect(countCalls(spy, 'pipeline-run')).toBe(1)
    const filters = spy.mock.calls.find((args) => {
      const f = args[0] as { queryKey?: unknown[] } | undefined
      return f?.queryKey?.[0] === 'pipeline-run'
    })
    const key = (filters?.[0] as { queryKey?: unknown[] }).queryKey
    expect(key).toEqual(['pipeline-run', 'run-9'])
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    expect(countCalls(spy, 'pipeline-run')).toBe(1)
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
