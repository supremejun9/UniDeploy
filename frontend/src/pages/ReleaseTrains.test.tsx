import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import ReleaseTrainsPage from './ReleaseTrains'
import { listApplicationImages, listApplicationOptions } from '../api/applications'
import { listEnvironments } from '../api/environments'
import { getApplicationPipeline, listPipelineGitRefs } from '../api/pipelines'
import {
  advanceReleaseTrain,
  createReleaseTrain,
  getReleaseTrain,
  listReleaseTrains,
  rollbackReleaseTrain,
  startReleaseTrain,
} from '../api/releaseTrains'
import { useAuthStore } from '../stores/authStore'
import type { ReleaseTrain } from '../types/releaseTrain'

vi.mock('../api/environments', () => ({
  listEnvironments: vi.fn(),
}))
vi.mock('../api/applications', () => ({
  listApplicationOptions: vi.fn(),
  listApplicationImages: vi.fn(),
}))
vi.mock('../api/pipelines', () => ({
  getApplicationPipeline: vi.fn(),
  listPipelineGitRefs: vi.fn(),
}))
vi.mock('../api/releaseTrains', () => ({
  listReleaseTrains: vi.fn(),
  createReleaseTrain: vi.fn(),
  getReleaseTrain: vi.fn(),
  deleteReleaseTrain: vi.fn(),
  startReleaseTrain: vi.fn(),
  advanceReleaseTrain: vi.fn(),
  pauseReleaseTrain: vi.fn(),
  rollbackReleaseTrain: vi.fn(),
}))

const draftTrain: ReleaseTrain = {
  id: 'rt-1',
  name: '2026-12 订单链路升级',
  description: '先发基础服务，再发网关',
  environment_id: 'env-prod',
  status: 'draft',
  current_wave: 0,
  created_by: 'ops-lead',
  created_at: '2026-12-25T10:00:00Z',
  updated_at: '2026-12-25T10:00:00Z',
  environment: { id: 'env-prod', name: 'prod', is_production: true },
  items: [
    {
      id: 'item-1',
      train_id: 'rt-1',
      application_id: 'app-1',
      image_tag: 'v2.1.0',
      wave_order: 1,
      status: 'pending',
      created_at: '2026-12-25T10:00:00Z',
      updated_at: '2026-12-25T10:00:00Z',
      application: { id: 'app-1', name: 'order-core' },
    },
    {
      id: 'item-2',
      train_id: 'rt-1',
      application_id: 'app-2',
      image_tag: 'v2.1.0',
      wave_order: 2,
      status: 'pending',
      created_at: '2026-12-25T10:00:00Z',
      updated_at: '2026-12-25T10:00:00Z',
      application: { id: 'app-2', name: 'api-gateway' },
    },
  ],
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReleaseTrainsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
  useAuthStore
    .getState()
    .setPermissions(['deployments:view', 'deployments:create', 'deployments:rollback'])
  vi.mocked(listEnvironments).mockResolvedValue([
    { id: 'env-prod', name: 'prod', env_type: 'gitops', is_production: true, is_active: true } as never,
  ])
  vi.mocked(listApplicationOptions).mockResolvedValue([
    { id: 'app-1', name: 'order-core' },
    { id: 'app-2', name: 'api-gateway' },
  ])
  vi.mocked(listApplicationImages).mockResolvedValue([
    { tag: 'v3.0.0', source: 'registry', pushed_at: '2026-12-29T10:00:00Z' } as never,
  ])
  vi.mocked(getApplicationPipeline).mockResolvedValue({
    id: 'pl-1',
    application_id: 'app-1',
    provider: 'dag',
  } as never)
  vi.mocked(listPipelineGitRefs).mockResolvedValue({
    branches: ['main', 'release/1.0'],
    tags: ['v1.0.0'],
  })
  vi.mocked(listReleaseTrains).mockResolvedValue({ items: [draftTrain], total: 1 })
  vi.mocked(getReleaseTrain).mockResolvedValue(draftTrain)
})

describe('ReleaseTrainsPage', () => {
  it('展示组合发版单列表并在抽屉中按批次分组，支持启动、推进与联动回滚', async () => {
    const user = userEvent.setup()
    const runningWave1: ReleaseTrain = {
      ...draftTrain,
      status: 'running',
      current_wave: 1,
      items: [
        { ...draftTrain.items![0], status: 'success', deployment_id: 'dep-w1-1' },
        draftTrain.items![1],
      ],
    }
    const runningWave2: ReleaseTrain = {
      ...runningWave1,
      current_wave: 2,
      items: [
        { ...draftTrain.items![0], status: 'success', deployment_id: 'dep-w1-1' },
        { ...draftTrain.items![1], status: 'deploying', deployment_id: 'dep-w2-1' },
      ],
    }
    const rolledBack: ReleaseTrain = {
      ...runningWave2,
      status: 'rolled_back',
    }
    vi.mocked(startReleaseTrain).mockResolvedValue(runningWave1)
    vi.mocked(advanceReleaseTrain).mockResolvedValue(runningWave2)
    vi.mocked(rollbackReleaseTrain).mockResolvedValue(rolledBack)

    renderPage()

    expect(await screen.findByText('2026-12 订单链路升级')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /查看详情/ }))

    expect(await screen.findByTestId('release-train-wave-1')).toHaveTextContent('order-core')
    expect(screen.getByTestId('release-train-wave-2')).toHaveTextContent('api-gateway')

    // 启动第 1 批
    await user.click(screen.getByRole('button', { name: /启动第 1 批/ }))
    const pop1 = document.querySelector('.ant-popconfirm-buttons') as HTMLElement
    await user.click(within(pop1).getByRole('button', { name: /启动第 1 批/ }))
    await waitFor(() => expect(startReleaseTrain).toHaveBeenCalledWith('rt-1'))

    // 推进下一批
    const advanceBtn = await screen.findByRole('button', { name: /推进下一批/ })
    await user.click(advanceBtn)
    const pop2 = document.querySelectorAll('.ant-popconfirm-buttons')
    await user.click(within(pop2[pop2.length - 1] as HTMLElement).getByRole('button', { name: /推进下一批/ }))
    await waitFor(() => expect(advanceReleaseTrain).toHaveBeenCalledWith('rt-1'))

    // 联动回滚
    await user.click(screen.getByRole('button', { name: /联动回滚/ }))
    const pop3 = document.querySelectorAll('.ant-popconfirm-buttons')
    await user.click(
      within(pop3[pop3.length - 1] as HTMLElement).getByRole('button', { name: /确认联动回滚/ }),
    )
    await waitFor(() => expect(rollbackReleaseTrain).toHaveBeenCalledWith('rt-1'))
  })

  it('新建组合发版单弹窗提交环境与服务批次列表', async () => {
    const user = userEvent.setup()
    vi.mocked(createReleaseTrain).mockResolvedValue({ ...draftTrain, id: 'rt-new', name: '新发版单' })

    renderPage()
    await screen.findByText('2026-12 订单链路升级')

    await user.click(screen.getByRole('button', { name: /新建组合发版单/ }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('发版单名称'), '新发版单')

    // 选择环境
    await user.click(within(dialog).getByLabelText('目标环境'))
    await user.click(
      await screen.findByText('prod（生产）', { selector: '.ant-select-item-option-content' }),
    )

    // 选择应用与 Tag
    await user.click(within(dialog).getByRole('combobox', { name: '选择应用' }))
    await user.click(
      await screen.findByText('order-core', { selector: '.ant-select-item-option-content' }),
    )
    await user.type(within(dialog).getByPlaceholderText(/镜像 Tag/), 'v3.0.0')

    await user.click(within(dialog).getByRole('button', { name: '创建发版单' }))

    await waitFor(() =>
      expect(createReleaseTrain).toHaveBeenCalledWith({
        name: '新发版单',
        description: undefined,
        environment_id: 'env-prod',
        items: [{ application_id: 'app-1', source_type: 'image', image_tag: 'v3.0.0', wave_order: 1 }],
      }),
    )
  })

  it('支持切换「代码构建」模式创建先构建再按波次发的组合发版单，并在详情展示构建阶段与构建链接', async () => {
    const user = userEvent.setup()
    const buildTrain: ReleaseTrain = {
      ...draftTrain,
      id: 'rt-build',
      name: '先构建发版单',
      status: 'building',
      current_wave: 0,
      items: [
        {
          ...draftTrain.items![0],
          source_type: 'build',
          git_ref: 'release/1.0',
          image_tag: 'train-20261230-rtbuil',
          pipeline_run_id: 'run-12345678-aaaa',
          pipeline_run: { id: 'run-12345678-aaaa', status: 'running', provider: 'dag' },
          status: 'building',
        },
      ],
    }
    vi.mocked(createReleaseTrain).mockResolvedValue(buildTrain)
    vi.mocked(getReleaseTrain).mockResolvedValue(buildTrain)

    renderPage()
    await screen.findByText('2026-12 订单链路升级')

    await user.click(screen.getByRole('button', { name: /新建组合发版单/ }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('发版单名称'), '先构建发版单')
    await user.click(within(dialog).getByLabelText('目标环境'))
    await user.click(
      await screen.findByText('prod（生产）', { selector: '.ant-select-item-option-content' }),
    )
    await user.click(within(dialog).getByRole('combobox', { name: '选择应用' }))
    await user.click(
      await screen.findByText('order-core', { selector: '.ant-select-item-option-content' }),
    )

    // 切换为代码构建模式并选择/输入分支
    await user.click(within(dialog).getByText('代码构建'))
    expect(await within(dialog).findByText(/先构建再按波次发布/)).toBeInTheDocument()
    const gitRefBox = await within(dialog).findByTestId('prop-clone-ref')
    const refInput = within(gitRefBox).getByRole('combobox')
    await user.type(refInput, 'release/1.0')

    await user.click(within(dialog).getByRole('button', { name: '创建发版单' }))

    await waitFor(() =>
      expect(createReleaseTrain).toHaveBeenCalledWith({
        name: '先构建发版单',
        description: undefined,
        environment_id: 'env-prod',
        items: [
          {
            application_id: 'app-1',
            source_type: 'build',
            git_ref: 'release/1.0',
            image_tag: undefined,
            wave_order: 1,
          },
        ],
      }),
    )

    // 创建成功后自动打开抽屉，展示构建阶段与构建运行链接
    expect(await screen.findByText(/并行构建阶段/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /查看构建 #run-1234/ })).toBeInTheDocument()
  })

  it('非连续波次（如 Wave 1 → Wave 3）推进确认提示实际下一波次号', async () => {
    const user = userEvent.setup()
    const gappedTrain: ReleaseTrain = {
      ...draftTrain,
      status: 'running',
      current_wave: 1,
      items: [
        { ...draftTrain.items![0], wave_order: 1, status: 'success' },
        { ...draftTrain.items![1], wave_order: 3, status: 'pending' },
      ],
    }
    vi.mocked(listReleaseTrains).mockResolvedValue({ items: [gappedTrain], total: 1 })
    vi.mocked(getReleaseTrain).mockResolvedValue(gappedTrain)

    renderPage()
    await screen.findByText('2026-12 订单链路升级')
    await user.click(screen.getByRole('button', { name: /查看详情/ }))

    const advanceBtn = await screen.findByRole('button', { name: /推进下一批/ })
    await user.click(advanceBtn)
    expect(await screen.findByText('确认推进至第 3 批？')).toBeInTheDocument()
  })
})
