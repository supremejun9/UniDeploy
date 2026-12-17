import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import BuildLogDrawer from './BuildLogDrawer'
import { getPipelineRunLogs, getPipelineRunStatus } from '../../api/pipelines'
import type { PipelineRun } from '../../types/pipeline'

vi.mock('../../api/pipelines', async (original) => ({
  ...(await original<typeof import('../../api/pipelines')>()),
  getPipelineRunStatus: vi.fn(),
  getPipelineRunLogs: vi.fn(),
  buildRunLogsWebSocketUrl: vi.fn(() => 'ws://localhost/run-logs'),
}))
vi.mock('../../api/pods', () => ({ fetchWsTicket: vi.fn().mockResolvedValue('t') }))
// 阶段组件依赖运行节点接口，抽屉渲染用例不关心：stub 掉保持最小
vi.mock('./PipelineStages', () => ({ default: () => <div data-testid="pipeline-stages-stub" /> }))

// WebSocket stub：捕获实例，测试中手动推送日志帧（无消息时组件挂起等待，不报错）。
// stub 放 beforeEach（而非模块顶层）——afterEach unstub 后每个用例重新注入，杜绝泄漏
const wsInstances: Array<{
  onmessage: ((e: { data: string }) => void) | null
  onclose: (() => void) | null
}> = []
class WsStub {
  onmessage: ((e: { data: string }) => void) | null = null
  onerror: (() => void) | null = null
  onclose: (() => void) | null = null
  constructor() {
    wsInstances.push(this)
  }
  close() {}
}
beforeEach(() => {
  vi.stubGlobal('WebSocket', WsStub)
})

// 防 stub 泄漏到同文件后续新增的真实 WebSocket 用例
afterEach(() => {
  vi.unstubAllGlobals()
  wsInstances.length = 0
})

function show(run: PipelineRun) {
  vi.mocked(getPipelineRunStatus).mockResolvedValue(run)
  vi.mocked(getPipelineRunLogs).mockResolvedValue({
    lines: [],
    next: 0,
    status: run.status,
    finished: run.status !== 'running' && run.status !== 'pending',
  })
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <BuildLogDrawer run={run} onClose={() => {}} onRunUpdate={() => undefined} />
    </QueryClientProvider>,
  )
}

const nativeRunning: PipelineRun = {
  id: 'run-n1',
  pipeline_id: 'pipe-1',
  jenkins_build_id: 5,
  provider: 'native',
  status: 'running',
  triggered_by: 'owner',
  parameters: {},
  started_at: null,
  finished_at: null,
  duration_seconds: null,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

describe('BuildLogDrawer 渲染', () => {
  it('native 运行中构建走 WS 实时流：标题状态与实时徽标，log 帧追加显示', async () => {
    show(nativeRunning)
    expect(await screen.findByText('构建详情 · #5')).toBeInTheDocument()
    expect(screen.getByText('构建中')).toBeInTheDocument()
    expect(screen.getByText('实时')).toBeInTheDocument()
    await waitFor(() => expect(wsInstances.length).toBeGreaterThan(0))
    act(() => {
      wsInstances[0]?.onmessage?.({ data: JSON.stringify({ type: 'log', content: 'Step 1/4: FROM jdk17' }) })
    })
    expect(await screen.findByText('Step 1/4: FROM jdk17')).toBeInTheDocument()
  })

  it('WS 意外断开时保留日志并回退轮询', async () => {
    show(nativeRunning)
    await waitFor(() => expect(wsInstances.length).toBeGreaterThan(0))
    act(() => {
      wsInstances[0]?.onmessage?.({ data: JSON.stringify({ type: 'log', content: 'partial-line' }) })
    })
    expect(await screen.findByText('partial-line')).toBeInTheDocument()
    expect(screen.getByText('实时')).toBeInTheDocument()
    act(() => wsInstances[0]?.onclose?.())
    expect(await screen.findByText('轮询中')).toBeInTheDocument()
    expect(screen.getByText('partial-line')).toBeInTheDocument()
  })

  it('失败构建展示失败诊断摘要', async () => {
    show({
      ...nativeRunning,
      id: 'run-f1',
      status: 'failed',
      jenkins_build_id: 0,
      finished_at: '',
      failure_detail: {
        stage: 'build',
        category: 'exec',
        summary: '构建脚本退出码 1',
        source: 'platform',
        occurred_at: '2026-01-01T00:00:00Z',
        evidence: 'exit code 1',
        suggestion: '检查构建日志',
      },
    })
    expect(await screen.findByText('构建详情 · 未创建构建')).toBeInTheDocument()
    expect(screen.getByText('构建脚本退出码 1')).toBeInTheDocument()
    expect(screen.getByText(/失败阶段：build/)).toBeInTheDocument()
    expect(screen.getByText('失败')).toBeInTheDocument()
    expect(screen.queryByText('实时')).not.toBeInTheDocument()
  })

  it('S6：支持从日志弹窗跳转到独立构建详情页与 DAG 画布', async () => {
    const dagRun: PipelineRun = { ...nativeRunning, id: 'run-dag-1', provider: 'dag', status: 'success' }
    vi.mocked(getPipelineRunStatus).mockResolvedValue(dagRun)
    vi.mocked(getPipelineRunLogs).mockResolvedValue({
      lines: ['done'],
      next: 4,
      status: 'success',
      finished: true,
    })
    const onOpenDetailPage = vi.fn()
    const onOpenDagRun = vi.fn()
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <BuildLogDrawer
          run={dagRun}
          onClose={() => {}}
          onRunUpdate={() => undefined}
          onOpenDetailPage={onOpenDetailPage}
          onOpenDagRun={onOpenDagRun}
        />
      </QueryClientProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: /DAG 画布/ }))
    expect(onOpenDagRun).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: /独立页打开/ }))
    expect(onOpenDetailPage).toHaveBeenCalledTimes(1)
  })
})
