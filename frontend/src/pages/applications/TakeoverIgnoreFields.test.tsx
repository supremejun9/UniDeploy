import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { TakeoverIgnoreFieldsModal } from './TakeoverIgnoreFields'
import { getGitOpsIgnoreFields, updateGitOpsIgnoreFields } from '../../api/applications'

vi.mock('../../api/applications', () => ({
  getGitOpsIgnoreFields: vi.fn(),
  updateGitOpsIgnoreFields: vi.fn(),
  updateTakeoverIgnoreFields: vi.fn(),
}))

describe('TakeoverIgnoreFieldsModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('加载失败时展示错误告警与重试入口并禁用保存按钮，重试成功后恢复可用', async () => {
    const user = userEvent.setup()
    vi.mocked(getGitOpsIgnoreFields)
      .mockRejectedValueOnce(new Error('ArgoCD 连接超时'))
      .mockResolvedValueOnce({
        environment_id: 'env-1',
        argocd_application: 'demo-dev',
        fields: ['/spec/replicas'],
        checksum_fields: [],
      })

    render(
      <TakeoverIgnoreFieldsModal
        appId="app-1"
        appName="demo"
        environmentId="env-1"
        useGitOpsApi
        fields={[]}
        open
        onClose={vi.fn()}
      />,
    )

    expect(await screen.findByText('免管字段加载失败')).toBeInTheDocument()
    expect(screen.getByText('ArgoCD 连接超时')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /保\s?存/ })).toBeDisabled()

    await user.click(screen.getByRole('button', { name: /重\s?试/ }))

    await waitFor(() => {
      expect(screen.queryByText('免管字段加载失败')).not.toBeInTheDocument()
      expect(screen.getByRole('button', { name: /保\s?存/ })).toBeEnabled()
    })
    expect(updateGitOpsIgnoreFields).not.toHaveBeenCalled()
  })
})
