import { describe, expect, it } from 'vitest'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { render, screen } from '@testing-library/react'
import { useAuthStore } from '../stores/authStore'
import PermRoute from './PermRoute'
import { PERM } from '../auth/permissions'

const admin = { id: 'u1', username: 'root', email: 'r@a.b', role: 'admin' as const }
const developer = { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' as const }

function renderAt(path: string, initial: string) {
  return render(
    <MemoryRouter initialEntries={[initial]}>
      <Routes>
        <Route path="/login" element={<div>登录页</div>} />
        <Route
          path={path}
          element={<PermRoute perm={PERM.UsersManage} />}
        >
          <Route index element={<div>用户管理页</div>} />
        </Route>
      </Routes>
    </MemoryRouter>,
  )
}

describe('PermRoute', () => {
  it('未登录跳转登录页', () => {
    useAuthStore.getState().logout()
    renderAt('/settings/users', '/settings/users')
    expect(screen.getByText('登录页')).toBeInTheDocument()
  })

  it('无权限显示 403', () => {
    useAuthStore.getState().setAuth(developer)
    renderAt('/settings/users', '/settings/users')
    expect(screen.getByText('403')).toBeInTheDocument()
  })

  it('有权限正常渲染子页面', () => {
    useAuthStore.getState().setAuth(admin)
    renderAt('/settings/users', '/settings/users')
    expect(screen.getByText('用户管理页')).toBeInTheDocument()
  })
})
