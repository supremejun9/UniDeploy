import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import StatusTag, { k8sStatusToTag } from './StatusTag'

describe('StatusTag', () => {
  it('状态映射语义 tone 并渲染 pill', () => {
    render(<StatusTag status="success" />)
    const pill = screen.getByText('成功').closest('.ud-pill')
    expect(pill).toHaveAttribute('data-tone', 'success')
  })

  it('running/pending 挂流光', () => {
    render(
      <>
        <StatusTag status="running" />
        <StatusTag status="pending" />
        <StatusTag status="success" />
      </>,
    )
    const pills = document.querySelectorAll('.ud-pill')
    expect(pills[0]).toHaveClass('ud-pill-pulsing')
    expect(pills[1]).toHaveClass('ud-pill-pulsing')
    expect(pills[2]).not.toHaveClass('ud-pill-pulsing')
  })

  it('语义总表：approved 归 running，终态归 neutral，failed 归 error', () => {
    render(
      <>
        <StatusTag status="approved" />
        <StatusTag status="queued" />
        <StatusTag status="failed" />
      </>,
    )
    const pills = document.querySelectorAll('.ud-pill')
    expect(pills[0]).toHaveAttribute('data-tone', 'running')
    expect(pills[1]).toHaveAttribute('data-tone', 'neutral')
    expect(pills[2]).toHaveAttribute('data-tone', 'error')
  })

  it('未知状态回退 neutral 且展示原文', () => {
    render(<StatusTag status="mystery" />)
    const pill = screen.getByText('mystery').closest('.ud-pill')
    expect(pill).toHaveAttribute('data-tone', 'neutral')
  })

  it('text 覆盖默认文案', () => {
    render(<StatusTag status="pending" text="排队中" />)
    expect(screen.getByText('排队中')).toBeInTheDocument()
  })

  it('k8sStatusToTag 映射不变', () => {
    expect(k8sStatusToTag('Running')).toEqual({ status: 'success', text: 'Running' })
    expect(k8sStatusToTag('CrashLoopBackOff').status).toBe('failed')
    expect(k8sStatusToTag('Succeeded')).toEqual({ status: 'approved', text: 'Succeeded' })
  })
})
