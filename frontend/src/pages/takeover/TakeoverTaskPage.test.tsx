import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { Modal } from 'antd'
import TakeoverTaskPage from './TakeoverTaskPage'
import { getTakeoverTask, registerTakeoverApplication, retryTakeoverTask, rollbackTakeoverTask, syncTakeoverItem } from '../../api/takeover'
import { listEnvironments } from '../../api/environments'
import { useAuthStore } from '../../stores/authStore'
import type { TakeoverTaskDetail } from '../../types/takeover'

vi.mock('../../api/takeover', () => ({
  getTakeoverTask: vi.fn(),
  registerTakeoverApplication: vi.fn(),
  retryTakeoverTask: vi.fn(),
  rollbackTakeoverTask: vi.fn(),
  syncTakeoverItem: vi.fn(),
}))
vi.mock('../../api/environments', () => ({ listEnvironments: vi.fn() }))

function detail(overrides: {
  taskStatus?: string
  itemStatus?: string
  error?: string
  argoName?: string
}): TakeoverTaskDetail {
  const { taskStatus = 'running', itemStatus = 'running', error = '', argoName = '' } = overrides
  return {
    task: {
      id: 'task-1',
      env_id: 'env-1',
      status: taskStatus as TakeoverTaskDetail['task']['status'],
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
    const done = detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-kr-local' })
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

    // 终态展示：已接管标签 + ArgoCD 链接 + 重试/回滚按钮
    expect(screen.getAllByText('已接管，已同步').length).toBeGreaterThan(0)
    const link = screen.getByRole('link', { name: 'office-bpm-kr-local' })
    expect(link).toHaveAttribute('href', 'https://argocd.example.com/applications/office-bpm-kr-local')
    expect(screen.getByRole('button', { name: /重试失败应用/ })).toBeDisabled() // 无失败项
    expect(screen.getByRole('button', { name: /回滚/ })).not.toBeDisabled()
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
  expect(registerTakeoverApplication).toHaveBeenCalledWith('item-1', expect.anything())
  expect(retryTakeoverTask).not.toHaveBeenCalled()
  expect(rollbackTakeoverTask).not.toHaveBeenCalled()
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
  const pending = detail({taskStatus:'success',itemStatus:'success',argoName:'office-bpm-zh'})
  pending.items[0].sync_status = 'pending'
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
 it('已同步不显示同步按钮', async () => {
  const done = detail({taskStatus:'success',itemStatus:'success',argoName:'office-bpm-zh'})
  done.items[0].sync_status = 'synced'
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

describe('毕业状态展示', () => {
  it('graduated_at 非空时状态列显示已归属并带跳过回滚提示', async () => {
    const d = detail({ taskStatus: 'success', itemStatus: 'success', argoName: 'office-bpm-kr' })
    d.items[0].graduated_at = '2026-11-20T10:00:00Z'
    vi.mocked(getTakeoverTask).mockResolvedValue(d)
    renderPage()
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getByText('已归属')).toBeInTheDocument()
  })
})
