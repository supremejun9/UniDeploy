import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import ProdDeployConfirmModal from './ProdDeployConfirmModal'

describe('ProdDeployConfirmModal', () => {
  const base = {
    open: true,
    applicationName: 'order-service',
    environmentName: 'prod',
    imageTag: 'v1.2.3',
    approvers: ['alice', 'bob'],
    requiresApproval: true,
    onConfirm: vi.fn(),
    onCancel: vi.fn(),
  }

  it('展示应用名、镜像 Tag、目标环境与审批人', () => {
    render(<ProdDeployConfirmModal {...base} />)
    expect(screen.getByText('生产环境部署确认')).toBeInTheDocument()
    expect(screen.getByText('order-service')).toBeInTheDocument()
    expect(screen.getByText('v1.2.3')).toBeInTheDocument()
    expect(screen.getByText('alice、bob')).toBeInTheDocument()
  })

  it('点击确认部署触发 onConfirm，点击取消触发 onCancel', async () => {
    const user = userEvent.setup()
    const onConfirm = vi.fn()
    const onCancel = vi.fn()
    render(<ProdDeployConfirmModal {...base} onConfirm={onConfirm} onCancel={onCancel} />)

    await user.click(screen.getByRole('button', { name: '确认部署' }))
    expect(onConfirm).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole('button', { name: '取 消' }))
    expect(onCancel).toHaveBeenCalledTimes(1)
  })

  it('未开启审批的环境提示将立即执行', () => {
    render(<ProdDeployConfirmModal {...base} approvers={[]} requiresApproval={false} />)
    expect(screen.getByText('无需审批')).toBeInTheDocument()
    expect(screen.getByText(/确认后将立即执行部署/)).toBeInTheDocument()
  })
})
