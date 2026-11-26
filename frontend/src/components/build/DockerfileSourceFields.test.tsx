import { beforeEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { Form } from 'antd'
import type { FormInstance } from 'antd'
import DockerfileSourceFields from './DockerfileSourceFields'
import { listBuildTemplateOptions } from '../../api/settings'
import type { BuildTemplateOption } from '../../types/setting'

vi.mock('../../api/settings', () => ({
  listBuildTemplateOptions: vi.fn(),
}))

const javaTemplate: BuildTemplateOption = {
  id: 'tpl-java',
  name: 'java-springboot',
  category: 'java-springboot',
  version: 2,
  is_builtin: true,
  params_schema: [
    { name: 'SERVER_PORT', description: '服务端口', required: true, default: '8080' },
    { name: 'JAVA_OPTS', description: 'JVM 参数' },
  ],
}

let formRef: FormInstance

function Harness() {
  const [form] = Form.useForm()
  formRef = form
  return (
    <Form form={form}>
      <DockerfileSourceFields form={form} />
    </Form>
  )
}

function show() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <Harness />
    </QueryClientProvider>,
  )
}

async function chooseTemplate(name: string) {
  fireEvent.mouseDown(screen.getByLabelText('构建模板'))
  fireEvent.click(await screen.findByText(name, { selector: '.ant-select-item-option-content' }))
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listBuildTemplateOptions).mockResolvedValue([javaTemplate])
})

it('默认 repo 来源只展示路径输入', async () => {
  show()
  expect(await screen.findByRole('textbox', { name: 'Dockerfile 路径' })).toBeInTheDocument()
  expect(screen.queryByLabelText('构建模板')).not.toBeInTheDocument()
  expect(screen.queryByRole('textbox', { name: 'Dockerfile 内容' })).not.toBeInTheDocument()
})

it('切到平台模板后选择模板按 schema 默认值预填参数', async () => {
  show()
  await userEvent.click(await screen.findByRole('radio', { name: '平台模板' }))
  await chooseTemplate('java-springboot（v2）')

  expect(await screen.findByRole('textbox', { name: '参数 SERVER_PORT' })).toHaveValue('8080')
  expect(screen.getByRole('textbox', { name: '参数 JAVA_OPTS' })).toHaveValue('')
  expect(formRef.getFieldValue('build_template_id')).toBe('tpl-java')
  expect(formRef.getFieldValue('build_template_params')).toEqual({ SERVER_PORT: '8080' })
})

it('模板必填参数缺失时校验拦截', async () => {
  show()
  await userEvent.click(await screen.findByRole('radio', { name: '平台模板' }))
  await chooseTemplate('java-springboot（v2）')
  await userEvent.clear(await screen.findByRole('textbox', { name: '参数 SERVER_PORT' }))

  let error: unknown
  try {
    await formRef.validateFields()
  } catch (e) {
    error = e
  }
  expect(JSON.stringify(error)).toContain('请填写参数 SERVER_PORT')
})

it('切到自定义内容后缺少 FROM 校验拦截，合法内容通过', async () => {
  show()
  await userEvent.click(await screen.findByRole('radio', { name: '自定义内容' }))
  const textarea = await screen.findByRole('textbox', { name: 'Dockerfile 内容' })
  await userEvent.type(textarea, 'RUN echo hello')

  let error: unknown
  try {
    await formRef.validateFields()
  } catch (e) {
    error = e
  }
  expect(JSON.stringify(error)).toContain('Dockerfile 缺少 FROM 指令')

  await userEvent.clear(textarea)
  await userEvent.type(textarea, 'FROM alpine:3.20')
  await waitFor(async () => {
    await expect(formRef.validateFields()).resolves.toBeTruthy()
  })
})

it('切换来源不清空其它来源已填值', async () => {
  show()
  await userEvent.type(await screen.findByRole('textbox', { name: 'Dockerfile 路径' }), '/build/Dockerfile')
  await userEvent.click(screen.getByRole('radio', { name: '自定义内容' }))
  await userEvent.click(screen.getByRole('radio', { name: '仓库内文件' }))
  expect(await screen.findByRole('textbox', { name: 'Dockerfile 路径' })).toHaveValue('/build/Dockerfile')
})