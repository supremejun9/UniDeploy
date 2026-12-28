import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DeploymentOriginTags from './DeploymentOriginTags'
import PromotePreviewPanel from './PromotePreviewPanel'
import RollbackPreviewPanel from './RollbackPreviewPanel'
import { getPromotePreview, getRollbackPreview } from '../../api/deployments'
import type { RollbackMode } from '../../types/deployment'

vi.mock('../../api/deployments', () => ({
  getPromotePreview: vi.fn(),
  getRollbackPreview: vi.fn(),
}))

function wrap(ui: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}

describe('Batch 2 晋升差异预警、回滚双模式 Diff 与外部 Git 标签', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('PromotePreviewPanel 展示目标环境缺失 env Key 预警与 crane 跨仓流式同步提示', async () => {
    const onCross = vi.fn()
    vi.mocked(getPromotePreview).mockResolvedValue({
      missing_env_keys: ['PAYMENT_SECRET', 'REDIS_TIMEOUT'],
      port_diffs: ['8080 → 9090'],
      cross_registry_sync_needed: true,
      source_registry: 'harbor.internal',
      target_registry: 'swr.cn-north-4.myhuaweicloud.com',
    })

    wrap(
      <PromotePreviewPanel
        deploymentId="dep-uat-1"
        targetEnvironmentId="env-prod"
        onCrossRegistryDetected={onCross}
      />,
    )

    const warn = await screen.findByTestId('promote-missing-env-alert')
    expect(warn).toHaveTextContent('PAYMENT_SECRET')
    expect(warn).toHaveTextContent('REDIS_TIMEOUT')
    expect(warn).toHaveTextContent('8080 → 9090')

    const craneAlert = screen.getByTestId('promote-cross-registry-alert')
    expect(craneAlert).toHaveTextContent('crane 无特权流式同步并校验 sha256 Digest')
    expect(onCross).toHaveBeenCalledWith(true)
  })

  it('RollbackPreviewPanel 支持双模式单选切换并实时拉取渲染态 YAML Diff 与受影响文件', async () => {
    const user = userEvent.setup()
    vi.mocked(getRollbackPreview).mockImplementation(async (_id, mode) => ({
      mode,
      affected_files:
        mode === 'image_only'
          ? ['kustomization.yaml']
          : ['kustomization.yaml', 'deployment.yaml'],
      rendered_diff:
        mode === 'image_only'
          ? '- image: harbor/app:v2\n+ image: harbor/app:v1'
          : '- replicas: 4\n+ replicas: 2',
    }))

    function Harness() {
      const [mode, setMode] = useState<RollbackMode>('image_only')
      return (
        <RollbackPreviewPanel
          deploymentId="dep-1"
          mode={mode}
          onModeChange={setMode}
          gitCommitSha="abcdef123456"
        />
      )
    }

    wrap(<Harness />)

    const preview = await screen.findByTestId('rollback-diff-preview')
    expect(preview).toHaveTextContent('kustomization.yaml')
    expect(preview).toHaveTextContent('harbor/app:v1')
    expect(getRollbackPreview).toHaveBeenCalledWith('dep-1', 'image_only')

    await user.click(screen.getByLabelText(/整目录配置与镜像完整还原/))
    await waitFor(() =>
      expect(getRollbackPreview).toHaveBeenCalledWith('dep-1', 'full_directory'),
    )
    expect(await screen.findByText(/replicas: 2/)).toBeInTheDocument()
    expect(screen.getByText('deployment.yaml')).toBeInTheDocument()
  })

  it('RollbackPreviewPanel 兼容后端单数 warning 字段并渲染警告提示', async () => {
    vi.mocked(getRollbackPreview).mockResolvedValue({
      mode: 'image_only',
      affected_files: ['kustomization.yaml'],
      rendered_diff: '- image: harbor/app:v2\n+ image: harbor/app:v1',
      warning: '目标提交缺少完整快照，已降级为仅回滚镜像',
    })

    wrap(
      <RollbackPreviewPanel
        deploymentId="dep-warn"
        mode="image_only"
        onModeChange={vi.fn()}
      />,
    )

    expect(
      await screen.findByText('目标提交缺少完整快照，已降级为仅回滚镜像'),
    ).toBeInTheDocument()
  })

  it('DeploymentOriginTags 渲染「外部 Git 变更」与「休眠/扩缩容」标识', () => {
    wrap(
      <>
        <DeploymentOriginTags record={{ trigger_source: 'external_git', change_type: 'config' }} />
        <DeploymentOriginTags record={{ trigger_source: 'manual', change_type: 'scale' }} />
      </>,
    )
    expect(screen.getByTestId('external-git-tag')).toHaveTextContent('外部 Git 变更')
    expect(screen.getByTestId('scale-change-tag')).toHaveTextContent('休眠/扩缩容')
  })
})
