import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import PodLogsModal, { shouldShowDiagnostics } from './PodLogsModal'
import { getPodEvents, getPodLogs } from '../../api/pods'
import type { PodEvent } from '../../api/deployments'
import type { PodSummary } from '../../types/pod'

vi.mock('../../api/pods', () => ({
  getPodLogs: vi.fn(),
  getPodEvents: vi.fn(),
}))
vi.mock('../../api/sse', () => ({
  subscribeEvents: vi.fn(() => () => {}),
}))

function makePod(overrides: Partial<PodSummary> = {}): PodSummary {
  return {
    name: 'office-bpm-96fb878bc-n5p58',
    namespace: 'kr-local',
    environment: 'dev',
    status: 'Running',
    node: 'worker06',
    restarts: 0,
    created_at: '2026-11-09T10:11:50Z',
    containers: [
      { name: 'office-bpm', image: 'office-bpm:latest', ready: true, restarts: 0, state: 'Running' },
    ],
    ...overrides,
  }
}

function makeEvent(lastSeen: string): PodEvent {
  return {
    first_seen: lastSeen,
    last_seen: lastSeen,
    type: 'Warning',
    reason: 'Unhealthy',
    message: 'Liveness probe failed: connection refused',
    count: 9,
    object_name: 'office-bpm-96fb878bc-n5p58',
  }
}

const recent = () => new Date(Date.now() - 60 * 1000).toISOString()
const stale = () => new Date(Date.now() - 10 * 60 * 1000).toISOString()

describe('shouldShowDiagnostics', () => {
  it('容器全部就绪且事件已过期（启动期探针失败）时不展示', () => {
    expect(shouldShowDiagnostics(makePod(), makeEvent(stale()))).toBe(false)
  })

  it('容器就绪但事件未过期时展示', () => {
    expect(shouldShowDiagnostics(makePod(), makeEvent(recent()))).toBe(true)
  })

  it('容器未就绪时即使事件过期也展示', () => {
    const pod = makePod({
      containers: [
        { name: 'office-bpm', image: 'office-bpm:latest', ready: false, restarts: 0, state: 'Running' },
      ],
    })
    expect(shouldShowDiagnostics(pod, makeEvent(stale()))).toBe(true)
  })

  it('镜像拉取失败态时无论事件新旧必展示', () => {
    const pod = makePod({ reason: 'ImagePullBackOff' })
    expect(shouldShowDiagnostics(pod, makeEvent(stale()))).toBe(true)
    expect(shouldShowDiagnostics(pod, undefined)).toBe(true)
  })

  it('无诊断事件且非拉取失败时不展示', () => {
    expect(shouldShowDiagnostics(makePod(), undefined)).toBe(false)
  })
})

describe('PodLogsModal --previous 崩溃日志与 Init 容器分组', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(getPodEvents).mockResolvedValue([])
    vi.mocked(getPodLogs).mockResolvedValue({
      pod: 'office-bpm-96fb878bc-n5p58',
      container: 'office-bpm',
      environment: 'prod',
      namespace: 'kr-local',
      fetched_at: new Date().toISOString(),
      log: 'panic: fatal crash stack\n',
    })
  })

  it('restarts > 0 时展示「查看上次崩溃日志（Previous）」开关并传 previous=true 重拉日志，容器选择器区分应用容器与 Init 容器', async () => {
    const crashingPod = makePod({
      environment: 'prod',
      restarts: 2,
      containers: [
        {
          name: 'office-bpm',
          image: 'office-bpm:v1.2.0',
          ready: false,
          restarts: 2,
          state: 'Waiting',
          state_reason: 'CrashLoopBackOff',
        },
        {
          name: 'envoy-sidecar',
          image: 'envoy:v1.28',
          ready: true,
          restarts: 0,
          state: 'Running',
        },
      ],
      init_containers: [
        {
          name: 'db-migrate',
          image: 'flyway:10',
          ready: true,
          restarts: 0,
          state: 'Terminated',
        },
      ],
    })

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <PodLogsModal applicationId="app-1" pod={crashingPod} onClose={() => {}} />
      </QueryClientProvider>,
    )

    await waitFor(() =>
      expect(getPodLogs).toHaveBeenCalledWith(
        'app-1',
        'kr-local',
        'office-bpm-96fb878bc-n5p58',
        expect.objectContaining({ container: 'office-bpm', environment: 'prod' }),
      ),
    )

    // 切换 Previous 开关应携带 previous: true 重新拉取崩溃前日志
    const prevSwitch = await screen.findByRole('switch', {
      name: '查看上次崩溃日志（Previous）',
    })
    await userEvent.click(prevSwitch)
    await waitFor(() =>
      expect(getPodLogs).toHaveBeenCalledWith(
        'app-1',
        'kr-local',
        'office-bpm-96fb878bc-n5p58',
        expect.objectContaining({ container: 'office-bpm', previous: true }),
      ),
    )

    // 打开容器选择器验证分组（应用容器 vs Init 初始化容器）
    const containerSelect = screen.getByRole('combobox', { name: '选择容器' })
    fireEvent.mouseDown(containerSelect)
    expect(await screen.findByText('应用容器（主容器 / Sidecar）')).toBeInTheDocument()
    expect(screen.getByText('Init 初始化容器')).toBeInTheDocument()
    expect(screen.getByText(/db-migrate（Init）/)).toBeInTheDocument()
  })
})
