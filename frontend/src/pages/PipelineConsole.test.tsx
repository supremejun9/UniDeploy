import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { render, screen, waitFor } from '@testing-library/react'
import PipelineConsolePage from './PipelineConsole'
import { listApplicationOptions } from '../api/applications'
import { listPipelineRuns, getApplicationPipeline } from '../api/pipelines'
import { useAuthStore } from '../stores/authStore'
import type { PipelineRun } from '../types/pipeline'

vi.mock('../api/applications', () => ({
  listApplicationOptions: vi.fn(),
}))
vi.mock('../api/pipelines', () => ({
  listPipelineRuns: vi.fn(),
  getApplicationPipeline: vi.fn(),
}))
// SSE 健康探测与重型面板子组件不进本页测试面
vi.mock('../api/sse', () => ({ isSSEHealthy: vi.fn(() => true) }))
vi.mock('../components/pipeline/PipelinePanel', () => ({
  default: () => <div data-testid="pipeline-panel" />,
  BuildLogDrawer: () => null,
}))

const mockedApps = vi.mocked(listApplicationOptions)
const mockedRuns = vi.mocked(listPipelineRuns)
const mockedPipeline = vi.mocked(getApplicationPipeline)

function makeRun(overrides: Partial<PipelineRun> = {}): PipelineRun {
  return {
    id: 'run-1',
    status: 'success',
    jenkins_build_id: 12,
    triggered_by: 'admin',
    parameters: {},
    started_at: '2026-11-01T00:00:00Z',
    finished_at: '2026-11-01T00:01:00Z',
    duration_seconds: 60,
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-01T00:01:00Z',
    pipeline: {
      id: 'p1',
      application_id: 'a1',
      application: { id: 'a1', name: 'orders-service' },
    },
    ...overrides,
  } as unknown as PipelineRun
}

function renderPage(initial = '/pipelines') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initial]}>
        <Routes>
          <Route path="/pipelines" element={<PipelineConsolePage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'root', email: 'r@a.b', role: 'admin' })
  mockedApps.mockResolvedValue([{ id: 'a1', name: 'orders-service' }])
})

describe('PipelineConsolePage', () => {
  it('无数据时渲染表头与刷新控件不崩溃', async () => {
    mockedRuns.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    renderPage()
    expect(screen.getByText('构建记录')).toBeInTheDocument()
    await waitFor(() => expect(mockedRuns).toHaveBeenCalled())
    // 空数据不崩溃：表格列头完整渲染（列设置等处可能重复出现，用多元素匹配）
    expect(screen.getAllByText('触发时间').length).toBeGreaterThanOrEqual(1)
    expect(screen.getAllByText('应用').length).toBeGreaterThanOrEqual(1)
    expect(screen.getAllByText('构建号').length).toBeGreaterThanOrEqual(1)
  })

  it('渲染运行列表并展示应用名与状态', async () => {
    mockedRuns.mockResolvedValue({
      items: [makeRun({ status: 'running' }), makeRun({ id: 'run-2', status: 'failed' })],
      total: 2,
      page: 1,
      page_size: 20,
    })
    renderPage()
    // 应用名同时出现在下拉与两行记录中，取多元素匹配
    const cells = await screen.findAllByText('orders-service')
    expect(cells.length).toBeGreaterThanOrEqual(2)
    // 触发人与构建号按行渲染
    expect(screen.getAllByText('admin').length).toBeGreaterThanOrEqual(2)
    expect(screen.getAllByText('#12').length).toBeGreaterThanOrEqual(2)
  })

  it('URL status 参数透传给列表接口', async () => {
    mockedRuns.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    renderPage('/pipelines?status=running')
    await waitFor(() =>
      expect(mockedRuns).toHaveBeenCalledWith(
        expect.objectContaining({ status: 'running', page: 1, page_size: 20 }),
      ),
    )
  })

  it('带 application_id 时解析流水线用于过滤', async () => {
    mockedRuns.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    mockedPipeline.mockResolvedValue({ id: 'p1' } as never)
    renderPage('/pipelines?application_id=a1')
    await waitFor(() => expect(mockedPipeline).toHaveBeenCalledWith('a1'))
    await waitFor(() =>
      expect(mockedRuns).toHaveBeenCalledWith(expect.objectContaining({ pipeline_id: 'p1' })),
    )
  })
})
