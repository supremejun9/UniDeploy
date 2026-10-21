import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { AxiosError } from 'axios'
import LoginPage from './LoginPage'
import { login, fetchPublicConfig } from '../api/auth'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'

vi.mock('../api/auth', () => ({
  login: vi.fn(),
  oauth2LoginURL: 'https://sso.example.com/oauth2/v1/authorize',
  fetchPublicConfig: vi.fn(),
}))

function LocationProbe() {
  const location = useLocation()
  return <span data-testid="loc">{location.pathname}</span>
}

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/login']}>
        <LoginPage />
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('LoginPage', () => {
  it('每次进入默认浅色，仍可手动切换深色', async () => {
    useThemeStore.setState({ mode: 'dark' })
    localStorage.setItem('ud.theme-mode', 'dark')
    const first = renderPage()
    expect(useThemeStore.getState().mode).toBe('light')
    await userEvent.click(screen.getByRole('button', { name: '切换到深色模式' }))
    expect(useThemeStore.getState().mode).toBe('dark')
    first.unmount()
    renderPage()
    expect(useThemeStore.getState().mode).toBe('light')
    expect(localStorage.getItem('ud.theme-mode')).toBe('light')
  })
  beforeEach(() => {
    vi.mocked(fetchPublicConfig).mockResolvedValue({ oauth2_enabled: false } as never)
    useAuthStore.setState({ user: null, permissions: null })
  })

  it('渲染品牌区与表单', () => {
    renderPage()
    expect(screen.getByText('UniDeploy')).toBeInTheDocument()
    expect(screen.getByText(/让每一次发布/)).toBeInTheDocument()
    expect(screen.getByPlaceholderText('用户名')).toBeInTheDocument()
    expect(screen.getByPlaceholderText('密码')).toBeInTheDocument()
  })

  it('空提交显示校验错误且不调登录', async () => {
    renderPage()
    await userEvent.click(screen.getByRole('button', { name: /登\s*录/ }))
    await waitFor(() => expect(screen.getAllByText('请输入用户名').length).toBeGreaterThan(0))
    expect(vi.mocked(login)).not.toHaveBeenCalled()
  })

  it('登录成功后记录会话并跳转仪表盘', async () => {
    vi.mocked(login).mockResolvedValue({
      user: { id: '1', username: 'admin', email: 'a@b.c', role: 'admin' },
      permissions: [],
    } as never)
    renderPage()
    await userEvent.type(screen.getByPlaceholderText('用户名'), 'admin')
    await userEvent.type(screen.getByPlaceholderText('密码'), 'admin123')
    await userEvent.click(screen.getByRole('button', { name: /登\s*录/ }))
    await waitFor(() => expect(useAuthStore.getState().user?.username).toBe('admin'))
    await waitFor(() => expect(screen.getByTestId('loc')).toHaveTextContent('/dashboard'), {
      timeout: 3000,
    })
  })

  it('登录失败展示后端错误信息', async () => {
    // extractErrorMessage 只透出 AxiosError 响应体里的 message（与真实后端 401 信封一致）
    vi.mocked(login).mockRejectedValue(
      new AxiosError('Request failed', 'ERR_BAD_REQUEST', undefined, undefined, {
        data: { code: 401, message: '用户名或密码错误' },
      } as never),
    )
    renderPage()
    await userEvent.type(screen.getByPlaceholderText('用户名'), 'admin')
    await userEvent.type(screen.getByPlaceholderText('密码'), 'wrong')
    await userEvent.click(screen.getByRole('button', { name: /登\s*录/ }))
    await waitFor(() => expect(screen.getByText('用户名或密码错误')).toBeInTheDocument())
  })

  it('oauth2_enabled 时显示 SSO 入口', async () => {
    vi.mocked(fetchPublicConfig).mockResolvedValue({ oauth2_enabled: true } as never)
    renderPage()
    await waitFor(() =>
      expect(screen.getByRole('link', { name: /企业 SSO/ })).toBeInTheDocument(),
    )
  })
})
