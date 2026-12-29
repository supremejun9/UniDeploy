import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import ExpectedVsActualCard from './ExpectedVsActualCard'
import { extractExpectedImageTag } from '../../utils/applicationBinding'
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

  it('对比表使用固定布局，长镜像串不得撑开列宽（回归：表格溢出视口）', () => {
    const app = { default_replicas: 1 } as Application
    const rows: ApplicationRuntimeConfig[] = [
      {
        environment_id: 'env-1',
        environment_name: 'dev',
        namespace: 'demo',
        desired_replicas: 1,
        ready_replicas: 1,
        containers: [{ name: 'demo', cpu_limit: '500m', memory_limit: '1Gi' }],
        not_found: false,
      },
    ]
    const longImage =
      'zh-harbor.dev.bitv-ex.com/uat/kr-fe-pro-beta:BITV_TEST_WITHDRAW_1-3-aaaaaaaaaaaaaaaaaaaa'
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={{ image_tag: 'v1' } as DeploymentRecord}
        pods={[
          {
            name: 'demo-0',
            namespace: 'demo',
            environment: 'dev',
            status: 'Running',
            node: 'node-1',
            restarts: 0,
            created_at: '2026-12-04T00:00:00Z',
            containers: [{ name: 'demo', image: longImage, ready: true, restarts: 0, state: 'Running' }],
          },
        ]}
        expectedConfig={null}
        loading={false}
        updatedAt={0}
      />,
    )
    // table-layout 必须为 fixed：auto 布局下 nowrap 长串会把整卡推出容器/视口
    const table = document.querySelector('.ud-overview-col table, table')
    expect(table).not.toBeNull()
    expect((table as HTMLElement).style.tableLayout).toBe('fixed')
    expect(screen.getByText(longImage)).toBeInTheDocument()
  })

  it('values 读取失败时期望列标「读取失败」，不回退应用级快照误标不一致（回归：GitLab 断连误报漂移）', () => {
    const app = {
      default_replicas: 1,
      deployment_config: { replicas: 1, containers: [{ name: 'demo', cpu_limit: '200m', memory_limit: '128Mi' }] },
    } as Application
    const rows: ApplicationRuntimeConfig[] = [
      {
        environment_id: 'env-b',
        environment_name: 'prod',
        namespace: 'demo',
        desired_replicas: 2,
        ready_replicas: 2,
        containers: [{ name: 'demo', cpu_limit: '250m', memory_limit: '256Mi' }],
        not_found: false,
      },
    ]
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={null}
        pods={[]}
        expectedConfig={null}
        expectedValuesError
        loading={false}
        updatedAt={0}
      />,
    )
    // 应用级快照（1 副本 / 200m / 128Mi）不得当成期望值比对出红色「不一致」
    expect(screen.queryByText('— / 200m')).not.toBeInTheDocument()
    expect(screen.getAllByText('读取失败').length).toBeGreaterThanOrEqual(3)
    expect(screen.queryByText('不一致', { exact: false })).not.toBeInTheDocument()
    expect(screen.getByText('2 ready')).toBeInTheDocument()
    expect(screen.getByText('— / 250m')).toBeInTheDocument()
  })

  it('集群被手动扩缩时副本数标「不一致」，不因集群内部自洽而显示一致', () => {
    const app = { default_replicas: 1 } as Application
    const rows: ApplicationRuntimeConfig[] = [
      {
        environment_id: 'env-b',
        environment_name: 'prod',
        namespace: 'demo',
        desired_replicas: 2,
        ready_replicas: 2,
        containers: [{ name: 'demo', cpu_limit: '250m', memory_limit: '256Mi' }],
        not_found: false,
      },
    ]
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={null}
        pods={[]}
        expectedConfig={{
          replicas: 1,
          containers: [{ name: 'demo', cpu_limit: '250m', memory_limit: '256Mi' }],
        }}
        loading={false}
        updatedAt={0}
      />,
    )
    expect(screen.getByText('2 ready')).toBeInTheDocument()
    expect(screen.getByText('不一致', { exact: false })).toBeInTheDocument()
  })

  it('S9：期望镜像优先取本环境 Git values.yaml，忽略历史失败部署 Tag', () => {
    expect(
      extractExpectedImageTag('image:\n  repository: harbor/app\n  tag: "home_5-26" # comment\nreplicas: 1\n'),
    ).toBe('home_5-26')

    const app = { default_replicas: 1 } as Application
    const rows: ApplicationRuntimeConfig[] = [
      {
        environment_id: 'env-dev',
        environment_name: 'dev',
        namespace: 'kr-local',
        desired_replicas: 1,
        ready_replicas: 1,
        containers: [{ name: 'beta', cpu_limit: '500m', memory_limit: '256Mi' }],
        not_found: false,
      },
    ]
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={{ image_tag: 'latest-5', status: 'failed' } as DeploymentRecord}
        pods={[
          {
            name: 'beta-1',
            namespace: 'kr-local',
            environment: 'dev',
            status: 'Running',
            ip: '10.0.0.1',
            node: 'n1',
            restarts: 0,
            created_at: '',
            containers: [{ name: 'beta', image: 'zh-harbor/dist/beta:home_5-26', ready: true, restarts: 0, state: 'Running' }],
          },
        ]}
        expectedConfig={{
          replicas: 1,
          containers: [{ name: 'beta', cpu_limit: '500m', memory_limit: '256Mi' }],
        }}
        expectedImageTag="home_5-26"
        loading={false}
        updatedAt={0}
      />,
    )
    expect(screen.getByText('home_5-26')).toBeInTheDocument()
    expect(screen.queryByText('latest-5')).not.toBeInTheDocument()
  })

  it('多容器场景按 target_container 精确匹配目标容器而非硬编码 containers[0]', () => {
    const app = { default_replicas: 1 } as Application
    const rows: ApplicationRuntimeConfig[] = [
      {
        environment_id: 'env-dev',
        environment_name: 'dev',
        namespace: 'demo',
        desired_replicas: 2,
        ready_replicas: 2,
        containers: [
          { name: 'envoy-sidecar', cpu_request: '50m', cpu_limit: '100m', memory_request: '64Mi', memory_limit: '128Mi' },
          { name: 'app-core', cpu_request: '250m', cpu_limit: '1000m', memory_request: '512Mi', memory_limit: '1Gi' },
        ],
        not_found: false,
      },
    ]
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={null}
        pods={[
          {
            name: 'app-core-0',
            namespace: 'demo',
            environment: 'dev',
            status: 'Running',
            node: 'n1',
            restarts: 0,
            created_at: '',
            containers: [
              { name: 'envoy-sidecar', image: 'envoyproxy/envoy:v1.29', ready: true, restarts: 0, state: 'Running' },
              { name: 'app-core', image: 'harbor/team/app-core:v2.1.0', ready: true, restarts: 0, state: 'Running' },
            ],
          },
        ]}
        manifestSummary={{
          workload_kind: 'Deployment',
          workload_name: 'app-core',
          namespace: 'demo',
          target_container: 'app-core',
          image: 'harbor/team/app-core:v2.1.0',
          replicas: 2,
          hpa_managed: false,
          containers: [
            { name: 'envoy-sidecar', image: 'envoyproxy/envoy:v1.29', is_target: false, cpu_request: '50m', cpu_limit: '100m', memory_request: '64Mi', memory_limit: '128Mi' },
            { name: 'app-core', image: 'harbor/team/app-core:v2.1.0', is_target: true, cpu_request: '250m', cpu_limit: '1000m', memory_request: '512Mi', memory_limit: '1Gi' },
          ],
          services: [],
          ingresses: [],
          rendered_yaml: '',
        }}
        expectedImageTag="v2.1.0"
        loading={false}
        updatedAt={0}
      />,
    )

    expect(screen.getByText('harbor/team/app-core:v2.1.0')).toBeInTheDocument()
    expect(screen.queryByText('envoyproxy/envoy:v1.29')).not.toBeInTheDocument()
    expect(screen.getAllByText('250m / 1000m')).toHaveLength(2)
    expect(screen.queryByText('50m / 100m')).not.toBeInTheDocument()
    expect(screen.queryByText('不一致', { exact: false })).not.toBeInTheDocument()
  })

  it('应用休眠缩容至 0/0 且无 Pod 时，镜像行展示「已休眠」而非误报红色「不一致」', () => {
    const app = { default_replicas: 1 } as Application
    const rows: ApplicationRuntimeConfig[] = [
      {
        environment_id: 'env-1',
        environment_name: 'uat',
        namespace: 'demo',
        desired_replicas: 0,
        ready_replicas: 0,
        containers: [{ name: 'demo', cpu_request: '100m', cpu_limit: '200m', memory_request: '128Mi', memory_limit: '256Mi' }],
        not_found: false,
      },
    ]
    render(
      <ExpectedVsActualCard
        app={app}
        rows={rows}
        latestDeployment={{ image_tag: '1.31-alpine-appuser', status: 'success' } as DeploymentRecord}
        pods={[]}
        expectedConfig={{
          replicas: 0,
          containers: [{ name: 'demo', cpu_request: '100m', cpu_limit: '200m', memory_request: '128Mi', memory_limit: '256Mi' }],
        }}
        expectedImageTag="1.31-alpine-appuser"
        loading={false}
        updatedAt={0}
      />,
    )
    expect(screen.getByText('已休眠（0 实例）')).toBeInTheDocument()
    expect(screen.getByText('● 已休眠')).toBeInTheDocument()
    expect(screen.queryByText('不一致', { exact: false })).not.toBeInTheDocument()
  })
})
