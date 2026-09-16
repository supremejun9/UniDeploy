import { render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import DashboardPage from './Dashboard'
import {
  getDashboardActivity,
  getDashboardEnvironments,
  getDashboardOverview,
  getDashboardTrends,
} from '../api/dashboard'
import type { DashboardTrends } from '../types/dashboard'

// jsdom 无 canvas：mock echarts 实例与初始化入口
const { chartMock, initMock } = vi.hoisted(() => ({
  chartMock: { setOption: vi.fn(), resize: vi.fn(), dispose: vi.fn() },
  initMock: vi.fn(),
}))

vi.mock('echarts', () => ({
  init: initMock.mockImplementation(() => chartMock),
}))

vi.mock('../api/dashboard', () => ({
  getDashboardOverview: vi.fn(),
  getDashboardTrends: vi.fn(),
  getDashboardEnvironments: vi.fn(),
  getDashboardActivity: vi.fn(),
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
