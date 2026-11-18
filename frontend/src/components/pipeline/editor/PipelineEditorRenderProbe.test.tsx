import { describe, expect, it, vi, beforeEach } from 'vitest'
import { memo } from 'react'
import { render, screen, fireEvent } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PipelineEditor from './PipelineEditor'
import { listPipelineNodes } from '../../../api/pipelines'
import { useAuthStore } from '../../../stores/authStore'
import type { DagNodeData } from './types'
import type { PipelineNodeDef } from '../../../types/pipeline'

// 渲染计数探针：包一层原 CanvasNode 并保留 memo（与真实组件语义一致），且自身消费
// StagedFlowContext（广播重渲染消费者组件时探针函数被调用，计数才涨得起来）。
// 验证 context 稳定壳后纯 UI/拖动重渲染不再广播到无关节点。
const { counts } = vi.hoisted(() => ({ counts: new Map<string, number>() }))

vi.mock('./CanvasNode', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./CanvasNode')>()
  const Original = actual.default
  const { useOptionalStagedFlow } = await import('./useStagedFlow')
  return {
    default: memo(function ProbeCanvasNode({ data, selected }: { data: DagNodeData; selected?: boolean }) {
      useOptionalStagedFlow()
      counts.set(data.nodeName, (counts.get(data.nodeName) ?? 0) + 1)
      return <Original data={data} selected={selected} />
    }),
  }
})

vi.mock('../../../api/pipelines', async (original) => ({
  ...(await original<typeof import('../../../api/pipelines')>()),
  listPipelineNodes: vi.fn(),
  savePipelineNodes: vi.fn(),
  triggerPipelineBuild: vi.fn(),
  listPipelineRuns: vi.fn(),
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

function show() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <PipelineEditor pipelineId="pipe-1" />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  counts.clear()
  vi.resetAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'owner', email: '', role: 'developer' })
  useAuthStore.getState().setPermissions(['pipelines:view', 'pipelines:configure'])
})

describe('StagedFlow context 稳定壳渲染探针', () => {
  it('纯 UI 重渲染（快捷键弹窗开关）不触发 CanvasNode 重渲染', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', config: { stage_name: '源' } }),
      def({ node_name: 'c-1', config: { stage_name: '部署' }, depends_on: ['a-1'] }),
    ])
    show()
    await screen.findAllByTestId('dag-editor-node')
    const before = new Map(counts)
    expect(before.get('a-1')).toBeGreaterThan(0)
    expect(before.get('c-1')).toBeGreaterThan(0)
    // EditorInner 因自身 UI state 重渲染：context value 恒定 → 无关节点计数不增长
    // （帮助浮窗收起态先展开，快捷键入口在展开卡片内）
    fireEvent.click(screen.getByTestId('canvas-help-toggle'))
    fireEvent.click(screen.getByTestId('open-shortcuts'))
    expect(counts.get('a-1')).toBe(before.get('a-1'))
    expect(counts.get('c-1')).toBe(before.get('c-1'))
    fireEvent.click(screen.getByTestId('shortcuts-modal').querySelector('.ant-modal .ant-modal-close')!)
    expect(counts.get('a-1')).toBe(before.get('a-1'))
    expect(counts.get('c-1')).toBe(before.get('c-1'))
  })
})
