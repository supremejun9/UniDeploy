import { beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PodsPanel from './PodsPanel'
import { listApplicationPods } from '../../api/pods'
import { listEnvironments } from '../../api/environments'
import type { Environment } from '../../types/environment'
import type { PodSummary } from '../../types/pod'

vi.mock('../../api/pods', () => ({ listApplicationPods: vi.fn() }))
vi.mock('../../api/environments', () => ({ listEnvironments: vi.fn() }))
vi.mock('./PodLogsDrawer', () => ({ default: ({ applicationId, pod }: { applicationId: string; pod: PodSummary | null }) => (
  pod ? <div>日志目标 {applicationId}/{pod.namespace}/{pod.name}/{pod.environment}</div> : null
) }))
vi.mock('./PodTerminalModal', () => ({ default: () => null }))
vi.mock('./NetworkTestModal', () => ({ default: () => null }))

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listEnvironments).mockResolvedValue([
    { id: 'bound-env', name: 'zh' } as Environment, { id: 'other-env', name: 'other' } as Environment,
  ])
  vi.mocked(listApplicationPods).mockResolvedValue([{
    name: 'office-bpm-pod', namespace: 'kr-local', environment: 'zh', status: 'Running', node: 'node-1',
    restarts: 0, created_at: '', containers: [{ name: 'main', image: 'harbor.example/office:v1', ready: true, restarts: 0, state: 'Running', state_reason: '' }],
  }])
})

function show(environmentId?: string) {
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <PodsPanel applicationId="app-1" environmentId={environmentId} />
  </QueryClientProvider>)
}

it('显示接管应用的实际命名空间与 Pod，并将运行位置传给日志入口', async () => {
  show('bound-env')
  expect(await screen.findByText('kr-local')).toBeInTheDocument()
  expect(screen.getByText('office-bpm-pod')).toBeInTheDocument()
  expect(listApplicationPods).toHaveBeenCalledWith('app-1', { environment: 'all', status: undefined })
  await userEvent.click(screen.getByRole('button', { name: /日志/ }))
  expect(screen.getByText('日志目标 app-1/kr-local/office-bpm-pod/zh')).toBeInTheDocument()
  await userEvent.click(screen.getAllByRole('combobox')[0])
  await waitFor(() => expect(screen.getByRole('option', { name: 'zh' })).toBeInTheDocument())
  expect(screen.queryByText('other', { exact: true })).not.toBeInTheDocument()
})

it('普通应用保留全部环境筛选', async () => {
  show()
  await screen.findByText('kr-local')
  await userEvent.click(screen.getAllByRole('combobox')[0])
  expect(await screen.findByText('other', { exact: true })).toBeInTheDocument()
})
