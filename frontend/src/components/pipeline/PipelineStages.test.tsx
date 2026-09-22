import { beforeEach, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import PipelineStages from './PipelineStages'
import { getPipelineRunStages, getPipelineStageLog } from '../../api/pipelines'
vi.mock('../../api/pipelines', () => ({ getPipelineRunStages: vi.fn(), getPipelineStageLog: vi.fn() }))
beforeEach(() => vi.resetAllMocks())
function show(hasBuild = true) {
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <PipelineStages runId="run1" active={false} hasBuild={hasBuild} />
  </QueryClientProvider>)
}
it('shows real statuses and loads only the selected stage log', async () => {
  vi.mocked(getPipelineRunStages).mockResolvedValue([
    { id: '1', name: '编译', status: 'SUCCESS', startTimeMillis: 0, durationMillis: 2000 },
    { id: '2', name: '测试', status: 'FAILED', startTimeMillis: 0, durationMillis: 1000 },
  ])
  vi.mocked(getPipelineStageLog).mockResolvedValue({ text: 'test failed at step 2', hasMore: false })
  show()
  expect(await screen.findByText('成功')).toBeInTheDocument()
  expect(await screen.findByText('失败')).toBeInTheDocument()
  expect(getPipelineStageLog).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole('button', { name: /测试/ }))
  expect(await screen.findByText('test failed at step 2')).toBeInTheDocument()
  expect(getPipelineStageLog).toHaveBeenCalledWith('run1', '2')
})
it('does not fetch stages before a build exists', async () => {
  show(false)
  expect(screen.getByText(/未创建 Jenkins 构建/)).toBeInTheDocument()
  expect(getPipelineRunStages).not.toHaveBeenCalled()
})
it('shows request errors instead of pretending the stage list is empty', async () => {
  vi.mocked(getPipelineRunStages).mockRejectedValue(new Error('offline'))
  show()
  expect(await screen.findByText('请求失败，请稍后重试')).toBeInTheDocument()
  expect(screen.queryByText(/Jenkins 尚未返回阶段/)).not.toBeInTheDocument()
})
