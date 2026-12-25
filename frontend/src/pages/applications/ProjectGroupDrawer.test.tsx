import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import ProjectGroupDrawer from './ProjectGroupDrawer'
import {
  addProjectGroupMember,
  createProjectGroup,
  deleteProjectGroup,
  listProjectGroupMembers,
  listProjectGroups,
  removeProjectGroupMember,
} from '../../api/projectGroups'
import { listUserOptions } from '../../api/users'
import { useAuthStore } from '../../stores/authStore'

vi.mock('../../api/projectGroups', () => ({
  listProjectGroups: vi.fn(),
  createProjectGroup: vi.fn(),
  updateProjectGroup: vi.fn(),
  deleteProjectGroup: vi.fn(),
  listProjectGroupMembers: vi.fn(),
  addProjectGroupMember: vi.fn(),
  removeProjectGroupMember: vi.fn(),
}))

vi.mock('../../api/users', () => ({
  listUserOptions: vi.fn(),
}))

const sampleGroups = [
  {
    id: 'pg-1',
    name: '电商交易域',
    code: 'trade',
    description: '订单与支付核心服务',
    application_count: 5,
    member_count: 2,
    created_at: '2026-10-01T00:00:00Z',
    updated_at: '2026-10-01T00:00:00Z',
  },
]

function renderDrawer() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ProjectGroupDrawer open onClose={() => {}} />
    </QueryClientProvider>,
  )
}

describe('ProjectGroupDrawer 项目组与成员继承管理', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
    useAuthStore.getState().setPermissions(['applications:view', 'applications:create', 'applications:edit'])
    vi.mocked(listProjectGroups).mockResolvedValue(sampleGroups)
    vi.mocked(listProjectGroupMembers).mockResolvedValue([
      {
        user_id: 'u2',
        username: 'bob',
        email: 'bob@example.com',
        role: 'owner',
        created_at: '2026-10-02T00:00:00Z',
      },
    ])
    vi.mocked(listUserOptions).mockResolvedValue([
      { id: 'u2', username: 'bob', email: 'bob@example.com' },
      { id: 'u3', username: 'alice', email: 'alice@example.com' },
    ])
    vi.mocked(createProjectGroup).mockResolvedValue({
      id: 'pg-2',
      name: '基础平台',
      code: 'infra',
      created_at: '2026-10-02T00:00:00Z',
      updated_at: '2026-10-02T00:00:00Z',
    })
    vi.mocked(deleteProjectGroup).mockResolvedValue(undefined)
    vi.mocked(addProjectGroupMember).mockResolvedValue({
      user_id: 'u3',
      username: 'alice',
      role: 'member',
      created_at: '2026-10-02T00:00:00Z',
    })
    vi.mocked(removeProjectGroupMember).mockResolvedValue(undefined)
  })

  it('展示项目组列表，新建项目组并明确删除不级联删应用', async () => {
    const user = userEvent.setup()
    renderDrawer()

    expect(await screen.findByText('电商交易域')).toBeInTheDocument()

    // 新建项目组
    await user.click(screen.getByRole('button', { name: /新建项目组/ }))
    const modalTitle = await screen.findByText('新建项目组', { selector: '.ant-modal-title' })
    const dialog = modalTitle.closest('.ant-modal') as HTMLElement
    await user.type(within(dialog).getByLabelText('项目组名称'), '基础平台')
    await user.type(within(dialog).getByLabelText('标识编码（可选）'), 'infra')
    await user.click(within(dialog).getByRole('button', { name: /创\s*建/ }))

    await waitFor(() =>
      expect(createProjectGroup).toHaveBeenCalledWith({
        name: '基础平台',
        code: 'infra',
        description: undefined,
      }),
    )

    // 删除确认提示「仅解除应用归属，绝不删除应用」
    await user.click(screen.getByRole('button', { name: '删除项目组-电商交易域' }))
    expect(await screen.findByText(/仅解除应用归属，绝不删除应用/)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '确认删除' }))
    await waitFor(() => expect(deleteProjectGroup).toHaveBeenCalledWith('pg-1'))
  })

  it('展开项目组成员区展示批量继承提示，并可从 /v1/users/options 添加成员', async () => {
    const user = userEvent.setup()
    renderDrawer()

    expect(await screen.findByText('电商交易域')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /成\s*员/ }))

    expect(await screen.findByText(/成员将自动批量继承该组下全部应用的权限/)).toBeInTheDocument()
    expect(await screen.findByText('bob')).toBeInTheDocument()

    const userSelect = screen.getByRole('combobox', { name: '选择要添加的组内成员' })
    fireEvent.mouseDown(userSelect)
    const option = await screen.findByText(/alice（alice@example.com）/)
    await user.click(option)

    await user.click(screen.getByRole('button', { name: /添加成员/ }))
    await waitFor(() =>
      expect(addProjectGroupMember).toHaveBeenCalledWith('pg-1', {
        user_id: 'u3',
        role: 'member',
      }),
    )
  })
})
