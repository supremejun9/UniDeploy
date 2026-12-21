import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import TakeoverPreviewPage from './TakeoverPreviewPage'
import { executeTakeover, previewTakeover } from '../../api/takeover'
import type { TakeoverPreviewItem } from '../../types/takeover'

vi.mock('../../api/takeover', () => ({
  previewTakeover: vi.fn(),
  executeTakeover: vi.fn(),
}))

function item(overrides: Partial<TakeoverPreviewItem>): TakeoverPreviewItem {
  return {
    app: 'app-a',
    namespace: 'kr-local',
    template: 'java-springboot',
    confidence: 0.9,
    chart_yaml: 'apiVersion: v2\nname: app-a\n',
    values_yaml: 'app:\n  name: app-a\nimage:\n  tag: "1.0"\n',
    meta_yaml: 'createdBy: admin\n',
    render_consistent: true,
    severity: 'none',
    diff: '',
    diff_details: [],
    ...overrides,
  }
}

function renderAt(search: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[`/takeover/preview${search}`]}>
        <Routes>
          <Route path="/takeover/preview" element={<TakeoverPreviewPage />} />
          <Route path="/takeover" element={<div>TAKEOVER-ROUTE</div>} />
          <Route path="/takeover/tasks/:id" element={<div>TASK-ROUTE</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
})

describe('预览页一致性标签', () => {
  it('渲染一致显示绿色标签，重大差异显示红色标签与差异详情', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({
      previews: [
        item({ app: 'consistent-app', render_consistent: true, severity: 'none' }),
        item({
          app: 'major-app',
          render_consistent: false,
          severity: 'major',
          diff: '--- existing\n+++ rendered\n- old\n+ new\n',
          diff_details: [
            { path: 'spec.template.spec.containers[0].stdin', existing: true, rendered: null },
          ],
        }),
      ],
    })
    renderAt('?env_id=env-1&apps=consistent-app,major-app')

    expect(await screen.findByText('渲染一致')).toBeInTheDocument()
    expect(await screen.findByText('有重大差异')).toBeInTheDocument()
    // 差异明细表展示字段路径
    expect(await screen.findByText(/stdin/)).toBeInTheDocument()
    // 三件套 Tab 存在
    expect(screen.getAllByText('values.yaml').length).toBe(2)
    expect(screen.getAllByText('Chart.yaml').length).toBe(2)
    expect(screen.getAllByText('meta.yaml').length).toBe(2)
  })

  it('轻微差异显示黄色标签', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({
      previews: [
        item({ app: 'minor-app', render_consistent: false, severity: 'minor', diff: '- a\n+ b\n' }),
      ],
    })
    renderAt('?env_id=env-1&apps=minor-app')
    expect(await screen.findByText('有轻微差异')).toBeInTheDocument()
  })

  it('单个应用可独立接管，全部接管携带全部应用', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({
      previews: [item({ app: 'app-a' }), item({ app: 'app-b' })],
    })
    vi.mocked(executeTakeover).mockResolvedValue({
      task_id: 'task-9',
      status: 'pending',
      total: 2,
      completed: 0,
    })
    renderAt('?env_id=env-1&apps=app-a,app-b')

    // 两个卡片各有一个「接管」按钮（共 2 个）+ 1 个全部接管
    const takeButtons = await screen.findAllByRole('button', { name: /^接\s?管$/ })
    expect(takeButtons).toHaveLength(2)

    // 全部接管 → 确认框 → 确认后执行并跳任务页
    await userEvent.click(screen.getByRole('button', { name: /全部接管/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('kr-local/app-a、kr-local/app-b')
    await userEvent.click(await screen.findByRole('button', { name: /开始接管/ }))

    expect(executeTakeover).toHaveBeenCalledWith('env-1', ['kr-local/app-a', 'kr-local/app-b'], {
      auto_sync: false,
      create_mr: false,
      commit_message: '',
      overwrite: false,
    })
    expect(await screen.findByText('TASK-ROUTE')).toBeInTheDocument()
  })

  it('取消返回接管页', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({ previews: [item({})] })
    renderAt('?env_id=env-1&apps=app-a')
    const cancelButtons = await screen.findAllByRole('button', { name: /取\s?消/ })
    await userEvent.click(cancelButtons[0])
    expect(await screen.findByText('TAKEOVER-ROUTE')).toBeInTheDocument()
  })

  it('缺少参数时提示返回接管页', () => {
    renderAt('')
    expect(screen.getByText(/缺少扫描参数/)).toBeInTheDocument()
  })

  it('S13：存在 major 差异的条目禁用「接管」按钮并从「全部接管」计数中剔除，给出修复指引', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({
      previews: [
        item({ app: 'ok-app', render_consistent: true, severity: 'none' }),
        item({
          app: 'major-app',
          render_consistent: false,
          severity: 'major',
          diff: '- a\n+ b\n',
        }),
      ],
    })
    renderAt('?env_id=env-1&apps=ok-app,major-app')

    // 全部接管计数仅计入 1 个可接管应用
    const allBtn = await screen.findByRole('button', { name: '全部接管（1）' })
    expect(allBtn).toBeEnabled()
    expect(screen.getByText(/共 1 个应用存在重大渲染差异（major），已禁用接管/)).toBeInTheDocument()
    expect(screen.getByText('存在重大渲染差异，已拦截接管')).toBeInTheDocument()

    // 两个单卡「接管」按钮中：ok-app 可点，major-app 禁用
    const takeButtons = screen.getAllByRole('button', { name: /^接\s?管$/ })
    expect(takeButtons).toHaveLength(2)
    expect(takeButtons[0]).toBeEnabled()
    expect(takeButtons[1]).toBeDisabled()

    // 点「全部接管（1）」弹出的确认框仅含 ok-app，不含 major-app
    await userEvent.click(allBtn)
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('kr-local/ok-app')
    expect(dialog.textContent).not.toContain('kr-local/major-app')
  })
})
