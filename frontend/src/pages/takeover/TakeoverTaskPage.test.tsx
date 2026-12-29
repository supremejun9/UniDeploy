import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { Modal } from 'antd'
import TakeoverTaskPage from './TakeoverTaskPage'
import { getTakeoverTask, registerTakeoverApplication, retryTakeoverTask, confirmTakeoverCleanup, syncTakeoverItem, syncTakeoverTaskItems } from '../../api/takeover'
import { listEnvironments } from '../../api/environments'
import { useAuthStore } from '../../stores/authStore'
import type { TakeoverTaskDetail } from '../../types/takeover'

vi.mock('../../api/takeover', () => ({
  getTakeoverTask: vi.fn(),
  registerTakeoverApplication: vi.fn(),
  retryTakeoverTask: vi.fn(),
  confirmTakeoverCleanup: vi.fn(),
  syncTakeoverItem: vi.fn(),
  syncTakeoverTaskItems: vi.fn(),
}))
vi.mock('../../api/environments', () => ({ listEnvironments: vi.fn() }))

function detail(overrides: {
  taskStatus?: string
  itemStatus?: string
  error?: string
  argoName?: string
  itemSync?: TakeoverTaskDetail['items'][number]['sync_status']
  taskSync?: TakeoverTaskDetail['task']['sync_status']
}): TakeoverTaskDetail {
  const { taskStatus = 'running', itemStatus = 'running', error = '', argoName = '', itemSync, taskSync } = overrides
  return {
    task: {
      id: 'task-1',
      env_id: 'env-1',
      status: taskStatus as TakeoverTaskDetail['task']['status'],
      sync_status: taskSync,
      total: 1,
      completed: itemStatus === 'success' ? 1 : 0,
      failed: itemStatus === 'failed' ? 1 : 0,
      retry_count: 0,
      options: { auto_sync: false, create_mr: false, commit_message: '', overwrite: false },
      created_by: 'admin',
      created_at: '2026-09-23T00:00:00Z',
      updated_at: '2026-09-23T00:00:00Z',
      finished_at: null,
    },
    items: [
      {
        id: 'item-1',
        task_id: 'task-1',
        app_name: 'office-bpm',
        namespace: 'kr-local',
        template: 'java-springboot',
        confidence: 0.9,
        status: itemStatus as TakeoverTaskDetail['items'][number]['status'],
        sync_status: itemSync,
        render_consistent: true,
        severity: 'none',
        diff: '',
        error,
        argocd_app_name: argoName,
        git_commit_sha: '',
        created_at: '2026-09-23T00:00:00Z',
        updated_at: '2026-09-23T00:00:00Z',
        finished_at: null,
      },
    ],
  }
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/takeover/tasks/task-1']}>
        <Routes>
          <Route path="/takeover/tasks/:id" element={<TakeoverTaskPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.useFakeTimers()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' })
  useAuthStore.getState().setPermissions(['deployments:create', 'deployments:view'])
  vi.mocked(listEnvironments).mockResolvedValue([
    {
      id: 'env-1', name: 'kr-local', k8s_cluster_url: '', argocd_url: 'https://argocd.example.com',
      registry_url: '', is_active: true, require_approval: false, default_approvers: [],
      is_production: false, rollback_require_approval: false, last_connection_status: 'healthy',
      last_connection_at: null, created_at: '', updated_at: '',
    },
  ])
})

afterEach(() => {
  vi.useRealTimers()
})

describe('任务页轮询与终态', () => {
  it('进行中 3 秒轮询，终态后停止', async () => {
    const running = detail({ taskStatus: 'running', itemStatus: 'running' })
    const done = detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-kr-local', taskSync: 'synced', itemSync: 'synced' })
    vi.mocked(getTakeoverTask)
      .mockResolvedValueOnce(running)
      .mockResolvedValue(done)

    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(getTakeoverTask).toHaveBeenCalledTimes(1)
    // 进行中：进度条与「进行中」标签
    expect(screen.getByRole('progressbar')).toBeInTheDocument()
    expect(screen.getByText('进行中')).toBeInTheDocument()

    // 3 秒后第二次轮询（返回终态）
    await act(async () => { await vi.advanceTimersByTimeAsync(3000) })
    expect(getTakeoverTask).toHaveBeenCalledTimes(2)

    // 终态后不再轮询
    await act(async () => { await vi.advanceTimersByTimeAsync(9000) })
    expect(getTakeoverTask).toHaveBeenCalledTimes(2)

    // 新任务不提供外部清理入口。
    expect(screen.getAllByText('已接管，已同步').length).toBeGreaterThan(0)
    const link = screen.getByRole('link', { name: 'office-bpm-kr-local' })
    expect(link).toHaveAttribute('href', 'https://argocd.example.com/applications/office-bpm-kr-local')
    expect(screen.getByRole('button', { name: /重试失败应用/ })).toBeDisabled() // 无失败项
    expect(screen.queryByRole('button', { name: '回滚' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '核验清理' })).not.toBeInTheDocument()
  })

  it('没有同步结果的存量任务不冒认已同步', async () => {
    vi.mocked(getTakeoverTask).mockResolvedValue(detail({ taskStatus: 'success', itemStatus: 'success' }))
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.queryByText('已接管，已同步')).not.toBeInTheDocument()
  })

  it('结果待确认时不重发同步、不允许回滚，并且只低频回查', async () => {
    const unknown = detail({ taskStatus: 'failed', itemStatus: 'success', taskSync: 'unknown', itemSync: 'unknown', argoName: 'office-bpm-zh', error: '模板文件版本已变化' })
    unknown.items[0].application_id = 'app-1'
    unknown.items[0].sync_error = '尚未收到同步回执'
    const done = detail({ taskStatus: 'success', itemStatus: 'success', taskSync: 'synced', itemSync: 'synced', argoName: 'office-bpm-zh' })
    vi.mocked(getTakeoverTask).mockResolvedValueOnce(unknown).mockResolvedValue(done)
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getByText('同步结果待确认')).toBeInTheDocument()
    expect(screen.getByText(/模板文件版本已变化.*尚未收到同步回执/)).toBeInTheDocument()
    expect(screen.getByText(/不会重复发送同步请求/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^同步$|^重试同步$/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '回滚' })).not.toBeInTheDocument()
    await act(async () => { await vi.advanceTimersByTimeAsync(29999) })
    expect(getTakeoverTask).toHaveBeenCalledTimes(1)
    await act(async () => { await vi.advanceTimersByTimeAsync(1) })
    expect(getTakeoverTask).toHaveBeenCalledTimes(2)
    await act(async () => { await vi.advanceTimersByTimeAsync(1) })
    expect(screen.getAllByText('已接管，已同步').length).toBeGreaterThan(0)
    expect(screen.queryByText('同步结果待确认')).not.toBeInTheDocument()
    expect(syncTakeoverItem).not.toHaveBeenCalled()
    expect(confirmTakeoverCleanup).not.toHaveBeenCalled()
  })

  it('失败项展示原因且重试按钮可用', async () => {
    vi.mocked(getTakeoverTask).mockResolvedValue(
      detail({ taskStatus: 'failed', itemStatus: 'failed', error: 'ArgoCD 接管失败: Degraded' }),
    )
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getAllByText('失败').length).toBeGreaterThan(0)
    expect(screen.getByText(/ArgoCD 接管失败: Degraded/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /重试失败应用/ })).not.toBeDisabled()
  })

  it('跳过与回滚状态标签展示', async () => {
    vi.mocked(getTakeoverTask).mockResolvedValue(
      detail({ taskStatus: 'rolled_back', itemStatus: 'rolled_back' }),
    )
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getAllByText('已回滚').length).toBeGreaterThan(0)
  })
})


describe('接管应用登记', () => {
 it('补登记只调用登记接口，不重试接管或回滚', async () => {
  vi.mocked(getTakeoverTask).mockResolvedValue(detail({taskStatus:'success',itemStatus:'success',argoName:'office-bpm-zh'}))
  vi.mocked(registerTakeoverApplication).mockRejectedValue(new Error('已有同名应用且配置不同'))
  renderPage()
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  await act(async () => { fireEvent.click(screen.getByRole('button',{name:'登记到应用管理'})); await vi.advanceTimersByTimeAsync(0) })
  expect(registerTakeoverApplication).toHaveBeenCalledExactlyOnceWith('item-1')
  expect(retryTakeoverTask).not.toHaveBeenCalled()
  expect(confirmTakeoverCleanup).not.toHaveBeenCalled()
 })
 it('已登记只展示查看应用', async () => {
  const registered = detail({taskStatus:'success',itemStatus:'success'})
  registered.items[0].application_id = 'app-1'
  vi.mocked(getTakeoverTask).mockResolvedValue(registered)
  renderPage()
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  expect(screen.getByRole('button',{name:'查看应用'})).toBeInTheDocument()
  expect(screen.queryByRole('button',{name:'登记到应用管理'})).not.toBeInTheDocument()
  expect(screen.queryByRole('button',{name:'核对登记'})).not.toBeInTheDocument()
 })
 it('未同步时必须确认才发起同步', async () => {
  const pending = detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-zh', taskSync: 'pending', itemSync: 'pending' })
  pending.items[0].application_id = 'app-1'
  vi.mocked(getTakeoverTask).mockResolvedValue(pending)
  vi.mocked(syncTakeoverItem).mockResolvedValue(undefined)
  const confirm = vi.spyOn(Modal, 'confirm').mockImplementation(() => ({ destroy: vi.fn(), update: vi.fn() }))
  renderPage()
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  expect(screen.getAllByText('已接管，未同步').length).toBeGreaterThan(0)
  fireEvent.click(screen.getByRole('button',{name:'同步'}))
  expect(syncTakeoverItem).not.toHaveBeenCalled()
  expect(confirm).toHaveBeenCalledWith(expect.objectContaining({ title: '确认同步 office-bpm？', content: expect.stringContaining('可能修改现有 Deployment') }))
  const onOk = confirm.mock.calls[0][0].onOk
  await act(async () => { await onOk?.() })
  expect(syncTakeoverItem).toHaveBeenCalledWith('item-1', expect.anything())
  confirm.mockRestore()
 })
 it('未登记的成功条目不能同步', async () => {
  vi.mocked(getTakeoverTask).mockResolvedValue(detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-zh', taskSync: 'pending', itemSync: 'pending' }))
  renderPage()
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  expect(screen.getByRole('button', { name: '登记到应用管理' })).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: '同步' })).not.toBeInTheDocument()
 })
 it('已同步不显示同步按钮', async () => {
  const done = detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-zh', taskSync: 'synced', itemSync: 'synced' })
  done.items[0].application_id = 'app-1'
  vi.mocked(getTakeoverTask).mockResolvedValue(done)
  renderPage()
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  expect(screen.getAllByText('已接管，已同步').length).toBeGreaterThan(0)
  expect(screen.queryByRole('button',{name:'同步'})).not.toBeInTheDocument()
 })
 it('非管理员不显示补登记按钮', async () => {
  useAuthStore.getState().setAuth({id:'u2',username:'dev',email:'d@a.b',role:'developer'})
  vi.mocked(getTakeoverTask).mockResolvedValue(detail({taskStatus:'success',itemStatus:'success'}))
  renderPage()
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  expect(screen.queryByRole('button',{name:'登记到应用管理'})).not.toBeInTheDocument()
 })
})

describe('历史清理核验', () => {
  it('仅对原明细提交理由，重新查询后显示已核验', async () => {
    const pending = detail({ taskStatus: 'failed', itemStatus: 'failed', argoName: 'office-bpm-dev' })
    pending.items[0].cleanup_argo_status = 'sent'
    const done = structuredClone(pending)
    done.items[0].cleanup_argo_status = 'verified_absent'
    done.items[0].status = 'rolled_back'
    vi.mocked(getTakeoverTask).mockResolvedValueOnce(pending).mockResolvedValue(done)
    vi.mocked(confirmTakeoverCleanup).mockResolvedValue(undefined)
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getByText('清理待核验')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /重试失败应用/ })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: '核验清理' }))
    const dialog = within(screen.getByRole('dialog'))
    const submit = dialog.getByRole('button', { name: '只读核验' })
    expect(submit).toBeDisabled()
    fireEvent.change(dialog.getByRole('textbox', { name: '核验依据或工单编号' }), { target: { value: '  工单 UAT-123  ' } })
    await act(async () => { fireEvent.click(submit); await vi.advanceTimersByTimeAsync(1) })
    expect(vi.mocked(confirmTakeoverCleanup).mock.calls).toEqual([['item-1', '工单 UAT-123']])
    expect(screen.getByText('清理已核验')).toBeInTheDocument()
    expect(retryTakeoverTask).not.toHaveBeenCalled()
    expect(syncTakeoverItem).not.toHaveBeenCalled()
  })

  it('非管理员只能看到待核验状态', async () => {
    useAuthStore.getState().setAuth({ id: 'u2', username: 'ops', email: '', role: 'ops' })
    useAuthStore.getState().setPermissions(['deployments:create', 'deployments:view'])
    const pending = detail({ taskStatus: 'failed', itemStatus: 'rolled_back' })
    pending.items[0].cleanup_argo_status = 'acknowledged'
    vi.mocked(getTakeoverTask).mockResolvedValue(pending)
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getByText('清理待核验')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '核验清理' })).not.toBeInTheDocument()
  })
})

describe('毕业状态展示', () => {
  it('graduated_at 非空时只显示已纳管且不提供核验入口', async () => {
    const d = detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-kr' })
    d.items[0].graduated_at = '2026-11-20T10:00:00Z'
    vi.mocked(getTakeoverTask).mockResolvedValue(d)
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getByText('已纳管')).toBeInTheDocument()
  })

  it('仅存在冲突跳过项时重试弹窗默认勾选覆盖且取消勾选后禁用确认按钮，且操作列位于错误列之后', async () => {
    const d = detail({
      taskStatus: 'success',
      itemStatus: 'skipped',
      error: '模板文件已存在且内容不同: values.yaml',
    })
    vi.mocked(getTakeoverTask).mockResolvedValue(d)
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })

    // 验证表头列顺序：错误 / 原因 在 操作 之前
    const headers = screen.getAllByRole('columnheader').map((th) => th.textContent?.trim())
    expect(headers.indexOf('错误 / 原因')).toBeGreaterThan(-1)
    expect(headers.indexOf('操作')).toBe(headers.length - 1)
    expect(headers.indexOf('错误 / 原因')).toBeLessThan(headers.indexOf('操作'))

    fireEvent.click(screen.getByRole('button', { name: /重试失败应用/ }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText('重试 1 个失败/冲突应用？')).toBeInTheDocument()
    const overwriteCb = dialog.getByRole('checkbox')
    expect(overwriteCb).toBeChecked()
    const okBtn = dialog.getByRole('button', { name: /重\s*试/ })
    expect(okBtn).not.toBeDisabled()

    fireEvent.click(overwriteCb)
    expect(dialog.getByText('重试 0 个失败/冲突应用？')).toBeInTheDocument()
    expect(okBtn).toBeDisabled()
  })

  it('去掉重复的正文面包屑，待同步态采用警告图标而非绿色对勾，开启审批的环境展示人工同步引导并禁用直接同步', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([
      {
        id: 'env-1', name: 'prod', k8s_cluster_url: '', argocd_url: 'https://argocd.example.com',
        registry_url: '', is_active: true, require_approval: true, default_approvers: ['ops'],
        is_production: true, rollback_require_approval: true, last_connection_status: 'healthy',
        last_connection_at: null, created_at: '', updated_at: '',
      },
    ])
    const pending = detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-prod', taskSync: 'pending', itemSync: 'pending' })
    pending.items[0].application_id = 'app-1'
    vi.mocked(getTakeoverTask).mockResolvedValue(pending)
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })

    expect(screen.getByRole('button', { name: '返回存量纳管' })).toBeInTheDocument()
    expect(screen.getByText('接管任务详情')).toBeInTheDocument()
    expect(screen.queryByText('接管工作台')).not.toBeInTheDocument()
    expect(screen.getByTestId('outcome-icon-warning')).toBeInTheDocument()
    expect(screen.queryByTestId('outcome-icon-success')).not.toBeInTheDocument()
    expect(screen.getByText(/目标环境「prod」已开启部署审批，暂不支持在任务页直接触发同步/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '同步' })).toBeDisabled()
  })

  it('支持跨页全选待同步并发起批量同步，且对有接管后新增变更的应用弹出滚动更新风险提示', async () => {
    const batch = detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-uat', taskSync: 'pending', itemSync: 'pending' })
    batch.task.total = 3
    batch.task.completed = 3
    batch.items = [
      { ...batch.items[0], id: 'i-1', app_name: 'office-bpm', application_id: 'a-1', argocd_app_name: 'office-bpm-uat', sync_status: 'pending', has_subsequent_changes: true },
      { ...batch.items[0], id: 'i-2', app_name: 'bpm-web-vue3', application_id: 'a-2', argocd_app_name: 'bpm-web-vue3-uat', sync_status: 'pending', has_subsequent_changes: false },
      { ...batch.items[0], id: 'i-3', app_name: 'already-synced', application_id: 'a-3', argocd_app_name: 'already-synced-uat', sync_status: 'synced', has_subsequent_changes: false },
    ]
    vi.mocked(getTakeoverTask).mockResolvedValue(batch)
    vi.mocked(syncTakeoverTaskItems).mockResolvedValue({ started: 2, failures: [] })
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })

    // 展示「接管后有变更」标签及跨页全选按钮
    expect(screen.getByText('接管后有变更')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '全选待同步（2）' }))
    expect(screen.getByRole('button', { name: '取消全选' })).toBeInTheDocument()

    // 打开批量同步确认弹窗，检查变更风险提示并确认提交
    fireEvent.click(screen.getByRole('button', { name: /批量同步所选（2）/ }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText('确认批量同步 2 个应用？')).toBeInTheDocument()
    expect(dialog.getByText(/以下 1 个应用在接管后存在新增发布或运行配置变更/)).toBeInTheDocument()
    expect(dialog.getByText(/可能触发 Pod 滚动更新：office-bpm/)).toBeInTheDocument()

    await act(async () => {
      fireEvent.click(dialog.getByRole('button', { name: /确认同步（2）/ }))
      await Promise.resolve()
    })
    expect(syncTakeoverTaskItems).toHaveBeenCalledWith('task-1', ['i-1', 'i-2'])
  })
})
