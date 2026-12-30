import { beforeEach, describe, expect, it } from 'vitest'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import HomePage from './HomePage'
import DocsPage from './DocsPage'
import { useAuthStore } from '../stores/authStore'

describe('HomePage & DocsPage 门户与文档中心', () => {
  beforeEach(() => {
    useAuthStore.getState().logout()
  })

  it('未登录访问 /home 展示旗舰主屏、登录入口、交付演练切换与 CLI 切换', async () => {
    const user = userEvent.setup()
    render(
      <MemoryRouter initialEntries={['/home']}>
        <Routes>
          <Route path="/home" element={<HomePage />} />
          <Route path="/docs/*" element={<DocsPage />} />
        </Routes>
      </MemoryRouter>,
    )

    expect(screen.getByText(/把确定性交付给每一次发布/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /控制台登录/ })).toBeInTheDocument()

    // 切换 Hero 交互沙盘阶段
    const sandbox = screen.getByTestId('home-delivery-sandbox')
    await user.click(within(sandbox).getByRole('tab', { name: '03 波次发布' }))
    expect(within(sandbox).getByText(/多服务「先构建再按波次发」/)).toBeInTheDocument()

    // 切换一键部署终端到离线交付
    await user.click(screen.getByText('纯内网离线交付'))
    expect(screen.getByText(/offline-bundle/)).toBeInTheDocument()
  })

  it('已登录访问 /home 自动切换为「进入控制台」并展示用户名', () => {
    useAuthStore.getState().setAuth({ id: 'u1', username: 'alice', email: 'a@b.c', role: 'admin' })
    render(
      <MemoryRouter initialEntries={['/home']}>
        <Routes>
          <Route path="/home" element={<HomePage />} />
        </Routes>
      </MemoryRouter>,
    )

    expect(screen.getAllByRole('button', { name: /进入控制台/ }).length).toBeGreaterThanOrEqual(1)
    expect(screen.getByText('alice')).toBeInTheDocument()
  })

  it('/docs 支持全文检索过滤章节与切换章节内容', async () => {
    const user = userEvent.setup()
    render(
      <MemoryRouter initialEntries={['/docs']}>
        <Routes>
          <Route path="/docs" element={<DocsPage />} />
          <Route path="/docs/:slug" element={<DocsPage />} />
        </Routes>
      </MemoryRouter>,
    )

    expect(screen.getByRole('heading', { name: '快速开始与平台总览' })).toBeInTheDocument()

    // 切换至存量纳管章节
    await user.click(screen.getByRole('button', { name: /存量纳管/ }))
    expect(await screen.findByRole('heading', { name: '存量业务 0 重启批量纳管' })).toBeInTheDocument()

    // 搜索关键词过滤
    const sidebar = screen.getByLabelText('文档目录')
    const searchInput = within(sidebar).getByPlaceholderText(/检索文档关键词/)
    await user.type(searchInput, 'unideployctl')
    expect(within(sidebar).getByRole('button', { name: /部署与运维/ })).toBeInTheDocument()
    expect(within(sidebar).queryByRole('button', { name: /存量纳管/ })).not.toBeInTheDocument()
  })
})
