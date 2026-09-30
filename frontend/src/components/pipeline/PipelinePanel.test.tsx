import { beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import PipelinePanel from './PipelinePanel'
import { getApplicationPipeline, listPipelineRuns, upsertApplicationPipeline } from '../../api/pipelines'
import { useAuthStore } from '../../stores/authStore'
import type { Pipeline } from '../../types/pipeline'

vi.mock('../../api/pipelines', async (original) => ({
  ...(await original<typeof import('../../api/pipelines')>()),
  getApplicationPipeline: vi.fn(), listPipelineRuns: vi.fn(), upsertApplicationPipeline: vi.fn(),
}))

const pipeline: Pipeline = {
  id: 'pipe-1', application_id: 'app-1', jenkins_job_name: 'team/office-bpm',
  jenkins_params: { BRANCH: 'main' }, auto_trigger: false, created_at: '', updated_at: '',
}

function show(onDeploy?: () => void) {
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <MemoryRouter><PipelinePanel applicationId="app-1" applicationName="office-bpm" onDeploy={onDeploy} /></MemoryRouter>
  </QueryClientProvider>)
}

beforeEach(() => {
  vi.resetAllMocks()
  useAuthStore.getState().setAuth({ id: 'user-1', username: 'owner', email: '', role: 'developer' })
  useAuthStore.getState().setPermissions(['pipelines:view', 'pipelines:configure', 'pipelines:trigger', 'deployments:create'])
  vi.mocked(getApplicationPipeline).mockResolvedValue(pipeline)
  vi.mocked(listPipelineRuns).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
  vi.mocked(upsertApplicationPipeline).mockResolvedValue(pipeline)
})

it('未关联流水线时可配置已有 Jenkins Job', async () => {
  vi.mocked(getApplicationPipeline).mockRejectedValue({ response: { status: 404 } })
  show()
  await userEvent.click(await screen.findByRole('button', { name: /配置流水线/ }))
  await userEvent.type(screen.getByRole('textbox', { name: 'Jenkins Job 名' }), 'team/office-bpm')
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', {
    jenkins_job_name: 'team/office-bpm', jenkins_params: {}, auto_trigger: false,
  }))
})

it('构建成功后使用接管应用的 GitOps 发布入口', async () => {
  const onDeploy = vi.fn()
  vi.mocked(listPipelineRuns).mockResolvedValue({ items: [{
    id: 'run-1', pipeline_id: 'pipe-1', jenkins_build_id: 12, status: 'success', triggered_by: 'owner',
    parameters: {}, started_at: null, finished_at: null, duration_seconds: 10, created_at: '',
  }], total: 1, page: 1, page_size: 20 })
  show(onDeploy)
  expect(await screen.findByText('#12')).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: /部署/ }))
  expect(onDeploy).toHaveBeenCalledOnce()
})

it('仅查看权限不显示配置或构建按钮', async () => {
  useAuthStore.getState().setPermissions(['pipelines:view'])
  show()
  await screen.findByText('team/office-bpm')
  expect(screen.queryByRole('button', { name: /立即构建/ })).not.toBeInTheDocument()
  expect(screen.queryByRole('button', { name: /修改配置/ })).not.toBeInTheDocument()
})
