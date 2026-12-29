import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import TakeoverPreviewPage from './TakeoverPreviewPage'
import { listEnvironments } from '../../api/environments'
import { executeTakeover, previewTakeover } from '../../api/takeover'
import type { Environment } from '../../types/environment'
import type { TakeoverPreviewItem } from '../../types/takeover'

vi.mock('../../api/environments', () => ({
  listEnvironments: vi.fn(),
}))
vi.mock('../../api/takeover', () => ({
  previewTakeover: vi.fn(),
  executeTakeover: vi.fn(),
}))

function item(overrides: Partial<TakeoverPreviewItem>): TakeoverPreviewItem {
  return {
    app: 'app-a',
    namespace: 'kr-local',
    containers: ['app-a', 'envoy-sidecar'],
    target_container: 'app-a',
    hpa_managed: false,
    deployment_yaml: 'apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: app-a\n',
    kustomization_yaml:
      'apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - deployment.yaml\n',
    service_yaml: 'apiVersion: v1\nkind: Service\nmetadata:\n  name: app-a\n',
    ...overrides,
  }
}

function renderAt(search: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[`/takeover/preview${search}`]}>
        <Routes>
          <Route path="/takeover/preview" element={<TakeoverPreviewPage />} />
          <Route path="/takeover" element={<div>TAKEOVER-ROUTE</div>} />
          <Route path="/takeover/tasks/:id" element={<div>TASK-ROUTE</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listEnvironments).mockResolvedValue([
    { id: 'env-1', name: 'dev', is_production: false, is_active: true } as Environment,
    { id: 'env-prod', name: 'prod', is_production: true, is_active: true } as Environment,
  ])
})

describe('v2.0 原生 Kustomize 清单预览页（去 Helm 化）', () => {
  it('直接展示清洗后的原生 deployment.yaml + kustomization.yaml + service.yaml，移除 Chart.yaml/values.yaml 且展示 HPA 副本免管徽章', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({
      previews: [
        item({ app: 'order-app', hpa_managed: true }),
      ],
    })
    renderAt('?env_id=env-1&apps=order-app')

    expect(await screen.findByText('HPA 副本免管')).toBeInTheDocument()
    expect(screen.getByText('首同步 0 Pod 重启')).toBeInTheDocument()
    expect(screen.getByText('deployment.yaml')).toBeInTheDocument()
    expect(screen.getByText('kustomization.yaml')).toBeInTheDocument()
    expect(screen.getByText('service.yaml')).toBeInTheDocument()
    expect(screen.queryByText('Chart.yaml')).not.toBeInTheDocument()
    expect(screen.queryByText('values.yaml')).not.toBeInTheDocument()
  })

  it('支持选择 target_container 并在全部接管时携带主容器映射提交', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({
      previews: [
        item({ app: 'app-a', containers: ['envoy', 'app-a-core'], target_container: 'envoy' }),
        item({ app: 'app-b', containers: ['app-b'], target_container: 'app-b' }),
      ],
    })
    vi.mocked(executeTakeover).mockResolvedValue({
      task_id: 'task-9',
      status: 'pending',
      total: 2,
      completed: 0,
    })
    renderAt('?env_id=env-1&apps=app-a,app-b')

    const takeButtons = await screen.findAllByRole('button', { name: /^接\s?管$/ })
    expect(takeButtons).toHaveLength(2)

    // 切换 app-a 的目标主容器为 app-a-core
    fireEvent.mouseDown(screen.getByRole('combobox', { name: '主容器-app-a' }))
    fireEvent.click(
      await screen.findByText('app-a-core', { selector: '.ant-select-item-option-content' }),
    )

    await userEvent.click(screen.getByRole('button', { name: /全部接管/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('kr-local/app-a、kr-local/app-b')
    await userEvent.click(await screen.findByRole('button', { name: /开始接管/ }))

    expect(executeTakeover).toHaveBeenCalledWith('env-1', ['kr-local/app-a', 'kr-local/app-b'], {
      auto_sync: false,
      create_mr: false,
      commit_message: '',
      overwrite: false,
      target_containers: {
        'kr-local/app-a': 'app-a-core',
        'kr-local/app-b': 'app-b',
      },
    })
    expect(await screen.findByText('TASK-ROUTE')).toBeInTheDocument()
  })

  it('取消返回接管页', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({ previews: [item({})] })
    renderAt('?env_id=env-1&apps=app-a')
    const cancelButtons = await screen.findAllByRole('button', { name: /取\s?消/ })
    await userEvent.click(cancelButtons[0])
    expect(await screen.findByText('TAKEOVER-ROUTE')).toBeInTheDocument()
  })

  it('缺少参数时提示返回接管页', () => {
    renderAt('')
    expect(screen.getByText(/缺少扫描参数/)).toBeInTheDocument()
  })

  it('存在明文敏感 env 的条目禁用「接管」按钮并从「全部接管」计数中剔除', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({
      previews: [
        item({ app: 'ok-app' }),
        item({
          app: 'leak-app',
          plaintext_sensitive_env: ['app/DB_PASS'],
        }),
      ],
    })
    renderAt('?env_id=env-1&apps=ok-app,leak-app')

    const allBtn = await screen.findByRole('button', { name: '全部接管（1）' })
    expect(allBtn).toBeEnabled()
    const takeButtons = screen.getAllByRole('button', { name: /^接\s?管$/ })
    expect(takeButtons[0]).toBeEnabled()
    expect(takeButtons[1]).toBeDisabled()
  })

  it('生产环境即使 URL 传入 allow_plaintext_env=1 也不会在环境加载完成前放行明文敏感变量', async () => {
    vi.mocked(previewTakeover).mockResolvedValue({
      previews: [
        item({
          app: 'prod-leak-app',
          plaintext_sensitive_env: ['app/DB_PASSWORD'],
        }),
      ],
    })
    renderAt('?env_id=env-prod&apps=prod-leak-app&allow_plaintext_env=1')

    expect(await screen.findByText('prod-leak-app')).toBeInTheDocument()
    const allBtn = screen.getByRole('button', { name: '全部接管（0）' })
    expect(allBtn).toBeDisabled()
    expect(screen.getByRole('button', { name: /^接\s?管$/ })).toBeDisabled()
  })
})
