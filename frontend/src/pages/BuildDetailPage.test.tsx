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
})
