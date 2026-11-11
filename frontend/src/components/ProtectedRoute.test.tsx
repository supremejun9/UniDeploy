import { describe, expect, it, beforeEach } from 'vitest'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { render, screen } from '@testing-library/react'
import ProtectedRoute from './ProtectedRoute'
import { useAuthStore } from '../stores/authStore'

const user = { id: 'u1', username: 'root', email: 'r@a.b', role: 'admin' as const }

function renderAt(initial: string) {
  return render(
    <MemoryRouter initialEntries={[initial]}>
      <Routes>
        <Route path="/login" element={<div>登录页</div>} />
        <Route element={<ProtectedRoute />}>
          <Route path="/dashboard" element={<div>仪表盘</div>} />
        </Route>
      </Routes>
    </MemoryRouter>,
  )
}

describe('ProtectedRoute', () => {
  beforeEach(() => {
    useAuthStore.getState().logout()
  })

  it('未登录重定向登录页（replace）', () => {
    renderAt('/dashboard')
    expect(screen.getByText('登录页')).toBeInTheDocument()
    expect(screen.queryByText('仪表盘')).not.toBeInTheDocument()
  })

  it('已登录渲染子路由', () => {
    useAuthStore.getState().setAuth(user)
    renderAt('/dashboard')
    expect(screen.getByText('仪表盘')).toBeInTheDocument()
  })

  it('登出后再次渲染即被守卫拦截', () => {
    useAuthStore.getState().setAuth(user)
    const { unmount } = renderAt('/dashboard')
    expect(screen.getByText('仪表盘')).toBeInTheDocument()
    unmount()

    useAuthStore.getState().logout()
    renderAt('/dashboard')
    expect(screen.getByText('登录页')).toBeInTheDocument()
  })
})
