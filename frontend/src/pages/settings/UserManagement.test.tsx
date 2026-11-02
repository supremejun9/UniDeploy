import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import UserManagementPage from './UserManagement'
import { useAuthStore } from '../../stores/authStore'
import * as usersApi from '../../api/users'

vi.mock('../../api/users', () => ({
  listUsers: vi.fn().mockResolvedValue([
    {
      id: 'u1',
      username: 'alice',
      email: 'a@x.com',
      role: 'developer',
      roles: ['developer'],
      created_at: '2026-01-01T00:00:00Z',
    },
  ]),
  inviteUser: vi.fn(),
  deleteUser: vi.fn(),
  setUserRoles: vi.fn().mockResolvedValue({}),
}))
vi.mock('../../api/settings', () => ({ listRoles: vi.fn().mockResolvedValue([]) }))

const renderPage = () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <UserManagementPage />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  useAuthStore.setState({ user: { username: 'admin', role: 'admin' } as never, permissions: null })
  vi.mocked(usersApi.setUserRoles).mockClear()
})

// alice 行内的角色 Select（页面还有顶部「按角色筛选」combobox；Modal 内也会出现用户名，故限定 tbody）
const openRowSelect = async () => {
  const tbody = document.querySelector('.ant-table-tbody') as HTMLElement
  const row = await within(tbody).findByText('alice').then((el) => el.closest('tr')!)
  const select = within(row).getByRole('combobox')
  fireEvent.mouseDown(select)
}

describe('用户角色变更', () => {
  it('变更角色先弹确认，确认后才提交', async () => {
    renderPage()
    await openRowSelect()
    // multiple Select：加选「运维」→ 新角色集 ['developer','ops']，弹出确认
    fireEvent.click(await screen.findByText('运维（部署/审批/环境）'))
    expect(await screen.findByText('确认变更角色？')).toBeInTheDocument()
    expect(usersApi.setUserRoles).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: '确认变更' }))
    await waitFor(() =>
      expect(usersApi.setUserRoles).toHaveBeenCalledWith('u1', ['developer', 'ops']),
    )
  })

  it('清空全部角色被拦截并提示，不提交', async () => {
    renderPage()
    await openRowSelect()
    // antd multiple Select：点击已选中 option 即取消选中，唯一角色被取消即清空
    const clearOpt = await screen.findByText('开发（应用/部署申请）')
    fireEvent.click(clearOpt)
    expect(await screen.findByText('至少保留一个角色')).toBeInTheDocument()
    // 清空被拦截，确认弹窗未打开，不存在提交路径
    expect(screen.queryByText('确认变更角色？')).not.toBeInTheDocument()
    expect(usersApi.setUserRoles).not.toHaveBeenCalled()
  })
})
