import { describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import FailedDeploymentPanel from './FailedDeploymentPanel'
import {
  getDeploymentDiagnosis,
  getDeploymentEvents,
  getDeploymentPodLog,
  getDeploymentResources,
} from '../../api/deployments'
import type { PodEvent, WorkloadDeployment } from '../../api/deployments'

vi.mock('../../api/deployments', () => ({
  getDeploymentDiagnosis: vi.fn(),
  getDeploymentEvents: vi.fn(),
  getDeploymentResources: vi.fn(),
  getDeploymentPodLog: vi.fn(),
}))

const mockedDiagnosis = vi.mocked(getDeploymentDiagnosis)
const mockedEvents = vi.mocked(getDeploymentEvents)
const mockedResources = vi.mocked(getDeploymentResources)
const mockedPodLog = vi.mocked(getDeploymentPodLog)

function renderPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <FailedDeploymentPanel deploymentId="d1" />
    </QueryClientProvider>,
  )
}

const events: PodEvent[] = [
  {
    first_seen: '2026-09-11T01:00:00Z',
    last_seen: '2026-09-11T01:05:00Z',
    type: 'Normal',
    reason: 'Scheduled',
    message: '成功调度',
    count: 1,
    object_name: 'app-abc',
  },
  {
    first_seen: '2026-09-11T01:02:00Z',
    last_seen: '2026-09-11T01:06:00Z',
    type: 'Warning',
    reason: 'BackOff',
    message: 'Back-off restarting failed container',
    count: 5,
    object_name: 'app-abc',
  },
  {
    first_seen: '2026-09-11T01:03:00Z',
    last_seen: '2026-09-11T01:04:00Z',
    type: 'Warning',
    reason: 'Unhealthy',
    message: 'Readiness probe failed',
    count: 3,
    object_name: 'app-abc',
  },
]

const resources: WorkloadDeployment[] = [
  {
    name: 'order-service',
    replicas: 2,
    ready: 0,
    available: 0,
    pods: [
      {
        name: 'order-service-aaaa',
        status: 'Running',
        restarts: 4,
        start_time: null,
        containers: [
          { name: 'app', image: 'reg/app:v1', ready: false, restarts: 4, state: 'Waiting', state_reason: 'CrashLoopBackOff' },
        ],
      },
    ],
  },
]

describe('FailedDeploymentPanel', () => {
  it('事件按 Warning 优先排序并展示 Warning 计数', async () => {
    mockedEvents.mockResolvedValue(events)
    mockedResources.mockResolvedValue(resources)
    renderPanel()

    // 面板标题与 Warning 计数（mock 事件中 2 条 Warning）
    expect(await screen.findByText('失败下钻')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByText('2 条 Warning')).toBeInTheDocument())

    // 第一行应为 Warning（BackOff），Normal 事件排在其后
    const rows = screen.getAllByRole('row')
    const bodyRows = rows.filter((r) => r.closest('table') && r.closest('thead') === null)
    expect(bodyRows[0]).toHaveTextContent('BackOff')
    expect(bodyRows[bodyRows.length - 1]).toHaveTextContent('Scheduled')
  })

  it('Pod 状态页签展示容器状态与重启次数', async () => {
    mockedEvents.mockResolvedValue(events)
    mockedResources.mockResolvedValue(resources)
    renderPanel()

    await screen.findByText('失败下钻')
    const user = (await import('@testing-library/user-event')).default.setup()
    await user.click(await screen.findByRole('tab', { name: 'Pod 状态' }))

    expect(await screen.findByText('order-service-aaaa')).toBeInTheDocument()
    expect(screen.getByText('CrashLoopBackOff')).toBeInTheDocument()
    expect(screen.getByText('↻4')).toBeInTheDocument()
  })

  it('提供日志入口，选择 Pod 后可拉取日志', async () => {
    mockedEvents.mockResolvedValue(events)
    mockedResources.mockResolvedValue(resources)
    mockedPodLog.mockResolvedValue({
      pod: 'order-service-aaaa',
      container: 'app',
      fetched_at: '2026-09-11T01:07:00Z',
      log: 'panic: runtime error\n',
    })
    renderPanel()

    await screen.findByText('失败下钻')
    const user = (await import('@testing-library/user-event')).default.setup()
    await user.click(await screen.findByRole('tab', { name: '日志' }))

    // antd Select placeholder 样式带 pointer-events: none，需以 mouseDown 打开下拉；
    // findAllByText 会命中 rc-select 的 a11y 镜像节点，须点击真实选项 content 节点
    fireEvent.mouseDown(screen.getByRole('combobox'))
    const podCandidates = await screen.findAllByText('order-service-aaaa')
    fireEvent.click(
      podCandidates.find((el) => el.className.includes('ant-select-item-option-content')) ??
        podCandidates[0],
    )
    expect(await screen.findByText(/panic: runtime error/)).toBeInTheDocument()
  })

  it('自动识别 CrashLoopBackOff 白话根因并支持一键跳转 Pod 日志', async () => {
    mockedEvents.mockResolvedValue(events)
    mockedResources.mockResolvedValue(resources)
    mockedPodLog.mockResolvedValue({
      pod: 'order-service-aaaa',
      container: 'app',
      fetched_at: '2026-09-11T01:07:00Z',
      log: 'fatal: missing DB_PASSWORD\n',
    })
    renderPanel()

    expect(await screen.findByText(/可能原因：应用启动后反复崩溃/)).toBeInTheDocument()
    const user = (await import('@testing-library/user-event')).default.setup()
    await user.click(screen.getByRole('button', { name: '查看 Pod 日志' }))
    expect(await screen.findByText(/fatal: missing DB_PASSWORD/)).toBeInTheDocument()
  })

  it('支持通过「刷新根因诊断」拉取服务端一句话根因诊断并展开依据', async () => {
    mockedEvents.mockResolvedValue([])
    mockedResources.mockResolvedValue([])
    mockedDiagnosis.mockResolvedValue({
      category: 'image_pull',
      summary: '无法拉取镜像 registry.example.com/app:v9.9.9，仓库返回 manifest unknown',
      evidence: 'Failed to pull image: manifest unknown',
      suggestion: '请检查镜像版本号或仓库凭证',
      diagnosed_at: '2026-12-25T10:00:00Z',
    })
    renderPanel()

    const user = (await import('@testing-library/user-event')).default.setup()
    await user.click(await screen.findByRole('button', { name: /刷新根因诊断/ }))
    await waitFor(() => expect(mockedDiagnosis).toHaveBeenCalledWith('d1'))

    expect(await screen.findByTestId('diagnosis-category-tag')).toHaveTextContent('镜像拉取失败')
    expect(screen.getByText(/manifest unknown/)).toBeInTheDocument()
    await user.click(screen.getByText('查看诊断依据（原始证据）'))
    expect(await screen.findByText('Failed to pull image: manifest unknown')).toBeInTheDocument()
  })
})
