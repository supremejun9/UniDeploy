import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import NotFoundPage from './NotFoundPage'

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/missing" element={<NotFoundPage />} />
        <Route path="/dashboard" element={<div>仪表盘</div>} />
      </Routes>
    </MemoryRouter>,
  )
}

describe('NotFoundPage', () => {
  it('渲染 404 渐变字与返回按钮', () => {
    renderAt('/missing')
    expect(screen.getByTestId('notfound-404')).toBeInTheDocument()
    expect(screen.getByText('页面不存在或已被移动')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '返回首页' })).toBeInTheDocument()
  })

  it('返回首页走 SPA 跳转，不触发整页刷新', async () => {
    renderAt('/missing')
    await userEvent.click(screen.getByRole('button', { name: '返回首页' }))
    expect(await screen.findByText('仪表盘')).toBeInTheDocument()
  })
})
