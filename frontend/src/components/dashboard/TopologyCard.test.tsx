import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const navigateMock = vi.fn()
vi.mock('react-router-dom', async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  useNavigate: () => navigateMock,
}))

vi.mock('../../api/applications', () => ({
  listAllApplications: vi.fn().mockResolvedValue([
    {
      id: 'app-a',
      name: 'order-service',
      deployment_locations: [{ environment_id: 'env-1', environment_name: 'prod', namespace: 'ns' }],
    },
    {
      id: 'app-b',
      name: 'user-center',
      deployment_locations: [{ environment_id: 'env-1', environment_name: 'prod', namespace: 'ns' }],
    },
    {
      id: 'app-c',
      name: 'cart-service',
      deployment_locations: [{ environment_id: 'env-2', environment_name: 'staging', namespace: 'ns' }],
    },
  ]),
}))

import TopologyCard from './TopologyCard'
import type { EnvironmentHealth } from '../../types/dashboard'

const envs: EnvironmentHealth[] = [
  { environment: 'prod', is_active: true, cluster_status: 'healthy', total_pods: 12, deployments_last_24h: 3, deployment_success_rate: 100, degraded_apps: 0 },
  { environment: 'staging', is_active: true, cluster_status: 'unhealthy', total_pods: 2, deployments_last_24h: 1, deployment_success_rate: 50, degraded_apps: 1 },
]

function renderCard(props: Partial<Parameters<typeof TopologyCard>[0]> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <TopologyCard environments={envs} {...props} />
    </QueryClientProvider>,
  )
}

describe('TopologyCard', () => {
  beforeEach(() => navigateMock.mockClear())

  it('加载中渲染骨架屏', () => {
    renderCard({ environments: undefined, loading: true })
    expect(document.querySelector('.ant-skeleton')).toBeInTheDocument()
  })

  it('按环境分组渲染拓扑行与应用节点', async () => {
    renderCard()
    await waitFor(() => expect(screen.getByText('order-service')).toBeInTheDocument())
    // 环境节点带 pod 数
    expect(screen.getByText('prod')).toBeInTheDocument()
    expect(screen.getByText('12 pods')).toBeInTheDocument()
    // prod 行含 order-service 与 user-center，staging 行含 cart-service
    const prodRow = screen.getByText('prod').closest('.topo-row')
    expect(prodRow?.textContent).toContain('order-service')
    expect(prodRow?.textContent).toContain('user-center')
    const stagingRow = screen.getByText('staging').closest('.topo-row')
    expect(stagingRow?.textContent).toContain('cart-service')
  })

  it('点击应用节点跳应用详情', async () => {
    renderCard()
    await waitFor(() => screen.getByText('order-service'))
    fireEvent.click(screen.getByText('order-service'))
    expect(navigateMock).toHaveBeenCalledWith('/applications/app-a')
  })
})
