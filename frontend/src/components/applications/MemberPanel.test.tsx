import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import MemberPanel from './MemberPanel'
import {
  addApplicationMember,
  listApplicationMembers,
  removeApplicationMember,
} from '../../api/applications'
import { listUserOptions } from '../../api/users'
import { useAuthStore } from '../../stores/authStore'

vi.mock('../../api/applications', () => ({
  listApplicationMembers: vi.fn(),
  addApplicationMember: vi.fn(),
  removeApplicationMember: vi.fn(),
}))

vi.mock('../../api/users', () => ({
  listUserOptions: vi.fn(),
}))

function renderPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemberPanel applicationId="app-1" />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  // 普通开发者（非 admin），但是该应用的应用负责人（owner）
  useAuthStore
    .getState()
    .setAuth({ id: 'u-owner', username: 'alice', email: 'alice@example.com', role: 'developer' })
  useAuthStore.getState().setPermissions(['applications:view', 'applications:edit'])
  vi.mocked(listApplicationMembers).mockResolvedValue([
    {
      user_id: 'u-owner',
      username: 'alice',
      role: 'owner',
      created_at: '2026-12-01T00:00:00Z',
    },
  ])
  vi.mocked(listUserOptions).mockResolvedValue([
    { id: 'u-owner', username: 'alice', email: 'alice@example.com' },
    { id: 'u-bob', username: 'bob', email: 'bob@example.com' },
  ])
  vi.mocked(addApplicationMember).mockResolvedValue(undefined as never)
  vi.mocked(removeApplicationMember).mockResolvedValue(undefined)
})

describe('MemberPanel 自助成员搜索邀请', () => {
  it('非 admin 应用负责人（owner）使用 listUserOptions 搜索并添加成员，无需手输 UUID', async () => {
    const user = userEvent.setup()
    renderPanel()
    expect(await screen.findByText('应用负责人（owner）')).toBeInTheDocument()

    await user.click(await screen.findByRole('button', { name: /添加成员/ }))
    await waitFor(() => expect(listUserOptions).toHaveBeenCalled())
    expect(screen.queryByPlaceholderText(/UUID/i)).not.toBeInTheDocument()

    // 搜索并选择 bob
    const select = screen.getByRole('combobox', { name: '搜索并选择用户' })
    fireEvent.mouseDown(select)
    fireEvent.change(select, { target: { value: 'bob' } })
    await waitFor(() => expect(listUserOptions).toHaveBeenLastCalledWith('bob'))

    const option = await screen.findByText(/bob（bob@example\.com）/, {
      selector: '.ant-select-item-option-content',
    })
    await user.click(option)
    await user.click(screen.getByRole('button', { name: /^添\s*加$/ }))

    await waitFor(() =>
      expect(addApplicationMember).toHaveBeenCalledWith('app-1', {
        user_id: 'u-bob',
        role: 'member',
      }),
    )
  })

  it('唯一负责人禁用移除按钮，存在多位负责人时允许移除其他负责人', async () => {
    const user = userEvent.setup()
    const { unmount } = renderPanel()
    const soleRemoveBtn = await screen.findByRole('button', { name: /移除/ })
    expect(soleRemoveBtn).toBeDisabled()
    unmount()

    vi.mocked(listApplicationMembers).mockResolvedValue([
      {
        user_id: 'u-owner',
        username: 'alice',
        role: 'owner',
        created_at: '2026-12-01T00:00:00Z',
      },
      {
        user_id: 'u-bob',
        username: 'bob',
        role: 'owner',
        created_at: '2026-12-02T00:00:00Z',
      },
    ])
    renderPanel()
    const removeButtons = await screen.findAllByRole('button', { name: /移除/ })
    expect(removeButtons).toHaveLength(2)
    expect(removeButtons[0]).toBeEnabled()
    expect(removeButtons[1]).toBeEnabled()

    await user.click(removeButtons[1])
    await user.click(await screen.findByRole('button', { name: /确\s*定|OK/i }))
    await waitFor(() => expect(removeApplicationMember).toHaveBeenCalledWith('app-1', 'u-bob'))
  })
})
