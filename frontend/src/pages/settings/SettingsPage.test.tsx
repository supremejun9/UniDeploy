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
vi.mock('../takeover/TakeoverPage', () => ({ default: () => <div>takeover-pane</div> }))

function renderPage(search = '') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  // useBlocker 需要数据路由，与应用运行时保持一致
  const router = createMemoryRouter([{ path: '/settings', element: <SettingsPage /> }], {
    initialEntries: [`/settings${search}`],
  })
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

// 接管存量入口从主导航收敛到系统设置：无设置管理权限的 developer 也能经此分区触达
describe('系统设置接管存量分区', () => {
  it('仅 deployments:create 权限时只见接管分区并默认选中', () => {
    useAuthStore.getState().setPermissions(['deployments:create'])
    renderPage()
    expect(screen.getByRole('tab', { name: '接管存量应用' })).toBeInTheDocument()
    expect(screen.queryByRole('tab', { name: '通知配置' })).not.toBeInTheDocument()
    expect(screen.getByText('takeover-pane')).toBeInTheDocument()
  })

  it('?tab=takeover 时选中接管分区', () => {
    useAuthStore
      .getState()
      .setPermissions(['settings:manage', 'deployments:create'])
    renderPage('?tab=takeover')
    expect(screen.getByRole('tab', { name: '接管存量应用' })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    expect(screen.getByText('takeover-pane')).toBeInTheDocument()
  })

  it('无 deployments:create 权限时不渲染接管分区', () => {
    useAuthStore.getState().setPermissions(['settings:manage'])
    renderPage('?tab=takeover')
    expect(screen.queryByRole('tab', { name: '接管存量应用' })).not.toBeInTheDocument()
    // 无权限访问请求的分区时回退到第一个可见分区
    expect(screen.getByRole('tab', { name: '通知配置' })).toHaveAttribute('aria-selected', 'true')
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
})
