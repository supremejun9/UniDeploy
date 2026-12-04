import { describe, expect, it } from 'vitest'
import type { Application } from '../types/application'
import { resolveEnvironmentBinding } from './applicationBinding'

const base: Application = {
  id: 'app-1',
  name: 'demo',
  git_repo: 'https://git.example.com/demo.git',
  dockerfile_path: '/Dockerfile',
  default_replicas: 1,
  cpu_limit: '500m',
  memory_limit: '1Gi',
  registry_type: '',
  registry_url: '',
  registry_project: '',
  registry_credential_id: '',
  created_by: 'ut',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

const binding = (environmentId: string, revision: string) => ({
  environment_id: environmentId,
  repo_url: 'https://git.example.com/demo.git',
  revision,
  chart_path: 'charts/demo',
  values_path: `values/${environmentId}.yaml`,
})

describe('resolveEnvironmentBinding', () => {
  it('无应用时返回 undefined', () => {
    expect(resolveEnvironmentBinding(undefined, 'env-a')).toBeUndefined()
  })

  it('无环境上下文时优先接管，其次主绑定', () => {
    const app: Application = {
      ...base,
      takeover: {
        environment_id: 'env-takeover',
        namespace: 'ns',
        argocd_application: 'demo',
        project: 'default',
        repo_url: 'https://git.example.com/demo.git',
        revision: 'main',
        chart_path: 'charts/demo',
        values_path: 'values/takeover.yaml',
      },
      gitops: binding('env-main', 'main'),
    }
    expect(resolveEnvironmentBinding(app)?.environment_id).toBe('env-takeover')
    expect(resolveEnvironmentBinding({ ...app, takeover: undefined })?.environment_id).toBe('env-main')
  })

  it('环境命中接管时接管优先于绑定表', () => {
    const app: Application = {
      ...base,
      takeover: {
        environment_id: 'env-a',
        namespace: 'ns',
        argocd_application: 'demo',
        project: 'default',
        repo_url: 'https://git.example.com/demo.git',
        revision: 'takeover',
        chart_path: 'charts/demo',
        values_path: 'values/a.yaml',
      },
      gitops_bindings: [binding('env-a', 'table')],
    }
    expect(resolveEnvironmentBinding(app, 'env-a')?.revision).toBe('takeover')
  })

  it('非主绑定环境从绑定表解析（多环境核心场景）', () => {
    const app: Application = {
      ...base,
      gitops: binding('env-main', 'main'),
      gitops_bindings: [binding('env-main', 'main'), binding('env-b', 'release')],
    }
    const resolved = resolveEnvironmentBinding(app, 'env-b')
    expect(resolved?.environment_id).toBe('env-b')
    expect(resolved?.revision).toBe('release')
  })

  it('绑定表无该环境时回退主绑定', () => {
    const app: Application = {
      ...base,
      gitops: binding('env-main', 'main'),
      gitops_bindings: [binding('env-b', 'release')],
    }
    expect(resolveEnvironmentBinding(app, 'env-main')?.revision).toBe('main')
  })

  it('绑定与主绑定都不匹配时返回 undefined', () => {
    const app: Application = {
      ...base,
      gitops: binding('env-main', 'main'),
      gitops_bindings: [binding('env-b', 'release')],
    }
    expect(resolveEnvironmentBinding(app, 'env-c')).toBeUndefined()
  })
})
