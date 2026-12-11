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

  it('成功记录操作收进更多菜单，包含详情与回滚', async () => {
    const user = (await import('@testing-library/user-event')).default.setup()
    renderCard({ record: { ...record, status: 'success' } })
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    expect(await screen.findByRole('menuitem', { name: /查看部署详情/ })).toBeInTheDocument()
    expect(screen.getByRole('menuitem', { name: /回滚到此版本/ })).toBeInTheDocument()
  })

  it('排队等非成功非失败记录不提供回滚入口', async () => {
    const user = (await import('@testing-library/user-event')).default.setup()
    renderCard({ record: { ...record, status: 'running' } })
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    expect(await screen.findByRole('menuitem', { name: /查看部署详情/ })).toBeInTheDocument()
    expect(screen.queryByRole('menuitem', { name: /回滚到此版本/ })).toBeNull()
  })
})