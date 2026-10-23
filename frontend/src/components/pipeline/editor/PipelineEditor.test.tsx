import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor, fireEvent } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PipelineEditor from './PipelineEditor'
import { listPipelineNodes } from '../../../api/pipelines'
import { useAuthStore } from '../../../stores/authStore'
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

// React Flow 把节点坐标写在 wrapper 的 transform 上，从 DOM 读回验证排版结果
function nodePos(id: string): { x: number; y: number } {
  const el = document.querySelector(`.react-flow__node[data-id="${id}"]`) as HTMLElement | null
  expect(el).not.toBeNull()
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

describe('PipelineEditor 自动排版（组件级）', () => {
  // 回归：坐标故意拖乱后点「自动排版」，dagre 结果必须整体覆盖节点位置——
  // A、B 同 y 并排，且都位于 C 上方（用户验收标准）
  it('A、B 并连 C 时排版后 A/B 同 y 且在 C 正上方', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', position_x: 10, position_y: 500 }),
      def({ node_name: 'b-1', position_x: 900, position_y: 30 }),
      def({ node_name: 'c-1', position_x: 300, position_y: 260, depends_on: ['a-1', 'b-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('auto-layout'))
    // LR 横向：A、B 同 x（同层垂直并排）、位于 C 左侧，且 y 跨越 C（C 居中会合）
    await waitFor(() => {
      const a = nodePos('a-1')
      const b = nodePos('b-1')
      const c = nodePos('c-1')
      expect(a.x).toBe(b.x)
      expect(a.x).toBeLessThan(c.x)
      expect(b.x).toBeLessThan(c.x)
      expect(a.y).not.toBe(b.y)
      expect(Math.min(a.y, b.y)).toBeLessThan(c.y)
      expect(Math.max(a.y, b.y)).toBeGreaterThan(c.y)
    })
  })
})
