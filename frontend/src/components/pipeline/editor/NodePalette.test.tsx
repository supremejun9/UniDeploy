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

  it('搜索框按名称/描述过滤条目，无命中的分组整体隐藏', () => {
    render(<NodePalette />)
    fireEvent.change(screen.getByTestId('palette-search'), { target: { value: 'SSH' } })
    expect(screen.getByTestId('palette-ssh_deploy')).toBeInTheDocument()
    expect(screen.queryByTestId('palette-shell')).not.toBeInTheDocument()
    expect(screen.queryByTestId('palette-buildkit')).not.toBeInTheDocument()
    expect(screen.queryByText('构建与测试')).not.toBeInTheDocument()
    // 大小写不敏感 + 描述命中：清空恢复全量
    fireEvent.change(screen.getByTestId('palette-search'), { target: { value: '机器人' } })
    expect(screen.getByTestId('palette-notify')).toBeInTheDocument()
    expect(screen.queryByTestId('palette-shell')).not.toBeInTheDocument()
    fireEvent.change(screen.getByTestId('palette-search'), { target: { value: '' } })
    expect(screen.getByTestId('palette-shell')).toBeInTheDocument()
    expect(screen.getByText('构建与测试')).toBeInTheDocument()
  })

  it('搜索无命中时显示空态提示', () => {
    render(<NodePalette />)
    fireEvent.change(screen.getByTestId('palette-search'), { target: { value: '不存在的节点类型' } })
    expect(screen.getByText(/无匹配节点/)).toBeInTheDocument()
    expect(screen.queryByTestId('palette-shell')).not.toBeInTheDocument()
  })

  it('S8：sshDeployEnabled=false 时隐藏实验性 ssh_deploy 条目', () => {
    render(<NodePalette sshDeployEnabled={false} />)
    expect(screen.queryByTestId('palette-ssh_deploy')).not.toBeInTheDocument()
    expect(screen.getByTestId('palette-argocd_deploy')).toBeInTheDocument()
  })
})
