import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import PropertiesPanel from './PropertiesPanel'
import type { DagFlowNode } from './types'

function node(partial: Partial<DagFlowNode['data']>): DagFlowNode {
  return {
    id: 'shell-1',
    type: 'dagNode',
    position: { x: 0, y: 0 },
    data: { nodeName: 'shell-1', nodeType: 'shell', config: {}, ...partial },
  }
}

describe('PropertiesPanel 属性面板', () => {
  it('未选中节点显示占位提示', () => {
    render(<PropertiesPanel selected={null} onChange={vi.fn()} />)
    expect(screen.getByText(/选中画布上的节点后可编辑其配置/)).toBeInTheDocument()
  })

  it('shell 节点渲染镜像与脚本字段并回写 config', () => {
    const onChange = vi.fn()
    render(<PropertiesPanel selected={node({ config: { image: 'alpine:3.20', script: 'echo hi' } })} onChange={onChange} />)
    const image = screen.getByTestId('prop-shell-image') as HTMLInputElement
    const script = screen.getByTestId('prop-shell-script') as HTMLTextAreaElement
    expect(image.value).toBe('alpine:3.20')
    expect(script.value).toBe('echo hi')
    fireEvent.change(image, { target: { value: 'busybox:1.36' } })
    expect(onChange).toHaveBeenCalledWith({ config: { image: 'busybox:1.36', script: 'echo hi' } })
  })

  it('buildkit 节点渲染 Tag 字段；argocd 节点渲染应用/环境字段', () => {
    const onChange = vi.fn()
    const { rerender } = render(
      <PropertiesPanel selected={node({ nodeName: 'build-1', nodeType: 'buildkit', config: { image_tag: 'v1.0' } })} onChange={onChange} />,
    )
    expect((screen.getByTestId('prop-buildkit-tag') as HTMLInputElement).value).toBe('v1.0')

    rerender(
      <PropertiesPanel selected={node({ nodeName: 'deploy-1', nodeType: 'argocd_deploy', config: { app_name: 'demo', env_name: 'prod' } })} onChange={onChange} />,
    )
    expect((screen.getByTestId('prop-deploy-app') as HTMLInputElement).value).toBe('demo')
    expect((screen.getByTestId('prop-deploy-env') as HTMLInputElement).value).toBe('prod')
  })

  it('超时字段回写 timeoutSeconds（清空为 null）', () => {
    const onChange = vi.fn()
    render(<PropertiesPanel selected={node({ timeoutSeconds: 600 })} onChange={onChange} />)
    const holder = screen.getByTestId('prop-timeout')
    const input = (holder.tagName === 'INPUT' ? holder : holder.querySelector('input')) as HTMLInputElement
    fireEvent.change(input, { target: { value: '' } })
    expect(onChange).toHaveBeenCalledWith({ timeoutSeconds: null })
  })
})
