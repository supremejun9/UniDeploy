import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import NodePalette from './NodePalette'

describe('NodePalette 分类节点库', () => {
  it('渲染三个分类面板与全部条目卡片', () => {
    render(<NodePalette />)
    expect(screen.getByText('基础任务')).toBeInTheDocument()
    expect(screen.getByText('构建与测试')).toBeInTheDocument()
    expect(screen.getByText('部署')).toBeInTheDocument()
    // 7 个条目：shell/notify/buildkit/unit-test/lint/argocd_deploy
    for (const key of ['shell', 'notify', 'buildkit', 'unit-test', 'lint', 'argocd_deploy']) {
      expect(screen.getByTestId(`palette-${key}`)).toBeInTheDocument()
    }
  })

  it('拖拽卡片时 dataTransfer 携带类型与变体预设', () => {
    const set = vi.fn()
    const dataTransfer = { setData: set, effectAllowed: '' }
    render(<NodePalette />)
    fireEvent.dragStart(screen.getByTestId('palette-notify'), { dataTransfer })
    expect(set).toHaveBeenCalledWith('application/unideploy-node-type', 'shell')
    expect(set).toHaveBeenCalledWith('application/unideploy-node-preset', 'notify')
    set.mockClear()
    fireEvent.dragStart(screen.getByTestId('palette-argocd_deploy'), { dataTransfer })
    expect(set).toHaveBeenCalledWith('application/unideploy-node-type', 'argocd_deploy')
    expect(set).toHaveBeenCalledWith('application/unideploy-node-preset', 'argocd_deploy')
  })
})
