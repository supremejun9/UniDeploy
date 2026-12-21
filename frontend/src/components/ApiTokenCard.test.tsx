import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ApiToken } from '../api/tokens'
import ApiTokenCard from './ApiTokenCard'
import { createToken, deleteToken, listTokens } from '../api/tokens'

vi.mock('../api/tokens', () => ({
  listTokens: vi.fn(),
  createToken: vi.fn(),
  deleteToken: vi.fn(),
}))

// jsdom 不派发 CSS transitionend，rc-motion 弹层动画期间元素保持 pointer-events:none；
// userEvent 会拒绝此类点击，弹层内元素（Select 下拉/Popconfirm 弹层）改用 fireEvent 直接派发

function makeToken(overrides: Partial<ApiToken> = {}): ApiToken {
  return {
    id: 't1',
    name: 'CI 流水线',
    prefix: 'unid_abcdef12',
    scopes: ['read'],
    last_used_at: null,
    expires_at: null,
    created_at: '2026-09-11T00:00:00Z',
    updated_at: '2026-09-11T00:00:00Z',
    ...overrides,
  }
}

function renderCard() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ApiTokenCard />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listTokens).mockResolvedValue([makeToken()] as never)
})

async function openCreateModal(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: /新建 Token/ }))
  const nameInput = await screen.findByPlaceholderText('例如：CI 流水线')
  await user.type(nameInput, 'CI 流水线')
  // antd Select 打开下拉依赖 mousedown；placeholder 渲染在 selection 容器 div 内
  fireEvent.mouseDown(await screen.findByText('选择权限范围'))
  fireEvent.click(await screen.findByText('read（全部查询接口）'))
}

describe('ApiTokenCard', () => {
  it('渲染 Token 列表（名称/前缀/scope）与删除入口', async () => {
    renderCard()
    expect(await screen.findByText('CI 流水线')).toBeInTheDocument()
    expect(screen.getByText('unid_abcdef12…')).toBeInTheDocument()
    expect(screen.getByText('read')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /删\s*除/ })).toBeInTheDocument()
  })

  it('创建成功后明文 token 仅展示一次，关闭后不可再查看', async () => {
    const user = userEvent.setup()
    vi.mocked(createToken).mockResolvedValue({
      token: makeToken({ id: 't2' }),
      secret: 'unid_fresh_secret_value',
    } as never)
    renderCard()
    await openCreateModal(user)

    await user.click(screen.getByRole('button', { name: /创 建/ }))

    // 明文一次性展示
    const secretInput = await screen.findByDisplayValue('unid_fresh_secret_value')
    expect(secretInput).toHaveAttribute('readonly')
    expect(screen.getByText(/仅显示这一次/)).toBeInTheDocument()

    // 关闭弹窗后明文不再可见（jsdom 下离开动画不结束，DOM 会保留但已隐藏）
    await user.click(screen.getByRole('button', { name: /我已保存，关闭/ }))
    await waitFor(() =>
      expect(screen.getByDisplayValue('unid_fresh_secret_value')).not.toBeVisible(),
    )
    expect(vi.mocked(createToken).mock.calls[0]?.[0]).toEqual({
      name: 'CI 流水线',
      scopes: ['read'],
    })
    // antd 弹层动画 + userEvent 逐键输入在全量并发跑时 CPU 争抢可达 6s+，30s 防超时 flaky
  }, 30000)

  it('删除需二次确认，确认后调用删除接口', async () => {
    const user = userEvent.setup()
    vi.mocked(deleteToken).mockResolvedValue(undefined as never)
    renderCard()
    await screen.findByText('CI 流水线')

    // 行内「删除」按钮打开 Popconfirm
    await user.click(screen.getByRole('button', { name: /删\s*除/ }))
    // Popconfirm 弹层内的确认按钮（共两个「删除」按钮时，第二个是弹层的）
    const confirmButtons = await screen.findAllByRole('button', { name: /删\s*除/ })
    expect(confirmButtons.length).toBe(2)
    fireEvent.click(confirmButtons[1])

    // useMutation 会给 mutationFn 附加执行上下文作为第二参数，只断言首参
    await waitFor(() =>
      expect(vi.mocked(deleteToken).mock.calls[0]?.[0]).toBe('t1'),
    )
  }, 30000)

  it('复制按钮将明文写入剪贴板', async () => {
    const user = userEvent.setup()
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    })
    vi.mocked(createToken).mockResolvedValue({
      token: makeToken(),
      secret: 'unid_copy_me',
    } as never)
    renderCard()
    await openCreateModal(user)
    await user.click(screen.getByRole('button', { name: /创 建/ }))
    await screen.findByDisplayValue('unid_copy_me')
    await user.click(screen.getByRole('button', { name: /复制/ }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('unid_copy_me'))
  }, 30000)

  it('空列表展示空态', async () => {
    vi.mocked(listTokens).mockResolvedValue([] as never)
    renderCard()
    expect(await screen.findByText('暂无 Token')).toBeInTheDocument()
    const table = screen.getByRole('table')
    expect(within(table).queryByRole('button', { name: /删 除/ })).not.toBeInTheDocument()
  })
})
