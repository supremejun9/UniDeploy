import { describe, expect, it, vi, beforeEach } from 'vitest'
import { act, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PipelineRunView from './PipelineRunView'
import { getPipelineRunNodes, getPipelineRunStatus } from '../../../api/pipelines'
import { subscribeEvents } from '../../../api/sse'
import type { PipelineRun, PipelineRunNodeView } from '../../../types/pipeline'

vi.mock('../../../api/pipelines', async (original) => ({
  ...(await original<typeof import('../../../api/pipelines')>()),
  getPipelineRunStatus: vi.fn(),
  getPipelineRunNodes: vi.fn(),
}))

const sseListeners: Array<(evt: Record<string, unknown>) => void> = []

vi.mock('../../../api/sse', () => ({
  subscribeEvents: vi.fn((listener: (evt: Record<string, unknown>) => void) => {
    sseListeners.push(listener)
    return () => {
      const i = sseListeners.indexOf(listener)
      if (i >= 0) sseListeners.splice(i, 1)
    }
  }),
}))

function view(partial: Partial<PipelineRunNodeView>): PipelineRunNodeView {
  return {
    id: 'rn-1',
    run_id: 'run-1',
    node_id: 'n-1',
    node_name: 'build-1',
    node_type: 'buildkit',
    config_snapshot: {},
    status: 'running',
    external_ref: 'job-1',
    started_at: null,
    finished_at: null,
    duration_seconds: null,
    outputs: {},
    depends_on: [],
    position_x: 0,
    position_y: 0,
    ...partial,
  }
}

function show() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <PipelineRunView runId="run-1" />
    </QueryClientProvider>,
  )
}

const runRow = { id: 'run-1', pipeline_id: 'p1', jenkins_build_id: 0, status: 'running', triggered_by: 'u1', parameters: {}, started_at: null, finished_at: null, duration_seconds: null, created_at: '' } as unknown as PipelineRun

beforeEach(() => {
  vi.clearAllMocks()
  sseListeners.length = 0
  vi.mocked(getPipelineRunStatus).mockResolvedValue(runRow)
})

describe('PipelineRunView 泳道只读画布（组件级）', () => {
  it('按泳道渲染阶段列与运行节点，编辑器交互入口在只读视图隐藏', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-build', node_name: 'build-1', status: 'success', config_snapshot: { stage_name: '构建' } }),
      view({
        id: 'rn-deploy',
        node_name: 'deploy-1',
        node_type: 'argocd_deploy',
        status: 'running',
        config_snapshot: { stage_name: '部署' },
        depends_on: ['build-1'],
      }),
    ])
    show()
    // 阶段列头与业务节点都出现（jsdom 无尺寸测量，边不渲染，边形状见 RunNode.test）
    expect(await screen.findByTestId('stage-title-构建')).toBeInTheDocument()
    expect(screen.getByTestId('stage-title-部署')).toBeInTheDocument()
    const runNodes = await screen.findAllByTestId('dag-run-node')
    expect(runNodes).toHaveLength(2)
    expect(screen.getAllByTestId('run-node-status-bar')).toHaveLength(2)
    // 只读：编辑器交互入口不渲染
    expect(screen.queryByTestId('stage-add-构建')).toBeNull()
    expect(screen.queryByTestId('stage-delete-构建')).toBeNull()
  })

  it('SSE 状态推进：节点卡片实时变色', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-build', node_name: 'build-1', status: 'running' }),
      view({
        id: 'rn-deploy',
        node_name: 'deploy-1',
        node_type: 'argocd_deploy',
        status: 'pending',
        depends_on: ['build-1'],
      }),
    ])
    show()
    const nodeOf = (name: string) =>
      screen
        .getAllByTestId('dag-run-node')
        .find((el) => el.textContent?.includes(name)) as HTMLElement
    await waitFor(() => expect(nodeOf('build-1')).toHaveAttribute('data-status', 'running'))

    // SSE 推送 build-1 成功：节点卡片同步变化
    await act(async () => {
      sseListeners.forEach((fn) =>
        fn({ run_id: 'run-1', topic: 'pipeline.node_status', node_run_id: 'rn-build', status: 'success' }),
      )
    })
    await waitFor(() => {
      expect(nodeOf('build-1')).toHaveAttribute('data-status', 'success')
      expect(nodeOf('deploy-1')).toHaveAttribute('data-status', 'pending')
    })
  })

  it('SSE 订阅注册即生效（挂载后监听器就位）', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([])
    show()
    await screen.findByText('该运行没有 DAG 节点（可能为非编排引擎构建）')
    expect(subscribeEvents).toHaveBeenCalled()
  })
})
