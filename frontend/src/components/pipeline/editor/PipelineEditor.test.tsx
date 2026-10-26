import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor, fireEvent } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PipelineEditor from './PipelineEditor'
import { savePipelineNodes, listPipelineNodes } from '../../../api/pipelines'
import { useAuthStore } from '../../../stores/authStore'
import { COL_WIDTH, STAGE_COL_GAP, xOfStage } from './stageModel'
import type { PipelineNodeDef } from '../../../types/pipeline'

vi.mock('../../../api/pipelines', async (original) => ({
  ...(await original<typeof import('../../../api/pipelines')>()),
  listPipelineNodes: vi.fn(),
  savePipelineNodes: vi.fn(),
}))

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

function show() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <PipelineEditor pipelineId="pipe-1" applicationName="demo" />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.resetAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'owner', email: '', role: 'developer' })
  useAuthStore.getState().setPermissions(['pipelines:view', 'pipelines:configure'])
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
    // 同列两节点：列内局部 x 相同、y 递增（行槽等距）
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
    vi.mocked(savePipelineNodes).mockResolvedValue([])
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('save-pipeline'))
    fireEvent.click(await screen.findByRole('button', { name: /OK|确 定/ }))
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
    expect(b.position_x).toBe(xOfStage(0))
    expect(c.position_x).toBeGreaterThan(b.position_x)
    // 各列首行：行序在列内比较，跨列 y 相同
    expect(b.position_y).toBe(c.position_y)
  })

  it('列内排序：被依赖的节点排在依赖方之后（依赖深度升序）', async () => {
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
})
