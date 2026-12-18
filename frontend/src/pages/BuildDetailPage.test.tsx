import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { fireEvent, render, screen } from '@testing-library/react'
import BuildDetailPage from './BuildDetailPage'
import { getPipelineRunLogs, getPipelineRunStatus } from '../api/pipelines'
import { useAuthStore } from '../stores/authStore'
import type { PipelineRun } from '../types/pipeline'

vi.mock('../api/pipelines', async (original) => ({
  ...(await original<typeof import('../api/pipelines')>()),
  getPipelineRunStatus: vi.fn(),
  getPipelineRunLogs: vi.fn(),
  retryPipelineRun: vi.fn(),
}))
vi.mock('../components/pipeline/PipelineStages', () => ({
  default: () => <div data-testid="pipeline-stages-stub" />,
}))

function LocationProbe() {
  const loc = useLocation()
  return <div data-testid="location-probe">{loc.pathname + loc.search}</div>
}

function renderDetail(run: PipelineRun) {
  vi.mocked(getPipelineRunStatus).mockResolvedValue(run)
  vi.mocked(getPipelineRunLogs).mockResolvedValue({
    lines: ['build ok'],
    next: 8,
    status: run.status,
    finished: true,
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[`/builds/${run.id}`]}>
        <Routes>
          <Route path="/builds/:id" element={<BuildDetailPage />} />
          <Route path="/pipelines/dag-runs/:runId" element={<LocationProbe />} />
          <Route path="/deployments" element={<LocationProbe />} />
          <Route path="/applications/:id" element={<LocationProbe />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
})

const dagSuccessRun: PipelineRun = {
  id: 'run-dag-99',
  pipeline_id: 'pipe-1',
  jenkins_build_id: 0,
  provider: 'dag',
  status: 'success',
  triggered_by: 'alice',
  parameters: { TAG: 'v2.4.0' },
  started_at: '2026-12-17T01:00:00Z',
  finished_at: '2026-12-17T01:02:00Z',
  duration_seconds: 120,
  created_at: '2026-12-17T01:00:00Z',
  updated_at: '2026-12-17T01:02:00Z',
  pipeline: {
    id: 'pipe-1',
    application_id: 'app-42',
    application: { id: 'app-42', name: 'order-service' },
  },
} as unknown as PipelineRun

describe('BuildDetailPage S6 形态互通', () => {
  it('DAG 成功构建展示「查看 DAG 画布」与「部署此构建」，且部署携带 application 与 image', async () => {
    renderDetail(dagSuccessRun)
    expect(await screen.findByRole('button', { name: /查看 DAG 画布/ })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /部署此构建/ }))
    expect(await screen.findByTestId('location-probe')).toHaveTextContent(
      '/deployments?application=app-42&image=v2.4.0',
    )
  })

  it('点击「查看 DAG 画布」可直达 DAG 运行画布页', async () => {
    renderDetail(dagSuccessRun)
    fireEvent.click(await screen.findByRole('button', { name: /查看 DAG 画布/ }))
    expect(await screen.findByTestId('location-probe')).toHaveTextContent(
      '/pipelines/dag-runs/run-dag-99',
    )
  })

  it('构建信息卡片中的应用名可直达应用流水线 Tab', async () => {
    renderDetail(dagSuccessRun)
    fireEvent.click(await screen.findByRole('button', { name: 'order-service' }))
    expect(await screen.findByTestId('location-probe')).toHaveTextContent(
      '/applications/app-42?tab=pipeline',
    )
  })

  it('带 environment_id 时，部署此构建与应用链接透传 env 参数', async () => {
    const runWithEnv: PipelineRun = {
      ...dagSuccessRun,
      pipeline: {
        ...dagSuccessRun.pipeline!,
        environment_id: 'env-prod',
      },
    }
    const { unmount } = renderDetail(runWithEnv)
    fireEvent.click(await screen.findByRole('button', { name: /部署此构建/ }))
    expect(await screen.findByTestId('location-probe')).toHaveTextContent(
      '/deployments?application=app-42&image=v2.4.0&env=env-prod',
    )
    unmount()

    renderDetail(runWithEnv)
    fireEvent.click(await screen.findByRole('button', { name: 'order-service' }))
    expect(await screen.findByTestId('location-probe')).toHaveTextContent(
      '/applications/app-42?tab=pipeline&env=env-prod',
    )
  })

  it('仅 DAG 且关联流水线存在时展示重新构建，Jenkins/Native/已删除流水线不展示', async () => {
    const dagFailed: PipelineRun = { ...dagSuccessRun, status: 'failed' }
    const { unmount: u1 } = renderDetail(dagFailed)
    expect(await screen.findByRole('button', { name: /重新构建/ })).toBeInTheDocument()
    u1()

    const jenkinsFailed: PipelineRun = { ...dagSuccessRun, provider: 'jenkins', status: 'failed' }
    const { unmount: u2 } = renderDetail(jenkinsFailed)
    await screen.findByText(/order-service · 构建详情/)
    expect(screen.queryByRole('button', { name: /重新构建/ })).not.toBeInTheDocument()
    u2()

    const deletedPipelineFailed: PipelineRun = { ...dagSuccessRun, status: 'failed', pipeline: null }
    renderDetail(deletedPipelineFailed)
    await screen.findByText('构建详情 · 构建详情')
    expect(screen.queryByRole('button', { name: /重新构建/ })).not.toBeInTheDocument()
  })

  it('详情加载失败时副标题不卡在加载中', async () => {
    vi.mocked(getPipelineRunStatus).mockRejectedValue(new Error('not found'))
    vi.mocked(getPipelineRunLogs).mockResolvedValue({
      lines: [],
      next: 0,
      status: 'failed',
      finished: true,
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/builds/run-missing']}>
          <Routes>
            <Route path="/builds/:id" element={<BuildDetailPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByText(/构建详情加载失败/)).toBeInTheDocument()
    expect(screen.queryByText('加载构建记录…')).not.toBeInTheDocument()
  })

  it('构建成功且无关联部署时展示友好引导与可点击「前往部署」按钮，不误提示修复后重新构建', async () => {
    renderDetail({ ...dagSuccessRun, environment_ids: [] })
    expect(
      await screen.findByText(/本次构建已成功完成，但流水线未自动触发部署/),
    ).toBeInTheDocument()
    expect(screen.queryByText(/修复后重新构建/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /前往部署/ }))
    expect(await screen.findByTestId('location-probe')).toHaveTextContent(
      '/deployments?application=app-42&image=v2.4.0',
    )
  })
})
