import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import DashboardPage from './Dashboard'
import {
  getDashboardActivity,
  getDashboardDora,
  getDashboardDrift,
  getDashboardEnvironments,
  getDashboardFailureReasons,
  getDashboardHealth,
  getDashboardHeatmap,
  getDashboardOverview,
  getDashboardTrends,
} from '../api/dashboard'
import { listDeployments } from '../api/deployments'
import { listPipelineApprovals } from '../api/pipelines'
import { useAuthStore } from '../stores/authStore'
import type {
  DashboardHealth,
  DashboardTrends,
  DoraSummary,
  EnvironmentHealth,
  FailureReasonsResult,
  HeatmapResult,
} from '../types/dashboard'

// jsdom 无 canvas：mock echarts 实例与初始化入口
const { chartMock, initMock } = vi.hoisted(() => ({
  chartMock: { setOption: vi.fn(), resize: vi.fn(), dispose: vi.fn() },
  initMock: vi.fn(),
}))

vi.mock('../theme/echartsTheme', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../theme/echartsTheme')>()),
  echarts: {
    init: initMock.mockImplementation(() => chartMock),
    registerTheme: vi.fn(),
  },
}))

vi.mock('../api/dashboard', () => ({
  getDashboardOverview: vi.fn(),
  getDashboardTrends: vi.fn(),
  getDashboardEnvironments: vi.fn(),
  getDashboardActivity: vi.fn(),
  getDashboardDora: vi.fn(),
  getDashboardDrift: vi.fn(),
  getDashboardHealth: vi.fn(),
  getDashboardFailureReasons: vi.fn(),
  getDashboardHeatmap: vi.fn(),
}))

vi.mock('../api/applications', () => ({
  listAllApplications: vi.fn(() => Promise.resolve([])),
  listApplications: vi.fn(() =>
    Promise.resolve({
      items: [],
      total: 0,
      page: 1,
      page_size: 1,
      status_counts: { total: 0, healthy: 0, unhealthy: 0 },
    }),
  ),
}))

vi.mock('../api/deployments', () => ({
  listDeployments: vi.fn(() => Promise.resolve({ items: [], total: 0 })),
}))

vi.mock('../api/pipelines', () => ({
  listPipelineApprovals: vi.fn(() => Promise.resolve({ items: [], total: 0, page: 1, page_size: 20 })),
}))

const overviewData = {
  total_applications: 4,
  total_deployments_today: 3,
  deployments_yesterday: 1,
  deployment_success_rate: null,
  total_builds_today: 2,
  builds_yesterday: 2,
  build_success_rate: null,
  avg_deployment_duration: 210,
  avg_build_duration: 150,
}

const trendsData: DashboardTrends = {
  deployments: [
    { date: '2026-09-05', count: 2 },
    { date: '2026-09-06', count: 5 },
  ],
  builds: [
    { date: '2026-09-05', count: 3 },
    { date: '2026-09-06', count: 7 },
  ],
}

const doraData: DoraSummary = {
  days: 30,
  deployment_frequency: 0.23,
  lead_time_seconds: 3600,
  mttr_seconds: 7200,
  change_failure_rate: 0.89,
  methodology: '口径说明',
  daily: [{ date: '2026-10-20', deployments: 12, failures: 0 }],
}

const healthData: DashboardHealth = {
  score: 88,
  prev_score: 84,
  grade: '良好',
  window_days: 30,
  dimensions: [
    { key: 'build', label: '构建稳定性', value: 96.7, weight: 25 },
    { key: 'deploy', label: '部署成功率', value: 92, weight: 25, detail: '' },
    { key: 'approval', label: '审批时效', value: 88, weight: 25, detail: '4h SLA · 3 单' },
    { key: 'gitops', label: 'GitOps 一致性', value: 75, weight: 25, detail: '1/3 漂移' },
  ],
}

const devEnv: EnvironmentHealth = {
  environment: 'dev',
  is_active: true,
  cluster_status: 'healthy',
  total_pods: 12,
  deployments_last_24h: 2,
  deployment_success_rate: 100,
  degraded_apps: 0,
}

const emptyFailure: FailureReasonsResult = { window_hours: 24, total: 0, items: [] }
const emptyHeat: HeatmapResult = { days: 14, cells: [] }

function renderPage() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <DashboardPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.setState({
    user: { id: 'u1', username: 'admin', email: 'admin@example.com', role: 'admin' },
    permissions: null,
  })
  vi.mocked(getDashboardOverview).mockResolvedValue(overviewData)
  vi.mocked(getDashboardTrends).mockResolvedValue(trendsData)
  vi.mocked(getDashboardHealth).mockResolvedValue(healthData)
  vi.mocked(getDashboardEnvironments).mockResolvedValue([devEnv])
  vi.mocked(getDashboardActivity).mockResolvedValue([])
  vi.mocked(getDashboardDora).mockResolvedValue(doraData)
  vi.mocked(getDashboardFailureReasons).mockResolvedValue(emptyFailure)
  vi.mocked(getDashboardHeatmap).mockResolvedValue(emptyHeat)
  vi.mocked(getDashboardDrift).mockResolvedValue({ total_apps: 0, drift_apps: 0, items: [] })
  vi.mocked(listDeployments).mockResolvedValue({ items: [], total: 0 } as never)
  vi.mocked(listPipelineApprovals).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
})

describe('DashboardPage 页面骨架', () => {
  it('渲染新信息架构的面板标题与查询参数', async () => {
    renderPage()
    expect(await screen.findByText('交付健康度')).toBeInTheDocument()
    expect(screen.getByText('交付趋势')).toBeInTheDocument()
    expect(screen.getByText('需要你处理')).toBeInTheDocument()
    expect(screen.getByText('环境状态')).toBeInTheDocument()
    expect(screen.getByText('失败原因分布')).toBeInTheDocument()
    expect(screen.getByText('发布时段')).toBeInTheDocument()
    expect(screen.getByText('交付效能')).toBeInTheDocument()
    expect(screen.getByText('最近活动')).toBeInTheDocument()
    // 趋势与热力图均带 14 天窗口参数
    await waitFor(() => expect(getDashboardTrends).toHaveBeenCalledWith(14))
    await waitFor(() => expect(getDashboardHeatmap).toHaveBeenCalledWith(14))
  })

  it('statline 展示今日节奏与进行中实时数', async () => {
    vi.mocked(listDeployments).mockImplementation(async ({ status }: { status?: string }) =>
      status === 'running' ? ({ items: [], total: 2 } as never) : ({ items: [], total: 0 } as never),
    )
    renderPage()
    const statline = await screen.findByText('今日构建')
    expect(statline.closest('.ud-statline')!.textContent).toContain('今日部署')
    await waitFor(() =>
      expect(statline.closest('.ud-statline')!.textContent).toContain('2'),
    )
  })

  it('空平台时展示三步上手引导', async () => {
    vi.mocked(getDashboardOverview).mockResolvedValue({ ...overviewData, total_applications: 0 })
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    renderPage()
    expect(await screen.findByText('开始使用 UniDeploy')).toBeInTheDocument()
    expect(screen.getByText('连接第一个集群环境')).toBeInTheDocument()
    expect(screen.getByText('发起第一次部署')).toBeInTheDocument()
  })
})

describe('DashboardPage 交付健康度', () => {
  it('渲染环形仪表分数、评级与四维指标', async () => {
    renderPage()
    expect(await screen.findByText('88')).toBeInTheDocument()
    expect(screen.getByText('良好')).toBeInTheDocument()
    const healthCard = screen.getByText('交付健康度').closest('.ud-glass')!
    expect(healthCard.textContent).toContain('较上一周期 +4')
    expect(document.querySelector('.ud-health')!.textContent).toContain('构建稳定性')
    expect(document.querySelector('.ud-health')!.textContent).toContain('GitOps 一致性')
    // 最弱项（gitops 75 < 90）触发提示
    expect(document.querySelector('.ud-health')!.textContent).toContain('偏低')
    // 四条维度条
    expect(document.querySelectorAll('.ud-health-dim')).toHaveLength(4)
  })

  it('无样本时显示占位与无样本评级', async () => {
    vi.mocked(getDashboardHealth).mockResolvedValue({
      score: null,
      prev_score: null,
      grade: '',
      window_days: 30,
      dimensions: [
        { key: 'build', label: '构建稳定性', value: null, weight: 25 },
        { key: 'deploy', label: '部署成功率', value: null, weight: 25 },
        { key: 'approval', label: '审批时效', value: null, weight: 25 },
        { key: 'gitops', label: 'GitOps 一致性', value: null, weight: 25 },
      ],
    })
    renderPage()
    await waitFor(() => expect(screen.getByText('无样本')).toBeInTheDocument())
    const healthCard = document.querySelector('.ud-health')!
    expect(healthCard.textContent).toContain('—')
    // 原型拍板：无「四维加权合成」解释块，无样本时 delta 不渲染
    expect(healthCard.textContent).not.toContain('四维加权合成')
    expect(healthCard.textContent).not.toContain('较上一周期')
  })
})

describe('DashboardPage 需要你处理（待办队列）', () => {
  it('待审批 / 漂移 / 失败聚合成队列并按优先级排序', async () => {
    vi.mocked(listDeployments).mockImplementation(async ({ status }: { status?: string }) => {
      if (status === 'pending_approval') {
        return {
          items: [
            {
              id: 'd1',
              created_at: new Date(Date.now() - 1 * 3600_000).toISOString(),
              application: { name: 'orders-api' },
            },
          ],
          total: 2,
        } as never
      }
      return { items: [], total: 0 } as never
    })
    vi.mocked(getDashboardDrift).mockResolvedValue({
      total_apps: 3,
      drift_apps: 1,
      items: [{ application: 'orders-api', environment: 'dev', sync_status: 'Synced', checked_at: new Date().toISOString() }],
    })
    vi.mocked(getDashboardFailureReasons).mockResolvedValue({
      window_hours: 24,
      total: 3,
      items: [{ reason: '镜像拉取超时', count: 3 }],
    })
    renderPage()
    await waitFor(() => expect(screen.getByText('待审批部署')).toBeInTheDocument())
    // 队列首项为最高优先级（审批），其后为漂移与失败
    const queue = document.querySelector('.ud-queue')!
    const titles = [...queue.querySelectorAll('.ud-queue-title')].map((el) => el.textContent)
    expect(titles[0]).toContain('待审批部署')
    expect(titles).toEqual(
      expect.arrayContaining([
        expect.stringContaining('GitOps 漂移'),
        expect.stringContaining('构建 / 部署失败'),
      ]),
    )
    // 超过 3h 剩余 < 0.5h 未超 → 未标紧急；这里最早剩余 0.5h 整 → 不触发
    expect(screen.queryByText('紧急')).not.toBeInTheDocument()
  })

  it('临近 SLA 的待审批标紧急', async () => {
    vi.mocked(listDeployments).mockImplementation(async ({ status }: { status?: string }) => {
      if (status === 'pending_approval') {
        return {
          items: [
            {
              id: 'd1',
              created_at: new Date(Date.now() - 3.6 * 3600_000).toISOString(),
              application: { name: 'orders-api' },
            },
          ],
          total: 1,
        } as never
      }
      return { items: [], total: 0 } as never
    })
    renderPage()
    expect(await screen.findByText('紧急')).toBeInTheDocument()
  })

  it('无待办时展示全部处理完毕空态', async () => {
    renderPage()
    expect(
      await screen.findByText('没有待审批、异常环境、配置漂移或近 24h 失败'),
    ).toBeInTheDocument()
  })
})

describe('DashboardPage 环境状态矩阵', () => {
  it('渲染 pods、成功率与 GitOps 同步态', async () => {
    vi.mocked(getDashboardDrift).mockResolvedValue({
      total_apps: 3,
      drift_apps: 1,
      items: [{ application: 'orders-api', environment: 'dev', sync_status: 'Synced', checked_at: new Date().toISOString() }],
    })
    renderPage()
    await waitFor(() => expect(screen.getByText('dev')).toBeInTheDocument())
    const matrix = document.querySelector('.ud-envmat')!
    expect(matrix.textContent).toContain('12')
    expect(screen.getByText('待同步')).toBeInTheDocument()
  })

  it('异常环境显示异常 pill', async () => {
    vi.mocked(getDashboardEnvironments).mockResolvedValue([
      { ...devEnv, cluster_status: 'unhealthy' },
    ])
    renderPage()
    await waitFor(() =>
      expect(document.querySelector('.ud-envmat-pill.is-bad')).toBeInTheDocument(),
    )
    expect(document.querySelector('.ud-envmat')!.textContent).toContain('dev')
  })

  it('部分环境 ArgoCD 列表失败时该环境同步态显示未知而非已同步', async () => {
    vi.mocked(getDashboardDrift).mockResolvedValue({
      total_apps: 3,
      drift_apps: 0,
      unavailable_envs: ['dev'],
      items: [],
    })
    renderPage()
    await waitFor(() => expect(screen.getByText('dev')).toBeInTheDocument())
    const pill = document.querySelector('.ud-sync-pill.is-unknown')
    expect(pill).toBeInTheDocument()
    expect(pill!.textContent).toBe('未知')
    expect(screen.queryByText('已同步')).not.toBeInTheDocument()
  })

  it('drift 查询整体失败时全部环境同步态显示未知', async () => {
    vi.mocked(getDashboardDrift).mockRejectedValue(new Error('argo down'))
    renderPage()
    await waitFor(() =>
      expect(document.querySelector('.ud-sync-pill.is-unknown')).toBeInTheDocument(),
    )
    expect(screen.queryByText('已同步')).not.toBeInTheDocument()
  })
})

describe('DashboardPage 失败原因分布与热力图', () => {
  it('按计数降序渲染失败原因条', async () => {
    vi.mocked(getDashboardFailureReasons).mockResolvedValue({
      window_hours: 24,
      total: 5,
      items: [
        { reason: '镜像拉取超时', count: 3 },
        { reason: '节点 config 缺少必填字段 script', count: 2 },
      ],
    })
    renderPage()
    await waitFor(() =>
      expect(document.querySelectorAll('.ud-faildist-item')).toHaveLength(2),
    )
    const dist = document.querySelector('.ud-faildist')!
    expect(dist.textContent).toContain('镜像拉取超时')
    expect(dist.textContent).toContain('节点 config 缺少必填字段 script')
  })

  it('近 24h 无失败展示平稳空态', async () => {
    renderPage()
    expect(
      await screen.findByText('构建与部署运行平稳'),
    ).toBeInTheDocument()
  })

  it('热力图按 4h × 星期渲染分桶与图例', async () => {
    vi.mocked(getDashboardHeatmap).mockResolvedValue({
      days: 14,
      cells: [
        { dow: 3, bucket: 3, count: 5 },
        { dow: 3, bucket: 5, count: 2 },
      ],
    })
    renderPage()
    const heat = await waitFor(() => {
      const el = document.querySelector('.ud-heat')
      if (!el) throw new Error('heat not rendered yet')
      return el
    })
    // 原型拍板：格子纯色无数字；计数在 foot 汇总行
    expect(heat.textContent).toContain('单桶最高 5 次')
    expect(document.querySelectorAll('.ud-heat-cell')).toHaveLength(42)
    // 展示口径为本地时区（后端 bucket 为 UTC），期望值按测试环境时区换算
    const off = -new Date().getTimezoneOffset() / 60
    const hh = (h: number) => String(((h % 24) + 24) % 24).padStart(2, '0')
    const label = `${hh(3 * 4 + off)}–${hh(3 * 4 + off + 4)}`
    expect(screen.getByText(new RegExp(`最集中 周三 ${label}`))).toBeInTheDocument()
    expect(document.querySelector('.ud-heat-scale')).toBeInTheDocument()
  })
})

describe('DashboardPage 交付效能与最近部署', () => {
  it('DORA 4 盒渲染数值与评级（含变更失败率评级）', async () => {
    renderPage()
    // 部署频率展示口径为次/周（0.23 次/天 × 7 ≈ 1.6）
    expect(await screen.findByText('1.6')).toBeInTheDocument()
    expect(screen.getByText('次/周')).toBeInTheDocument()
    expect(screen.getByText('部署频率')).toBeInTheDocument()
    expect(screen.getByText('变更前置时间')).toBeInTheDocument()
    expect(screen.getByText('变更失败率')).toBeInTheDocument()
    expect(screen.getByText('平均部署耗时')).toBeInTheDocument()
    // 平均部署耗时 210s → 3m 30s 精英档；变更失败率 89% 样本 12 ≥ 10 → 待改进评级徽章渲染
    expect(screen.getByText('3m 30s')).toBeInTheDocument()
    const cells = document.querySelectorAll('.ud-doragrid-cell')
    expect(cells).toHaveLength(4)
    expect(cells[2].querySelector('.ud-dora-grade')).toHaveTextContent('待改进')
  })

  it('DORA 接口失败时展示错误告警而不是无限骨架屏', async () => {
    vi.mocked(getDashboardDora).mockRejectedValue(new Error('dora down'))
    renderPage()
    expect(await screen.findByText('交付效能数据加载失败')).toBeInTheDocument()
  })

  it('需要你处理队列汇总 DAG 流水线待审批单', async () => {
    vi.mocked(listPipelineApprovals).mockResolvedValue({
      items: [
        {
          id: 'pa-1',
          run_id: 'r-1',
          node_run_id: 'nr-1',
          attempt: 1,
          status: 'pending',
          approvers: ['admin'],
          approved_by: null,
          rejected_by: null,
          comment: null,
          expires_at: new Date(Date.now() + 3600_000).toISOString(),
          created_at: new Date(Date.now() - 1800_000).toISOString(),
          updated_at: new Date().toISOString(),
          application_id: 'app-1',
          application_name: 'pay-svc',
          node_name: '上线审批',
          triggered_by: 'alice',
          run_status: 'running',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    })
    renderPage()
    expect(await screen.findByText('待审批流水线')).toBeInTheDocument()
  })

  it('趋势/失败原因/环境状态查询出错时展示错误文案而不叠空态或冒充平稳', async () => {
    vi.mocked(getDashboardTrends).mockRejectedValue(new Error('trends down'))
    vi.mocked(getDashboardFailureReasons).mockRejectedValue(new Error('failure down'))
    vi.mocked(getDashboardEnvironments).mockRejectedValue(new Error('env down'))
    renderPage()
    expect(await screen.findByText('趋势数据加载失败')).toBeInTheDocument()
    expect(screen.queryByText('暂无趋势数据')).not.toBeInTheDocument()
    expect(await screen.findByText('失败原因分布加载失败，稍后自动重试')).toBeInTheDocument()
    expect(screen.queryByText('构建与部署运行平稳')).not.toBeInTheDocument()
    expect(await screen.findByText('环境状态加载失败，稍后自动重试')).toBeInTheDocument()
  })

  it('最近活动表同时渲染部署与构建行，并区分类型标签', async () => {
    vi.mocked(getDashboardActivity).mockResolvedValue([
      {
        id: '1',
        type: 'deployment',
        application_name: 'orders-api',
        environment: 'dev',
        image_tag: 'v1.2.0',
        status: 'success',
        operator: 'admin',
        duration_seconds: 95,
        build_number: null,
        error_summary: null,
        created_at: new Date().toISOString(),
        detail_url: '/deployments/history?id=1',
      },
      {
        id: '2',
        type: 'build',
        application_name: 'orders-api',
        environment: null,
        image_tag: null,
        status: 'success',
        operator: 'admin',
        duration_seconds: 30,
        build_number: 42,
        error_summary: null,
        created_at: new Date().toISOString(),
        detail_url: '/builds/2',
      },
    ])
    renderPage()
    expect((await screen.findAllByText('orders-api')).length).toBe(2)
    expect(screen.getByText('v1.2.0')).toBeInTheDocument()
    expect(screen.getByText('#42')).toBeInTheDocument()
    expect(document.querySelectorAll('.ud-recent-row')).toHaveLength(2)
  })

  it('drift_apps=0 但存在 unavailable_envs 时，队列展示「GitOps 检测受限」并可点开抽屉查看不可达环境', async () => {
    vi.mocked(getDashboardDrift).mockResolvedValue({
      total_apps: 0,
      drift_apps: 0,
      unavailable_envs: ['prod-hz'],
      items: [],
    })
    renderPage()
    const item = await screen.findByText('GitOps 检测受限')
    fireEvent.click(item)
    expect(await screen.findByText(/以下环境检测不可用：prod-hz/)).toBeInTheDocument()
  })
})

describe('DashboardPage 趋势图（echarts）', () => {
  it('数据就绪后 setOption 携带部署/构建与失败散点序列，且仅合并 14 天窗口内的 DORA 失败数', async () => {
    vi.mocked(getDashboardDora).mockResolvedValue({
      ...doraData,
      daily: [
        { date: '2026-08-20', deployments: 4, failures: 9 },
        { date: '2026-09-06', deployments: 5, failures: 1 },
      ],
    })
    renderPage()
    await waitFor(() => {
      const last = chartMock.setOption.mock.calls.slice(-1)[0]![0] as {
        xAxis: { data: string[] }
      }
      expect(last.xAxis.data).toEqual(['09-05', '09-06'])
    })
    const option = chartMock.setOption.mock.calls.slice(-1)[0]![0] as {
      xAxis: { data: string[] }
      series: { name: string; data: unknown[] }[]
    }
    expect(option.xAxis.data).toEqual(['09-05', '09-06'])
    // 原型拍板：构建=蓝在左（series[0]）、部署=绿在右（series[1]）
    expect(option.series[0]).toMatchObject({ name: '构建', type: 'bar', data: [3, 7] })
    expect(option.series[1]).toMatchObject({ name: '部署', type: 'bar', data: [2, 5] })
    // 窗口外 2026-08-20 的 9 次失败不应混入 14 天趋势图和汇总口径
    expect(option.series[2]).toMatchObject({ name: '部署失败', type: 'line', data: [0, 1] })
    const failChip = document.querySelector('.is-fail-chip')
    expect(failChip).toHaveTextContent('部署失败 1')
  })

  it('组件卸载时 dispose 图表实例', async () => {
    const { unmount } = renderPage()
    await waitFor(() => expect(initMock).toHaveBeenCalled())
    unmount()
    expect(chartMock.dispose).toHaveBeenCalled()
  })

  it('S15：普通研发角色默认进入「我的工作台」视图，并支持一键切回运营大盘', async () => {
    window.localStorage.removeItem('unideploy-dashboard-view')
    useAuthStore.getState().setAuth({ id: 'dev-1', username: 'alice', email: 'a@b.c', role: 'developer' })
    useAuthStore.getState().setPermissions(['applications:view', 'deployments:create'])
    renderPage()
    expect(await screen.findByText('常用应用快捷发布')).toBeInTheDocument()
    expect(screen.getByText('进行中与待处理')).toBeInTheDocument()
    // 点击顶部切换器可查看运营大盘
    fireEvent.click(screen.getByText('运营大盘'))
    expect(await screen.findByText('交付健康度')).toBeInTheDocument()
    window.localStorage.removeItem('unideploy-dashboard-view')
  })
})
