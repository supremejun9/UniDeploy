import { describe, expect, it, vi, beforeEach } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import SpecifyImageModal, { type ImageTagTarget } from './SpecifyImageModal'

const targets: ImageTagTarget[] = [
  { nodeName: 'buildkit-1', imageTag: '' },
  { nodeName: 'buildkit-2', imageTag: 'harbor.local/app:v1' },
]

const show = (props?: Partial<{ targets: ImageTagTarget[]; onApply: (n: string, t: string) => void }>) =>
  render(
    <SpecifyImageModal
      open
      targets={props?.targets ?? targets}
      onCancel={vi.fn()}
      onApply={props?.onApply ?? vi.fn()}
    />,
  )

beforeEach(() => vi.clearAllMocks())

describe('SpecifyImageModal 指定镜像', () => {
  it('列出全部 BuildKit 节点并预填当前镜像 Tag', () => {
    show()
    const first = screen.getByTestId('image-tag-input-buildkit-1') as HTMLInputElement
    const second = screen.getByTestId('image-tag-input-buildkit-2') as HTMLInputElement
    expect(first.value).toBe('')
    expect(second.value).toBe('harbor.local/app:v1')
    expect(screen.getByTestId('image-tag-apply-all')).toBeInTheDocument()
  })

  it('「应用到全部」把批量 Tag 填入所有节点草稿', () => {
    show()
    fireEvent.change(screen.getByTestId('image-tag-batch'), { target: { value: 'harbor.local/app:v2' } })
    fireEvent.click(screen.getByTestId('image-tag-apply-all'))
    expect((screen.getByTestId('image-tag-input-buildkit-1') as HTMLInputElement).value).toBe('harbor.local/app:v2')
    expect((screen.getByTestId('image-tag-input-buildkit-2') as HTMLInputElement).value).toBe('harbor.local/app:v2')
  })

  it('确认时仅对有改动的节点回调 onApply', () => {
    const onApply = vi.fn()
    show({ onApply })
    fireEvent.change(screen.getByTestId('image-tag-input-buildkit-1'), {
      target: { value: 'harbor.local/app:v2' },
    })
    fireEvent.click(screen.getByRole('button', { name: /应用到节点/ }))
    expect(onApply).toHaveBeenCalledTimes(1)
    expect(onApply).toHaveBeenCalledWith('buildkit-1', 'harbor.local/app:v2')
  })

  it('无 BuildKit 节点时显示空态且确认按钮禁用', () => {
    show({ targets: [] })
    expect(screen.getByText(/暂无镜像构建/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /应用到节点/ })).toBeDisabled()
  })
})
