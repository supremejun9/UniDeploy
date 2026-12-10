import { act } from '@testing-library/react'
import { describe, expect, it, vi, beforeEach } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import PipelineDagEditorPage from './PipelineDagEditorPage'

// 面包屑应用名回退查询：测试桩返回空列表，页面不发起真实请求
vi.mock('../api/pipelines', async (original) => ({
  ...(await original<typeof import('../api/pipelines')>()),
  listPipelineRuns: vi.fn().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 1 }),
}))

// 编辑器替身：仅捕获 onDirtyChange/onBack，隔离画布与数据依赖
let editorProps: { onDirtyChange?: (d: boolean) => void; onBack?: () => void } = {}
vi.mock('../components/pipeline/editor/PipelineEditor', () => ({
  default: (props: typeof editorProps) => {
    editorProps = props
    return <div data-testid="editor-stub" />
  },
}))

function renderPage() {
  const router = createMemoryRouter(
    [
      { path: '/pipelines/:pipelineId/edit', element: <PipelineDagEditorPage /> },
      { path: '/elsewhere', element: <div data-testid="elsewhere">elsewhere</div> },
    ],
    // 预置一条历史：保证「返回」(navigate(-1)) 有可回退目标
    { initialEntries: ['/elsewhere', '/pipelines/p1/edit'], initialIndex: 1 },
  )
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  return router
}

/** Modal.confirm 的标题同时渲染于 header 与 confirm body 两处节点，按 confirm 侧选择器精确定位 */
const findConfirm = () => screen.findByText('有未保存的修改', { selector: '.ant-modal-confirm-title' })
const queryConfirm = () => screen.queryByText('有未保存的修改', { selector: '.ant-modal-confirm-title' })

beforeEach(() => {
  vi.clearAllMocks()
  editorProps = {}
})

describe('PipelineDagEditorPage dirty 离开拦截', () => {
  it('非 dirty 时返回/跳转不经确认，直接离开', async () => {
    const router = renderPage()
    expect(await screen.findByTestId('editor-stub')).toBeInTheDocument()
    await router.navigate('/elsewhere')
    expect(await screen.findByTestId('elsewhere')).toBeInTheDocument()
    expect(queryConfirm()).not.toBeInTheDocument()
  })

  it('dirty 时路由跳转被拦截：确认「离开」后放行导航', async () => {
    const router = renderPage()
    await screen.findByTestId('editor-stub')
    // 编辑器上报 dirty（act 内 flush state）
    act(() => editorProps.onDirtyChange!(true))
    await router.navigate('/elsewhere')
    expect(await findConfirm()).toBeInTheDocument()
    expect(screen.queryByTestId('elsewhere')).not.toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: /离 开|离开/ }))
    await waitFor(() => expect(screen.getByTestId('elsewhere')).toBeInTheDocument())
  })

  it('dirty 时路由跳转被拦截：点「继续编辑」留在当前页', async () => {
    const router = renderPage()
    await screen.findByTestId('editor-stub')
    act(() => editorProps.onDirtyChange!(true))
    await router.navigate('/elsewhere')
    expect(await findConfirm()).toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: /继续编辑|继 续 编 辑/ }))
    await waitFor(() => expect(queryConfirm()).not.toBeInTheDocument())
    expect(screen.queryByTestId('elsewhere')).not.toBeInTheDocument()
    expect(screen.getByTestId('editor-stub')).toBeInTheDocument()
  })

  it('返回按钮走 onBack（navigate(-1)），dirty 时同样被拦截确认', async () => {
    renderPage()
    await screen.findByTestId('editor-stub')
    expect(editorProps.onBack).toBeTypeOf('function')
    act(() => editorProps.onDirtyChange!(true))
    // 返回 = navigate(-1) → 回到预置的 /elsewhere，被 blocker 拦下弹确认
    editorProps.onBack!()
    expect(await findConfirm()).toBeInTheDocument()
    expect(screen.queryByTestId('elsewhere')).not.toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: /离 开|离开/ }))
    await waitFor(() => expect(screen.getByTestId('elsewhere')).toBeInTheDocument())
  })
})
