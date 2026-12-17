import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { render, screen } from '@testing-library/react'
import SettingsPage from './SettingsPage'
import { useAuthStore } from '../../stores/authStore'

vi.mock('./NotificationSettings', () => ({ default: () => <div>notifications-pane</div> }))
vi.mock('./LDAPSettings', () => ({ default: () => <div /> }))
vi.mock('./JenkinsSettings', () => ({ default: () => <div /> }))
vi.mock('./CredentialSettings', () => ({ default: () => <div /> }))
vi.mock('./BuildCredentialSettings', () => ({ default: () => <div>build-credential-pane</div> }))
vi.mock('./BaseImageSettings', () => ({ default: () => <div>base-image-pane</div> }))
vi.mock('./BuildTemplateSettings', () => ({ default: () => <div>build-template-pane</div> }))
vi.mock('./GitLabRepoSettings', () => ({ default: () => <div /> }))
vi.mock('./RoleManagement', () => ({ default: () => <div /> }))
vi.mock('./UserManagement', () => ({ default: () => ({}) }))
vi.mock('./AuditLogSettings', () => ({ default: () => <div>audit-logs-pane</div> }))

function renderPage(search = '') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  // useBlocker 需要数据路由，与应用运行时保持一致
  const router = createMemoryRouter(
    [
      { path: '/settings', element: <SettingsPage /> },
      // 接管已迁出为独立工作台：供 ?tab=takeover 深链重定向断言
      { path: '/takeover', element: <div>takeover-workbench</div> },
    ],
    {
      initialEntries: [`/settings${search}`],
    },
  )
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

const user = { id: 'u1', username: 'dev', email: 'd@a.b', role: 'developer' as const }

beforeEach(() => {
  useAuthStore.getState().setAuth(user)
  useAuthStore.getState().setPermissions([])
})

// 接管已迁出为独立运维工作台 /takeover：设置页不再承载该分区，旧深链重定向
describe('接管深链重定向', () => {
  it('?tab=takeover 重定向到 /takeover 工作台', () => {
    useAuthStore.getState().setPermissions(['settings:manage'])
    renderPage('?tab=takeover')
    expect(screen.getByText('takeover-workbench')).toBeInTheDocument()
  })

  it('settings:manage 权限时渲染构建凭证分区', () => {
    useAuthStore.getState().setPermissions(['settings:manage'])
    renderPage('?tab=build-credentials')
    expect(screen.getByRole('tab', { name: '构建凭证' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('build-credential-pane')).toBeInTheDocument()
  })

  it('settings:manage 权限时渲染基础镜像分区', () => {
    useAuthStore.getState().setPermissions(['settings:manage'])
    renderPage('?tab=base-images')
    expect(screen.getByRole('tab', { name: '基础镜像' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('base-image-pane')).toBeInTheDocument()
  })

  it('S9：仅持有 settings:view 权限时展示审计日志分区', () => {
    useAuthStore.getState().setPermissions(['settings:view'])
    renderPage('?tab=audit-logs')
    expect(screen.getByRole('tab', { name: '审计日志' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('audit-logs-pane')).toBeInTheDocument()
  })
})
