import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import ApplicationListPage from './ApplicationListPage'
import { listApplications, listDeploymentLocationOptions } from '../../api/applications'
import { listEnvironments } from '../../api/environments'
import { listProjectGroups } from '../../api/projectGroups'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
import type { Environment } from '../../types/environment'

vi.mock('../../api/applications', () => ({
  listApplications: vi.fn(),
  listDeploymentLocationOptions: vi.fn(),
  deleteApplication: vi.fn(),
  listManagedArgoApps: vi.fn(),
  listLiveCleanupTargets: vi.fn(),
}))
vi.mock('../../api/environments', () => ({
  listEnvironments: vi.fn(),
}))
vi.mock('../../api/projectGroups', () => ({
  listProjectGroups: vi.fn(),
}))
vi.mock('./CreateApplicationModal', () => ({ default: () => <div /> }))

function installMatchMedia(width: number) {
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    value: (query: string) => {
      const min = query.match(/min-width:\s*(\d+(?:\.\d+)?)px/)
      const max = query.match(/max-width:\s*(\d+(?:\.\d+)?)px/)
      const matches = (!min || width >= Number(min[1])) && (!max || width <= Number(max[1]))
      return {
        matches,
        media: query,
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => false,
      }
    },
  })
}

beforeAll(() => installMatchMedia(1440))

const matrixApps: Application[] = [
  {
    id: 'app-order',
    name: 'order-service',
    project_id: 'pg-trade',
    project_name: '交易中心',
    git_repo: 'https://git.example.com/trade/order.git',
    dockerfile_path: '/Dockerfile',
    default_replicas: 2,
    cpu_limit: '1000m',
    memory_limit: '1Gi',
    registry_type: 'harbor',
    registry_url: '',
    registry_project: 'trade',
    registry_credential_id: '',
    created_by: 'admin',
    created_at: '2026-10-01T00:00:00Z',
    updated_at: '2026-10-01T00:00:00Z',
    env_versions: [
      {
        environment_id: 'env-dev',
        environment_name: 'dev',
        is_production: false,
        sort_order: 10,
        namespace: 'trade-dev',
        image_tag: 'v2.3.0-rc1',
        deployment_id: 'dep-dev-1',
        deployment_status: 'success',
        desired_replicas: 0,
        ready_replicas: 0,
        is_sleeping: true,
        health_status: 'sleeping',
      },
      {
        environment_id: 'env-prod',
        environment_name: 'prod',
        is_production: true,
        sort_order: 30,
        namespace: 'trade-prod',
        image_tag: 'v2.2.0',
        deployment_id: 'dep-prod-1',
        deployment_status: 'success',
        desired_replicas: 3,
        ready_replicas: 3,
        is_sleeping: false,
        health_status: 'healthy',
      },
    ],
  },
]

const sortedEnvs: Environment[] = [
  { id: 'env-prod', name: 'prod', is_production: true, sort_order: 30, is_active: true } as Environment,
  { id: 'env-dev', name: 'dev', is_production: false, sort_order: 10, is_active: true } as Environment,
  { id: 'env-uat', name: 'uat', is_production: false, sort_order: 20, is_active: true } as Environment,
]

function renderList() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ApplicationListPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('ApplicationListPage 项目组持久化筛选与多环境版本矩阵视图', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    window.localStorage.clear()
    useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
    useAuthStore.getState().setPermissions(['applications:view', 'applications:create', 'deployments:create'])
    vi.mocked(listDeploymentLocationOptions).mockResolvedValue({ environments: [], namespaces: [] })
    vi.mocked(listProjectGroups).mockResolvedValue([
      {
        id: 'pg-trade',
        name: '交易中心',
        created_at: '2026-10-01T00:00:00Z',
        updated_at: '2026-10-01T00:00:00Z',
      },
    ])
    vi.mocked(listEnvironments).mockResolvedValue(sortedEnvs)
    vi.mocked(listApplications).mockResolvedValue({
      items: matrixApps,
      total: 1,
      page: 1,
      page_size: 20,
    })
  })

  it('项目组下拉筛选传 project_id 并持久化到 localStorage', async () => {
    const user = userEvent.setup()
    renderList()

    await screen.findByRole('link', { name: 'order-service' })
    const select = screen.getByRole('combobox', { name: '按项目组筛选' })
    fireEvent.mouseDown(select)
    const opt = (await screen.findAllByText('交易中心')).find((el) =>
      el.className.includes('ant-select-item-option-content'),
    )
    await user.click(opt!)

    await waitFor(() =>
      expect(listApplications).toHaveBeenCalledWith(
        expect.objectContaining({ project_id: 'pg-trade' }),
      ),
    )
    expect(window.localStorage.getItem('unideploy-app-project-filter')).toBe('pg-trade')
  })

  it('切换「多环境矩阵」视图请求 with_matrix=true，按 sort_order 排序展示列与休眠/健康单元格', async () => {
    const user = userEvent.setup()
    renderList()

    await screen.findByRole('link', { name: 'order-service' })
    await user.click(screen.getByText('多环境矩阵'))

    await waitFor(() =>
      expect(listApplications).toHaveBeenCalledWith(
        expect.objectContaining({ with_matrix: true }),
      ),
    )

    // 按 sort_order ASC 排列列头：dev (10) -> uat (20) -> prod (30)
    await waitFor(() => {
      const headers = screen.getAllByRole('columnheader').map((h) => h.textContent ?? '')
      const devIdx = headers.findIndex((t) => t.includes('dev'))
      const uatIdx = headers.findIndex((t) => t.includes('uat'))
      const prodIdx = headers.findIndex((t) => t.includes('prod'))
      expect(devIdx).toBeGreaterThan(-1)
      expect(devIdx).toBeLessThan(uatIdx)
      expect(uatIdx).toBeLessThan(prodIdx)
    })

    // dev 单元格展示休眠 0/0 与 tag，prod 展示健康版本
    const devCell = await screen.findByTestId('matrix-cell-app-order-env-dev')
    expect(devCell).toHaveTextContent('v2.3.0-rc1')
    expect(devCell).toHaveTextContent('已休眠 0/0')

    const prodCell = screen.getByTestId('matrix-cell-app-order-env-prod')
    expect(prodCell).toHaveTextContent('v2.2.0')
    expect(prodCell).toHaveTextContent('健康 3/3')
  })
})
