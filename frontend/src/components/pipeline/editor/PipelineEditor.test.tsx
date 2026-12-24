import { describe, expect, it, vi, beforeEach } from 'vitest'
import { act, render, screen, waitFor, fireEvent } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PipelineEditor, { extractNodeFromWarning, type PipelineEditorProps } from './PipelineEditor'
import { savePipelineNodes, listPipelineNodes, triggerPipelineBuild, listPipelineRuns } from '../../../api/pipelines'
import { listEnvironments } from '../../../api/environments'
import { useAuthStore } from '../../../stores/authStore'
import { localXOfCol } from './stageModel'
import type { PipelineNodeDef, PipelineRun } from '../../../types/pipeline'
import type { Environment } from '../../../types/environment'

vi.mock('../../../api/pipelines', async (original) => ({
  ...(await original<typeof import('../../../api/pipelines')>()),
  listPipelineNodes: vi.fn(),
  savePipelineNodes: vi.fn(),
  triggerPipelineBuild: vi.fn(),
  listPipelineRuns: vi.fn(),
}))
vi.mock('../../../api/environments', () => ({ listEnvironments: vi.fn() }))

function def(partial: Partial<PipelineNodeDef>): PipelineNodeDef {
  return {
    id: 'node-id',
    pipeline_id: 'pipe-1',
    node_name: 'shell-1',
    node_type: 'shell',
    config: {},
    depends_on: [],
    timeout_seconds: null,
    position_x: 0,
    position_y: 0,
    created_at: '',
    updated_at: '',
    ...partial,
  }
}

function nodeCard(id: string): HTMLElement {
  const el = document.querySelector<HTMLElement>(`[data-testid="dag-editor-node"][data-node-id="${id}"]`)
  expect(el, `node card ${id} not found`).not.toBeNull()
  return el!
}

function colNodeIds(colIdx: number): string[] {
  const col = screen.getByTestId(`topo-col-${colIdx}`)
  return Array.from(col.querySelectorAll<HTMLElement>('[data-testid="dag-editor-node"]')).map(
    (el) => el.dataset.nodeId ?? '',
  )
}

function show(props?: Partial<PipelineEditorProps>) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const editor = (overrides?: Partial<PipelineEditorProps>) => (
    <QueryClientProvider client={client}>
      <PipelineEditor pipelineId="pipe-1" applicationName="demo" {...props} {...overrides} />
    </QueryClientProvider>
  )
  const { rerender } = render(editor())
  return { client, changePipeline: (pipelineId: string) => rerender(editor({ pipelineId })) }
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listEnvironments).mockResolvedValue([])
  useAuthStore.getState().setAuth({ id: 'u1', username: 'owner', email: '', role: 'developer' })
  useAuthStore.getState().setPermissions(['pipelines:view', 'pipelines:configure', 'pipelines:trigger'])
})

describe('PipelineEditor 自动拓扑横排画布（方案 A）', () => {
  it('串行依赖自动从左到右拆分为横向多列，不再挤在同一竖列', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'clone-1', node_type: 'git_clone', config: { stage_name: '默认阶段' } }),
      def({ node_name: 'test-1', node_type: 'shell', config: { stage_name: '默认阶段' }, depends_on: ['clone-1'] }),
      def({ node_name: 'build-1', node_type: 'buildkit', config: { stage_name: '默认阶段' }, depends_on: ['test-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(colNodeIds(0)).toEqual(['clone-1'])
    expect(colNodeIds(1)).toEqual(['test-1'])
    expect(colNodeIds(2)).toEqual(['build-1'])
    expect(screen.getByTestId('editor-draft-status')).toHaveTextContent('已保存 · 3 步 · 3 节点')
  })

  it('同层并行分支自动对齐在同一列并展示并行计数徽标', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'clone-1', node_type: 'git_clone' }),
      def({ node_name: 'test-1', node_type: 'shell', depends_on: ['clone-1'] }),
      def({ node_name: 'lint-1', node_type: 'shell', depends_on: ['clone-1'] }),
      def({ node_name: 'build-1', node_type: 'buildkit', depends_on: ['test-1', 'lint-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(colNodeIds(0)).toEqual(['clone-1'])
    expect(colNodeIds(1)).toEqual(['test-1', 'lint-1'])
    expect(colNodeIds(2)).toEqual(['build-1'])
    expect(screen.getByTestId('topo-col-1')).toHaveTextContent('并行 ×2')
    expect(nodeCard('build-1')).toHaveTextContent('汇聚：test-1 + lint-1')
  })

  it('保存：自动同步拓扑步骤名（步骤 1 / 步骤 2）与左→右 position_x，并保留原有节点配置', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({
        node_name: 'b-1',
        config: { stage_name: '构建', image: 'alpine:3.20' },
        position_x: 100,
        position_y: 200,
      }),
      def({
        node_name: 'c-1',
        config: { stage_name: '检查' },
        position_x: 300,
        position_y: 0,
        depends_on: ['b-1'],
      }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: '2026-01-01T00:00:00Z', warnings: [] })
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalled())
    const payload = vi.mocked(savePipelineNodes).mock.calls[0][1] as {
      nodes: Array<{ node_name: string; config: Record<string, unknown>; depends_on: string[]; position_x: number; position_y: number }>
    }
    const b = payload.nodes.find((n) => n.node_name === 'b-1')!
    const c = payload.nodes.find((n) => n.node_name === 'c-1')!
    expect(b.config.stage_name).toBe('步骤 1')
    expect(b.config.image).toBe('alpine:3.20')
    expect(c.config.stage_name).toBe('步骤 2')
    expect(c.depends_on).toEqual(['b-1'])
    expect(b.position_x).toBe(localXOfCol(0))
    expect(c.position_x).toBeGreaterThan(b.position_x)
    expect(b.position_y).toBe(c.position_y)
  })

  it('删除中间节点自动桥接上下游依赖，且支持撤销恢复', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'clone-1', node_type: 'git_clone' }),
      def({ node_name: 'test-1', node_type: 'shell', depends_on: ['clone-1'] }),
      def({ node_name: 'build-1', node_type: 'buildkit', depends_on: ['test-1'] }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: 'ver-bridge', warnings: [] })
    show()
    await screen.findAllByTestId('dag-editor-node')

    // 删除 test-1 → clone-1 与 build-1 自动桥接为 2 列
    fireEvent.click(screen.getByRole('button', { name: '删除节点 test-1' }))
    await waitFor(() => expect(document.querySelector('[data-node-id="test-1"]')).toBeNull())
    expect(colNodeIds(0)).toEqual(['clone-1'])
    expect(colNodeIds(1)).toEqual(['build-1'])

    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalled())
    const payload = vi.mocked(savePipelineNodes).mock.calls[0][1] as {
      nodes: Array<{ node_name: string; depends_on: string[] }>
    }
    expect(payload.nodes.find((n) => n.node_name === 'build-1')!.depends_on).toEqual(['clone-1'])
  })

  it('写死目标：未选中节点直接保存也会纠正旧 deploy 目标，顶栏展示紧凑锁定胶囊', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([
      {
        id: 'env-uat', name: 'uat', k8s_cluster_url: '', argocd_url: '', registry_url: '',
        is_active: true, require_approval: false, default_approvers: [], is_production: false,
        rollback_require_approval: false, last_connection_status: 'unknown', last_connection_at: null,
        created_at: '', updated_at: '',
      } as Environment,
    ])
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({
        node_name: 'deploy-1',
        node_type: 'argocd_deploy',
        config: { stage_name: '部署', app_name: 'other-app', env_name: 'prod' },
      }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: '2026-01-01T00:00:00Z', warnings: [] })
    show({ fixedAppName: 'demo', fixedEnvId: 'env-uat' })
    await screen.findAllByTestId('dag-editor-node')
    await waitFor(() => expect(listEnvironments).toHaveBeenCalled())
    expect(await screen.findByTestId('dag-context')).toHaveTextContent('来源：demo / uat')

    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalled())

    const payload = vi.mocked(savePipelineNodes).mock.calls[0][1] as {
      nodes: Array<{ node_name: string; config: Record<string, unknown> }>
    }
    const deploy = payload.nodes.find((n) => n.node_name === 'deploy-1')!
    expect(deploy.config.app_name).toBe('demo')
    expect(deploy.config.env_name).toBe('uat')
  })

  it('写死目标支持直传环境名（fixedEnvName，运行详情回跳场景）', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({
        node_name: 'deploy-1',
        node_type: 'argocd_deploy',
        config: { stage_name: '部署', app_name: 'other-app', env_name: 'prod' },
      }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: '2026-01-01T00:00:00Z', warnings: [] })
    show({ fixedAppName: 'demo', fixedEnvName: 'uat' })
    await screen.findAllByTestId('dag-editor-node')
    expect(await screen.findByTestId('dag-context')).toHaveTextContent('来源：demo / uat')

    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalled())

    const payload = vi.mocked(savePipelineNodes).mock.calls[0][1] as {
      nodes: Array<{ node_name: string; config: Record<string, unknown> }>
    }
    const deploy = payload.nodes.find((n) => n.node_name === 'deploy-1')!
    expect(deploy.config.app_name).toBe('demo')
    expect(deploy.config.env_name).toBe('uat')
  })

  it('固定环境无法解析时 fail closed：禁用保存与触发并展示错误提示', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([])
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'deploy-1', node_type: 'argocd_deploy', config: { stage_name: '部署' } }),
    ])
    show({ fixedAppName: 'demo', fixedEnvId: 'env-missing' })
    await screen.findAllByTestId('dag-editor-node')
    expect(await screen.findByTestId('fixed-env-error')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('save-pipeline')).toBeDisabled())
    expect(screen.getByTestId('trigger-build')).toBeDisabled()
  })

  it('保存携带乐观锁版本：首次不带 expected_updated_at，成功后从响应记忆，再次保存携带', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', config: { stage_name: '构建' } })])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: 'ver-2', warnings: [] })
    show()
    await screen.findAllByTestId('dag-editor-node')
    const confirmSave = async (callIndex: number) => {
      await waitFor(() =>
        expect(screen.getByTestId('save-pipeline')).not.toHaveClass('ant-btn-loading'),
      )
      fireEvent.click(screen.getByTestId('save-pipeline'))
      await waitFor(() => expect(savePipelineNodes).toHaveBeenCalledTimes(callIndex + 1))
    }
    await confirmSave(0)
    expect((vi.mocked(savePipelineNodes).mock.calls[0][1] as { expected_updated_at?: string }).expected_updated_at).toBeUndefined()
    await confirmSave(1)
    expect((vi.mocked(savePipelineNodes).mock.calls[1][1] as { expected_updated_at?: string }).expected_updated_at).toBe('ver-2')
  })

  it('保存响应 warnings 渲染于警告条（逐条列出并可定位到节点）', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', config: { stage_name: '构建' }, position_x: 0, position_y: 40 }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({
      nodes: [],
      updated_at: 'ver-9',
      warnings: [
        '空阶段「草稿」已忽略',
        '节点 a-1 引用了不可达变量 ${GHOST}（可来自：全局变量、触发参数、上游节点产出）',
      ],
    })
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('save-pipeline'))
    expect(screen.queryByText('以画布当前内容全量保存编排？')).not.toBeInTheDocument()
    const warningBar = await screen.findByTestId('save-warnings')
    expect(warningBar.textContent).toContain('空阶段「草稿」已忽略')
    expect(warningBar.textContent).toContain('${GHOST}')
    fireEvent.click(screen.getByTestId('warning-locate-a-1'))
    expect(screen.getAllByTestId('dag-editor-node').length).toBeGreaterThan(0)
  })

  it('撤销/重做：删除节点后可撤销恢复、重做再次移除；按钮 disabled 跟随栈空', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1' }),
      def({ node_name: 'b-1', depends_on: ['a-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    const undoBtn = screen.getByTestId('undo') as HTMLButtonElement
    const redoBtn = screen.getByTestId('redo') as HTMLButtonElement
    expect(undoBtn.disabled).toBe(true)
    expect(redoBtn.disabled).toBe(true)

    fireEvent.click(screen.getByRole('button', { name: '删除节点 b-1' }))
    await waitFor(() => expect(document.querySelector('[data-node-id="b-1"]')).toBeNull())
    expect(undoBtn.disabled).toBe(false)
    expect(redoBtn.disabled).toBe(true)

    fireEvent.click(undoBtn)
    await waitFor(() => expect(document.querySelector('[data-node-id="b-1"]')).not.toBeNull())
    expect(redoBtn.disabled).toBe(false)

    fireEvent.click(redoBtn)
    await waitFor(() => expect(document.querySelector('[data-node-id="b-1"]')).toBeNull())
    expect(undoBtn.disabled).toBe(false)
  })

  it('dirty：模型变更后 beforeunload 拦截，保存成功后放行', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1' }),
      def({ node_name: 'b-1', depends_on: ['a-1'] }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: 'ver-4', warnings: [] })
    show()
    await screen.findAllByTestId('dag-editor-node')
    const dispatchUnload = () => {
      const evt = new Event('beforeunload', { cancelable: true })
      window.dispatchEvent(evt)
      return evt.defaultPrevented
    }
    expect(dispatchUnload()).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: '删除节点 b-1' }))
    await waitFor(() => expect(document.querySelector('[data-node-id="b-1"]')).toBeNull())
    expect(dispatchUnload()).toBe(true)
    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(dispatchUnload()).toBe(false))
  })

  it('节点重命名：属性面板不再展示所属阶段下拉，改名后画布节点与连线引用同步更新', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', position_x: 0 }),
      def({ node_name: 'c-1', position_x: 600, depends_on: ['a-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(nodeCard('a-1'))
    const input = (await screen.findByTestId('prop-node-name')) as HTMLInputElement
    // 方案 A 取消了手工阶段概念，属性面板不再显示「所属阶段（列）」下拉
    expect(screen.queryByTestId('prop-stage')).toBeNull()
    fireEvent.change(input, { target: { value: 'a-2' } })
    fireEvent.blur(input)
    expect(await screen.findByText('节点已重命名为 a-2')).toBeInTheDocument()
    await waitFor(() => {
      expect(document.querySelector('[data-node-id="a-2"]')).not.toBeNull()
      expect(document.querySelector('[data-node-id="a-1"]')).toBeNull()
    })
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: 'ver-5', warnings: [] })
    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalled())
    const payload = vi.mocked(savePipelineNodes).mock.calls[0][1] as { nodes: Array<{ node_name: string; depends_on: string[] }> }
    expect(payload.nodes.find((n) => n.node_name === 'c-1')!.depends_on).toEqual(['a-2'])
  })

  it('空编排画布显示模板与首节点引导，非空编排不显示引导', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([])
    show()
    expect(await screen.findByTestId('canvas-empty-guide')).toBeInTheDocument()
    expect(screen.getByTestId('topo-add-first')).toBeInTheDocument()
  })

  it('非空编排不显示空画布引导，展示列间 + 与底部并行入口', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(screen.queryByTestId('canvas-empty-guide')).toBeNull()
    expect(screen.getByTestId('topo-insert-after-0')).toBeInTheDocument()
    expect(screen.getByTestId('topo-add-parallel-0')).toBeInTheDocument()
    expect(screen.getByTestId('add-node-tail')).toBeInTheDocument()
  })

  it('? 键打开并可关闭快捷键速查弹窗', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    const canvas = screen.getByTestId('dag-canvas')
    const modalBody = () => screen.getByTestId('shortcuts-modal').querySelector('.ant-modal')!
    fireEvent.keyDown(canvas, { key: '?' })
    expect(modalBody()).not.toHaveStyle({ display: 'none' })
    fireEvent.click(screen.getByRole('button', { name: /close|关闭/i }))
    await waitFor(() => expect(modalBody()).toHaveStyle({ display: 'none' }))
  })

  it('工具栏触发构建：调用 triggerPipelineBuild 并以返回 run 回调宿主', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    vi.mocked(triggerPipelineBuild).mockResolvedValue({ id: 'run-77' } as PipelineRun)
    const onTriggered = vi.fn()
    show({ onTriggered })
    await screen.findAllByTestId('dag-editor-node')
    expect(screen.getByTestId('trigger-build')).not.toBeDisabled()
    fireEvent.click(screen.getByTestId('trigger-build'))
    await waitFor(() => expect(triggerPipelineBuild).toHaveBeenCalledWith('pipe-1'), { timeout: 5000 })
    expect(onTriggered).toHaveBeenCalledWith('run-77')
  })

  it('dirty 未保存时按钮显示「保存并运行」，点击先保存再触发；⌘S 直接保存不弹确认框', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', position_x: 0, position_y: 40 }),
      def({ node_name: 'b-1', depends_on: ['a-1'] }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: 'ver-save-run', warnings: [] })
    vi.mocked(triggerPipelineBuild).mockResolvedValue({ id: 'run-dirty-1' } as PipelineRun)
    const onTriggered = vi.fn()
    const onGoHome = vi.fn()
    show({ onTriggered, onGoHome })
    await screen.findAllByTestId('dag-editor-node')
    expect(screen.getByTestId('trigger-build')).toHaveTextContent('触发运行')

    // 做一次模型变更置 dirty（删除 b-1）
    fireEvent.click(screen.getByRole('button', { name: '删除节点 b-1' }))
    await waitFor(() => expect(document.querySelector('[data-node-id="b-1"]')).toBeNull())
    expect(screen.getByTestId('trigger-build')).toBeEnabled()
    expect(screen.getByTestId('trigger-build')).toHaveTextContent('保存并运行')
    fireEvent.click(screen.getByTestId('trigger-build'))
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(triggerPipelineBuild).toHaveBeenCalledWith('pipe-1'))
    expect(onTriggered).toHaveBeenCalledWith('run-dirty-1')

    // ⌘S 直接触发保存，无确认弹窗阻塞
    fireEvent.keyDown(window, { key: 's', metaKey: true })
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalledTimes(2))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    // 「返回首页」逃生出口可点击
    fireEvent.click(screen.getByTestId('editor-home'))
    expect(onGoHome).toHaveBeenCalledTimes(1)
  })

  it('触发失败展示错误信息不回调', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    vi.mocked(triggerPipelineBuild).mockRejectedValue({
      isAxiosError: true,
      response: { status: 400, data: { message: '流水线尚未配置编排节点，无法触发' } },
    })
    const onTriggered = vi.fn()
    show({ onTriggered })
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('trigger-build'))
    await waitFor(() => expect(screen.getByTestId('trigger-error').textContent).toContain('尚未配置编排节点'), { timeout: 5000 })
    expect(onTriggered).not.toHaveBeenCalled()
  })

  it('查看最近运行：有记录回调宿主，无记录提示', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    vi.mocked(listPipelineRuns).mockResolvedValue({ items: [{ id: 'run-9' }], total: 1, page: 1, page_size: 1 } as never)
    const onOpenRun = vi.fn()
    show({ onOpenRun })
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('open-last-run'))
    await waitFor(() => expect(onOpenRun).toHaveBeenCalledWith('run-9'))
  })

  it('查看最近运行：无记录时提示先触发构建且不回调', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    vi.mocked(listPipelineRuns).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 1 } as never)
    const onOpenRun = vi.fn()
    show({ onOpenRun })
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('open-last-run'))
    await waitFor(() => expect(screen.getByText(/还没有运行记录/)).toBeTruthy())
    expect(onOpenRun).not.toHaveBeenCalled()
    expect(listPipelineRuns).toHaveBeenCalledWith({ pipeline_id: 'pipe-1', page_size: 1 })
  })
})

describe('PipelineEditor 草稿与编排导航', () => {
  it('初次加载失败可重试，重试成功前不能提交空草稿', async () => {
    vi.mocked(listPipelineNodes).mockRejectedValueOnce(new Error('network')).mockResolvedValue([def({ node_name: 'loaded' })])
    show()
    expect(await screen.findByText('编排加载失败')).toBeInTheDocument()
    expect(screen.getByTestId('save-pipeline')).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: '重新加载' }))
    expect(await screen.findByTestId('dag-outline-loaded')).toBeInTheDocument()
    expect(screen.getByTestId('save-pipeline')).not.toBeDisabled()
  })

  it('大纲选中与画布、属性联动，查询缓存刷新不覆盖草稿或撤销记录', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'original' }),
      def({ node_name: 'extra', depends_on: ['original'] }),
    ])
    const { client } = show()
    fireEvent.click(await screen.findByTestId('dag-outline-original'))
    expect(await screen.findByTestId('prop-node-name')).toHaveValue('original')
    fireEvent.click(screen.getByRole('button', { name: '删除节点 extra' }))
    await waitFor(() => expect(screen.queryByTestId('dag-outline-extra')).not.toBeInTheDocument())
    await act(async () => {
      client.setQueryData(['pipeline-nodes', 'pipe-1'], [def({ node_name: 'server-only' })])
    })
    expect(screen.queryByTestId('dag-outline-server-only')).not.toBeInTheDocument()
    expect(screen.getByTestId('dag-outline-original')).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByTestId('prop-node-name')).toHaveValue('original')
    expect(screen.getByTestId('editor-draft-status')).toHaveTextContent('有未保存的修改')
    fireEvent.click(screen.getByTestId('undo'))
    await waitFor(() => expect(screen.getByTestId('dag-outline-extra')).toBeInTheDocument())
  })

  it('只保存确认时的快照，等待响应期间做的修改不会被标为已保存', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'original' })])
    let resolveSave!: (result: Awaited<ReturnType<typeof savePipelineNodes>>) => void
    vi.mocked(savePipelineNodes).mockReturnValue(new Promise((resolve) => { resolveSave = resolve }))
    show()
    fireEvent.click(await screen.findByTestId('dag-outline-original'))
    const nameInput = await screen.findByTestId('prop-node-name')
    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalledTimes(1))
    fireEvent.change(nameInput, { target: { value: 'edited-during-save' } })
    fireEvent.blur(nameInput)
    expect(await screen.findByTestId('dag-outline-edited-during-save')).toBeInTheDocument()
    await act(async () => resolveSave({ nodes: [], updated_at: 'ver-2' }))
    expect(await screen.findByText('提交的版本已保存，保存期间的修改仍在草稿中')).toBeInTheDocument()
    expect(vi.mocked(savePipelineNodes).mock.calls[0][1].nodes[0].node_name).toBe('original')
    expect(screen.getByTestId('editor-draft-status')).toHaveTextContent('有未保存的修改')
    expect(screen.getByTestId('trigger-build')).toHaveTextContent('保存并运行')
  })

  it('切换流水线时重置草稿、选中和撤销栈', async () => {
    vi.mocked(listPipelineNodes).mockImplementation(async (id) => [
      def({ node_name: `node-${id}` }),
      def({ node_name: `tail-${id}`, depends_on: [`node-${id}`] }),
    ])
    const { changePipeline } = show()
    fireEvent.click(await screen.findByTestId('dag-outline-node-pipe-1'))
    expect(await screen.findByTestId('prop-node-name')).toHaveValue('node-pipe-1')
    fireEvent.click(screen.getByRole('button', { name: '删除节点 tail-pipe-1' }))
    await waitFor(() => expect(screen.queryByTestId('dag-outline-tail-pipe-1')).not.toBeInTheDocument())
    changePipeline('pipe-2')
    expect(await screen.findByTestId('dag-outline-node-pipe-2')).toHaveAttribute('aria-pressed', 'false')
    expect(screen.getByTestId('dag-bottom-dock')).toHaveAttribute('data-open', 'false')
    expect(screen.queryByTestId('dag-outline-node-pipe-1')).not.toBeInTheDocument()
    expect(screen.getByTestId('undo')).toBeDisabled()
    expect(screen.getByTestId('editor-draft-status')).toHaveTextContent('已保存')
  })

  it('进入编排页默认不自动选中节点、底部配置坞收起；点击节点后从底部推开，点收起或按 ESC 关闭', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'clone-1', node_type: 'git_clone' }),
      def({ node_name: 'test-1', node_type: 'shell', depends_on: ['clone-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(screen.getByTestId('dag-bottom-dock')).toHaveAttribute('data-open', 'false')
    expect(screen.getByTestId('dag-outline-clone-1')).toHaveAttribute('aria-pressed', 'false')

    fireEvent.click(nodeCard('clone-1'))
    expect(screen.getByTestId('dag-bottom-dock')).toHaveAttribute('data-open', 'true')
    expect(screen.getByTestId('prop-node-name')).toHaveValue('clone-1')

    fireEvent.keyDown(window, { key: 'Escape' })
    expect(screen.getByTestId('dag-bottom-dock')).toHaveAttribute('data-open', 'false')
  })
})

describe('PipelineEditor 节点配置校验状态', () => {
  it('节点缺必填项时顶部显示紧凑单行提醒并列出问题/定位入口，不再写死校验通过', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'notify-1', node_type: 'notify', config: { webhook_url: '', message: '', format: 'wecom' } }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    const alert = await screen.findByTestId('node-config-issues')
    expect(alert.textContent).toContain('notify-1')
    expect(alert.textContent).toContain('Webhook URL：请填写 Webhook URL')
    expect(alert.textContent).toContain('消息内容：请填写消息内容')
    expect(screen.getByText('2 项待完善')).toBeInTheDocument()
    expect(screen.queryByText('校验通过')).not.toBeInTheDocument()
    fireEvent.click(screen.getByTestId('issue-locate-notify-1'))
    expect(screen.getAllByTestId('dag-editor-node').length).toBeGreaterThan(0)
  })

  it('节点配置完整且无警告时顶部显示校验通过', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'shell-1', config: { image: 'alpine:3.20', script: 'echo ok' } }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(await screen.findByText('校验通过')).toBeInTheDocument()
    expect(screen.queryByTestId('node-config-issues')).not.toBeInTheDocument()
  })
})

describe('extractNodeFromWarning', () => {
  it('从后端警告文本提取节点名', () => {
    expect(
      extractNodeFromWarning('节点 a-1 引用了不可达变量 ${GHOST}（可来自：全局变量、触发参数、上游节点产出）'),
    ).toBe('a-1')
  })

  it('非警告文本返回 null', () => {
    expect(extractNodeFromWarning('编排已保存')).toBeNull()
    expect(extractNodeFromWarning('')).toBeNull()
  })
})
