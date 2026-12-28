import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Modal } from 'antd'
import EnvironmentsPage from './Environments'
import {
  createEnvironment,
  deleteEnvironment,
  listEnvironments,
  testEnvironmentConnection,
  updateEnvironment,
} from '../api/environments'
import { useAuthStore } from '../stores/authStore'
import type { Environment } from '../types/environment'

vi.mock('../api/environments', () => ({
  listEnvironments: vi.fn(),
  createEnvironment: vi.fn(),
  updateEnvironment: vi.fn(),
  deleteEnvironment: vi.fn(),
  testEnvironmentConnection: vi.fn(),
}))

vi.mock('../api/dashboard', () => ({
  getDashboardEnvironments: vi.fn().mockResolvedValue([]),
}))

vi.mock('../api/users', () => ({
  listUserOptions: vi.fn().mockResolvedValue([
    { id: 'u-ops', username: 'ops-lead', email: 'ops@example.com' },
  ]),
}))

const developer = { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' as const }

function makeEnv(): Environment {
  return {
    id: 'env-1',
    name: 'dev',
    k8s_cluster_url: 'https://k8s.example.com',
    argocd_url: 'https://argo.example.com',
    registry_url: 'https://reg.example.com',
    is_active: true,
    require_approval: false,
    default_approvers: [],
    approval_steps_config: null,
    is_production: false,
    rollback_require_approval: false,
    last_connection_status: 'unknown',
    last_connection_at: null,
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-01T00:00:00Z',
    counts: { applications: 2, deployments: 3, active_deployments: 1, registered_takeovers: 1 },
  }
}

function renderPage(loadedEnvironment?: Environment, initialEntry = '/environments') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  if (loadedEnvironment) {
    client.setQueryDefaults(['environments', undefined], { staleTime: Infinity })
    client.setQueryData(['environments', undefined], [loadedEnvironment])
  }
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={client}>
        <EnvironmentsPage />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listEnvironments).mockResolvedValue([makeEnv()])
})

describe('环境页关联统计展示', () => {
  it('列表渲染应用/部署统计与在途 Tag', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    expect(await screen.findByText('dev')).toBeInTheDocument()
    expect(await screen.findByText('2 应用 · 3 部署')).toBeInTheDocument()
    expect(screen.getByText('1 在途')).toBeInTheDocument()
  })

  it('无统计时显示占位符', async () => {
    const env = makeEnv()
    delete env.counts
    vi.mocked(listEnvironments).mockResolvedValue([env])
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    expect(await screen.findByText('dev')).toBeInTheDocument()
    expect(screen.getByText('-')).toBeInTheDocument()
  })

  it('有关联应用的环境禁止删除并悬浮提示先处理关联应用', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /删除/ })
    expect(btn).toBeDisabled()
    await user.hover(btn.closest('span')!)
    expect(
      await screen.findByText('该环境存在 2 个关联应用、1 个接管绑定、1 条在途部署，请先删除或迁移关联应用后再删除环境'),
    ).toBeInTheDocument()
    expect(deleteEnvironment).not.toHaveBeenCalled()
  })

  it('无关联应用的环境（即使有历史部署）允许弹出确认并删除', async () => {
    const user = userEvent.setup()
    vi.mocked(listEnvironments).mockResolvedValue([
      { ...makeEnv(), counts: { applications: 0, deployments: 3, active_deployments: 0, registered_takeovers: 0 } },
    ])
    vi.mocked(deleteEnvironment).mockResolvedValue(undefined)
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /删除/ })
    expect(btn).not.toBeDisabled()
    await user.click(btn)
    expect(await screen.findByText('软删除，历史 3 条部署记录将保留')).toBeInTheDocument()
    const popconfirmBtns = document.querySelector('.ant-popconfirm-buttons') as HTMLElement
    expect(popconfirmBtns).toBeTruthy()
    await user.click(within(popconfirmBtns).getByRole('button', { name: /删\s*除/ }))
    await waitFor(() => expect(deleteEnvironment).toHaveBeenCalledTimes(1))
    expect(vi.mocked(deleteEnvironment).mock.calls[0][0]).toBe('env-1')
  })
})

describe('环境页写操作按 environments:manage 禁用', () => {
  it('仅有 view 权限时新建按钮禁用且悬浮提示 manage', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /新建环境/ })
    expect(btn).toBeDisabled()
    await user.hover(btn.closest('span')!)
    expect(await screen.findByText('需要 environments:manage 权限')).toBeInTheDocument()
  })

  it('仅有 view 权限时行内编辑/删除/测试连通均禁用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view'])
    renderPage()
    expect(await screen.findByRole('button', { name: /测试连通/ })).toBeDisabled()
    expect(screen.getByRole('button', { name: /编辑/ })).toBeDisabled()
    expect(screen.getByRole('button', { name: /删除/ })).toBeDisabled()
  })

  it('有 manage 权限时新建按钮可点并弹出表单', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /新建环境/ })
    expect(btn).not.toBeDisabled()
    await user.click(btn)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    expect(createEnvironment).not.toHaveBeenCalled()
  })

  it('有 manage 权限且无关联应用时行内按钮可用', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([
      { ...makeEnv(), counts: { applications: 0, deployments: 0, active_deployments: 0, registered_takeovers: 0 } },
    ])
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    // 先等数据行落地，再断言行内操作，避免接口回填慢于查询窗口
    await screen.findByText('dev')
    expect(await screen.findByRole('button', { name: /测试连通/ })).not.toBeDisabled()
    expect(await screen.findByRole('button', { name: /编辑/ })).not.toBeDisabled()
    expect(await screen.findByRole('button', { name: /删除/ })).not.toBeDisabled()
  })

  it('连通失败的长报错渲染为可换行红字，不用不换行的 Tag', async () => {
    const user = userEvent.setup()
    const longError =
      'kubeconfig 解析失败: invalid configuration: no configuration has been provided, try setting KUBERNETES_MASTER environment variable'
    const env = makeEnv()
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    vi.mocked(testEnvironmentConnection).mockResolvedValue({
      k8s: { ok: false, message: longError },
      argocd: { ok: true, message: '', version: 'unknown' },
    })
    renderPage(env)
    const button = screen.getByRole('button', { name: /测试连通/ })
    expect(button).toBeEnabled()
    await user.click(button)
    expect(testEnvironmentConnection).toHaveBeenCalledWith(env.id)
    const dialog = await screen.findByRole('dialog', { name: `连通性测试 - ${env.name}` })
    const alert = within(dialog).getByRole('alert')
    expect(alert).toHaveTextContent(longError)
    expect(alert).toHaveStyle({ wordBreak: 'break-word' })
    // 报错不再包在 antd Tag 里（Tag 不换行会撑破 520 宽弹窗）
    expect(alert.closest('.ant-tag')).toBeNull()
    // Modal.info 命令式弹窗不随 RTL cleanup 卸载，destroyAll 清场避免污染后续用例
    Modal.destroyAll()
    await waitFor(() =>
      expect(screen.queryByText(`连通性测试 - ${makeEnv().name}`)).not.toBeInTheDocument(),
    )
  })
})

describe('环境页生产标记', () => {
  beforeEach(() => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
  })

  it('生产环境在列表中标出', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([{ ...makeEnv(), name: 'online', is_production: true }])
    renderPage()
    expect(await screen.findByText('online')).toBeInTheDocument()
    expect(screen.getByText('生产')).toBeInTheDocument()
  })

  it('新建时按名称预填生产开关', async () => {
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: /新建环境/ }))
    const dialog = await screen.findByRole('dialog')
    const prodSwitch = within(dialog).getByRole('switch', { name: '生产环境' })
    expect(prodSwitch).not.toBeChecked()
    await user.type(within(dialog).getByLabelText('环境名称'), 'prod-cn')
    expect(prodSwitch).toBeChecked()
  })

  it('编辑时可显式切换生产标记并提交', async () => {
    const user = userEvent.setup()
    vi.mocked(updateEnvironment).mockResolvedValue({ ...makeEnv(), is_production: true })
    renderPage()
    await user.click(await screen.findByRole('button', { name: /编辑/ }))
    const dialog = await screen.findByRole('dialog')
    const prodSwitch = within(dialog).getByRole('switch', { name: '生产环境' })
    expect(prodSwitch).not.toBeChecked()
    await user.click(prodSwitch)
    await user.click(within(dialog).getByRole('button', { name: /保\s*存/ }))
    await waitFor(() => expect(updateEnvironment).toHaveBeenCalled())
    expect(vi.mocked(updateEnvironment).mock.calls[0][1]).toMatchObject({ is_production: true })
  })
})

describe('环境页回滚审批开关', () => {
  beforeEach(() => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
  })

  it('仅开回滚审批也要求配置审批人', async () => {
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: /新建环境/ }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).queryByText('默认审批人（用户名）')).not.toBeInTheDocument()
    await user.click(within(dialog).getByRole('switch', { name: '回滚审批' }))
    expect(within(dialog).getByText('默认审批人（用户名）')).toBeInTheDocument()
  })

  it('编辑时提交回滚审批开关', async () => {
    const user = userEvent.setup()
    vi.mocked(listEnvironments).mockResolvedValue([{ ...makeEnv(), default_approvers: ['ops'] }])
    vi.mocked(updateEnvironment).mockResolvedValue({ ...makeEnv(), rollback_require_approval: true })
    renderPage()
    await user.click(await screen.findByRole('button', { name: /编辑/ }))
    const dialog = await screen.findByRole('dialog')
    const rbSwitch = within(dialog).getByRole('switch', { name: '回滚审批' })
    expect(rbSwitch).not.toBeChecked()
    await user.click(rbSwitch)
    await user.click(within(dialog).getByRole('button', { name: /保\s*存/ }))
    await waitFor(() => expect(updateEnvironment).toHaveBeenCalled())
    expect(vi.mocked(updateEnvironment).mock.calls[0][1]).toMatchObject({
      rollback_require_approval: true,
      require_approval: false,
      default_approvers: ['ops'],
    })
  })
})

// 防止未使用导入告警：这些 mock 函数通过 vi.mock 生效
void deleteEnvironment
void testEnvironmentConnection

describe('环境列表加载失败错误态', () => {
  it('接口失败展示错误告警与重试入口，重试后恢复列表', async () => {
    vi.mocked(listEnvironments).mockRejectedValueOnce(new Error('network down'))
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view'])
    renderPage()
    expect(await screen.findByText('环境列表加载失败')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }))
    expect(await screen.findByText('dev')).toBeInTheDocument()
  })
})

describe('环境表单状态隔离、空审批链校验与高亮定位', () => {
  beforeEach(() => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
  })

  it('编辑不同环境时不残留上一个环境的字段值', async () => {
    const user = userEvent.setup()
    const env1 = { ...makeEnv(), id: 'env-1', name: 'dev', k8s_cluster_url: 'https://k8s-dev.example.com' }
    const env2 = { ...makeEnv(), id: 'env-2', name: 'prod', is_production: true, k8s_cluster_url: 'https://k8s-prod.example.com' }
    vi.mocked(listEnvironments).mockResolvedValue([env1, env2])
    renderPage()
    await screen.findByText('dev')
    const editBtns = screen.getAllByRole('button', { name: /编辑/ })
    await user.click(editBtns[0])
    const dialog1 = await screen.findByRole('dialog')
    expect(within(dialog1).getByDisplayValue('https://k8s-dev.example.com')).toBeInTheDocument()
    await user.click(within(dialog1).getByRole('button', { name: /取\s*消/ }))

    await user.click(editBtns[1])
    const dialog2 = await screen.findByRole('dialog')
    await waitFor(() => {
      expect(within(dialog2).getByDisplayValue('https://k8s-prod.example.com')).toBeInTheDocument()
    })
    expect(within(dialog2).getByRole('switch', { name: '生产环境' })).toBeChecked()
  })

  it('多级审批链为空时阻止提交并展示校验提示', async () => {
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: /新建环境/ }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('环境名称'), 'staging')
    await user.type(within(dialog).getByLabelText('K8s 集群地址'), 'https://k8s.example.com')
    await user.type(within(dialog).getByLabelText(/kubeconfig/), 'c2VjcmV0')
    await user.type(within(dialog).getByLabelText('ArgoCD 地址'), 'https://argo.example.com')
    await user.type(within(dialog).getByLabelText('ArgoCD API Token'), 'tok')
    await user.click(within(dialog).getByRole('switch', { name: '回滚审批' }))
    await user.click(within(dialog).getByText('多级审批链'))
    await user.click(within(dialog).getByRole('button', { name: /创\s*建/ }))
    expect(await within(dialog).findByText('多级审批链至少需要 1 个审批步骤')).toBeInTheDocument()
    expect(createEnvironment).not.toHaveBeenCalled()
  })

  it('URL 带 ?highlight=<envId> 时高亮目标环境行', async () => {
    renderPage(undefined, '/environments?highlight=env-1')
    await screen.findByText('dev')
    await waitFor(() => {
      const row = document.querySelector('tr[data-row-key="env-1"]')
      expect(row).toHaveClass('deployment-row-highlight')
    })
  })

  it('编辑环境弹窗展示默认流水线模板字段并透传提交', async () => {
    const user = userEvent.setup()
    vi.mocked(listEnvironments).mockResolvedValue([
      { ...makeEnv(), default_pipeline_template_id: 'tpl-k8s-1' },
    ])
    vi.mocked(updateEnvironment).mockResolvedValue({ ...makeEnv(), default_pipeline_template_id: 'tpl-k8s-1' })
    renderPage()
    await user.click(await screen.findByRole('button', { name: /编辑/ }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('默认流水线模板（可选）')).toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: /保\s*存/ }))
    await waitFor(() => expect(updateEnvironment).toHaveBeenCalled())
    expect(vi.mocked(updateEnvironment).mock.calls[0][1]).toMatchObject({
      default_pipeline_template_id: 'tpl-k8s-1',
    })
  })

  it('v2.0：K8s 环境表单支持借用构建执行集群、ArgoCD Destination/Project、排序权重与封网配置，且审批人调 listUserOptions', async () => {
    const { listUserOptions } = await import('../api/users')
    const user = userEvent.setup()
    vi.mocked(listEnvironments).mockResolvedValue([
      {
        ...makeEnv(),
        id: 'env-prod',
        name: 'prod',
        is_production: true,
        build_env_id: 'env-test',
        argocd_destination_server: 'https://hwc-prod-k8s:6443',
        argocd_project: 'proj-prod',
        sort_order: 40,
        is_frozen: true,
        freeze_reason: '大促封网',
        require_approval: true,
        default_approvers: ['ops-lead'],
      },
      { ...makeEnv(), id: 'env-test', name: 'test', is_production: false, sort_order: 20 },
    ])
    vi.mocked(updateEnvironment).mockResolvedValue(makeEnv())

    renderPage()
    expect(await screen.findByText('已封网')).toBeInTheDocument()
    const editBtns = screen.getAllByRole('button', { name: /编辑/ })
    await user.click(editBtns[0])
    const dialog = await screen.findByRole('dialog')

    expect(within(dialog).getByText('借用构建执行集群（可选）')).toBeInTheDocument()
    expect(within(dialog).getByDisplayValue('https://hwc-prod-k8s:6443')).toBeInTheDocument()
    expect(within(dialog).getByDisplayValue('proj-prod')).toBeInTheDocument()
    expect(within(dialog).getByDisplayValue('大促封网')).toBeInTheDocument()
    expect(listUserOptions).toHaveBeenCalled()

    await user.click(within(dialog).getByRole('button', { name: /保\s*存/ }))
    await waitFor(() => expect(updateEnvironment).toHaveBeenCalled())
    expect(vi.mocked(updateEnvironment).mock.calls[0][1]).toMatchObject({
      build_env_id: 'env-test',
      argocd_destination_server: 'https://hwc-prod-k8s:6443',
      argocd_project: 'proj-prod',
      sort_order: 40,
      is_frozen: true,
      freeze_reason: '大促封网',
    })
  })

  it('Batch 3：GitOps 环境表单支持配置 BuildKit 执行模式（job / daemon）及常驻服务地址', async () => {
    const user = userEvent.setup()
    vi.mocked(listEnvironments).mockResolvedValue([
      {
        ...makeEnv(),
        buildkit_mode: 'job',
        buildkit_daemon_addr: '',
      },
    ])
    vi.mocked(updateEnvironment).mockResolvedValue(makeEnv())

    renderPage()
    await user.click(await screen.findByRole('button', { name: /编辑/ }))
    const dialog = await screen.findByRole('dialog')

    expect(within(dialog).queryByLabelText('常驻 buildkitd 服务地址')).not.toBeInTheDocument()
    await user.click(within(dialog).getByRole('radio', { name: /常驻 buildkitd 服务池/ }))
    const addrInput = await within(dialog).findByLabelText('常驻 buildkitd 服务地址')
    await user.type(addrInput, 'tcp://buildkitd.unideploy-builds.svc:1234')

    await user.click(within(dialog).getByRole('button', { name: /保\s*存/ }))
    await waitFor(() => expect(updateEnvironment).toHaveBeenCalled())
    expect(vi.mocked(updateEnvironment).mock.calls[0][1]).toMatchObject({
      buildkit_mode: 'daemon',
      buildkit_daemon_addr: 'tcp://buildkitd.unideploy-builds.svc:1234',
    })
  })
})
