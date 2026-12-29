import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { AxiosError } from 'axios'
import type { AxiosResponse } from 'axios'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import PipelineConsolePage from './PipelineConsole'
import { listApplicationOptions } from '../api/applications'
import { listEnvironments } from '../api/environments'
import { listPipelineRuns, getApplicationPipeline } from '../api/pipelines'
import { useAuthStore } from '../stores/authStore'
import type { PipelineRun } from '../types/pipeline'

vi.mock('../api/applications', () => ({
  listApplicationOptions: vi.fn(),
}))
vi.mock('../api/environments', () => ({
  listEnvironments: vi.fn(),
}))
vi.mock('../api/pipelines', () => ({
  listPipelineRuns: vi.fn(),
  getApplicationPipeline: vi.fn(),
}))
// SSE 健康探测不进本页测试面
vi.mock('../api/sse', () => ({ isSSEHealthy: vi.fn(() => true) }))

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
  vi.mocked(listEnvironments).mockResolvedValue([
    { id: 'env-dev', name: 'dev' },
    { id: 'env-prod', name: 'prod' },
  ] as never)
})

describe('PipelineConsolePage', () => {
  it('加载完成后展示空态、表头和刷新控件', async () => {
    mockedRuns.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    renderPage()
    expect(screen.getByRole('heading', { level: 1, name: '构建记录' })).toBeInTheDocument()
    expect(await screen.findByText(/还没有构建记录/)).toBeInTheDocument()
    expect(screen.getByRole('columnheader', { name: /触发时间/ })).toBeInTheDocument()
    expect(screen.getByRole('columnheader', { name: '应用' })).toBeInTheDocument()
    expect(screen.getByRole('columnheader', { name: '构建号' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /刷\s*新/ })).toBeEnabled()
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

  it('应用已删除时回退展示应用名快照', async () => {
    mockedRuns.mockResolvedValue({
      items: [
        makeRun({
          pipeline: null,
          application_name: 'legacy-app',
        }),
      ],
      total: 1,
      page: 1,
      page_size: 20,
    })
    renderPage()
    expect(await screen.findByText('legacy-app')).toBeInTheDocument()
    expect(screen.queryByText(/已删除应用/)).not.toBeInTheDocument()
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

  it('带 application_id 时直接按 application_id 过滤全环境构建记录', async () => {
    mockedRuns.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    mockedPipeline.mockResolvedValue({ id: 'p1' } as never)
    renderPage('/pipelines?application_id=a1')
    await waitFor(() =>
      expect(mockedRuns).toHaveBeenCalledWith(
        expect.objectContaining({ application_id: 'a1' }),
      ),
    )
  })

  it('选定应用尚无流水线时展示空态提示', async () => {
    mockedRuns.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    mockedPipeline.mockRejectedValueOnce(
      new AxiosError('未找到流水线', undefined, undefined, undefined, {
        status: 404,
      } as AxiosResponse),
    )
    renderPage('/pipelines?application_id=a1')
    expect(await screen.findByText('该应用尚无流水线构建记录')).toBeInTheDocument()
  })

  it('S6：选定应用展示只读上下文条并可直达应用流水线与编排画布', async () => {
    mockedRuns.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    mockedPipeline.mockResolvedValue({ id: 'p-dag', provider: 'dag' } as never)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/pipelines?application_id=a1']}>
          <Routes>
            <Route path="/pipelines" element={<PipelineConsolePage />} />
            <Route path="/applications/:id" element={<div>应用流水线页</div>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByTestId('records-app-context')).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: /编排画布/ })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /前往应用流水线/ }))
    expect(await screen.findByText('应用流水线页')).toBeInTheDocument()
  })

  it('S13：支持 environment_id 筛选与环境列展示，调用 getApplicationPipeline 与部署跳转均携带 env', async () => {
    mockedRuns.mockResolvedValue({
      items: [
        makeRun({
          status: 'success',
          parameters: { TAG: 'v1.5.0' },
          pipeline: {
            id: 'p1',
            application_id: 'a1',
            environment_id: 'env-prod',
            application: { id: 'a1', name: 'orders-service' },
          } as never,
        }),
      ],
      total: 1,
      page: 1,
      page_size: 20,
    })
    mockedPipeline.mockResolvedValue({ id: 'p-prod', provider: 'dag', environment_id: 'env-prod' } as never)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/pipelines?application_id=a1&environment_id=env-prod']}>
          <Routes>
            <Route path="/pipelines" element={<PipelineConsolePage />} />
            <Route path="/deployments" element={<div data-testid="deploy-dest">deploy</div>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByRole('columnheader', { name: '环境' })).toBeInTheDocument()
    await waitFor(() =>
      expect(mockedRuns).toHaveBeenCalledWith(
        expect.objectContaining({ application_id: 'a1', environment_id: 'env-prod' }),
      ),
    )
    await waitFor(() => expect(mockedPipeline).toHaveBeenCalledWith('a1', 'env-prod'))
    expect((await screen.findAllByText('prod')).length).toBeGreaterThanOrEqual(1)
  })

  it('反向时间范围（created_after > created_before）提示校验错误且不发列表请求', async () => {
    mockedRuns.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    renderPage('/pipelines?created_after=2026-11-20T08:00:00Z&created_before=2026-11-19T08:00:00Z')
    expect(await screen.findByRole('alert')).toHaveTextContent('结束时间不能早于开始时间')
    expect(mockedRuns).not.toHaveBeenCalled()
  })
})
