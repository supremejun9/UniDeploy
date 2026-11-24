import { describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import DeploymentDetail from './DeploymentDetail'
import { getDeploymentPodLog, getDeploymentResources } from '../../api/deployments'
import type { DeploymentRecord } from '../../types/deployment'
import type { WorkloadDeployment } from '../../api/deployments'

vi.mock('../../api/deployments', () => ({
  getDeploymentEvents: vi.fn().mockResolvedValue([]),
  getDeploymentResources: vi.fn(),
  getDeploymentPodLog: vi.fn().mockResolvedValue({ pod: 'pod-1', container: 'app', fetched_at: '', log: 'hello\n' }),
}))

const mockedResources = vi.mocked(getDeploymentResources)
const mockedPodLog = vi.mocked(getDeploymentPodLog)

const record = (overrides: Partial<DeploymentRecord> = {}): DeploymentRecord =>
  ({
    id: 'dep-1',
    application_id: 'app-1',
    environment_id: 'env-1',
    image_tag: 'v1',
    status: 'running',
    operator: 'ut',
    started_at: null,
    finished_at: null,
    duration_seconds: null,
    argocd_application_name: 'app-uat',
    namespace: 'app',
    created_at: '2026-11-24T00:00:00Z',
    updated_at: '2026-11-24T00:00:00Z',
    application: { id: 'app-1', name: 'demo-app' },
    ...overrides,
  }) as DeploymentRecord

const tree: WorkloadDeployment[] = [
  {
    name: 'demo-app',
    replicas: 1,
    ready: 1,
    available: 1,
    pods: [
      {
        name: 'pod-1',
        status: 'Running',
        restarts: 2,
        start_time: '2026-11-24T00:00:00Z',
        containers: [{ name: 'app', image: 'img:v1', ready: true, restarts: 2, state: 'running' }],
      },
    ],
  },
]

function renderDetail(overrides: Partial<DeploymentRecord> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DeploymentDetail record={record(overrides)} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('DeploymentDetail 部署运行时详情', () => {
  it('running 记录展示准实时刷新文案', async () => {
    mockedResources.mockResolvedValue(structuredClone(tree))
    renderDetail()
    fireEvent.click(await screen.findByRole('tab', { name: /实时日志/ }))
    await waitFor(() => expect(screen.getByText(/3s 轮询/)).toBeTruthy())
  })

  it('非活动记录展示 60s 兜底文案', async () => {
    mockedResources.mockResolvedValue(structuredClone(tree))
    renderDetail({ status: 'success' })
    fireEvent.click(await screen.findByRole('tab', { name: /实时日志/ }))
    await waitFor(() => expect(screen.getByText(/60s 兜底刷新/)).toBeTruthy())
  })

  it('DAG 部署展示来源流水线运行链接', async () => {
    mockedResources.mockResolvedValue(structuredClone(tree))
    renderDetail({ pipeline_run_id: 'run-9' })
    const link = await screen.findByText('来源流水线运行')
    expect(link).toBeTruthy()
  })

  it('Pod 有重启时提供崩溃前日志切换并携带 previous 参数', async () => {
    mockedResources.mockResolvedValue(structuredClone(tree))
    mockedPodLog.mockClear()
    renderDetail({ status: 'success' })
    fireEvent.click(await screen.findByRole('tab', { name: /实时日志/ }))
    const toggle = await screen.findByRole('button', { name: '查看上次崩溃日志' })
    fireEvent.click(toggle)
    await waitFor(() =>
      expect(mockedPodLog).toHaveBeenCalledWith('dep-1', 'pod-1', undefined, 1000, true),
    )
    expect(await screen.findByText(/崩溃前的上一次容器日志/)).toBeTruthy()
    expect(screen.getByRole('button', { name: '返回当前日志' })).toBeTruthy()
  })

  it('Pod 无重启时不提供崩溃前日志入口', async () => {
    const noRestart = structuredClone(tree)
    noRestart[0].pods[0].restarts = 0
    noRestart[0].pods[0].containers[0].restarts = 0
    mockedResources.mockResolvedValue(noRestart)
    renderDetail()
    await waitFor(() => expect(mockedPodLog).toHaveBeenCalled())
    expect(screen.queryByRole('button', { name: '查看上次崩溃日志' })).toBeNull()
  })
})
