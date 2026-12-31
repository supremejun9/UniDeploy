import { act, renderHook } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest'
import { useSSEInvalidation } from './useSSEInvalidation'
import type { Paged } from '../types/api'
import type { DeploymentRecord, DeploymentStatusResult } from '../types/deployment'

// 假订阅器：绕开 EventSource，测试里直接向回调投递事件
const sseHandlers = vi.hoisted(() => new Set<(evt: Record<string, unknown>) => void>())
vi.mock('./sse', () => ({
  subscribeEvents: (fn: (evt: Record<string, unknown>) => void) => {
    sseHandlers.add(fn)
    return () => {
      sseHandlers.delete(fn)
    }
  },
}))

function emit(topic: string, id = 'dep-1', runId?: string, fields: Record<string, unknown> = {}): void {
  sseHandlers.forEach((fn) => fn({ topic, id, run_id: runId, ...fields }))
}

function setup() {
  const queryClient = new QueryClient()
  const spy = vi.spyOn(queryClient, 'invalidateQueries')
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  )
  const { unmount } = renderHook(() => useSSEInvalidation(), { wrapper })
  return { spy, queryClient, unmount }
}

function countCalls(
  spy: MockInstance<QueryClient['invalidateQueries']>,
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

  it('事件携带 run_id 时 DAG 节点列表查询同步即时失效（画布不靠 10s 轮询兜底）', () => {
    const { spy, unmount } = setup()
    emit('pipeline.node_status', 'dep-1', 'run-9')
    expect(countCalls(spy, 'pipeline-run-nodes')).toBe(1)
    const filters = spy.mock.calls.find((args) => {
      const f = args[0] as { queryKey?: unknown[] } | undefined
      return f?.queryKey?.[0] === 'pipeline-run-nodes'
    })
    const key = (filters?.[0] as { queryKey?: unknown[] }).queryKey
    expect(key).toEqual(['pipeline-run-nodes', 'run-9'])
    unmount()
  })

  it('S4: pipeline 事件同步即时失效 pipeline-approvals 与侧栏 pending-approvals-count', () => {
    const { spy, unmount } = setup()
    emit('pipeline.node_status', 'dep-1', 'run-9')
    expect(countCalls(spy, 'pipeline-approvals')).toBe(1)
    expect(countCalls(spy, 'pending-approvals-count')).toBe(1)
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

describe('useSSEInvalidation deployment 行内 patch（批次 4.14）', () => {
  beforeEach(() => {
    sseHandlers.clear()
    vi.useFakeTimers()
  })
  afterEach(() => {
    // 冲掉 deployment 分支启动的模块级 debounce timer，避免污染后续用例
    act(() => {
      vi.advanceTimersByTime(10_000)
    })
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('deployment 事件 payload patch 列表匹配行与详情 record，不匹配行保持原引用', () => {
    const queryClient = new QueryClient()
    const listKey = ['deployments', { applicationId: 'app-1', page: 1 }]
    const matchRow: DeploymentRecord = {
      id: 'dep-1',
      application_id: 'app-1',
      environment_id: 'env-1',
      image_tag: 'registry.local/demo:v1',
      status: 'running',
      description: '',
      operator: 'alice',
      started_at: null,
      finished_at: null,
      duration_seconds: null,
      argocd_application_name: 'demo',
      namespace: 'ns-old',
      rollback_from: null,
      created_at: '2026-11-04T00:00:00Z',
      updated_at: '2026-11-04T00:00:00Z',
    }
    const untouchedRow = { ...matchRow, id: 'dep-2', operator: 'bob' }
    queryClient.setQueryData<Paged<DeploymentRecord>>(listKey, {
      items: [matchRow, untouchedRow],
      total: 2,
      page: 1,
      page_size: 20,
    })
    const detail: DeploymentStatusResult = {
      record: { ...matchRow },
      argocd: { health: 'Progressing', sync: 'Syncing' },
    }
    queryClient.setQueryData<DeploymentStatusResult>(['deployment-status', 'dep-1'], detail)
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    )
    const { unmount } = renderHook(() => useSSEInvalidation(), { wrapper })

    act(() => {
      emit('deployment.succeeded', 'dep-1', undefined, {
        deployment_id: 'dep-1',
        status: 'success',
        image_tag: 'registry.local/demo:v2',
        operator: 'carol',
        namespace: 'ns-new',
      })
    })

    const list = queryClient.getQueryData<Paged<DeploymentRecord>>(listKey)
    // 匹配行被 merge：payload 四字段全部更新
    expect(list?.items[0]).toMatchObject({
      id: 'dep-1',
      status: 'success',
      image_tag: 'registry.local/demo:v2',
      operator: 'carol',
      namespace: 'ns-new',
    })
    // 不匹配行不动：值与对象引用均保持（不触发额外重渲染）
    expect(list?.items[1]).toBe(untouchedRow)
    // 单条详情 record 同步，其余字段（argocd 等）保留
    const patchedDetail = queryClient.getQueryData<DeploymentStatusResult>(['deployment-status', 'dep-1'])
    expect(patchedDetail?.record).toMatchObject({
      id: 'dep-1',
      status: 'success',
      image_tag: 'registry.local/demo:v2',
      operator: 'carol',
      namespace: 'ns-new',
    })
    expect(patchedDetail?.argocd).toEqual({ health: 'Progressing', sync: 'Syncing' })
    unmount()
  })

  it('payload 无可 patch 字段时不写任何缓存', () => {
    const queryClient = new QueryClient()
    const listKey = ['deployments', { page: 1 }]
    const listData: Paged<DeploymentRecord> = {
      items: [{ ...baseRow(), id: 'dep-1' }],
      total: 1,
      page: 1,
      page_size: 20,
    }
    queryClient.setQueryData(listKey, listData)
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    )
    const { unmount } = renderHook(() => useSSEInvalidation(), { wrapper })

    act(() => {
      // 仅 topic/id（服务端 payload 缺业务字段的防御路径）
      emit('deployment.updated', 'dep-1')
    })

    expect(queryClient.getQueryData(listKey)).toBe(listData)
    unmount()
  })

  it('列表与详情均无匹配行时缓存不变', () => {
    const queryClient = new QueryClient()
    const listKey = ['deployments', { page: 1 }]
    const listData: Paged<DeploymentRecord> = {
      items: [{ ...baseRow(), id: 'dep-other' }],
      total: 1,
      page: 1,
      page_size: 20,
    }
    queryClient.setQueryData(listKey, listData)
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    )
    const { unmount } = renderHook(() => useSSEInvalidation(), { wrapper })

    act(() => {
      emit('deployment.failed', 'dep-1', undefined, {
        deployment_id: 'dep-1',
        status: 'failed',
        image_tag: 'registry.local/demo:v3',
        operator: 'carol',
        namespace: 'ns-new',
      })
    })

    expect(queryClient.getQueryData(listKey)).toBe(listData)
    expect(queryClient.getQueryData(['deployment-status', 'dep-1'])).toBeUndefined()
    unmount()
  })

  it('release_train.updated 事件同时失效发版单详情与列表缓存', () => {
    const { spy, unmount } = setup()
    act(() => {
      emit('release_train.updated', 'train-42', undefined, { train_id: 'train-42', status: 'running' })
    })
    const keys = spy.mock.calls.map((args) => (args[0] as { queryKey?: unknown[] })?.queryKey)
    expect(keys).toContainEqual(['release-trains', 'detail', 'train-42'])
    expect(keys).toContainEqual(['release-trains'])
    unmount()
  })
})

/** 最小 DeploymentRecord 造数基线（patch 用例复用） */
function baseRow(): DeploymentRecord {
  return {
    id: 'dep-x',
    application_id: 'app-1',
    environment_id: 'env-1',
    image_tag: 'registry.local/demo:v1',
    status: 'running',
    description: '',
    operator: 'alice',
    started_at: null,
    finished_at: null,
    duration_seconds: null,
    argocd_application_name: 'demo',
    namespace: 'ns-old',
    rollback_from: null,
    created_at: '2026-11-04T00:00:00Z',
    updated_at: '2026-11-04T00:00:00Z',
  }
}
