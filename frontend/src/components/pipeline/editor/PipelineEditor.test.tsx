import { describe, expect, it, vi, beforeEach } from 'vitest'
import { act, render, screen, waitFor, fireEvent } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PipelineEditor, { extractNodeFromWarning, type PipelineEditorProps } from './PipelineEditor'
import { savePipelineNodes, listPipelineNodes, triggerPipelineBuild, listPipelineRuns } from '../../../api/pipelines'
import { listEnvironments } from '../../../api/environments'
import { useAuthStore } from '../../../stores/authStore'
import { COL_WIDTH, STAGE_COL_GAP, localXOfCol, xOfStage } from './stageModel'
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

// React Flow 把节点坐标写在 wrapper 的 transform 上；泳道子节点 transform 是列内局部坐标
function nodePos(id: string): { x: number; y: number } {
  const el = document.querySelector(`.react-flow__node[data-id="${id}"]`) as HTMLElement | null
  expect(el).not.toBeNull()
  const m = /translate\((-?[\d.]+)px,\s*(-?[\d.]+)px\)/.exec(el!.style.transform)
  expect(m, `transform: ${el!.style.transform}`).not.toBeNull()
  return { x: Number(m![1]), y: Number(m![2]) }
}

/** 按列头文本找 stage group 的 wrapper（stage id 为运行时生成，不可预知） */
function stagePos(name: string): { x: number; y: number } {
  const nodes = Array.from(document.querySelectorAll<HTMLElement>('.react-flow__node'))
  const el = nodes.find((n) => n.querySelector(`[data-testid="stage-title-${name}"]`))
  expect(el, `stage column ${name} not found`).not.toBeUndefined()
  const m = /translate\((-?[\d.]+)px,\s*(-?[\d.]+)px\)/.exec(el!.style.transform)
  expect(m, `transform: ${el!.style.transform}`).not.toBeNull()
  return { x: Number(m![1]), y: Number(m![2]) }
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

describe('PipelineEditor 泳道画布（组件级）', () => {
  it('旧数据无 stage_name：全部落「默认阶段」单列，节点照常渲染', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', position_x: 10, position_y: 40 }),
      def({ node_name: 'b-1', position_x: 150, position_y: 260 }),
    ])
    show()
    expect(await screen.findByTestId('stage-title-默认阶段')).toBeInTheDocument()
    await screen.findAllByTestId('dag-editor-node')
    // 同列两节点：x 相同、y 递增（纵向堆叠）
    const a = nodePos('a-1')
    const b = nodePos('b-1')
    expect(a.x).toBe(b.x)
    expect(b.y).toBeGreaterThan(a.y)
  })

  it('多列加载：列 group 按 position_x 顺序排列，等距分布在泳道画布上', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'd-1', config: { stage_name: '部署' }, position_x: 700, position_y: 0 }),
      def({ node_name: 'c-1', config: { stage_name: '检查' }, position_x: 300, position_y: 0 }),
      def({ node_name: 'b-1', config: { stage_name: '构建' }, position_x: 100, position_y: 200 }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    await waitFor(() => {
      expect(stagePos('构建').x).toBe(xOfStage(0))
      expect(stagePos('检查').x).toBe(xOfStage(1))
      expect(stagePos('部署').x).toBe(xOfStage(2))
      expect(stagePos('部署').x - stagePos('检查').x).toBe(COL_WIDTH + STAGE_COL_GAP)
    })
  })

  it('保存：阶段名写入 config.stage_name，列序→position_x，行序→position_y', async () => {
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
    expect(b.config.stage_name).toBe('构建')
    expect(b.config.image).toBe('alpine:3.20')
    expect(c.config.stage_name).toBe('检查')
    expect(c.depends_on).toEqual(['b-1'])
    expect(b.position_x).toBe(localXOfCol(0))
    expect(c.position_x).toBeGreaterThan(b.position_x)
    // 各列首行：行序在列内比较，跨列 y 相同
    expect(b.position_y).toBe(c.position_y)
  })

  it('写死目标：未选中节点直接保存也会纠正旧 deploy 目标', async () => {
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
    // 页级可见上下文：无需选中节点即可知道来源与目标已锁定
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
    // 直传环境名不依赖 environments 查询解析，无需等 listEnvironments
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

  it('列内排序：被依赖的节点排在依赖方之后（依赖深度升序，纵向）', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', position_x: 0, position_y: 40 }),
      def({ node_name: 'b-1', position_x: 0, position_y: 200 }),
      def({ node_name: 'c-1', position_x: 0, position_y: 360, depends_on: ['a-1', 'b-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    // 故意用加载序（c 最后）不干扰断言：a(0) b(0) c(1)
    fireEvent.click(screen.getByTestId('auto-layout'))
    await waitFor(() => {
      const a = nodePos('a-1')
      const b = nodePos('b-1')
      const c = nodePos('c-1')
      expect(c.y).toBeGreaterThan(a.y)
      expect(c.y).toBeGreaterThan(b.y)
      expect(a.x).toBe(b.x)
    })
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

  it('保存响应 warnings 渲染于警告条（逐条列出）', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', config: { stage_name: '构建' } })])
    vi.mocked(savePipelineNodes).mockResolvedValue({
      nodes: [],
      updated_at: 'ver-3',
      warnings: ['空阶段「草稿」已忽略', '节点 x 配置缺失，按默认执行'],
    })
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('save-pipeline'))
    expect(await screen.findByText('空阶段「草稿」已忽略')).toBeInTheDocument()
    expect(screen.getByText('节点 x 配置缺失，按默认执行')).toBeInTheDocument()
  })

  it('保存 warnings 聚合为警告条：逐条列出并可点击定位到节点', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', config: { stage_name: '构建' }, position_x: 0, position_y: 40 }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({
      nodes: [],
      updated_at: 'ver-9',
      warnings: ['节点 a-1 引用了不可达变量 ${GHOST}（可来自：全局变量、触发参数、上游节点产出）'],
    })
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('save-pipeline'))
    expect(screen.queryByText('以画布当前内容全量保存编排？')).not.toBeInTheDocument()
    const warningBar = await screen.findByTestId('save-warnings')
    expect(warningBar.textContent).toContain('${GHOST}')
    fireEvent.click(screen.getByTestId('warning-locate-a-1'))
    // fitView 行为 jsdom 不可观测，断言定位点击无异常且节点仍渲染（选中态可后续人工验证）
    expect(screen.getAllByTestId('dag-editor-node').length).toBeGreaterThan(0)
  })

  it('撤销/重做：添加阶段后可撤销移除，重做恢复；按钮 disabled 跟随栈空', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', config: { stage_name: '构建' } })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    const undoBtn = screen.getByTestId('undo') as HTMLButtonElement
    const redoBtn = screen.getByTestId('redo') as HTMLButtonElement
    expect(undoBtn.disabled).toBe(true)
    expect(redoBtn.disabled).toBe(true)
    // 新操作：添加阶段 → 撤销可用、重做清空
    fireEvent.click(screen.getByTestId('add-stage'))
    expect(await screen.findByTestId('stage-title-阶段 2')).toBeInTheDocument()
    expect(undoBtn.disabled).toBe(false)
    expect(redoBtn.disabled).toBe(true)
    fireEvent.click(undoBtn)
    await waitFor(() => expect(screen.queryByTestId('stage-title-阶段 2')).not.toBeInTheDocument())
    expect(redoBtn.disabled).toBe(false)
    fireEvent.click(redoBtn)
    await waitFor(() => expect(screen.getByTestId('stage-title-阶段 2')).toBeInTheDocument())
    expect(undoBtn.disabled).toBe(false)
  })

  it('dirty：模型变更后 beforeunload 拦截，保存成功后放行', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', config: { stage_name: '构建' } })])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: 'ver-4', warnings: [] })
    show()
    await screen.findAllByTestId('dag-editor-node')
    const dispatchUnload = () => {
      const evt = new Event('beforeunload', { cancelable: true })
      window.dispatchEvent(evt)
      return evt.defaultPrevented
    }
    expect(dispatchUnload()).toBe(false)
    fireEvent.click(screen.getByTestId('add-stage'))
    await screen.findByTestId('stage-title-阶段 2')
    expect(dispatchUnload()).toBe(true)
    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(dispatchUnload()).toBe(false))
  })

  it('换列方向冲突：把下游节点换到上游阶段被拒绝并提示，模型不变', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', config: { stage_name: '源' }, position_x: 0 }),
      def({ node_name: 'b-1', config: { stage_name: '构建' }, position_x: 300, depends_on: ['a-1'] }),
      def({ node_name: 'c-1', config: { stage_name: '部署' }, position_x: 600, depends_on: ['b-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    // 选中 c-1 → 属性面板换列到「源」（b-1(构建)→c-1(源) 将变右到左，方向违例）
    fireEvent.click(document.querySelector('.react-flow__node[data-id="c-1"]')!)
    expect(await screen.findByTestId('prop-stage')).toBeInTheDocument()
    fireEvent.mouseDown(screen.getByTestId('prop-stage').querySelector('.ant-select-selector')!)
    fireEvent.click(await screen.findByText('源', { selector: '.ant-select-item-option-content' }))
    expect(await screen.findByText(/节点 c-1 移动后与既有连线方向冲突/)).toBeInTheDocument()
    // 模型未变：所属阶段仍为「部署」（受控下拉值来自编排模型）
    await waitFor(() =>
      expect(screen.getByTestId('prop-stage').querySelector('.ant-select-selection-item')!.textContent).toBe('部署'),
    )
  })

  it('节点重命名：属性面板改名后画布节点与连线引用同步更新', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', config: { stage_name: '源' }, position_x: 0 }),
      def({ node_name: 'c-1', config: { stage_name: '部署' }, position_x: 600, depends_on: ['a-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(document.querySelector('.react-flow__node[data-id="a-1"]')!)
    const input = (await screen.findByTestId('prop-node-name')) as HTMLInputElement
    fireEvent.change(input, { target: { value: 'a-2' } })
    fireEvent.blur(input)
    expect(await screen.findByText('节点已重命名为 a-2')).toBeInTheDocument()
    await waitFor(() => {
      expect(document.querySelector('.react-flow__node[data-id="a-2"]')).not.toBeNull()
      expect(document.querySelector('.react-flow__node[data-id="a-1"]')).toBeNull()
    })
    // 保存时 depends_on 引用新名
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: 'ver-5', warnings: [] })
    fireEvent.click(screen.getByTestId('save-pipeline'))
    await waitFor(() => expect(savePipelineNodes).toHaveBeenCalled())
    const payload = vi.mocked(savePipelineNodes).mock.calls[0][1] as { nodes: Array<{ node_name: string; depends_on: string[] }> }
    expect(payload.nodes.find((n) => n.node_name === 'c-1')!.depends_on).toEqual(['a-2'])
  })

  it('画布导航增强：MiniMap 按节点数阈值渲染（少量节点隐藏，超过 8 个显示）', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(document.querySelector('.react-flow__minimap')).toBeNull()
  })

  it('节点数超过阈值时渲染 MiniMap', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue(
      Array.from({ length: 9 }, (_, i) => def({ node_name: `n-${i}`, position_x: 0, position_y: i * 160 })),
    )
    show()
    await screen.findAllByTestId('dag-editor-node')
    await waitFor(() => expect(document.querySelector('.react-flow__minimap')).toBeTruthy())
  })

  it('双击节点/阶段列头不触发空白居中逻辑：列头双击进入重命名编辑态', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    const stageTitle = document.querySelector('[data-testid^="stage-title-"]')
    expect(stageTitle).toBeTruthy()
    fireEvent.doubleClick(stageTitle as Element)
    // 双击列头应进入重命名（Input 出现），而不是仅做视口平移
    expect(document.querySelector('[data-testid^="stage-rename-input-"]')).toBeTruthy()
  })

  it('空编排画布显示拖入引导且不阻断交互层', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([])
    show()
    // findBy 直接等待 defsQuery 解析后进入画布分支（isLoading 时渲染的是 Spin，无覆盖层）
    expect(await screen.findByTestId('canvas-empty-guide')).toBeInTheDocument()
    expect(screen.getByText(/先添加阶段，再从节点库点击或拖入第一个节点/)).toBeInTheDocument()
  })

  it('非空编排不显示引导', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(screen.queryByTestId('canvas-empty-guide')).toBeNull()
  })

  it('? 键打开快捷键速查，画布帮助浮窗内入口同样可打开', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    const canvas = screen.getByTestId('dag-canvas')
    // jsdom 不派发动画事件：antd Modal appear 卡在 opacity:0、关闭后 root 不卸载，
    // 故以 .ant-modal 内联 display:none 作为开/关断言（testid 定位保证是本 Modal）
    const modalBody = () => screen.getByTestId('shortcuts-modal').querySelector('.ant-modal')!
    fireEvent.keyDown(canvas, { key: '?' })
    expect(modalBody()).not.toHaveStyle({ display: 'none' })
    fireEvent.click(screen.getByRole('button', { name: /close|关闭/i }))
    await waitFor(() => expect(modalBody()).toHaveStyle({ display: 'none' }))
    // 帮助浮窗：收起态为悬浮圆钮，展开后经「查看全部快捷键」入口打开速查
    fireEvent.click(screen.getByTestId('canvas-help-toggle'))
    expect(screen.getByTestId('canvas-help')).toBeInTheDocument()
    fireEvent.click(screen.getByTestId('open-shortcuts'))
    expect(modalBody()).not.toHaveStyle({ display: 'none' })
    // 展开态可收起还原为圆钮
    fireEvent.click(screen.getByTestId('canvas-help-close'))
    await waitFor(() => expect(screen.queryByTestId('canvas-help')).not.toBeInTheDocument())
    expect(screen.getByTestId('canvas-help-toggle')).toBeInTheDocument()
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
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    vi.mocked(savePipelineNodes).mockResolvedValue({ nodes: [], updated_at: 'ver-save-run', warnings: [] })
    vi.mocked(triggerPipelineBuild).mockResolvedValue({ id: 'run-dirty-1' } as PipelineRun)
    const onTriggered = vi.fn()
    const onGoHome = vi.fn()
    show({ onTriggered, onGoHome })
    await screen.findAllByTestId('dag-editor-node')
    expect(screen.getByTestId('trigger-build')).toHaveTextContent('触发运行')
    // 做一次模型变更置 dirty（添加阶段）
    fireEvent.click(screen.getByTestId('add-stage'))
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
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'original' })])
    const { client } = show()
    fireEvent.click(await screen.findByTestId('dag-outline-original'))
    expect(await screen.findByTestId('prop-node-name')).toHaveValue('original')
    fireEvent.click(screen.getByTestId('add-stage'))
    await screen.findByTestId('stage-title-阶段 2')
    await act(async () => {
      client.setQueryData(['pipeline-nodes', 'pipe-1'], [def({ node_name: 'server-only' })])
    })
    expect(screen.queryByTestId('dag-outline-server-only')).not.toBeInTheDocument()
    expect(screen.getByTestId('dag-outline-original')).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByTestId('prop-node-name')).toHaveValue('original')
    expect(screen.getByTestId('editor-draft-status')).toHaveTextContent('有未保存的修改')
    fireEvent.click(screen.getByTestId('undo'))
    await waitFor(() => expect(screen.queryByTestId('stage-title-阶段 2')).not.toBeInTheDocument())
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
    vi.mocked(listPipelineNodes).mockImplementation(async (id) => [def({ node_name: `node-${id}` })])
    const { changePipeline } = show()
    fireEvent.click(await screen.findByTestId('dag-outline-node-pipe-1'))
    expect(await screen.findByTestId('prop-node-name')).toHaveValue('node-pipe-1')
    fireEvent.click(screen.getByTestId('add-stage'))
    expect(await screen.findByTestId('stage-title-阶段 2')).toBeInTheDocument()
    changePipeline('pipe-2')
    // 检查器常驻：切换流水线后自动选中新流水线的首个节点
    expect(await screen.findByTestId('dag-outline-node-pipe-2')).toHaveAttribute('aria-pressed', 'true')
    expect(screen.queryByTestId('dag-outline-node-pipe-1')).not.toBeInTheDocument()
    expect(screen.queryByTestId('stage-title-阶段 2')).not.toBeInTheDocument()
    expect(screen.getByTestId('undo')).toBeDisabled()
    expect(screen.getByTestId('editor-draft-status')).toHaveTextContent('已保存')
  })
})

describe('PipelineEditor 节点配置校验状态', () => {
  it('节点缺必填项时顶部显示待完善数量并列出问题/定位入口，不再写死校验通过', async () => {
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
