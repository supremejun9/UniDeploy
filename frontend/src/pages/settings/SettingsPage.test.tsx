import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { fireEvent, render, screen } from '@testing-library/react'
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
vi.mock('./RoleManagement', () => ({ default: () => <div>role-management-pane</div> }))
vi.mock('./UserManagement', () => ({
  default: () => (
    <div className="ant-form ant-form-inline">
      <input type="search" aria-label="筛选用户" />
    </div>
  ),
}))
vi.mock('./AuditLogSettings', () => ({ default: () => <div>audit-logs-pane</div> }))

function renderPage(search = '') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  // useBlocker 需要数据路由，与应用运行时保持一致
  const router = createMemoryRouter(
    [
      { path: '/settings', element: <SettingsPage /> },
      // 接管已迁出为独立工作台：供 ?tab=takeover 深链重定向断言
      { path: '/takeover', element: <div>takeover-workbench</div> },
      // 部署主机已归并至环境管理：供 ?tab=deploy-hosts 深链重定向断言
      { path: '/environments', element: <div>environments-hosts-workbench</div> },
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
  it('?tab=takeover 重定向到 /takeover 工作台，?tab=deploy-hosts 归并重定向到 /environments?tab=hosts', () => {
    useAuthStore.getState().setPermissions(['settings:manage'])
    const { unmount } = renderPage('?tab=takeover')
    expect(screen.getByText('takeover-workbench')).toBeInTheDocument()
    unmount()

    renderPage('?tab=deploy-hosts')
    expect(screen.getByText('environments-hosts-workbench')).toBeInTheDocument()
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

  it('S13：GitLab 标签更名为「GitOps 配置仓库」，支持键盘上下方向键切换分区，搜索/筛选输入不触发未保存拦截', () => {
    useAuthStore.getState().setPermissions(['settings:manage'])
    const { unmount } = renderPage('?tab=gitlab')
    const gitlabTab = screen.getByRole('tab', { name: 'GitOps 配置仓库' })
    expect(gitlabTab).toHaveAttribute('aria-selected', 'true')
    expect(screen.queryByRole('tab', { name: 'GitLab 仓库' })).not.toBeInTheDocument()
    fireEvent.keyDown(gitlabTab, { key: 'ArrowDown' })
    expect(screen.getByRole('tab', { name: '镜像凭证' })).toHaveAttribute('aria-selected', 'true')
    unmount()

    // 仅持有 users:manage 也能访问角色管理与用户管理
    useAuthStore.getState().setPermissions(['users:manage'])
    renderPage('?tab=users')
    expect(screen.getByRole('tab', { name: '角色管理' })).toBeInTheDocument()
    // 在筛选框内输入后切 Tab，不应弹出「有未保存的修改」拦截框
    fireEvent.input(screen.getByRole('searchbox', { name: '筛选用户' }), { target: { value: 'bob' } })
    fireEvent.click(screen.getByRole('tab', { name: '角色管理' }))
    expect(screen.queryByText('有未保存的修改')).not.toBeInTheDocument()
    expect(screen.getByText('role-management-pane')).toBeInTheDocument()
  })
})
