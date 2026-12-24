import { describe, expect, it } from 'vitest'
import { diagnoseDeploymentFailure } from './failureDiagnosis'

describe('diagnoseDeploymentFailure', () => {
  it('识别 ImagePullBackOff 并引导检查镜像与构建配置', () => {
    const res = diagnoseDeploymentFailure({
      events: [
        {
          first_seen: '2026-12-22T00:00:00Z',
          last_seen: '2026-12-22T00:01:00Z',
          type: 'Warning',
          reason: 'Failed',
          message: 'Error: ImagePullBackOff pulling harbor.local/app:v9',
          count: 3,
          object_name: 'pod-1',
        },
      ],
    })
    expect(res?.id).toBe('image_pull')
    expect(res?.actionKind).toBe('app_build_config')
  })

  it('识别 OOMKilled 并引导调大内存上限', () => {
    const res = diagnoseDeploymentFailure({
      pods: [{ name: 'pod-1', status: 'Running', stateReason: 'OOMKilled' }],
    })
    expect(res?.id).toBe('oom_killed')
    expect(res?.actionKind).toBe('app_deploy_config')
  })

  it('识别 CrashLoopBackOff 并引导查看 Pod 日志', () => {
    const res = diagnoseDeploymentFailure({
      pods: [{ name: 'pod-1', status: 'CrashLoopBackOff' }],
    })
    expect(res?.id).toBe('crash_loop')
    expect(res?.actionKind).toBe('pod_logs')
  })

  it('识别 known_hosts 主机指纹错误并引导主机管理', () => {
    const res = diagnoseDeploymentFailure({
      errorMessage: '生产环境主机未配置 known_hosts 主机指纹',
    })
    expect(res?.id).toBe('ssh_host_key')
    expect(res?.actionKind).toBe('settings_hosts')
  })

  it('无法命中已知规则时返回 null', () => {
    expect(diagnoseDeploymentFailure({ errorMessage: 'unknown internal error' })).toBeNull()
  })
})
