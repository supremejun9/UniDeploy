import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import RuntimeConfigCard from './RuntimeConfigCard'
import { getApplicationRuntimeConfig } from '../../api/applications'

vi.mock('../../api/applications', () => ({ getApplicationRuntimeConfig: vi.fn() }))

function renderCard() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <RuntimeConfigCard appId="app-1" />
    </QueryClientProvider>,
  )
}

describe('RuntimeConfigCard', () => {
  it('渲染各部署位置的实际副本与资源', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      {
        environment_id: 'env-1',
        environment_name: 'demo',
        namespace: 'office-bpm',
        desired_replicas: 3,
        ready_replicas: 2,
        containers: [{ name: 'app', cpu_limit: '500m', memory_limit: '1Gi' }],
        not_found: false,
      },
    ])
    renderCard()
    expect(await screen.findByText('demo')).toBeTruthy()
    expect(screen.getByText('office-bpm')).toBeTruthy()
    expect(screen.getByText(/500m/)).toBeTruthy()
  })

  it('未部署的位置显示占位', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      {
        environment_id: 'env-1',
        environment_name: 'demo',
        namespace: 'x',
        desired_replicas: 0,
        ready_replicas: 0,
        containers: [],
        not_found: true,
      },
    ])
    renderCard()
    expect(await screen.findByText('未部署')).toBeTruthy()
  })

  // 后端 Go nil slice 序列化为 null：未部署记录的 containers 是 null 而非空数组
  it('未部署记录 containers 为 null 时不崩溃', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      {
        environment_id: 'env-1',
        environment_name: 'demo',
        namespace: 'x',
        desired_replicas: 0,
        ready_replicas: 0,
        containers: null,
        not_found: true,
      } as never,
    ])
    renderCard()
    expect(await screen.findByText('未部署')).toBeTruthy()
    expect(screen.getByText('demo')).toBeTruthy()
  })

  it('读取失败显示错误提示', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      {
        environment_id: 'env-1',
        environment_name: 'demo',
        namespace: 'x',
        desired_replicas: 0,
        ready_replicas: 0,
        containers: [],
        not_found: false,
        error: '读取集群 Deployment 失败，请检查环境连接',
      },
    ])
    renderCard()
    expect(await screen.findByText('读取失败')).toBeTruthy()
    fireEvent.mouseEnter(screen.getByText('读取失败'))
    expect(await screen.findByText(/读取集群 Deployment 失败/)).toBeTruthy()
  })
})
