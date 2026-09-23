import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import TakeoverPage from './TakeoverPage'
import { listEnvironments } from '../../api/environments'
import { scanTakeoverDeployments } from '../../api/takeover'
import { useAuthStore } from '../../stores/authStore'
import type { Environment } from '../../types/environment'
import type { ScannedDeployment } from '../../types/takeover'

vi.mock('../../api/environments', () => ({ listEnvironments: vi.fn() }))
vi.mock('../../api/takeover', () => ({
  executeTakeover: vi.fn(),
  scanTakeoverDeployments: vi.fn(),
}))

const env: Environment = {
  id: 'env-1',
  name: 'kr-local',
  k8s_cluster_url: 'https://k8s.example.com',
  argocd_url: 'https://argocd.example.com',
  registry_url: 'registry.example.com',
  is_active: true,
  require_approval: false,
  default_approvers: [],
  is_production: false,
  rollback_require_approval: false,
  last_connection_status: 'healthy',
  last_connection_at: null,
  created_at: '2026-09-01T00:00:00Z',
  updated_at: '2026-09-01T00:00:00Z',
}

const rows: ScannedDeployment[] = [
  {
    name: 'office-bpm',
    namespace: 'kr-local',
    image: 'harbor.example.com/dist/office-bpm:1.0',
    replicas: 2,
    status: 'running',
    already_managed: false,
    owner_referenced: false,
    matched_template: 'java-springboot',
    confidence: 0.9,
  },
  {
    name: 'already-managed-app',
    namespace: 'kr-local',
    image: 'harbor.example.com/dist/managed:1.0',
    replicas: 1,
    status: 'running',
    already_managed: true,
    owner_referenced: false,
    matched_template: 'java-springboot',
    confidence: 0.9,
  },
  {
    name: 'owned-app',
    namespace: 'kr-local',
    image: 'harbor.example.com/dist/owned:1.0',
    replicas: 1,
    status: 'running',
    already_managed: false,
    owner_referenced: true,
    matched_template: 'generic',
    confidence: 0.6,
  },
]

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/takeover']}>
        <Routes>
          <Route path="/takeover" element={<TakeoverPage />} />
          <Route path="/takeover/preview" element={<div>PREVIEW-ROUTE</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' })
  useAuthStore.getState().setPermissions(['deployments:create', 'deployments:view', 'environments:view'])
  vi.mocked(listEnvironments).mockResolvedValue([env])
})

describe('接管页', () => {
  it('未选环境时扫描按钮禁用，扫描后展示可接管/已纳管/被管理状态', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    renderPage()

    const scanBtn = await screen.findByRole('button', { name: /扫描/ })
    expect(scanBtn).toBeDisabled()

    // 选择环境
    await userEvent.click(screen.getByRole('combobox'))
    await userEvent.click(await screen.findByTitle('kr-local'))
    await userEvent.click(scanBtn)

    // 表格出现且状态列正确
    expect(await screen.findByText('office-bpm')).toBeInTheDocument()
    expect(await screen.findByText('已纳管')).toBeInTheDocument()
    expect(screen.getByText('被管理')).toBeInTheDocument()
    // 可接管行有 2 个（office-bpm 与 already-managed-app 行中仅前者勾选可用）
    await waitFor(() => {
      const checkboxes = screen.getAllByRole('checkbox')
      // 第一项是表头全选框
      expect(checkboxes[0]).not.toBeDisabled()
      expect(checkboxes[1]).not.toBeDisabled() // office-bpm
      expect(checkboxes[2]).toBeDisabled() // already-managed-app（已纳管）
      expect(checkboxes[3]).toBeDisabled() // owned-app（被管理）
    })
  })

  it('扫描失败时显示错误信息', async () => {
    vi.mocked(scanTakeoverDeployments).mockRejectedValue(new Error('集群连接失败'))
    renderPage()
    await userEvent.click(screen.getByRole('combobox'))
    await userEvent.click(await screen.findByTitle('kr-local'))
    await userEvent.click(screen.getByRole('button', { name: /扫描/ }))
    // Alert 描述 + message.error toast 均展示兜底错误文案
    const hints = await screen.findAllByText(/请求失败，请稍后重试/)
    expect(hints.length).toBeGreaterThan(0)
  })

  it('勾选后点击预览反推结果跳转预览页', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    renderPage()

    await userEvent.click(screen.getByRole('combobox'))
    await userEvent.click(await screen.findByTitle('kr-local'))
    await userEvent.click(await screen.findByRole('button', { name: /扫描/ }))

    const previewBtn = await screen.findByRole('button', { name: /预览反推结果/ })
    expect(previewBtn).toBeDisabled() // 未勾选时禁用

    const checkboxes = await screen.findAllByRole('checkbox')
    await userEvent.click(checkboxes[1]) // office-bpm
    expect(previewBtn).not.toBeDisabled()
    await userEvent.click(previewBtn)

    expect(await screen.findByText('PREVIEW-ROUTE')).toBeInTheDocument()
  })

  it('空环境展示空状态引导', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: [] })
    renderPage()
    await userEvent.click(screen.getByRole('combobox'))
    await userEvent.click(await screen.findByTitle('kr-local'))
    await userEvent.click(screen.getByRole('button', { name: /扫描/ }))
    expect(await screen.findByText(/当前环境没有可接管的 Deployment/)).toBeInTheDocument()
  })

  it('无 deployments:create 权限时动作按钮不可见', async () => {
    useAuthStore.getState().setPermissions(['deployments:view'])
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    renderPage()
    await userEvent.click(screen.getByRole('combobox'))
    await userEvent.click(await screen.findByTitle('kr-local'))
    await userEvent.click(screen.getByRole('button', { name: /扫描/ }))
    await screen.findByText('office-bpm')
    await waitFor(() => {
      expect(screen.queryByRole('button', { name: /预览反推结果/ })).toBeNull()
      expect(screen.queryByRole('button', { name: /批量接管/ })).toBeNull()
    })
  })

  it('勾选后批量接管弹出确认框', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows.slice(0, 1) })
    renderPage()
    await userEvent.click(screen.getByRole('combobox'))
    await userEvent.click(await screen.findByTitle('kr-local'))
    await userEvent.click(screen.getByRole('button', { name: /扫描/ }))

    const checkboxes = await screen.findAllByRole('checkbox')
    await userEvent.click(checkboxes[1])
    await userEvent.click(screen.getByRole('button', { name: /批量接管/ }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/确认接管（1 个应用）/)).toBeInTheDocument()
    expect(within(dialog).getByRole('checkbox', { name: /自动同步/ })).toBeChecked()
  })
})
