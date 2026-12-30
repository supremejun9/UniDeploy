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

    // 切换 Hero 交互沙盘阶段与暂停轮播控制
    const sandbox = screen.getByTestId('home-delivery-sandbox')
    await user.click(within(sandbox).getByRole('tab', { name: /03 波次发布/ }))
    expect(within(sandbox).getByText(/多服务「先构建再按波次发」/)).toBeInTheDocument()
    await user.click(within(sandbox).getByRole('button', { name: '暂停自动轮播' }))
    expect(within(sandbox).getByRole('button', { name: '开启自动轮播' })).toBeInTheDocument()

    // 切换 krusty 安全门禁实验室至拦截场景
    await user.click(screen.getByText('秒级拦截明文 Secret 与 503 空转'))
    expect(screen.getByText(/BLOCKED · 0.8ms 写入前硬拦截/)).toBeInTheDocument()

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

  it('/docs 支持结构化参数表、小节级精准检索直达与章节切换', async () => {
    const user = userEvent.setup()
    const { container } = render(
      <MemoryRouter initialEntries={['/docs']}>
        <Routes>
          <Route path="/docs" element={<DocsPage />} />
          <Route path="/docs/:slug" element={<DocsPage />} />
        </Routes>
      </MemoryRouter>,
    )

    expect(screen.getByRole('heading', { name: '快速开始、核心概念与角色分工' })).toBeInTheDocument()
    expect(container.querySelectorAll('.ud-docs-table').length).toBeGreaterThan(0)
    expect(container.querySelectorAll('.ud-docs-steps').length).toBeGreaterThan(0)

    // 切换至存量纳管章节
    const sidebar = screen.getByLabelText('文档目录')
    await user.click(within(sidebar).getByRole('button', { name: /存量纳管/ }))
    expect(
      await screen.findByRole('heading', { name: '存量业务 0 重启批量纳管、漂移回填与无损退场手册' }),
    ).toBeInTheDocument()

    // 搜索参数关键词触发小节级直达命中列表并点击跳转
    const searchInput = within(sidebar).getByPlaceholderText(/检索文档关键词/)
    await user.type(searchInput, 'TRUSTED_PROXIES')
    expect(within(sidebar).getByText(/命中具体小节/)).toBeInTheDocument()
    expect(within(sidebar).queryByRole('button', { name: /存量纳管/ })).not.toBeInTheDocument()

    const hitButtons = container.querySelectorAll('.ud-docs-hit-item')
    expect(hitButtons.length).toBeGreaterThan(0)
    await user.click(hitButtons[0] as HTMLElement)
    expect(
      await screen.findByRole('heading', { name: '平台一键部署、纯内网离线装机、备份恢复与升级' }),
    ).toBeInTheDocument()
  })
})
