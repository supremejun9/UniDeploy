import { Profiler } from 'react'
import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import PipelineRunView, {
  ElapsedTicker,
  applySelection,
  deriveFlowModels,
  type PipelineRunViewProps,
} from './PipelineRunView'
import { cancelPipelineRun, getPipelineRunNodes, getPipelineRunStatus, retryPipelineRun } from '../../../api/pipelines'
import { subscribeEvents } from '../../../api/sse'
import { useAuthStore } from '../../../stores/authStore'
import type { PipelineRun, PipelineRunNodeView } from '../../../types/pipeline'

vi.mock('../../../api/pipelines', async (original) => ({
  ...(await original<typeof import('../../../api/pipelines')>()),
  getPipelineRunStatus: vi.fn(),
  getPipelineRunNodes: vi.fn(),
  cancelPipelineRun: vi.fn(),
  retryPipelineRun: vi.fn(),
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

const mockSSEStatus = vi.hoisted(() => ({ value: 'disconnected' as string }))

vi.mock('../../../api/useSSEStatus', () => ({
  useSSEStatus: () => mockSSEStatus.value,
}))

vi.mock('../../../api/pods', () => ({ fetchWsTicket: vi.fn().mockRejectedValue(new Error('offline')) }))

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

function show(props?: Partial<PipelineRunViewProps>) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const runView = (overrides?: Partial<PipelineRunViewProps>) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <PipelineRunView runId="run-1" {...props} {...overrides} />
      </MemoryRouter>
    </QueryClientProvider>
  )
  const { rerender } = render(runView())
  return { changeRun: (runId: string) => rerender(runView({ runId })) }
}

const runRow = (status: string) =>
  ({ id: 'run-1', pipeline_id: 'p1', jenkins_build_id: 0, status, triggered_by: 'u1', parameters: {}, started_at: null, finished_at: null, duration_seconds: null, created_at: '' }) as unknown as PipelineRun

beforeEach(() => {
  vi.clearAllMocks()
  sseListeners.length = 0
  useAuthStore.getState().setAuth(
    { id: 'u1', username: 'owner', email: '', role: 'developer' },
    ['pipelines:view', 'pipelines:trigger', 'pipelines:configure'],
  )
  vi.mocked(getPipelineRunStatus).mockResolvedValue(runRow('running'))
  vi.mocked(cancelPipelineRun).mockResolvedValue(undefined)
  vi.mocked(retryPipelineRun).mockResolvedValue(runRow('running'))
})

describe('PipelineRunView 泳道只读画布（组件级）', () => {
  it('按拓扑步骤横排渲染运行节点（含并行列与汇聚提示），编辑器交互入口在只读视图隐藏', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-clone', node_name: 'clone-1', node_type: 'git_clone', status: 'success', config_snapshot: { stage_name: '旧阶段A' } }),
      view({ id: 'rn-test', node_name: 'test-1', node_type: 'shell', status: 'success', config_snapshot: { stage_name: '旧阶段A' }, depends_on: ['clone-1'] }),
      view({ id: 'rn-lint', node_name: 'lint-1', node_type: 'shell', status: 'running', config_snapshot: { stage_name: '旧阶段B' }, depends_on: ['clone-1'] }),
      view({
        id: 'rn-deploy',
        node_name: 'deploy-1',
        node_type: 'argocd_deploy',
        status: 'pending',
        config_snapshot: { stage_name: '部署' },
        depends_on: ['test-1', 'lint-1'],
      }),
    ])
    show()
    expect(await screen.findByTestId('topo-run-col-0')).toBeInTheDocument()
    expect(screen.getByTestId('topo-run-col-1')).toHaveTextContent('并行 ×2')
    expect(screen.getByTestId('topo-run-col-2')).toHaveTextContent('汇聚：test-1 + lint-1')
    const runNodes = await screen.findAllByTestId('dag-run-node')
    expect(runNodes).toHaveLength(4)
    expect(screen.getAllByTestId('run-node-status')).toHaveLength(4)
    // 只读：编辑器交互入口不渲染
    expect(screen.queryByTestId('topo-insert-after-0')).toBeNull()
    expect(screen.queryByTestId('topo-add-parallel-0')).toBeNull()
  })

  it('SSE 状态推进时画布、列表、时间线和选中详情同步，不会打开日志', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-build', node_name: 'build-1', status: 'running', started_at: '2026-01-01T00:00:00Z' }),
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
    fireEvent.click(screen.getByTestId('dag-outline-rn-build'))
    expect(screen.getByTestId('run-node-diagnosis')).toHaveTextContent('节点正在执行')

    // SSE 推送 build-1 成功：选中保持不变。
    await act(async () => {
      sseListeners.forEach((fn) =>
        fn({ run_id: 'run-1', topic: 'pipeline.node_status', node_run_id: 'rn-build', status: 'success' }),
      )
    })
    await waitFor(() => {
      expect(nodeOf('build-1')).toHaveAttribute('data-status', 'success')
      expect(nodeOf('deploy-1')).toHaveAttribute('data-status', 'pending')
      expect(screen.getByTestId('dag-outline-rn-build')).toHaveAttribute('data-status', 'success')
      expect(screen.getByTestId('dag-outline-rn-build')).toHaveAttribute('aria-pressed', 'true')
      expect(screen.getByTestId('timeline-bar-rn-build')).toHaveAttribute('data-status', 'success')
      expect(screen.getByTestId('run-node-diagnosis')).toHaveTextContent('节点已执行完成')
      expect(screen.getByTestId('run-progress')).toHaveTextContent('1/2 成功')
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
  })

  it('SSE 订阅注册即生效（挂载后监听器就位）', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([])
    show()
    await screen.findByText('该运行没有 DAG 节点（可能为非编排引擎构建）')
    expect(subscribeEvents).toHaveBeenCalled()
  })

  it('迟到的 running SSE 不把已 success 的节点打回 running（终态保护）', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-build', node_name: 'build-1', status: 'success' }),
    ])
    show()
    const nodeOf = () =>
      screen
        .getAllByTestId('dag-run-node')
        .find((el) => el.textContent?.includes('build-1')) as HTMLElement
    await waitFor(() => expect(nodeOf()).toHaveAttribute('data-status', 'success'))
    // 轮询快照之后到达的 running SSE：非终态不允许覆盖轮询终态
    await act(async () => {
      sseListeners.forEach((fn) =>
        fn({ run_id: 'run-1', topic: 'pipeline.node_status', node_run_id: 'rn-build', status: 'running' }),
      )
    })
    await waitFor(() => expect(nodeOf()).toHaveAttribute('data-status', 'success'))
  })

  it('轮询响应晚于 SSE 覆盖时以轮询为准', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-build', node_name: 'build-1', status: 'running' }),
    ])
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <PipelineRunView runId="run-1" />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    const nodeOf = () =>
      screen
        .getAllByTestId('dag-run-node')
        .find((el) => el.textContent?.includes('build-1')) as HTMLElement
    await waitFor(() => expect(nodeOf()).toHaveAttribute('data-status', 'running'))
    // SSE 先推 pending（覆盖生效），随后更晚到达的轮询快照为 success → 以轮询为准
    await act(async () => {
      sseListeners.forEach((fn) =>
        fn({ run_id: 'run-1', topic: 'pipeline.node_status', node_run_id: 'rn-build', status: 'pending' }),
      )
    })
    await waitFor(() => expect(nodeOf()).toHaveAttribute('data-status', 'pending'))
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-build', node_name: 'build-1', status: 'success' }),
    ])
    await act(async () => {
      await client.refetchQueries({ queryKey: ['pipeline-run-nodes', 'run-1'] })
    })
    await waitFor(() => expect(nodeOf()).toHaveAttribute('data-status', 'success'))
  })

  it('running 运行显示取消按钮：Popconfirm 确认后调用 cancelPipelineRun', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ status: 'running' })])
    show()
    expect(await screen.findByTestId('run-cancel')).toBeInTheDocument()
    expect(screen.queryByTestId('run-retry')).not.toBeInTheDocument()
    fireEvent.click(screen.getByTestId('run-cancel'))
    fireEvent.click(await screen.findByRole('button', { name: /确 认 取 消|确认取消/ }))
    await waitFor(() => expect(cancelPipelineRun).toHaveBeenCalledWith('run-1'))
    expect(await screen.findByText('已请求取消，运行即将中止')).toBeInTheDocument()
  })

  it('failed 运行显示重试按钮：点击后调用 retryPipelineRun', async () => {
    vi.mocked(getPipelineRunStatus).mockResolvedValue(runRow('failed'))
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ status: 'failed' })])
    show()
    expect(await screen.findByTestId('run-retry')).toBeInTheDocument()
    expect(screen.queryByTestId('run-cancel')).not.toBeInTheDocument()
    fireEvent.click(screen.getByTestId('run-retry'))
    await waitFor(() => expect(retryPipelineRun).toHaveBeenCalledWith('run-1'))
    expect(await screen.findByText('已发起重试，已成功节点将断点续跑')).toBeInTheDocument()
  })

  it('failed 运行顶部提示条内嵌重试按钮（原标题行按钮迁移）', async () => {
    vi.mocked(getPipelineRunStatus).mockResolvedValue(runRow('failed'))
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ status: 'failed' })])
    show()
    const alert = await screen.findByTestId('retry-alert')
    expect(alert.textContent).toContain('断点续跑')
    // 重试主操作位于顶部栏，提示条只保留说明
    expect(screen.getByTestId('run-retry')).toBeInTheDocument()
    expect(alert.contains(screen.getByTestId('run-retry'))).toBe(false)
  })

  it('终态运行（success）不渲染取消/重试按钮', async () => {
    vi.mocked(getPipelineRunStatus).mockResolvedValue(runRow('success'))
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ status: 'success' })])
    show()
    await screen.findAllByTestId('dag-run-node')
    expect(screen.queryByTestId('run-cancel')).not.toBeInTheDocument()
    expect(screen.queryByTestId('run-retry')).not.toBeInTheDocument()
  })

  it('时间线与任务大纲和诊断联动，仅显式操作才打开日志', async () => {
    const t0 = '2026-01-01T00:00:00Z'
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-1', node_name: 'build-1', status: 'success', started_at: t0, finished_at: '2026-01-01T00:01:00Z' }),
      view({ id: 'rn-2', node_name: 'deploy-1', node_type: 'argocd_deploy', status: 'running', started_at: '2026-01-01T00:01:00Z', depends_on: ['build-1'] }),
    ])
    show()
    const bars = await screen.findAllByTestId(/timeline-bar-/)
    expect(bars.length).toBe(2)
    fireEvent.click(screen.getByTestId('timeline-bar-rn-1'))
    expect(screen.getByTestId('timeline-bar-rn-1')).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByTestId('dag-outline-rn-1')).toHaveAttribute('aria-pressed', 'true')
    expect(within(screen.getByTestId('run-inspector')).getByRole('heading', { name: 'build-1' })).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    fireEvent.click(screen.getByTestId('run-open-node-log'))
    expect(await screen.findByRole('region', { name: /节点日志 · build-1/ })).toBeInTheDocument()
  })

  it('首屏定位失败但不打开日志；手动定位可清除遮挡失败节点的搜索词，点击查看日志再展开抽屉', async () => {
    vi.mocked(getPipelineRunStatus).mockResolvedValue(runRow('failed'))
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'good', node_name: 'checkout', status: 'success' }),
      view({ id: 'bad', node_name: 'build-1', status: 'failed', depends_on: ['checkout'],
        failure_detail: { stage: 'build', category: 'exec', summary: '没有找到 Dockerfile', source: 'platform', occurred_at: '' } }),
      view({ id: 'skipped', node_name: 'deploy-next', status: 'skipped', depends_on: ['build-1'] }),
    ])
    show()
    // 失败运行首屏自动定位失败节点且展示诊断摘要，但不自动弹日志遮挡画布
    expect(await screen.findByTestId('run-node-diagnosis')).toHaveTextContent('没有找到 Dockerfile')
    expect(screen.getByTestId('dag-outline-bad')).toHaveAttribute('aria-pressed', 'true')
    expect(screen.queryByTestId('node-log-dock')).not.toBeInTheDocument()
    const search = screen.getByRole('searchbox', { name: '搜索已有节点' })
    fireEvent.change(search, { target: { value: 'deploy-next' } })
    fireEvent.click(screen.getByTestId('dag-outline-skipped'))
    expect(screen.getByTestId('run-open-node-log')).toBeDisabled()
    fireEvent.click(screen.getByTestId('run-locate-failure'))
    expect(search).toHaveValue('')
    expect(screen.getByTestId('dag-outline-bad')).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByTestId('run-node-diagnosis')).toHaveTextContent('没有找到 Dockerfile')
    // 显式点击「查看失败日志」展开右侧宽日志抽屉，按 ESC 或点关闭按钮可收起
    fireEvent.click(screen.getByTestId('run-open-node-log'))
    const dock = await screen.findByTestId('node-log-dock')
    expect(dock).toHaveAttribute('aria-label', expect.stringContaining('build-1'))
    fireEvent.click(within(dock).getByRole('button', { name: '返回节点详情' }))
    expect(screen.queryByTestId('node-log-dock')).not.toBeInTheDocument()
  })

  it('切换运行重置搜索和选择，不接收上一运行的状态事件', async () => {
    vi.mocked(getPipelineRunNodes).mockImplementation(async (run_id) => [view({ run_id, id: 'shared-node-id', node_name: run_id })])
    const { changeRun } = show()
    fireEvent.click(await screen.findByTestId('dag-outline-shared-node-id'))
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'run-1' } })
    changeRun('run-2')
    expect(await screen.findByTestId('dag-outline-shared-node-id')).toHaveTextContent('run-2')
    // 切换运行后默认选中首个节点，检查器常驻有内容
    expect(screen.getByTestId('dag-outline-shared-node-id')).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('searchbox')).toHaveValue('')
    act(() => sseListeners.forEach((fn) => fn({ run_id: 'run-1', topic: 'pipeline.node_status', node_run_id: 'shared-node-id', status: 'failed' })))
    expect(screen.getByTestId('dag-outline-shared-node-id')).toHaveAttribute('data-status', 'running')
  })

  it('进度计数与总耗时：活跃运行显示 已完成 n/m 与实时耗时', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-1', status: 'success', started_at: '2026-01-01T00:00:00Z', finished_at: '2026-01-01T00:01:00Z', duration_seconds: 60 }),
      view({ id: 'rn-2', node_name: 'deploy-1', node_type: 'argocd_deploy', status: 'running', started_at: '2026-01-01T00:01:00Z' }),
    ])
    vi.mocked(getPipelineRunStatus).mockResolvedValue({
      ...runRow('running'),
      started_at: '2026-01-01T00:00:00Z',
    } as PipelineRun)
    show()
    await screen.findAllByTestId(/timeline-bar-/)
    expect(screen.getByTestId('run-progress').textContent).toMatch(/1\/2/)
    expect(screen.getByTestId('run-elapsed')).toBeTruthy()
  })

  it('全部未开始时隐藏甘特条', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ id: 'rn-1', status: 'pending' })])
    show()
    await screen.findByTestId('dag-run-canvas')
    expect(screen.queryByTestId('run-timeline')).toBeNull()
  })

  it('运行视图提供查看编排入口并回传 pipeline_id 与来源应用/环境', async () => {
    vi.mocked(getPipelineRunStatus).mockResolvedValue({
      ...runRow('running'),
      pipeline_id: 'pl-77',
      application_name: 'demo-app',
    } as PipelineRun)
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-1', status: 'success', node_name: 'build-1' }),
      view({ id: 'rn-deploy', node_name: 'deploy-1', node_type: 'argocd_deploy', status: 'success',
        config_snapshot: { app_name: 'demo-app', env_name: 'uat' } }),
    ])
    const onOpenEditor = vi.fn()
    show({ onOpenEditor })
    expect(await screen.findByTestId('open-editor')).toBeTruthy()
    fireEvent.click(screen.getByTestId('open-editor'))
    expect(onOpenEditor).toHaveBeenCalledWith('pl-77', { appName: 'demo-app', envName: 'uat' })
  })

  it('日志 Dock 打开时跟随大纲选中的节点', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-1', node_name: 'clone-1', node_type: 'git_clone', status: 'success' }),
      view({ id: 'rn-2', node_name: 'build-1', status: 'success' }),
    ])
    show()
    await screen.findAllByTestId('dag-run-node')
    // 打开 clone-1 的日志 Dock
    fireEvent.click(await screen.findByTestId('run-open-node-log'))
    expect(await screen.findByTestId('node-log-dock')).toHaveAttribute('aria-label', expect.stringContaining('clone-1'))
    // 大纲切换到 build-1：Dock 内容跟随，不再停留在 clone-1
    fireEvent.click(screen.getByTestId('dag-outline-rn-2'))
    expect(await screen.findByTestId('node-log-dock')).toHaveAttribute('aria-label', expect.stringContaining('build-1'))
  })

  it('HUD Commit 胶囊：git_clone 节点产出 GIT_COMMIT 时展示短哈希', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([
      view({ id: 'rn-clone', node_name: 'clone-1', node_type: 'git_clone', status: 'success', outputs: { GIT_COMMIT: '0123456789abcdef' } }),
    ])
    show()
    const pill = await screen.findByTestId('run-commit')
    expect(pill.textContent).toContain('01234567')
  })

  it('无 git_clone 产出时不渲染 Commit 胶囊', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ id: 'rn-1', status: 'success' })])
    show()
    await screen.findAllByTestId('dag-run-node')
    expect(screen.queryByTestId('run-commit')).toBeNull()
  })
})

describe('PipelineRunView 操作按钮权限对齐', () => {
  it('仅有 pipelines:view 权限时不渲染取消/重试/查看编排入口', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ status: 'running' })])
    useAuthStore.getState().setAuth({ id: 'u1', username: 'viewer', email: '', role: 'developer' }, ['pipelines:view'])
    const onOpenEditor = vi.fn()
    show({ onOpenEditor })
    await screen.findByTestId('topo-run-col-0')
    expect(screen.queryByTestId('run-cancel')).not.toBeInTheDocument()
    expect(screen.queryByTestId('open-editor')).not.toBeInTheDocument()
  })
})

describe('deriveFlowModels 引用保持（SSE 推送局部重建）', () => {
  const twoViews = () => [
    view({ id: 'rn-a', node_name: 'a' }),
    view({ id: 'rn-b', node_name: 'b', node_type: 'argocd_deploy', depends_on: ['a'] }),
  ]

  it('状态推送仅重建状态变化节点，其余节点引用保持', () => {
    const views = twoViews()
    const first = deriveFlowModels(views, {}, 0)
    const second = deriveFlowModels(views, { 'rn-a': { status: 'success', at: 1 } }, 0, first)
    const a1 = first.nodes.find((n) => n.id === 'rn-a')
    const a2 = second.nodes.find((n) => n.id === 'rn-a')
    expect(a2).not.toBe(a1)
    expect(a2 && a2.type === 'runNode' && a2.data.status).toBe('success')
    expect(second.nodes.find((n) => n.id === 'rn-b')).toBe(first.nodes.find((n) => n.id === 'rn-b'))
    expect(second.nodes.find((n) => n.id === 'rn-a') && second.nodes.find((n) => n.id === 'rn-b')).toBeTruthy()
  })

  it('下游状态未变的边引用保持；下游状态变化时边重建', () => {
    const views = twoViews()
    const first = deriveFlowModels(views, {}, 0)
    // a 状态推进不影响边（边只携带下游 b 的状态）
    const second = deriveFlowModels(views, { 'rn-a': { status: 'success', at: 1 } }, 0, first)
    expect(second.edges).toHaveLength(first.edges.length)
    expect(second.edges[0]).toBe(first.edges[0])
    // b 状态变化 → 携带该状态的边重建
    const third = deriveFlowModels(views, { 'rn-b': { status: 'success', at: 2 } }, 0, second)
    expect(third.edges[0]).not.toBe(second.edges[0])
    expect(third.edges[0].data?.targetStatus).toBe('success')
  })

  it('迟到的非终态覆盖被裁决恢复：view 引用保持 → 节点复用', () => {
    const views = [view({ id: 'rn-a', node_name: 'a', status: 'success' })]
    const first = deriveFlowModels(views, {}, 0)
    // 轮询时刻（10）晚于覆盖接收时刻（1）→ 覆盖失效，merged 引用不变
    const second = deriveFlowModels(views, { 'rn-a': { status: 'running', at: 1 } }, 10, first)
    expect(second.nodes.find((n) => n.id === 'rn-a')).toBe(first.nodes.find((n) => n.id === 'rn-a'))
  })

  it('状态覆盖仍在生效时，不保留新快照已经移除的诊断字段', () => {
    const snapshot = view({ failure_detail: { stage: 'build', category: 'exec', summary: '旧诊断', source: 'platform', occurred_at: '' } })
    const override = { [snapshot.id]: { status: 'failed' as const, at: 10 } }
    const first = deriveFlowModels([snapshot], override, 0)
    const updated = { ...snapshot }
    delete updated.failure_detail
    const second = deriveFlowModels([updated], override, 0, first)
    expect(second.sourceById.get(snapshot.id)).toMatchObject({ status: 'failed' })
    expect(second.sourceById.get(snapshot.id)).not.toHaveProperty('failure_detail')
  })

  it('阶段列 childCount 不变时引用保持', () => {
    const views = twoViews()
    const first = deriveFlowModels(views, {}, 0)
    const second = deriveFlowModels(views, { 'rn-a': { status: 'success', at: 1 } }, 0, first)
    expect(second.nodes.find((n) => n.type === 'stage')).toBe(first.nodes.find((n) => n.type === 'stage'))
  })

  it('前提：structuralSharing 内容不变时轮询响应保持 view 引用（main.tsx 未禁用）', async () => {
    // 两次 queryFn 返回内容相同但对象引用不同的快照（模拟轮询）
    const first = [view({ id: 'rn-a', node_name: 'a' })]
    let call = 0
    vi.mocked(getPipelineRunNodes).mockImplementation(() =>
      call++ === 0 ? Promise.resolve(first) : Promise.resolve([{ ...first[0] }]),
    )
    let data: PipelineRunNodeView[] | undefined
    function Probe() {
      const q = useQuery({
        queryKey: ['pipeline-run-nodes', 'run-1'],
        queryFn: () => getPipelineRunNodes('run-1'),
        refetchInterval: false,
      })
      data = q.data
      return null
    }
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <Probe />
      </QueryClientProvider>,
    )
    await waitFor(() => expect(data).toBe(first))
    await act(async () => {
      await client.refetchQueries({ queryKey: ['pipeline-run-nodes', 'run-1'] })
    })
    // structuralSharing 默认开启（main.tsx QueryClient 配置未禁用）：数组与元素引用均保持
    expect(data).toBe(first)
    expect(data?.[0]).toBe(first[0])
  })
})

describe('applySelection 选中态独立应用', () => {
  it('仅选中项换新引用，清空选中时返回原 models', () => {
    const models = deriveFlowModels(
      [
        view({ id: 'rn-a', node_name: 'a' }),
        view({ id: 'rn-b', node_name: 'b', node_type: 'argocd_deploy', depends_on: ['a'] }),
      ],
      {},
      0,
    )
    const withA = applySelection(models, 'rn-a', null)
    expect(applySelection(models, null, null)).toBe(models)
    expect(withA.nodes.find((n) => n.id === 'rn-a')?.selected).toBe(true)
    expect(withA.nodes.find((n) => n.id === 'rn-b')).toBe(models.nodes.find((n) => n.id === 'rn-b'))
    // 幂等：重复应用同一选中不再换引用
    expect(applySelection(withA, 'rn-a', null)).toBe(withA)
    // 切换选中：旧选中恢复原引用（去 selected），新选中换新
    const withB = applySelection(models, 'rn-b', null)
    expect(withB.nodes.find((n) => n.id === 'rn-a')).toBe(models.nodes.find((n) => n.id === 'rn-a'))
    expect(withB.nodes.find((n) => n.id === 'rn-b')?.selected).toBe(true)
  })

  it('边选中仅换该边引用', () => {
    const models = deriveFlowModels(
      [
        view({ id: 'rn-a', node_name: 'a' }),
        view({ id: 'rn-b', node_name: 'b', node_type: 'argocd_deploy', depends_on: ['a'] }),
      ],
      {},
      0,
    )
    const withEdge = applySelection(models, null, 'rn-a->rn-b')
    expect(withEdge.edges[0].selected).toBe(true)
    expect(withEdge.nodes).toBe(models.nodes)
  })
})

describe('ElapsedTicker（每秒 tick 下沉叶子组件）', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('活跃运行每秒自增：0s → 2s', async () => {
    vi.setSystemTime(new Date('2026-01-01T00:00:00Z'))
    render(<ElapsedTicker startedAt="2026-01-01T00:00:00Z" />)
    expect(screen.getByText('0s')).toBeTruthy()
    await act(async () => vi.advanceTimersByTime(2000))
    expect(screen.getByText('2s')).toBeTruthy()
  })

  it('tick 只重渲染叶子自身：相邻静态兄弟不随秒重渲染', async () => {
    vi.setSystemTime(new Date('2026-01-01T00:00:00Z'))
    let siblingRenders = 0
    render(
      <>
        <Profiler
          id="sibling"
          onRender={() => {
            siblingRenders += 1
          }}
        >
          <span data-testid="static-sibling">static</span>
        </Profiler>
        <ElapsedTicker startedAt="2026-01-01T00:00:00Z" />
      </>,
    )
    siblingRenders = 0 // 排除挂载初始 commit
    await act(async () => vi.advanceTimersByTime(2200))
    expect(screen.getByText('2s')).toBeTruthy()
    expect(siblingRenders).toBe(0)
  })

  it('终态显示固定时长，不再自增', async () => {
    render(<ElapsedTicker startedAt="2026-01-01T00:00:00Z" finishedAt="2026-01-01T00:01:05Z" />)
    expect(screen.getByText('1m5s')).toBeTruthy()
    await act(async () => vi.advanceTimersByTime(3000))
    expect(screen.getByText('1m5s')).toBeTruthy()
  })

  it('started_at 缺失时渲染为空', () => {
    const { container } = render(<ElapsedTicker />)
    expect(container.textContent).toBe('')
  })
})

describe('运行视图加载失败兜底', () => {
  it('节点列表接口失败时显示加载失败与重试按钮，不再误报“没有 DAG 节点”', async () => {
    vi.mocked(getPipelineRunNodes).mockRejectedValue(new Error('internal error'))
    show()
    expect(await screen.findByText('加载失败')).toBeInTheDocument()
    expect(screen.getByText('可能是网络波动或后端服务未响应，请稍后重试')).toBeInTheDocument()
    expect(screen.queryByText('该运行没有 DAG 节点（可能为非编排引擎构建）')).toBeNull()
    expect(screen.getByTestId('run-reload')).toBeInTheDocument()
  })

  it('点击重试重新拉取，恢复后画布正常渲染', async () => {
    vi.mocked(getPipelineRunNodes)
      .mockRejectedValueOnce(new Error('internal error'))
      .mockResolvedValue([view({ id: 'rn-1', node_name: 'build-1' })])
    show()
    expect(await screen.findByText('加载失败')).toBeInTheDocument()
    fireEvent.click(screen.getByTestId('run-reload'))
    expect(await screen.findByTestId('dag-run-node')).toBeInTheDocument()
    expect(screen.queryByText('加载失败')).toBeNull()
  })

  it('运行状态接口失败时顶部出现可重试告警，画布数据不受牵连照常渲染', async () => {
    vi.mocked(getPipelineRunStatus).mockRejectedValue(new Error('internal error'))
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ id: 'rn-1', node_name: 'build-1' })])
    show()
    expect(await screen.findByTestId('run-load-error')).toBeInTheDocument()
    expect(screen.getByTestId('run-reload')).toBeInTheDocument()
    expect(await screen.findByTestId('dag-run-node')).toBeInTheDocument()
  })
})

describe('SSE 断线重连提示', () => {
  it('SSE 重连中时显示实时连接断开横幅', async () => {
    mockSSEStatus.value = 'reconnecting'
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ id: 'rn-1', node_name: 'build-1' })])
    show()
    expect(await screen.findByTestId('sse-reconnecting')).toBeInTheDocument()
    expect(screen.getByText(/实时连接已断开/)).toBeInTheDocument()
  })

  it('连接正常或未连接时不显示横幅', async () => {
    mockSSEStatus.value = 'connected'
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ id: 'rn-1', node_name: 'build-1' })])
    show()
    expect(await screen.findByTestId('dag-run-node')).toBeInTheDocument()
    expect(screen.queryByTestId('sse-reconnecting')).toBeNull()

    mockSSEStatus.value = 'disconnected'
    expect(screen.queryByTestId('sse-reconnecting')).toBeNull()
  })
})
