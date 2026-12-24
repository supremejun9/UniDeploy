import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import DeploymentRecordCard from './DeploymentRecordCard'
import type { DeploymentRecord } from '../../types/deployment'

const record = {
  id: 'dep-1',
  application_id: 'app-1',
  environment_id: 'env-1',
  image_tag: 'v1.0.0',
  status: 'failed',
  description: '健康检查超时',
  created_at: '2026-11-24T10:00:00Z',
} as DeploymentRecord

const renderCard = (overrides: Partial<Parameters<typeof DeploymentRecordCard>[0]> = {}) =>
  render(
    <MemoryRouter>
      <DeploymentRecordCard
        record={record}
        canCreate
        canRollback
        onRetry={vi.fn()}
        onRollback={vi.fn()}
        {...overrides}
      />
    </MemoryRouter>,
  )

describe('DeploymentRecordCard 诊断入口（P4）', () => {
  it('失败记录提供诊断按钮，点击以 logs 模式回调', () => {
    const onDiagnose = vi.fn()
    renderCard({ onDiagnose })
    // 失败详情默认折叠，先展开再点击诊断
    fireEvent.click(screen.getByRole('button', { name: /展开失败详情/ }))
    fireEvent.click(screen.getByRole('button', { name: /诊断/ }))
    expect(onDiagnose).toHaveBeenCalledWith(record, 'logs')
  })

  it('成功记录不显示诊断按钮', () => {
    renderCard({ record: { ...record, status: 'success' }, onDiagnose: vi.fn() })
    expect(screen.queryByRole('button', { name: /诊断/ })).toBeNull()
  })

  it('未提供 onDiagnose 时不显示诊断按钮', () => {
    renderCard()
    expect(screen.queryByRole('button', { name: /诊断/ })).toBeNull()
  })

  it('成功记录直接露出详情与回滚按钮，不再藏进更多菜单', () => {
    const onRollback = vi.fn()
    const successRecord = { ...record, status: 'success' as const }
    renderCard({ record: successRecord, onRollback })
    expect(screen.getByRole('button', { name: '详情' })).toBeInTheDocument()
    const rb = screen.getByRole('button', { name: /回\s*滚/ })
    expect(rb).toBeEnabled()
    fireEvent.click(rb)
    expect(onRollback).toHaveBeenCalledWith(successRecord)
    expect(screen.queryByRole('button', { name: '更多操作' })).toBeNull()
  })

  it('排队等非成功非失败记录不提供回滚入口', () => {
    renderCard({ record: { ...record, status: 'running' } })
    expect(screen.getByRole('button', { name: '详情' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /回\s*滚/ })).toBeNull()
  })

  it('卡片形态（variant=card）渲染独立卡片并支持晋升与回滚回调', () => {
    const onPromote = vi.fn()
    const onRollback = vi.fn()
    const successRecord = { ...record, status: 'success' as const }
    renderCard({ record: successRecord, variant: 'card', onPromote, onRollback })
    expect(document.querySelector('.ud-deploy-card')).not.toBeNull()
    const promoteBtn = screen.getByRole('button', { name: /晋\s*升/ })
    fireEvent.click(promoteBtn)
    expect(onPromote).toHaveBeenCalledWith(successRecord)
    fireEvent.click(screen.getByRole('button', { name: /回\s*滚/ }))
    expect(onRollback).toHaveBeenCalledWith(successRecord)
  })
})