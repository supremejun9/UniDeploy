import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import WorkloadChangeConfirmModal from './WorkloadChangeConfirmModal'
import type { WorkloadChangeDetail } from '../../types/deployment'

const detail: WorkloadChangeDetail = {
  type: 'workload_change_requires_confirmation',
  target_image: 'reg.example.com/team/order-service:v9.9.9',
  diff: [
    { path: 'spec.replicas', existing: 3, rendered: 2 },
    {
      path: 'spec.template.spec.containers[0].env[1]',
      existing: { name: 'LOG_LEVEL', value: 'debug' },
      rendered: undefined,
    },
  ],
}

describe('WorkloadChangeConfirmModal', () => {
  it('展示目标镜像与差异明细，确认/取消回调正确触发', async () => {
    const onConfirm = vi.fn()
    const onCancel = vi.fn()
    render(
      <WorkloadChangeConfirmModal
        open
        detail={detail}
        onConfirm={onConfirm}
        onCancel={onCancel}
      />,
    )

    expect(screen.getByText('迁移首部署工作负载差异确认')).toBeInTheDocument()
    expect(screen.getByText(detail.target_image)).toBeInTheDocument()
    expect(screen.getByText('spec.replicas')).toBeInTheDocument()
    // 对象值 JSON 序列化展示，undefined 显示（无）
    expect(screen.getByText('{"name":"LOG_LEVEL","value":"debug"}')).toBeInTheDocument()
    expect(screen.getByText('（无）')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '确认执行部署' }))
    await waitFor(() => expect(onConfirm).toHaveBeenCalledTimes(1))
    fireEvent.click(screen.getByRole('button', { name: '取 消' }))
    await waitFor(() => expect(onCancel).toHaveBeenCalledTimes(1))
  })

  it('detail 为空时不崩溃，diff 表格显示空态', () => {
    render(
      <WorkloadChangeConfirmModal open detail={null} onConfirm={vi.fn()} onCancel={vi.fn()} />,
    )
    expect(screen.getByText('迁移首部署工作负载差异确认')).toBeInTheDocument()
    expect(screen.getByText('无差异明细')).toBeInTheDocument()
  })
})
