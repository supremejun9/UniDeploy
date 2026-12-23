import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DetailHeader from './DetailHeader'
import { graduateApplication } from '../../api/applications'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'

vi.mock('../../api/applications', () => ({
  graduateApplication: vi.fn(),
}))
vi.mock('./ApplicationEditor', () => ({ default: () => <div /> }))

function app(overrides: Partial<Application>): Application {
  return {
    id: 'a1',
    name: 'app-a',
    git_repo: 'https://git.example.com/team/app-a.git',
    dockerfile_path: '/Dockerfile',
    default_replicas: 1,
    cpu_limit: '500m',
    memory_limit: '1Gi',
    registry_type: '',
    registry_url: '',
    registry_project: '',
    registry_credential_id: '',
    created_by: 'admin',
    created_at: '2026-09-24T00:00:00Z',
    updated_at: '2026-09-24T00:00:00Z',
    ...overrides,
  }
}

function renderHeader(appObj: Application, latestDeployment?: DeploymentRecord | null) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DetailHeader
          app={appObj}
          latestDeployment={latestDeployment}
          onSync={() => {}}
          syncing={false}
          syncDisabled
          onOpenLogs={() => {}}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const deployment: DeploymentRecord = {
  id: 'd1',
  application_id: 'a1',
  environment_id: 'env-1',
  image_tag: 'v1.0.0',
  status: 'success',
  description: '',
  operator: 'admin',
  started_at: null,
  finished_at: null,
  duration_seconds: null,
  argocd_application_name: 'app-a-dev',
  namespace: 'ns',
  rollback_from: null,
  created_at: '2026-09-24T00:00:00Z',
  updated_at: '2026-09-24T00:00:00Z',
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' })
  useAuthStore.getState().setPermissions(['applications:edit', 'applications:view'])
})

describe('DetailHeader 接管状态与毕业入口', () => {
  it('registered 应用展示「已接管（托管中）」胶囊与毕业菜单，确认后调用毕业接口', async () => {
    const user = userEvent.setup()
    vi.mocked(graduateApplication).mockResolvedValue(undefined)
    renderHeader(app({
      takeover: {
        status: 'registered',
        environment_id: 'env-1',
        namespace: 'ns',
        argocd_application: 'app-a-dev',
        project: 'dev',
        repo_url: 'https://git.example.com/devops/gitops-configs.git',
        revision: 'master',
        chart_path: 'templates/java-springboot',
        values_path: 'apps/dev/app-a/values.yaml',
      },
    }))
    expect(screen.getByText('已接管（托管中）')).toBeInTheDocument()
    // 顶栏按钮数与毕业应用保持一致（不在顶栏额外塞长链接按钮导致整组按钮换行）
    expect(screen.queryByRole('button', { name: /前往接管工作台同步/ })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    expect(await screen.findByText('前往接管工作台同步')).toBeInTheDocument()
    await user.click(await screen.findByText('毕业（归属转移）'))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('原接管历史记录中该项将保留快照并标记为「已毕业」')
    expect(dialog).not.toHaveTextContent('整批回滚')
    // 非跨环境（首次毕业，无既有 gitops 绑定）不应出现转正/解除选项
    expect(within(dialog).queryByRole('radio', { name: /转正保留/ })).not.toBeInTheDocument()
    expect(within(dialog).queryByRole('radio', { name: /解除离开/ })).not.toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: /确\s*认\s*毕\s*业/ }))
    await waitFor(() => expect(graduateApplication).toHaveBeenCalledWith('a1'))
  })

  it('无 deployments:rollback 权限时回滚菜单禁用并说明原因', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setPermissions(['applications:view'])
    renderHeader(app({}), deployment)
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    const item = await screen.findByRole('menuitem', { name: /回滚最近部署/ })
    expect(item).toHaveAttribute('aria-disabled', 'true')
    expect(await screen.findByText(/deployments:rollback/)).toBeInTheDocument()
  })

  it('普通应用无接管胶囊与毕业菜单', () => {
    renderHeader(app({}))
    expect(screen.queryByText('已接管（托管中）')).not.toBeInTheDocument()
  })

  it('跨环境毕业默认转正保留（unbind_only=false），选解除离开传 true', async () => {
    const user = userEvent.setup()
    vi.mocked(graduateApplication).mockResolvedValue(undefined)
    const takeover = {
      status: 'registered' as const,
      environment_id: 'env-1',
      namespace: 'ns',
      argocd_application: 'app-a-dev',
      project: 'dev',
      repo_url: 'https://git.example.com/devops/gitops-configs.git',
      revision: 'master',
      chart_path: 'templates/java-springboot',
      values_path: 'apps/dev/app-a/values.yaml',
    }
    renderHeader(app({
      takeover,
      gitops: { ...takeover, environment_id: 'env-2', argocd_application: 'app-a-prod', project: 'prod' },
    }))
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    await user.click(await screen.findByText('毕业（归属转移）'))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('转正保留')

    // 默认转正保留（组件以 camelCase opts 调 API，真实 API 再转 snake_case 发请求）
    await user.click(within(dialog).getByRole('button', { name: /确\s*认\s*毕\s*业/ }))
    await waitFor(() => expect(graduateApplication).toHaveBeenCalledWith('a1', { unbindOnly: false }))

    // 重新打开，选择「解除离开」：须先勾选确认才能提交（二次确认防误丢环境）
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    await user.click(await screen.findByText('毕业（归属转移）'))
    const dialog2 = await screen.findByRole('dialog')
    await user.click(within(dialog2).getByRole('radio', { name: /解除离开/ }))
    const okButton = within(dialog2).getByRole('button', { name: /确\s*认\s*毕\s*业/ })
    expect(okButton).toBeDisabled()
    await user.click(within(dialog2).getByRole('checkbox', { name: /我确认放弃本环境绑定/ }))
    expect(okButton).toBeEnabled()
    await user.click(okButton)
    await waitFor(() => expect(graduateApplication).toHaveBeenCalledWith('a1', { unbindOnly: true }))
  })

  it('S15：页头渲染统一「发布」主按钮，具备 deployments:create 权限时可用', () => {
    useAuthStore.getState().setPermissions(['applications:view', 'deployments:create'])
    renderHeader(app({}))
    expect(screen.getByRole('button', { name: /发\s?布/ })).toBeEnabled()
  })

  it('新接入环境无 deployment_locations 时从 environments 字典解析环境名而不显示原始 UUID', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <DetailHeader
            app={app({
              gitops_bindings: [
                {
                  environment_id: 'env-uuid-99',
                  namespace: 'default',
                  argocd_application: 'app-a-staging',
                  project: 'staging',
                  repo_url: 'https://git.example.com/ops.git',
                  revision: 'main',
                  chart_path: 'charts/app',
                  values_path: 'apps/staging/app-a/values.yaml',
                },
              ],
            })}
            environmentId="env-uuid-99"
            environments={[{ id: 'env-uuid-99', name: 'staging', is_production: false } as never]}
            onSync={() => {}}
            syncing={false}
            syncDisabled
            onOpenLogs={() => {}}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(screen.getByText('staging')).toBeInTheDocument()
    expect(screen.queryByText('env-uuid-99')).not.toBeInTheDocument()
  })

  it('仅存在 gitops_bindings（无单环境 app.gitops）时跨环境毕业同样展示转正保留选项', async () => {
    const user = userEvent.setup()
    renderHeader(
      app({
        takeover: {
          status: 'registered',
          environment_id: 'env-1',
          namespace: 'ns',
          argocd_application: 'app-a-dev',
          project: 'dev',
          repo_url: 'https://git.example.com/ops.git',
          revision: 'main',
          chart_path: 'charts/app',
          values_path: 'apps/dev/app-a/values.yaml',
        },
        gitops_bindings: [
          {
            environment_id: 'env-2',
            namespace: 'ns',
            argocd_application: 'app-a-prod',
            project: 'prod',
            repo_url: 'https://git.example.com/ops.git',
            revision: 'main',
            chart_path: 'charts/app',
            values_path: 'apps/prod/app-a/values.yaml',
          },
        ],
      }),
    )
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    await user.click(await screen.findByText('毕业（归属转移）'))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('radio', { name: /转正保留/ })).toBeInTheDocument()
  })
})

