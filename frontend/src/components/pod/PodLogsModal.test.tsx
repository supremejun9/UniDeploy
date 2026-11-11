import { describe, expect, it } from 'vitest'
import { shouldShowDiagnostics } from './PodLogsModal'
import type { PodEvent } from '../../api/deployments'
import type { PodSummary } from '../../types/pod'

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
