import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import UserManagementPage from './UserManagement'
import { useAuthStore } from '../../stores/authStore'
import * as usersApi from '../../api/users'
import type { User } from '../../types/user'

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

// 静态 message 用独立 React root 渲染，jsdom/act 下会阻断本组件 root 的后续渲染
// （表现为 confirmLoading 永不复位），mock 为普通 spy 后主 root 调度恢复正常
vi.mock('antd', async (importOriginal) => {
  const antd = await importOriginal<typeof import('antd')>()
  return {
    ...antd,
    message: {
      ...antd.message,
      success: vi.fn(),
      error: vi.fn(),
      warning: vi.fn(),
    },
  }
})

const renderPage = () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <UserManagementPage />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  useAuthStore.setState({
    user: {
      id: 'u0',
      username: 'admin',
      email: 'admin@x.com',
      role: 'admin',
      roles: ['admin'],
      auth_source: 'local',
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    } as User,
    permissions: null,
  })
  vi.mocked(usersApi.setUserRoles).mockClear()
  vi.mocked(message.success).mockClear()
  vi.mocked(message.error).mockClear()
  vi.mocked(message.warning).mockClear()
})

// alice 行内的角色 Select（页面还有顶部「按角色筛选」combobox；Modal 内也会出现用户名，故限定 tbody）
const openRowSelect = async () => {
  const tbody = document.querySelector('.ant-table-tbody') as HTMLElement
  const row = await within(tbody).findByText('alice').then((el) => el.closest('tr')!)
  const select = within(row).getByRole('combobox')
  fireEvent.mouseDown(select)
}

// antd Modal 关闭动画在 jsdom 不卸载内容，仅将 wrapper 置为 display:none
const modalClosed = () => {
  const wrap = document.querySelector('.ant-modal-wrap')
  return wrap instanceof HTMLElement && getComputedStyle(wrap).display === 'none'
}

// 打开 alice 行内 Select 并加选「运维」，停在确认弹窗
const openConfirmModal = async () => {
  renderPage()
  await openRowSelect()
  // multiple Select：加选「运维」→ 新角色集 ['developer','ops']
  fireEvent.click(await screen.findByText('运维（部署/审批/环境，无用户与设置管理）'))
  await screen.findByText('确认变更角色？')
}

describe('用户角色变更', () => {
  it('变更角色先弹确认，确认后才提交', async () => {
    await openConfirmModal()
    expect(usersApi.setUserRoles).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: '确认变更' }))
    await waitFor(() =>
      expect(usersApi.setUserRoles).toHaveBeenCalledWith('u1', ['developer', 'ops']),
    )
    // 确认成功后弹窗异步关闭
    await waitFor(() => expect(modalClosed()).toBe(true))
  })

  it('取消确认弹窗不提交', async () => {
    await openConfirmModal()
    fireEvent.click(screen.getByRole('button', { name: /取\s*消/ }))
    await waitFor(() => expect(modalClosed()).toBe(true))
    expect(usersApi.setUserRoles).not.toHaveBeenCalled()
  })

  it('提交失败时弹窗保持打开，提示错误并可重试', async () => {
    await openConfirmModal()
    vi.mocked(usersApi.setUserRoles).mockRejectedValueOnce(new Error('denied'))
    fireEvent.click(screen.getByRole('button', { name: '确认变更' }))
    // 失败后错误提示出现，弹窗保持打开（上下文不丢）
    await waitFor(() => expect(message.error).toHaveBeenCalledWith('请求失败，请稍后重试'))
    expect(screen.getByText('确认变更角色？')).toBeInTheDocument()
    // loading 复位后可重试：再次确认以成功 mock 提交
    await waitFor(() => {
      const okBtn = screen.getByRole('button', { name: '确认变更' })
      expect(okBtn).not.toHaveClass('ant-btn-loading')
    })
    fireEvent.click(screen.getByRole('button', { name: '确认变更' }))
    await waitFor(() => expect(usersApi.setUserRoles).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(modalClosed()).toBe(true))
  })

  it('清空全部角色被拦截并提示，不提交', async () => {
    renderPage()
    await openRowSelect()
    // antd multiple Select：点击已选中 option 即取消选中，唯一角色被取消即清空
    fireEvent.click(await screen.findByText('开发（只读 + 基础操作）'))
    await waitFor(() => expect(message.warning).toHaveBeenCalledWith('至少保留一个角色'))
    // 清空被拦截，确认弹窗未打开，不存在提交路径
    expect(screen.queryByText('确认变更角色？')).not.toBeInTheDocument()
    expect(usersApi.setUserRoles).not.toHaveBeenCalled()
  })
})

describe('用户列表加载失败错误态', () => {
  it('接口失败展示错误告警与重试入口，重试后恢复用户列表', async () => {
    vi.mocked(usersApi.listUsers).mockRejectedValueOnce(new Error('network down'))
    renderPage()
    expect(await screen.findByText('用户列表加载失败')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }))
    expect(await screen.findByText('alice')).toBeInTheDocument()
  })
})
