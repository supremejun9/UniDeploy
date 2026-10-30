import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import NodePalette from './NodePalette'

describe('NodePalette 分类节点库', () => {
  it('渲染三个分类面板与全部条目卡片', () => {
    render(<NodePalette />)
    expect(screen.getByText('基础任务')).toBeInTheDocument()
    expect(screen.getByText('构建与测试')).toBeInTheDocument()
    expect(screen.getByText('部署')).toBeInTheDocument()
    // 8 个条目：shell/notify/approval/webhook-curl/buildkit/unit-test/lint/argocd_deploy
    for (const key of ['shell', 'notify', 'approval', 'webhook-curl', 'buildkit', 'unit-test', 'lint', 'argocd_deploy']) {
      expect(screen.getByTestId(`palette-${key}`)).toBeInTheDocument()
    }
  })

  it('拖拽卡片时 dataTransfer 携带类型与变体预设', () => {
    const set = vi.fn()
    const dataTransfer = { setData: set, effectAllowed: '' }
    render(<NodePalette />)
    // 原生消息通知条目：type=notify（preset 仍随 key 写入，拖入经 specOfItemType 还原原生 config）
    fireEvent.dragStart(screen.getByTestId('palette-notify'), { dataTransfer })
    expect(set).toHaveBeenCalledWith('application/unideploy-node-type', 'notify')
    expect(set).toHaveBeenCalledWith('application/unideploy-node-preset', 'notify')
    set.mockClear()
    // curl 通知变体：type=shell，preset 随条目 key（config 落地后经 defaultConfig.preset=notify 关联展示）
    fireEvent.dragStart(screen.getByTestId('palette-webhook-curl'), { dataTransfer })
    expect(set).toHaveBeenCalledWith('application/unideploy-node-type', 'shell')
    expect(set).toHaveBeenCalledWith('application/unideploy-node-preset', 'webhook-curl')
    set.mockClear()
    fireEvent.dragStart(screen.getByTestId('palette-argocd_deploy'), { dataTransfer })
    expect(set).toHaveBeenCalledWith('application/unideploy-node-type', 'argocd_deploy')
    expect(set).toHaveBeenCalledWith('application/unideploy-node-preset', 'argocd_deploy')
  })
})
