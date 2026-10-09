import { render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import DashboardPage from './Dashboard'
import {
  getDashboardActivity,
  getDashboardDrift,
  getDashboardDora,
  getDashboardEnvironments,
  getDashboardOverview,
  getDashboardTrends,
} from '../api/dashboard'
import type { DashboardTrends, DoraSummary } from '../types/dashboard'

// jsdom 无 canvas：mock echarts 实例与初始化入口
const { chartMock, initMock } = vi.hoisted(() => ({
  chartMock: { setOption: vi.fn(), resize: vi.fn(), dispose: vi.fn() },
  initMock: vi.fn(),
}))

vi.mock('echarts', () => ({
  init: initMock.mockImplementation(() => chartMock),
  registerTheme: vi.fn(),
}))

vi.mock('../api/dashboard', () => ({
  getDashboardOverview: vi.fn(),
  getDashboardTrends: vi.fn(),
  getDashboardEnvironments: vi.fn(),
  getDashboardActivity: vi.fn(),
  getDashboardDora: vi.fn(),
  getDashboardDrift: vi.fn(),
}))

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
    vi.mocked(getDashboardOverview).mockResolvedValue({
      total_applications: 1,
      total_deployments_today: 0,
      deployments_yesterday: 0,
      deployment_success_rate: 0,
      total_builds_today: 0,
      builds_yesterday: 0,
      build_success_rate: 0,
      avg_deployment_duration: null,
      avg_build_duration: null,
    })
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    // DORA/漂移请求保持 pending：DoraSection 显示 Spin、DoraTrend 不渲染，
    // 既有用例的 echarts init 调用次数断言（仅 TrendChart）不受影响
    vi.mocked(getDashboardDora).mockImplementation(
      () => new Promise<DoraSummary>(() => {}),
    )
    vi.mocked(getDashboardDrift).mockResolvedValue({
      total_apps: 0,
      drift_apps: 0,
      items: [],
    })
    // 趋势请求保持 pending，由用例手动放行，模拟「数据未就绪 → 就绪」的时序
    vi.mocked(getDashboardTrends).mockImplementation(
      () =>
        new Promise<DashboardTrends>((resolve) => {
          resolveTrends = resolve
        }),
    )
  })

  it('数据未就绪时图表容器已挂载并完成 init，不触发 setOption', async () => {
    renderPage()

    await waitFor(() => {
      expect(initMock).toHaveBeenCalledTimes(1)
    })
    expect(initMock.mock.calls[0][0]).toBeInstanceOf(HTMLDivElement)
    expect(chartMock.setOption).not.toHaveBeenCalled()
  })

  it('趋势数据就绪后应触发 setOption 且携带 7 天趋势数据', async () => {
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

    expect(chartMock.dispose).toHaveBeenCalledTimes(1)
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

// R28：DORA 区块渲染断言——数据就绪后渲染四个指标数值与迷你趋势
describe('DashboardPage DoraSection（R28）', () => {
  let resolveDora!: (v: DoraSummary) => void

  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(getDashboardOverview).mockResolvedValue({
      total_applications: 1,
      total_deployments_today: 0,
      deployments_yesterday: 0,
      deployment_success_rate: 0,
      total_builds_today: 0,
      builds_yesterday: 0,
      build_success_rate: 0,
      avg_deployment_duration: null,
      avg_build_duration: null,
    })
    vi.mocked(getDashboardEnvironments).mockResolvedValue([])
    vi.mocked(getDashboardActivity).mockResolvedValue([])
    vi.mocked(getDashboardTrends).mockResolvedValue({
      deployments: [],
      builds: [],
    })
    vi.mocked(getDashboardDrift).mockResolvedValue({
      total_apps: 0,
      drift_apps: 0,
      items: [],
    })
    vi.mocked(getDashboardDora).mockImplementation(
      () =>
        new Promise<DoraSummary>((resolve) => {
          resolveDora = resolve
        }),
    )
  })

  it('DORA 数据就绪后渲染四个指标数值与逐日趋势', async () => {
    renderPage()

    expect(screen.queryByText('部署频率')).not.toBeInTheDocument()
    resolveDora({
      days: 30,
      deployment_frequency: 1.5,
      lead_time_seconds: 3600,
      mttr_seconds: 7200,
      change_failure_rate: 0.2,
      methodology: '口径说明',
      daily: [
        { date: '2026-09-05', deployments: 2, failures: 1 },
        { date: '2026-09-06', deployments: 3, failures: 0 },
      ],
    })

    expect(await screen.findByText('DORA 指标（30 天）')).toBeInTheDocument()
    // resolve 传播到 React Query 缓存触发重渲染存在微任务延迟，用 waitFor 包裹数据区断言
    await waitFor(() => expect(screen.getByText('部署频率')).toBeInTheDocument())
    expect(screen.getByText('变更前置时长（中位）')).toBeInTheDocument()
    expect(screen.getByText('MTTR（中位）')).toBeInTheDocument()
    expect(screen.getByText('变更失败率')).toBeInTheDocument()
    // 数值断言：频率 1.5 次/天；lead time 3600s → 60m；MTTR 7200s → 120m；失败率 20.0%
    expect(screen.getByText('1.5')).toBeInTheDocument()
    expect(screen.getByText('60m')).toBeInTheDocument()
    expect(screen.getByText('120m')).toBeInTheDocument()
    expect(screen.getByText('20.0')).toBeInTheDocument()
    // 迷你趋势图：DoraTrend 完成第二次 echarts init 并携带逐日数据 setOption
    await waitFor(() => expect(initMock).toHaveBeenCalledTimes(2))
    const doraOption = chartMock.setOption.mock.calls[chartMock.setOption.mock.calls.length - 1][0] as {
      series: { name: string; data: number[] }[]
    }
    expect(doraOption.series[0]).toMatchObject({ name: '成功部署', data: [2, 3] })
    expect(doraOption.series[1]).toMatchObject({ name: '失败部署', data: [1, 0] })
  })
})
