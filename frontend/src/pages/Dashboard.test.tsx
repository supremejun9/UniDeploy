import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import DashboardPage from './Dashboard'
import {
  getDashboardActivity,
  getDashboardDora,
  getDashboardEnvironments,
  getDashboardOverview,
  getDashboardTrends,
  getDashboardResources,
} from '../api/dashboard'
import { listAllApplications, listApplications } from '../api/applications'
import { listDeployments } from '../api/deployments'
import { useAuthStore } from '../stores/authStore'
import type { DashboardTrends, DoraSummary, EnvironmentHealth } from '../types/dashboard'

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
  getDashboardResources: vi.fn(() => new Promise(() => {})),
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

const overviewData = {
  total_applications: 4,
  total_deployments_today: 0,
  deployments_yesterday: 0,
  deployment_success_rate: null,
  total_builds_today: 0,
  builds_yesterday: 0,
  build_success_rate: null,
  avg_deployment_duration: null,
  avg_build_duration: null,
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
  // 样本 ≥10：失败率参与评级与预警；前置时长 ≥5 次评级
  daily: [{ date: '2026-10-20', deployments: 12, failures: 0 }],
}

const devEnv: EnvironmentHealth = {
  environment: 'dev',
  is_active: true,
  cluster_status: 'healthy',
  total_pods: 435,
  deployments_last_24h: 0,
  deployment_success_rate: null,
  degraded_apps: 0,
}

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

describe('DashboardPage TrendChart（F-04）', () => {
  let resolveTrends!: (v: DashboardTrends) => void

  beforeEach(() => {
    // 只清调用记录，不清 mock 实现（echarts mock 工厂只执行一次，
    // restoreAllMocks 会把 vi.fn 的实现一并清除，导致后续用例 init 返回 undefined）
    vi.clearAllMocks()
    vi.mocked(getDashboardOverview).mockResolvedValue(overviewData)
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    // DORA 请求保持 pending：指标卡停留在 Skeleton，不影响趋势图断言
    vi.mocked(getDashboardDora).mockImplementation(() => new Promise<DoraSummary>(() => {}))
    // 趋势请求保持 pending，由用例手动放行，模拟「数据未就绪 → 就绪」的时序
    vi.mocked(getDashboardTrends).mockImplementation(
      () =>
        new Promise<DashboardTrends>((resolve) => {
          resolveTrends = resolve
        }),
    )
  })

  it('请求携带 14 天窗口参数（图表 7 天 + 前一周环比）', async () => {
    renderPage()
    await waitFor(() => expect(getDashboardTrends).toHaveBeenCalledWith(14))
    expect(getDashboardDora).toHaveBeenCalledWith(30)
  })

  it('数据未就绪时图表容器已挂载并完成 init，不触发 setOption', async () => {
    renderPage()

    await waitFor(() => {
      // 页面含趋势图与 DORA 复合图两个图表实例
      expect(initMock).toHaveBeenCalledTimes(2)
    })
    expect(initMock.mock.calls[0][0]).toBeInstanceOf(HTMLDivElement)
    expect(chartMock.setOption).not.toHaveBeenCalled()
  })

  it('趋势数据就绪后应触发 setOption 且携带趋势数据', async () => {
    renderPage()
    await waitFor(() => expect(initMock).toHaveBeenCalled())

    resolveTrends(trendsData)

    await waitFor(() => {
      expect(chartMock.setOption).toHaveBeenCalled()
    })
    const option = chartMock.setOption.mock.calls[0][0] as {
      xAxis: { data: string[] }
      series: { name: string; data: number[] }[]
    }
    expect(option.xAxis.data).toEqual(['09-05', '09-06'])
    expect(option.series[0]).toMatchObject({ name: '部署', data: [2, 5] })
    expect(option.series[1]).toMatchObject({ name: '构建', data: [3, 7] })
  })

  it('窗口 resize 应触发 chart.resize', async () => {
    renderPage()
    await waitFor(() => expect(initMock).toHaveBeenCalled())

    window.dispatchEvent(new Event('resize'))

    expect(chartMock.resize).toHaveBeenCalled()
  })

  it('组件卸载时应移除 resize 监听并 dispose 实例', async () => {
    const { unmount } = renderPage()
    await waitFor(() => expect(initMock).toHaveBeenCalled())

    unmount()

    expect(chartMock.dispose).toHaveBeenCalled()
    // 卸载后再触发 resize：监听已移除，实例不应再收到 resize
    chartMock.resize.mockClear()
    window.dispatchEvent(new Event('resize'))
    expect(chartMock.resize).not.toHaveBeenCalled()
  })

  it('页面应渲染趋势卡片标题（容器常驻不阻塞整页渲染）', async () => {
    renderPage()
    expect(await screen.findByText('近 7 天趋势')).toBeInTheDocument()
  })
})

// DORA 面板：4 盒指标（失败率超阈值浅红预警）
describe('DashboardPage DoraPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(getDashboardOverview).mockResolvedValue(overviewData)
    vi.mocked(getDashboardTrends).mockResolvedValue({ deployments: [], builds: [] })
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    vi.mocked(getDashboardResources).mockImplementation(() => new Promise(() => {}))
  })

  it('DORA 数据就绪后渲染 4 盒指标，失败率超阈值触发预警样式', async () => {
    vi.mocked(getDashboardDora).mockResolvedValue(doraData)
    renderPage()

    expect(await screen.findByText('DORA 指标 (30 天)')).toBeInTheDocument()
    // 数据就绪后：频率两位小数 + 次/天；前置时长 3600s → 60m；MTTR 7200s → 120m；失败率 89.0%
    expect(await screen.findByText('0.23')).toBeInTheDocument()
    expect(screen.getByText('部署频率')).toBeInTheDocument()
    expect(screen.getByText('0.23')).toBeInTheDocument()
    expect(screen.getByText('次/天')).toBeInTheDocument()
    expect(screen.getByText('变更前置时长 (中位数)')).toBeInTheDocument()
    expect(screen.getByText('60m')).toBeInTheDocument()
    expect(screen.getByText('MTTR (中位数)')).toBeInTheDocument()
    expect(screen.getByText('120m')).toBeInTheDocument()
    expect(screen.getByText('变更失败率')).toBeInTheDocument()
    expect(screen.getByText('89.0')).toBeInTheDocument()
    // 样本充分时评级徽章：频率 0.23 次/天 → HIGH，前置 3600s 不低于 Elite 阈值 → HIGH，MTTR 2h → HIGH，失败率 89% → LOW
    expect(document.querySelectorAll('.ud-dora-grade')).toHaveLength(4)
    expect(screen.getAllByText('HIGH')).toHaveLength(3)
    expect(screen.getByText('LOW')).toBeInTheDocument()
    // 仅失败率盒带预警样式
    expect(document.querySelectorAll('.ud-dora-metric-alert')).toHaveLength(1)
  })

  it('失败率样本不足时降噪为灰态占位，不触发预警样式', async () => {
    vi.mocked(getDashboardDora).mockResolvedValue({
      ...doraData,
      change_failure_rate: 1,
      daily: [{ date: '2026-10-20', deployments: 3, failures: 3 }],
    })
    renderPage()

    expect(await screen.findByText('变更失败率')).toBeInTheDocument()
    // 3/3=100% 但样本 <10 → 显示 '--' 与样本提示，无红色预警盒
    await screen.findByText(/3\/3 次失败，样本/)
    expect(document.querySelectorAll('.ud-dora-metric-alert')).toHaveLength(0)
    expect(document.querySelectorAll('.ud-dora-grade')).toHaveLength(1) // 仅 MTTR（样本 3<5 前置/频率不评级）
  })

  it('失败率低于阈值时不带预警样式，平均耗时缺数据显示占位符', async () => {
    vi.mocked(getDashboardDora).mockResolvedValue({ ...doraData, change_failure_rate: 0.032 })
    renderPage()

    expect(await screen.findByText('变更失败率')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByText('3.2')).toBeInTheDocument())
    expect(document.querySelectorAll('.ud-dora-metric-alert')).toHaveLength(0)
    expect(screen.getByText('--')).toBeInTheDocument()
  })
})

describe('DashboardPage StatusHero 态势条', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    useAuthStore.setState({
      user: { id: 'u1', username: 'admin', email: 'admin@example.com', role: 'admin' },
      permissions: null,
    })
    vi.mocked(getDashboardOverview).mockResolvedValue(overviewData)
    vi.mocked(getDashboardTrends).mockResolvedValue({ deployments: [], builds: [] })
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    vi.mocked(getDashboardResources).mockImplementation(() => new Promise(() => {}))
    vi.mocked(getDashboardDora).mockImplementation(() => new Promise(() => {}))
    vi.mocked(listAllApplications).mockResolvedValue([])
    vi.mocked(listDeployments).mockResolvedValue({ items: [], total: 0 } as never)
  })

  it('异常应用计数与应用管理同口径（with_runtime status_counts）', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [],
      total: 3,
      page: 1,
      page_size: 1,
      status_counts: { total: 3, healthy: 1, unhealthy: 2 },
    } as never)
    // 环境级 ArgoCD degraded_apps 与应用管理不一致时，以应用管理口径为准
    vi.mocked(getDashboardEnvironments).mockResolvedValue([{ ...devEnv, degraded_apps: 0 }])
    renderPage()

    const chip = await screen
      .findByText('异常应用')
      .then((el) => el.closest('.ud-hero-chip'))
    expect(chip).not.toBeNull()
    await waitFor(() =>
      expect(chip!.querySelector('.ud-hero-num')?.textContent).toBe('2'),
    )
    expect(chip!.querySelector('.ud-hero-dot')).toHaveStyle({ background: 'var(--ud-error)' })
    expect(listApplications).toHaveBeenCalledWith(
      expect.objectContaining({ with_runtime: true }),
    )
  })
})

// 第一排双等宽卡：发布概览 / 构建与效率
describe('DashboardPage OverviewGroups', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(getDashboardOverview).mockResolvedValue(overviewData)
    vi.mocked(getDashboardTrends).mockResolvedValue({ deployments: [], builds: [] })
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    vi.mocked(getDashboardResources).mockImplementation(() => new Promise(() => {}))
    vi.mocked(getDashboardDora).mockResolvedValue(doraData)
  })

  it('渲染发布概览与构建与效率双卡及 6 项指标', async () => {
    renderPage()

    expect(await screen.findByText('发布概览')).toBeInTheDocument()
    expect(screen.getByText('构建与效率')).toBeInTheDocument()
    expect(screen.getByText('应用总数')).toBeInTheDocument()
    expect(screen.getByText('今日部署')).toBeInTheDocument()
    expect(screen.getByText('部署成功率')).toBeInTheDocument()
    expect(screen.getByText('今日构建')).toBeInTheDocument()
    expect(screen.getByText('构建成功率')).toBeInTheDocument()
    expect(screen.getByText('平均部署耗时 (30天)')).toBeInTheDocument()
    // 数字滚动到位后展示应用总数 4
    await waitFor(() => expect(screen.getByText('4')).toBeInTheDocument())
    // 平均部署耗时缺数据 → 占位符（DORA 前置/MTTR 有值，仅此一处 --）
    expect(screen.getByText('--')).toBeInTheDocument()
  })
})

// 第二排右卡：环境健康
describe('DashboardPage EnvironmentPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(getDashboardOverview).mockResolvedValue(overviewData)
    vi.mocked(getDashboardTrends).mockResolvedValue({ deployments: [], builds: [] })
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    vi.mocked(getDashboardResources).mockImplementation(() => new Promise(() => {}))
    vi.mocked(getDashboardDora).mockImplementation(() => new Promise(() => {}))
    vi.mocked(getDashboardEnvironments).mockResolvedValue([devEnv])
  })

  it('渲染环境卡：健康徽标 + pods / 24h 部署 / 成功率', async () => {
    renderPage()

    expect(await screen.findByText('环境健康')).toBeInTheDocument()
    expect(await screen.findByText('dev')).toBeInTheDocument()
    expect(screen.getByText('健康')).toBeInTheDocument()
    expect(screen.getByText('435 pods')).toBeInTheDocument()
    expect(screen.getByText('24h 部署 0')).toBeInTheDocument()
    // 24h 无部署 → 无样本语义「—」而非误导性 0%
    expect(screen.getByText('成功率 —')).toBeInTheDocument()
    expect(screen.queryByText(/降级/)).not.toBeInTheDocument()
  })

  it('降级环境展示异常徽标与降级点名提示', async () => {
    vi.mocked(getDashboardEnvironments).mockResolvedValue([
      { ...devEnv, cluster_status: 'unhealthy', degraded_apps: 2, degraded_app_names: ['payment-gateway', 'risk-engine'] },
    ])
    renderPage()

    expect(await screen.findByText('异常')).toBeInTheDocument()
    expect(screen.getByText('降级 2 个应用：payment-gateway、risk-engine')).toBeInTheDocument()
  })

  it('无环境数据时展示空状态', async () => {
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    renderPage()

    expect(await screen.findByText('暂无环境数据')).toBeInTheDocument()
  })
})

describe('Dashboard activity filter and process resources', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(getDashboardOverview).mockResolvedValue(overviewData)
    vi.mocked(getDashboardTrends).mockResolvedValue({ deployments: [], builds: [] })
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    vi.mocked(getDashboardDora).mockImplementation(() => new Promise(() => {}))
    vi.mocked(getDashboardResources).mockImplementation(() => new Promise(() => {}))
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    vi.mocked(listAllApplications).mockResolvedValue([])
  })

  const activities = (count: number) =>
    Array.from({ length: count }, (_, i) => ({
      id: String(i),
      type: 'deployment' as const,
      application_name: `test-app-${i + 1}`,
      environment: null,
      image_tag: null,
      status: 'success',
      operator: 'admin',
      duration_seconds: 5,
      build_number: null,
      error_summary: null,
      created_at: new Date(Date.UTC(2026, 9, 9, 12, 0, count - i)).toISOString(),
      detail_url: `/deployments/history?id=${i}`,
    }))

  it('sorts and caps at the latest 20 activities, showing 10 per page', async () => {
    vi.mocked(getDashboardActivity).mockResolvedValue(activities(25).reverse())
    renderPage()
    expect(await screen.findByText('test-app-1')).toBeInTheDocument()
    expect(screen.getByText('test-app-10')).toBeInTheDocument()
    expect(screen.queryByText('test-app-11')).not.toBeInTheDocument()
    expect(screen.getByText('最近 20 条活动，每页 10 条')).toBeInTheDocument()
    fireEvent.click(screen.getByTitle('2'))
    expect(screen.getByText('test-app-11')).toBeInTheDocument()
    expect(screen.getByText('test-app-20')).toBeInTheDocument()
    expect(screen.queryByText('test-app-1')).not.toBeInTheDocument()
    expect(screen.queryByText('test-app-21')).not.toBeInTheDocument()
    expect(screen.queryByTitle('3')).not.toBeInTheDocument()
    fireEvent.click(screen.getByTitle('1'))
    expect(screen.getByText('test-app-1')).toBeInTheDocument()
  })

  it('仅失败筛选后只显示失败/中止项并展示失败计数', async () => {
    const mixed = [
      ...activities(3),
      {
        ...activities(1)[0],
        id: 'f-1',
        application_name: 'fail-app',
        status: 'failed',
        error_summary: 'ArgoCD 同步超时',
      },
      { ...activities(1)[0], id: 'a-1', application_name: 'abort-app', status: 'aborted' },
    ]
    vi.mocked(getDashboardActivity).mockResolvedValue(mixed)
    renderPage()
    expect(await screen.findByText('fail-app')).toBeInTheDocument()

    fireEvent.click(screen.getByText('仅失败'))

    expect(await screen.findByText('2 条失败记录，每页 10 条')).toBeInTheDocument()
    expect(screen.getByText('fail-app')).toBeInTheDocument()
    expect(screen.getByText('abort-app')).toBeInTheDocument()
    expect(screen.queryByText('test-app-1')).not.toBeInTheDocument()
  })

  it('部署/构建类型筛选与状态分布微条', async () => {
    const mixed = [
      ...activities(2),
      {
        ...activities(1)[0],
        id: 'b-1',
        type: 'build' as const,
        application_name: 'build-app',
        status: 'success',
      },
    ]
    vi.mocked(getDashboardActivity).mockResolvedValue(mixed)
    renderPage()
    expect(await screen.findByText('test-app-1')).toBeInTheDocument()
    // 分布微条：2 部署成功 + 1 构建成功 → 全绿
    expect(document.querySelector('.ud-act-segbar')).toBeInTheDocument()
    expect(document.querySelectorAll('.ud-act-seg-success')).toHaveLength(1)

    // Segmented 选项与面板头摘要文案可能重名，限定在活动工具条内点击
    const clickFilter = (label: string) => {
      const toolbar = document.querySelector('.ud-act-toolbar')!
      const target = [...toolbar.querySelectorAll('.ant-segmented-item-label')].find(
        (el) => el.textContent === label,
      )
      expect(target).toBeDefined()
      fireEvent.click(target!)
    }

    clickFilter('构建')
    expect(await screen.findByText('build-app')).toBeInTheDocument()
    expect(screen.queryByText('test-app-1')).not.toBeInTheDocument()
    expect(screen.getByText('1 条构建记录，每页 10 条')).toBeInTheDocument()

    clickFilter('部署')
    expect(await screen.findByText('test-app-1')).toBeInTheDocument()
    expect(screen.queryByText('build-app')).not.toBeInTheDocument()
    expect(screen.getByText('2 条部署记录，每页 10 条')).toBeInTheDocument()
  })

  it('失败项可展开查看错误简报', async () => {
    const failed = [
      ...activities(2),
      {
        ...activities(1)[0],
        id: 'f-1',
        application_name: 'fail-app',
        status: 'failed',
        error_summary: 'ArgoCD 同步超时',
      },
    ]
    vi.mocked(getDashboardActivity).mockResolvedValue(failed)
    renderPage()
    expect(await screen.findByText('fail-app')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '展开错误简报' }))
    expect(await screen.findByRole('note')).toHaveTextContent('ArgoCD 同步超时')

    // 再点收起，简报消失
    fireEvent.click(screen.getByRole('button', { name: '收起错误简报' }))
    expect(screen.queryByRole('note')).not.toBeInTheDocument()
  })

  it('失败项无简报时展开展示兜底文案', async () => {
    const failed = [
      { ...activities(1)[0], id: 'f-1', application_name: 'fail-app', status: 'failed' },
    ]
    vi.mocked(getDashboardActivity).mockResolvedValue(failed)
    renderPage()
    expect(await screen.findByText('fail-app')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '展开错误简报' }))
    expect(await screen.findByRole('note')).toHaveTextContent('暂无错误简报')
  })

  it('shows an empty activity state without pagination', async () => {
    renderPage()
    expect(await screen.findByText('暂无活动记录')).toBeInTheDocument()
    expect(screen.queryByTitle('2')).not.toBeInTheDocument()
  })

  it('renders compact CPU and RSS statistics with separate units', async () => {
    vi.mocked(getDashboardResources).mockResolvedValue({
      cpu_percent: 150,
      cpu_pending: false,
      memory_rss_bytes: 128 * 1024 * 1024,
      sampled_at: '2026-10-09T12:00:00Z',
      sample_interval_seconds: 10,
    })
    renderPage()
    expect(await screen.findByText('150.0')).toBeInTheDocument()
    expect(screen.getByText('128.0')).toBeInTheDocument()
    expect(screen.getByText('内存')).toBeInTheDocument()
    // CPU 有值时渲染迷你进度条
    expect(document.querySelector('.ud-resource-bar')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '刷新仪表盘' }))
    await waitFor(() => expect(getDashboardResources).toHaveBeenCalledTimes(2))
  })

  it('shows missing metrics as em-dash instead of zero', async () => {
    vi.mocked(getDashboardResources).mockResolvedValue({
      cpu_percent: null,
      cpu_pending: false,
      memory_rss_bytes: null,
      sampled_at: '2026-10-09T12:00:00Z',
      sample_interval_seconds: 0,
    })
    renderPage()
    expect(await screen.findAllByText('—')).toHaveLength(2)
    expect(screen.queryByText('0.0%')).not.toBeInTheDocument()
    expect(document.querySelector('.ud-resource-bar')).not.toBeInTheDocument()
  })

  it('shows a resource request failure', async () => {
    vi.mocked(getDashboardResources).mockRejectedValue(new Error('unavailable'))
    renderPage()
    expect(await screen.findByText('刷新失败')).toBeInTheDocument()
  })
})
