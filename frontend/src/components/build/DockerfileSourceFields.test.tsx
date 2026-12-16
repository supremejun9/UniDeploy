import { beforeEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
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
  expect(formRef.getFieldValue('build_template_version')).toBe(2)
  expect(formRef.getFieldValue('build_template_params')).toEqual({ SERVER_PORT: '8080' })
})

it('按钉住版本渲染参数表单，可升级到最新版本并补齐新增参数默认值', async () => {
  const versioned: BuildTemplateOption = {
    ...javaTemplate,
    version: 3,
    params_schema: [
      { name: 'SERVER_PORT', description: '服务端口', required: true, default: '8080' },
      { name: 'JAVA_OPTS', description: 'JVM 参数' },
      { name: 'JAVA_VERSION', description: 'JDK 版本', default: '21' },
    ],
    versions: [
      { version: 3, params_schema: [
        { name: 'SERVER_PORT', description: '服务端口', required: true, default: '8080' },
        { name: 'JAVA_OPTS', description: 'JVM 参数' },
        { name: 'JAVA_VERSION', description: 'JDK 版本', default: '21' },
      ] },
      { version: 2, params_schema: [
        { name: 'SERVER_PORT', description: '服务端口', required: true, default: '8080' },
        { name: 'JAVA_OPTS', description: 'JVM 参数' },
      ] },
      { version: 1, params_schema: [
        { name: 'SERVER_PORT', description: '服务端口', required: true, default: '8080' },
      ] },
    ],
  }
  vi.mocked(listBuildTemplateOptions).mockResolvedValue([versioned])
  show()
  await userEvent.click(await screen.findByRole('radio', { name: '平台模板' }))
  await chooseTemplate('java-springboot（v3）')
  expect(formRef.getFieldValue('build_template_version')).toBe(3)

  // 编辑历史配置：应用钉住 v1
  await act(async () => {
    formRef.setFieldsValue({
      build_template_version: 1,
      build_template_params: { SERVER_PORT: '8081' },
    })
  })
  expect(await screen.findByText('当前固定 v1，最新 v3')).toBeInTheDocument()
  expect(screen.getByRole('textbox', { name: '参数 SERVER_PORT' })).toHaveValue('8081')
  await waitFor(() => expect(screen.queryByRole('textbox', { name: '参数 JAVA_VERSION' })).not.toBeInTheDocument())

  await userEvent.click(screen.getByRole('button', { name: '升级到 v3' }))
  await waitFor(() => expect(formRef.getFieldValue('build_template_version')).toBe(3))
  expect(await screen.findByRole('textbox', { name: '参数 JAVA_VERSION' })).toHaveValue('21')
  expect(screen.getByRole('textbox', { name: '参数 SERVER_PORT' })).toHaveValue('8081')
  expect(formRef.getFieldValue('build_template_params')).toEqual({
    SERVER_PORT: '8081',
    JAVA_OPTS: '',
    JAVA_VERSION: '21',
  })
  expect(screen.getByText('当前固定 v3（最新）')).toBeInTheDocument()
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
it('inline 内容声明 ARG 后出现参数输入，无默认值必填、保留键不展示', async () => {
  show()
  await userEvent.click(await screen.findByRole('radio', { name: '自定义内容' }))
  const textarea = await screen.findByRole('textbox', { name: 'Dockerfile 内容' })
  await userEvent.type(
    textarea,
    'ARG NPM_REGISTRY=https://npm.bitv-ex.com\nARG BUILD_COMMAND\nARG BUILD_BASE_IMAGE\nFROM alpine:3.20',
  )
  const registry = await screen.findByRole('textbox', { name: '参数 NPM_REGISTRY' })
  expect(registry).toBeInTheDocument()
  expect(screen.queryByLabelText('参数 BUILD_BASE_IMAGE')).not.toBeInTheDocument()
  expect(screen.queryByLabelText('参数 BUILD_COMMAND')).toBeInTheDocument()

  // 无默认值的 BUILD_COMMAND 必填：留空校验拦截，填值后通过
  await waitFor(async () => {
    const err = await formRef.validateFields().then(
      () => null,
      (e) => e,
    )
    expect(JSON.stringify(err)).toContain('无默认值')
  })
  await userEvent.type(screen.getByRole('textbox', { name: '参数 BUILD_COMMAND' }), 'pnpm build')
  await waitFor(async () => {
    await expect(formRef.validateFields()).resolves.toBeTruthy()
  })
})

it('enableInlineParams=false 时不渲染参数输入（应用级创建表单无参数通道）', async () => {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <Form form={formRef!}>
        <DockerfileSourceFields form={formRef!} enableInlineParams={false} />
      </Form>
    </QueryClientProvider>,
  )
  await userEvent.click(await screen.findByRole('radio', { name: '自定义内容' }))
  await userEvent.type(await screen.findByRole('textbox', { name: 'Dockerfile 内容' }), 'ARG NPM_REGISTRY\nFROM alpine')
  expect(screen.queryByLabelText('参数 NPM_REGISTRY')).not.toBeInTheDocument()
})
