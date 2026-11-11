import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { Form } from 'antd'
import type { FormInstance } from 'antd'
import PipelineConfigModal, { type PipelineFormValues } from './PipelineConfigModal'

let capturedForm: FormInstance<PipelineFormValues> | null = null

function Harness() {
  const [form] = Form.useForm<PipelineFormValues>()
  capturedForm = form
  return (
    <PipelineConfigModal
      open
      canManage
      submitting={false}
      form={form}
      baseImageOptions={[]}
      baseImageLoading={false}
      baseImageError={false}
      buildCredentialOptions={[]}
      buildCredentialLoading={false}
      buildCredentialError={false}
      onCancel={() => {}}
      onSubmit={() => {}}
      onEnterCanvas={() => {}}
    />
  )
}

describe('PipelineConfigModal 表单错误滚动定位', () => {
  it('提交校验失败时滚动到首个错误字段（Jenkins Job 名）', async () => {
    render(<Harness />)
    const spy = vi.spyOn(capturedForm!, 'scrollToField')
    // 默认 provider 未选即渲染 Jenkins Job 必填分支，空值提交触发校验失败
    fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    await waitFor(() => expect(spy).toHaveBeenCalled())
    expect(spy.mock.calls[0][0]).toEqual(['jenkins_job_name'])
    expect(await screen.findByText('Jenkins Job 名不能为空')).toBeInTheDocument()
  })
})
