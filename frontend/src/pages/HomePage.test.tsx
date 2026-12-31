import { beforeEach, describe, expect, it } from 'vitest'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import HomePage from './HomePage'
import DocsPage from './DocsPage'
import { useAuthStore } from '../stores/authStore'

describe('HomePage & DocsPage 旗舰官网与 Mintlify 文档中心', () => {
  beforeEach(() => {
    useAuthStore.getState().logout()
  })

  it('未登录访问 /home 展示旗舰主屏、实景工作台切换、门禁实验室与多标签 CLI 切换', async () => {
    const user = userEvent.setup()
    render(
      <MemoryRouter initialEntries={['/home']}>
        <Routes>
          <Route path="/home" element={<HomePage />} />
          <Route path="/docs/*" element={<DocsPage />} />
        </Routes>
      </MemoryRouter>,
    )

    expect(screen.getByText(/让每一次云原生发布/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /控制台登录/ })).toBeInTheDocument()

    // 切换实景工作台视图（含 DevSecOps 与存量纳管）与暂停自动演练
    const workbench = screen.getByTestId('home-delivery-sandbox')
    await user.click(within(workbench).getByRole('tab', { name: /DevSecOps 扫描/ }))
    expect(within(workbench).getByText(/11 节点原生 DAG 安全扫描/)).toBeInTheDocument()
    await user.click(within(workbench).getByRole('tab', { name: /存量 0 重启纳管/ }))
    expect(within(workbench).getByText(/已原地收编存量工作负载/)).toBeInTheDocument()
    await user.click(within(workbench).getByRole('button', { name: '暂停自动轮播' }))
    expect(within(workbench).getByRole('button', { name: '开启自动轮播' })).toBeInTheDocument()

    // 切换架构视图至 DevSecOps 安全扫描流
    await user.click(screen.getByRole('tab', { name: 'DevSecOps 安全扫描流' }))
    expect(screen.getByText(/墨菲 SCA ∥ CodeQL 审计/)).toBeInTheDocument()

    // 切换 krusty 安全门禁实验室至拦截场景
    await user.click(screen.getByRole('tab', { name: /阻断明文 Secret 与 503 空转/ }))
    expect(screen.getByText(/BLOCKED · 0.8ms 写入前硬拦截/)).toBeInTheDocument()

    // 切换角色视角与多标签 CLI 代码块至纯内网离线交付
    await user.click(screen.getByRole('tab', { name: 'SRE / 发布运维' }))
    expect(screen.getByText(/批量 0 重启纳管存量集群/)).toBeInTheDocument()

    await user.click(screen.getByRole('tab', { name: '纯内网离线交付' }))
    expect(screen.getAllByText(/offline-bundle/).length).toBeGreaterThanOrEqual(1)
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

  it('/docs 支持快速导览卡片、语法高亮代码块、参数表、小节直达检索与 ⌘K 搜索弹窗', async () => {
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
    expect(screen.getByTestId('doc-visual-gitops-arch')).toBeInTheDocument()
    expect(container.querySelectorAll('.ud-docs-table').length).toBeGreaterThan(0)
    expect(container.querySelectorAll('.ud-docs-steps').length).toBeGreaterThan(0)
    expect(container.querySelectorAll('.ud-docs-qcard').length).toBeGreaterThan(0)

    // 切换至发布与组合发版单章节，验证失败熔断交互动图
    const sidebar = screen.getByLabelText('文档目录')
    await user.click(within(sidebar).getByRole('button', { name: /发版、金丝雀与发版单/ }))
    expect(await screen.findByTestId('doc-visual-train')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '模拟构建失败熔断' }))
    expect(screen.getByText(/熔断保护已触发/)).toBeInTheDocument()

    // 切换至存量纳管章节
    await user.click(within(sidebar).getByRole('button', { name: /存量纳管/ }))
    expect(
      await screen.findByRole('heading', { name: '存量业务 0 重启批量纳管、漂移回填与无损退场手册' }),
    ).toBeInTheDocument()

    // 搜索参数关键词触发小节级直达并点击跳转
    const searchInput = within(sidebar).getByPlaceholderText(/检索文档或参数/)
    await user.type(searchInput, 'TRUSTED_PROXIES')
    expect(within(sidebar).getByText(/命中具体小节/)).toBeInTheDocument()

    const hitButtons = container.querySelectorAll('.ud-docs-hit-btn')
    expect(hitButtons.length).toBeGreaterThan(0)
    await user.click(hitButtons[0] as HTMLElement)
    expect(
      await screen.findByRole('heading', { name: '平台一键部署、纯内网离线装机、备份恢复与升级' }),
    ).toBeInTheDocument()

    // 打开顶部 ⌘K 聚光灯搜索弹窗并检索
    await user.click(screen.getByRole('button', { name: '打开文档搜索' }))
    const dialog = screen.getByRole('dialog', { name: '文档快速搜索' })
    await user.type(within(dialog).getByPlaceholderText(/搜索章节/), 'HMAC')
    expect(within(dialog).getByText(/排障字典与 API\/Webhook/)).toBeInTheDocument()
  })
})
