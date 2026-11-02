import { describe, expect, it, vi, beforeEach, beforeAll } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, fireEvent, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import ApplicationListPage from './ApplicationListPage'
import {
  listApplications,
  listDeploymentLocationOptions,
  deleteApplication,
  listManagedArgoApps,
} from '../../api/applications'
import { useAuthStore } from '../../stores/authStore'
import type { Application, DeploymentLocationOptions } from '../../types/application'

vi.mock('../../api/applications', () => ({
  deleteApplication: vi.fn(),
  listApplications: vi.fn(),
  listDeploymentLocationOptions: vi.fn(),
  listManagedArgoApps: vi.fn(),
}))
vi.mock('./CreateApplicationModal', () => ({ default: () => <div /> }))

const admin = { id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' as const }

const locations: DeploymentLocationOptions = {
  environments: [
    { id: 'env-1', name: 'dev' },
    { id: 'env-2', name: 'prod' },
  ],
  namespaces: ['app-multi', 'ns-takeover'],
}

function app(overrides: Partial<Application>): Application {
  return {
    id: 'a1',
    name: 'app-a',
    git_repo: 'https://git.example.com/team/app-a.git',
    dockerfile_path: '/Dockerfile',
    default_replicas: 1,
    cpu_limit: '500m',
    memory_limit: '1Gi',
    registry_type: '',
    registry_url: '',
    registry_project: '',
    registry_credential_id: '',
    created_by: 'admin',
    created_at: '2026-09-24T00:00:00Z',
    updated_at: '2026-09-24T00:00:00Z',
    ...overrides,
  }
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ApplicationListPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listDeploymentLocationOptions).mockResolvedValue(locations)
  useAuthStore.getState().setAuth(admin)
  useAuthStore.getState().setPermissions(['applications:view', 'applications:delete'])
})

// 全局 stub 的 matchMedia 恒为 false，responsive 列（md 断点）会被隐藏；
// 此处按 min-width 命中规则覆盖，保证 md 列正常渲染
beforeAll(() => {
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    value: (query: string) => ({
      matches: /min-width:\s*(576|768)px/.test(query),
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }),
  })
})

// 同名应用可部署在多个环境/命名空间：列展示为多值 Tag，未部署占位
describe('应用列表部署环境与命名空间列', () => {
  it('多部署位置逐值展示，未部署应用显示占位', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [
        app({
          id: 'a-multi',
          name: 'app-multi',
          deployment_locations: [
            { environment_id: 'env-1', environment_name: 'dev', namespace: 'app-multi' },
            { environment_id: 'env-2', environment_name: 'prod', namespace: 'app-multi' },
          ],
        }),
        app({ id: 'a-nd', name: 'app-none' }),
      ],
      total: 2,
      page: 1,
      page_size: 10,
    })
    renderPage()
    expect((await screen.findAllByText('app-multi')).length).toBeGreaterThanOrEqual(1)
    expect((await screen.findAllByText('prod')).length).toBeGreaterThanOrEqual(1)
    // 命名空间列与下拉选项共享 mock 数据：'app-multi' 同时出现在名称与命名空间 Tag
    expect((await screen.findAllByText('app-multi')).length).toBeGreaterThanOrEqual(2)
    expect((await screen.findAllByText('未部署')).length).toBeGreaterThanOrEqual(2)
  })

  it('筛选下拉选项来自部署位置接口，选择后请求携带筛选参数', async () => {
    vi.mocked(listApplications).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 10 })
    renderPage()
    const user = userEvent.setup()
    // antd Select 以 mousedown 打开下拉，选项渲染在 body 顶层；
    // 必须点击真实下拉选项的 content 节点（a11y 镜像节点无点击处理器）
    const pick = async (combobox: HTMLElement, optionText: string) => {
      fireEvent.mouseDown(combobox)
      const candidates = await screen.findAllByText(optionText)
      const target =
        candidates.find((el) => el.className.includes('ant-select-item-option-content')) ??
        candidates[0]
      await user.click(target)
    }
    await pick(await screen.findByRole('combobox', { name: '按部署环境筛选' }), 'prod')
    await waitFor(() =>
      expect(listApplications).toHaveBeenCalledWith(
        expect.objectContaining({ environment_id: 'env-2', page: 1 }),
      ),
    )
    await pick(screen.getByRole('combobox', { name: '按命名空间筛选' }), 'ns-takeover')
    await waitFor(() =>
      expect(listApplications).toHaveBeenLastCalledWith(
        expect.objectContaining({ namespace: 'ns-takeover', page: 1 }),
      ),
    )
  })
})

describe('删除应用的 ArgoCD 选择', () => {
  beforeEach(() => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [app({})],
      total: 1,
      page: 1,
      page_size: 10,
    })
    vi.mocked(listManagedArgoApps).mockResolvedValue([
      { name: 'app-a-dev', environment_id: 'env-1', environment_name: 'dev' },
    ])
    vi.mocked(deleteApplication).mockResolvedValue(undefined)
  })
  it.each([false, true])('仅在用户勾选时删除 ArgoCD：%s', async (cleanup) => {
    renderPage()
    // 全量并发跑时首屏渲染慢于默认 1s 超时，放宽到 5s
    await userEvent.click(await screen.findByRole('button', { name: /删\s*除/ }, { timeout: 5000 }))
    const dialog = await screen.findByRole('dialog')
    const checkbox = within(dialog).getByRole('checkbox')
    await waitFor(() => expect(checkbox).toBeEnabled())
    expect(checkbox).not.toBeChecked()
    if (cleanup) await userEvent.click(checkbox)
    await userEvent.click(within(dialog).getByRole('button', { name: /删\s*除/ }))
    await waitFor(() => expect(deleteApplication).toHaveBeenCalledWith('a1', cleanup))
  })
  it('清单读取失败时明确提示并禁用 ArgoCD 删除选项', async () => {
    vi.mocked(listManagedArgoApps).mockRejectedValue(new Error('offline'))
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /删\s*除/ }, { timeout: 5000 }))
    expect(await screen.findByRole('alert')).toHaveTextContent('ArgoCD 应用清单加载失败')
    expect(screen.getByRole('checkbox')).toBeDisabled()
  })
})
