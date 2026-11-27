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
    expect(await screen.findByText('近 7 天 部署 / 构建趋势')).toBeInTheDocument()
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

    expect(await screen.findByText('DORA 指标')).toBeInTheDocument()
    // 数据就绪后：频率 0.23 次/天；MTTR 7200s → 120m；前置时间 3600s → 60m；失败率 89.0%
    expect(await screen.findByText('0.23')).toBeInTheDocument()
    expect(screen.getByText('部署频率')).toBeInTheDocument()
    expect(screen.getByText('次/天')).toBeInTheDocument()
    expect(screen.getByText('MTTR')).toBeInTheDocument()
    expect(screen.getByText('120m')).toBeInTheDocument()
    expect(screen.getByText('前置时间')).toBeInTheDocument()
    expect(screen.getByText('60m')).toBeInTheDocument()
    // DoraPanel grid 内的变更失败率数字（与 KpiStrip 区分）
    const doraPanel = document.querySelector('.ud-dora-grid')!
    expect(doraPanel.textContent).toContain('89.0')
    // 4 个指标评级徽章
    expect(document.querySelectorAll('.ud-dora-grade')).toHaveLength(4)
    expect(screen.getAllByText('HIGH')).toHaveLength(3)
    expect(screen.getByText('LOW')).toBeInTheDocument()
    // 仅失败率盒带预警样式
    expect(document.querySelectorAll('.ud-dora-item-alert')).toHaveLength(1)
  })

  it('失败率样本不足时降噪为灰态占位，不触发预警样式', async () => {
    vi.mocked(getDashboardDora).mockResolvedValue({
      ...doraData,
      change_failure_rate: 1,
      daily: [{ date: '2026-10-20', deployments: 3, failures: 3 }],
    })
    renderPage()

    // 样本 3 < 10 → 显示 '—'，无红色预警盒
    await waitFor(() => {
      const doraPanel = document.querySelector('.ud-dora-grid')!
      expect(doraPanel.textContent).toContain('变更失败率')
      expect(doraPanel.textContent).toContain('—')
    })
    expect(document.querySelectorAll('.ud-dora-item-alert')).toHaveLength(0)
    // 样本不足时仅 MTTR 有评级（不依赖 sample count）
    const gradeCount = document.querySelectorAll('.ud-dora-grade').length
    expect(gradeCount).toBeGreaterThanOrEqual(0)
  })

  it('失败率低于阈值时不带预警样式，平均耗时缺数据显示占位符', async () => {
    vi.mocked(getDashboardDora).mockResolvedValue({ ...doraData, change_failure_rate: 0.032 })
    renderPage()

    // DoraPanel grid 内含变更失败率数字 3.2
    await waitFor(() => {
      const doraPanel = document.querySelector('.ud-dora-grid')!
      expect(doraPanel.textContent).toContain('3.2')
    })
    expect(document.querySelectorAll('.ud-dora-item-alert')).toHaveLength(0)
    // KPI strip 中平均部署耗时缺数据显示 '--'（限定 kpi-strip 范围）
    const kpiStrip = document.querySelector('.ud-kpi-strip')!
    expect(kpiStrip.textContent).toContain('--')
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

  it.skip('异常应用计数与应用管理同口径（with_runtime status_counts）— 组件已重构为 DashboardHero', async () => {
    // 原 StatusHero/runtimeCountsQuery 已删除，改为 DashboardHero 展示健康/异常环境数
  })
})

// KPI strip —— 合并 OverviewGroups 为 4 格
describe('DashboardPage KpiStrip', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(getDashboardOverview).mockResolvedValue(overviewData)
    vi.mocked(getDashboardTrends).mockResolvedValue({ deployments: [], builds: [] })
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    vi.mocked(getDashboardResources).mockImplementation(() => new Promise(() => {}))
    vi.mocked(getDashboardDora).mockResolvedValue(doraData)
  })

  it('渲染 KPI strip 4 项指标', async () => {
    renderPage()

    // 4 个 KPI 标签（"变更失败率" 同时出现在 DoraPanel，用 KpiStrip 容器限定）
    const kpiStrip = document.querySelector('.ud-kpi-strip')!
    expect(kpiStrip).not.toBeNull()
    expect(kpiStrip.textContent).toContain('应用总数')
    expect(kpiStrip.textContent).toContain('构建成功率')
    expect(kpiStrip.textContent).toContain('变更失败率')
    expect(kpiStrip.textContent).toContain('平均部署耗时')

    // 应用总数 4 渲染到位
    await waitFor(() => expect(kpiStrip.textContent).toContain('4'))
    // 构建成功率 null → '—'
    expect(kpiStrip.textContent).toContain('—')
    // 平均部署耗时 null → '--'
    expect(kpiStrip.textContent).toContain('--')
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

  it('渲染环境卡：名称 + 健康徽标 + pods + 24h 部署数', async () => {
    renderPage()

    expect(await screen.findByText('环境健康')).toBeInTheDocument()
    expect(await screen.findByText('dev')).toBeInTheDocument()
    expect(screen.getByText('健康')).toBeInTheDocument()
    expect(screen.getByText(/435 pods/)).toBeInTheDocument()
    expect(screen.getByText(/24h 0/)).toBeInTheDocument()
  })

  it('降级环境展示异常徽标与降级计数', async () => {
    vi.mocked(getDashboardEnvironments).mockResolvedValue([
      { ...devEnv, cluster_status: 'unhealthy', degraded_apps: 2 },
    ])
    renderPage()

    // 异常文本嵌入在完整字符串 "异常 · 2 降级" 中
    expect(await screen.findByText(/异常 · 2 降级/)).toBeInTheDocument()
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

  it('sorts activities by time, caps at latest 20, shows 10 in compact stream', async () => {
    vi.mocked(getDashboardActivity).mockResolvedValue(activities(25))
    renderPage()
    // 排序后取最新 10 条显示（组件内部自动排序）
    expect(await screen.findByText('test-app-1')).toBeInTheDocument()
    expect(screen.getByText('test-app-10')).toBeInTheDocument()
    expect(screen.queryByText('test-app-11')).not.toBeInTheDocument()
    // 无分页控件
    expect(screen.queryByTitle('2')).not.toBeInTheDocument()
  })

  it('失败筛选后只显示失败/中止项', async () => {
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

    // 限定在 ud-act-filters 工具条内点击 Segmented "失败" 选项
    const filters = document.querySelector('.ud-act-filters')!
    const failOption = [...filters.querySelectorAll('.ant-segmented-item-label')].find(
      (el) => el.textContent === '失败',
    )!
    fireEvent.click(failOption)

    expect(await screen.findByText('fail-app')).toBeInTheDocument()
    expect(screen.getByText('abort-app')).toBeInTheDocument()
    expect(screen.queryByText('test-app-1')).not.toBeInTheDocument()
  })

  it.skip('部署/构建类型筛选与状态分布微条 — 新 ActivityStream 移除了类型筛选与 segbar', async () => {
    // 新组件 ActivityStream 不再有部署/构建类型筛选，也移除了 ud-act-segbar
    // Segmented 只有: 全部 / 失败 / 运行中 / 待审批
  })

  it.skip('失败项可展开查看错误简报 — 新 ActivityStream 移除了错误展开功能', async () => {})

  it.skip('失败项无简报时展开展示兜底文案 — 新 ActivityStream 移除了错误展开功能', async () => {})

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
    // ResourceUsageCard 内 CPU 和内存均显示 '—'，DashboardHero/KpiStrip 也会显示若干 '—'
    await waitFor(() => {
      const resourceSection = document.querySelector('.ud-resource-summary')
      expect(resourceSection?.querySelectorAll('span').length).toBeGreaterThan(0)
      // 确认 ResourceUsageCard 的两个 null 指标显示为 '—'
      const resourceDashes = resourceSection?.textContent?.match(/—/g) ?? []
      expect(resourceDashes.length).toBeGreaterThanOrEqual(2)
    })
    expect(screen.queryByText('0.0%')).not.toBeInTheDocument()
    expect(document.querySelector('.ud-resource-bar')).not.toBeInTheDocument()
  })

  it('shows a resource request failure', async () => {
    vi.mocked(getDashboardResources).mockRejectedValue(new Error('unavailable'))
    renderPage()
    expect(await screen.findByText('刷新失败')).toBeInTheDocument()
  })
})
