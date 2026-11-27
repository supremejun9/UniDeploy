import { describe, expect, it, vi, beforeEach } from 'vitest'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import OAuthCallbackPage from './OAuthCallbackPage'
import { fetchProfile } from '../api/auth'
import { useAuthStore } from '../stores/authStore'

vi.mock('../api/auth', () => ({
  fetchProfile: vi.fn(),
}))

const mockedProfile = vi.mocked(fetchProfile)

function renderAt(initial: string) {
  return render(
    <MemoryRouter initialEntries={[initial]}>
      <Routes>
        <Route path="/oauth/callback" element={<OAuthCallbackPage />} />
        <Route path="/dashboard" element={<div>仪表盘</div>} />
        <Route path="/login" element={<div>登录页</div>} />
      </Routes>
    </MemoryRouter>,
  )
}

// 组件从 window.location.hash 解析回调 fragment
function setFragment(fragment: string) {
  window.location.hash = fragment
}

beforeEach(() => {
  useAuthStore.getState().logout()
  mockedProfile.mockReset()
  setFragment('')
})

describe('OAuthCallbackPage', () => {
  it('回调携带 error 时显示失败告警', async () => {
    setFragment('#error=access_denied')
    renderAt('/oauth/callback')
    expect(await screen.findByText('SSO 登录失败')).toBeInTheDocument()
    expect(screen.getByText('access_denied')).toBeInTheDocument()
    expect(window.location.hash).toBe('')
    // 失败路径不调用 profile
    expect(mockedProfile).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: '返回登录' })).toBeInTheDocument()
  })

  it('失败后点击返回登录走 SPA 跳转', async () => {
    setFragment('#error=access_denied')
    renderAt('/oauth/callback')
    await userEvent.click(await screen.findByRole('button', { name: '返回登录' }))
    expect(await screen.findByText('登录页')).toBeInTheDocument()
  })

  it('成功路径：profile 落库并跳转仪表盘', async () => {
    mockedProfile.mockResolvedValue({
      user: { id: 'u1', username: 'sso', email: 's@a.b', role: 'admin' },
      permissions: ['deployments:create'],
    } as never)
    renderAt('/oauth/callback')
    await waitFor(() => expect(screen.getByText('仪表盘')).toBeInTheDocument())
    const state = useAuthStore.getState()
    expect(state.user?.username).toBe('sso')
    expect(state.permissions).toEqual(['deployments:create'])
  })

  it('忽略旧式 fragment 用户信息并从地址栏清除，用户以 profile 为准', async () => {
    setFragment('#user=' + encodeURIComponent(JSON.stringify({ id: 'evil', username: 'forged' })))
    mockedProfile.mockResolvedValue({
      user: { id: 'u2', username: 'fallback', email: 'f@a.b', role: 'developer' },
      permissions: null,
    } as never)
    renderAt('/oauth/callback')
    expect(window.location.hash).toBe('')
    await waitFor(() => expect(screen.getByText('仪表盘')).toBeInTheDocument())
    expect(useAuthStore.getState().user?.username).toBe('fallback')
  })

  it('profile 请求失败显示错误提示', async () => {
    mockedProfile.mockRejectedValue(new Error('network down'))
    renderAt('/oauth/callback')
    expect(await screen.findByText('SSO 登录失败')).toBeInTheDocument()
    expect(screen.getByText('登录成功但获取用户信息失败，请重试')).toBeInTheDocument()
  })
})
