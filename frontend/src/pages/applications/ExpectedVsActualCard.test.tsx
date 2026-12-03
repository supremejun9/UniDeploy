import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import ExpectedVsActualCard from './ExpectedVsActualCard'
import type { Application, ApplicationRuntimeConfig } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'

describe('ExpectedVsActualCard', () => {
  it('期望列取本环境 GitOps 配置，而不是集群实读值', () => {
    const app = { default_replicas: 1 } as Application
    const rows: ApplicationRuntimeConfig[] = [
      {
        environment_id: 'env-1',
        environment_name: 'dev',
        namespace: 'demo',
        desired_replicas: 2,
        ready_replicas: 2,
        containers: [{ name: 'demo', cpu_limit: '500m', memory_limit: '1Gi' }],
        not_found: false,
      },
    ]
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={{ image_tag: 'v1' } as DeploymentRecord}
        pods={[]}
        expectedConfig={{
          replicas: 4,
          containers: [{ name: 'demo', cpu_limit: '900m', memory_limit: '2Gi' }],
        }}
        loading={false}
        updatedAt={0}
      />,
    )
    // 期望列来自 GitOps（4 副本 / CPU 900m），与实际列（集群 ready 2 / CPU 500m）分开
    expect(screen.getByText('4')).toBeInTheDocument()
    expect(screen.getByText('— / 900m')).toBeInTheDocument()
    expect(screen.getByText('2 ready')).toBeInTheDocument()
    expect(screen.getByText('— / 500m')).toBeInTheDocument()
  })

  it('环境未部署时标注未部署，期望列仍取 GitOps 配置', () => {
    const app = { default_replicas: 1 } as Application
    const rows = [
      {
        environment_id: 'env-1',
        environment_name: 'dev',
        namespace: 'demo',
        desired_replicas: 0,
        ready_replicas: 0,
        containers: [],
        not_found: true,
      },
    ] as ApplicationRuntimeConfig[]
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={{ image_tag: 'v9' } as DeploymentRecord}
        pods={[]}
        expectedConfig={{
          replicas: 3,
          containers: [{ name: 'demo', cpu_limit: '700m', memory_limit: '1Gi' }],
        }}
        loading={false}
        updatedAt={0}
      />,
    )
    // 副本行实际值标「未部署」，其余资源行为空；四项状态均标未部署
    expect(screen.getByText('未部署')).toBeInTheDocument()
    expect(screen.getByText('副本数')).toBeInTheDocument()
    expect(screen.getByText('镜像')).toBeInTheDocument()
    expect(screen.getByText('3')).toBeInTheDocument()
    expect(screen.getByText('v9')).toBeInTheDocument()
    expect(screen.getByText('— / 700m')).toBeInTheDocument()
    expect(screen.getByText('— / 1Gi')).toBeInTheDocument()
  })

  it('集群读取失败时展示读取失败行与错误信息', () => {
    const app = { default_replicas: 1 } as Application
    const rows = [
      {
        environment_id: 'env-1',
        environment_name: 'dev',
        namespace: 'demo',
        desired_replicas: 1,
        ready_replicas: 0,
        containers: [],
        not_found: false,
        error: 'forbidden: cannot list pods',
      },
    ] as ApplicationRuntimeConfig[]
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={{ image_tag: 'v1' } as DeploymentRecord}
        pods={[]}
        expectedConfig={null}
        loading={false}
        updatedAt={0}
      />,
    )
    expect(screen.getByText('集群读取')).toBeInTheDocument()
    expect(screen.getByText('读取失败')).toBeInTheDocument()
  })
})
