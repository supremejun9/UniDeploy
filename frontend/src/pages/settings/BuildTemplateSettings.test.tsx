import { beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import BuildTemplateSettingsPage from './BuildTemplateSettings'
import {
  createBuildTemplate,
  deleteBuildTemplate,
  listBuildTemplates,
  listBuildTemplateVersions,
  previewBuildTemplate,
  updateBuildTemplate,
} from '../../api/settings'
import type { BuildTemplate } from '../../types/setting'

vi.mock('../../api/settings', async (original) => ({
  ...(await original<typeof import('../../api/settings')>()),
  listBuildTemplates: vi.fn(),
  listBuildTemplateVersions: vi.fn(),
  createBuildTemplate: vi.fn(),
  updateBuildTemplate: vi.fn(),
  deleteBuildTemplate: vi.fn(),
  previewBuildTemplate: vi.fn(),
}))

const javaTemplate: BuildTemplate = {
  id: 'tpl-java',
  name: 'java-springboot',
  category: 'java-springboot',
  version: 2,
  params_schema: [{ name: 'SERVER_PORT', description: '服务端口', required: true, default: '8080' }],
  content: 'ARG SERVER_PORT=8080\nFROM alpine:3.20',
  is_builtin: true,
  remarks: '内置 Java 模板',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-02T00:00:00Z',
}
const nodeTemplate: BuildTemplate = {
  id: 'tpl-node',
  name: 'node-frontend',
  category: 'node-frontend',
  version: 1,
  params_schema: null,
  content: 'FROM nginx:1.27',
  is_builtin: false,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-02T00:00:00Z',
}

function show() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <BuildTemplateSettingsPage />
    </QueryClientProvider>,
  )
}

// antd v5 响应式断点只使用 min-width；列表断言覆盖 xxl 折叠列（版本/参数），按宽视口模拟
function installMatchMedia(width: number) {
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    value: (query: string) => {
      const min = query.match(/min-width:\s*(\d+(?:\.\d+)?)px/)
      const max = query.match(/max-width:\s*(\d+(?:\.\d+)?)px/)
      const matches = (!min || width >= Number(min[1])) && (!max || width <= Number(max[1]))
      return {
        matches,
        media: query,
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => false,
      }
    },
  })
}

beforeEach(() => {
  installMatchMedia(1600)
  vi.resetAllMocks()
  vi.mocked(listBuildTemplates).mockResolvedValue([javaTemplate, nodeTemplate])
  vi.mocked(listBuildTemplateVersions).mockResolvedValue([
    {
      id: 'ver-2',
      template_id: 'tpl-java',
      version: 2,
      params_schema: javaTemplate.params_schema,
      content: javaTemplate.content,
      remarks: 'v2 备注',
      created_at: '2026-01-02T00:00:00Z',
    },
    {
      id: 'ver-1',
      template_id: 'tpl-java',
      version: 1,
      params_schema: [],
      content: 'FROM alpine:3.18',
      remarks: 'v1 备注',
      created_at: '2026-01-01T00:00:00Z',
    },
  ])
  vi.mocked(createBuildTemplate).mockResolvedValue(javaTemplate)
  vi.mocked(updateBuildTemplate).mockResolvedValue(javaTemplate)
  vi.mocked(deleteBuildTemplate).mockResolvedValue(undefined)
  vi.mocked(previewBuildTemplate).mockResolvedValue({
    content: javaTemplate.content,
    build_args: { SERVER_PORT: '8080' },
  })
})

it('列表展示名称、内置标记、版本与参数数，内置模板禁止删除', async () => {
  show()
  const row = (await screen.findAllByText('java-springboot'))[0].closest('tr') as HTMLElement
  expect(within(row).getByText('内置')).toBeInTheDocument()
  expect(within(row).getByText('v2')).toBeInTheDocument()
  expect(within(row).getByText('1 个')).toBeInTheDocument()
  expect(within(row).getByRole('button', { name: /删\s*除/ })).toBeDisabled()
  const nodeRow = screen.getAllByText('node-frontend')[0].closest('tr') as HTMLElement
  expect(within(nodeRow).getByRole('button', { name: /删\s*除/ })).toBeEnabled()
})

it('创建模板随 payload 提交正文与参数定义', async () => {
  show()
  await userEvent.click(await screen.findByRole('button', { name: /新增模板/ }))

  await userEvent.type(screen.getByRole('textbox', { name: '名称' }), 'custom-java')
  const content = screen.getByRole('textbox', { name: /模板正文/ })
  await userEvent.click(content)
  await userEvent.paste('ARG SERVER_PORT=8080\nFROM alpine:3.20')
  await userEvent.click(screen.getByRole('button', { name: /添加参数/ }))
  await userEvent.type(screen.getByPlaceholderText('SERVER_PORT'), 'SERVER_PORT')
  await userEvent.type(screen.getByPlaceholderText('默认值'), '9090')
  await userEvent.click(screen.getByRole('checkbox', { name: '必填' }))
  await userEvent.click(screen.getByRole('button', { name: /创\s*建/ }))

  await waitFor(() => expect(createBuildTemplate).toHaveBeenCalledWith({
    name: 'custom-java',
    category: undefined,
    remarks: undefined,
    content: 'ARG SERVER_PORT=8080\nFROM alpine:3.20',
    params_schema: [{ name: 'SERVER_PORT', default: '9090', required: true }],
  }))
})

it('模板正文缺少 FROM 时表单校验拦截', async () => {
  show()
  await userEvent.click(await screen.findByRole('button', { name: /新增模板/ }))

  await userEvent.type(screen.getByRole('textbox', { name: '名称' }), 'bad-template')
  const content = screen.getByRole('textbox', { name: /模板正文/ })
  await userEvent.click(content)
  await userEvent.paste('RUN echo hello')
  await userEvent.click(screen.getByRole('button', { name: /创\s*建/ }))

  expect(await screen.findByText('模板正文缺少 FROM 指令')).toBeInTheDocument()
  expect(createBuildTemplate).not.toHaveBeenCalled()
})

it('编辑回显正文与参数，修改备注随 payload 提交', async () => {
  show()
  await screen.findAllByText('java-springboot')
  await userEvent.click(screen.getAllByRole('button', { name: /编\s*辑/ })[0])

  expect(screen.getByRole('textbox', { name: /模板正文/ })).toHaveValue(javaTemplate.content)
  expect(screen.getByPlaceholderText('SERVER_PORT')).toHaveValue('SERVER_PORT')
  const remarks = screen.getByRole('textbox', { name: /备注/ })
  await userEvent.clear(remarks)
  await userEvent.type(remarks, '已更新')
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))

  await waitFor(() => expect(updateBuildTemplate).toHaveBeenCalledWith('tpl-java', {
    name: 'java-springboot',
    category: 'java-springboot',
    remarks: '已更新',
    content: javaTemplate.content,
    params_schema: javaTemplate.params_schema,
  }))
})

it('预览按默认值预填参数，试渲染展示 build-arg 与正文', async () => {
  show()
  await screen.findAllByText('java-springboot')
  await userEvent.click(screen.getAllByRole('button', { name: /预\s*览/ })[0])

  expect(await screen.findByRole('textbox', { name: 'SERVER_PORT' })).toHaveValue('8080')
  await userEvent.click(screen.getByRole('button', { name: '试渲染' }))

  await waitFor(() => expect(previewBuildTemplate).toHaveBeenCalledWith('tpl-java', { SERVER_PORT: '8080' }))
  expect(await screen.findByText('SERVER_PORT=8080')).toBeInTheDocument()
})

it('切换预览不同模板时重置参数，不泄露上一个模板的参数值', async () => {
  show()
  await screen.findAllByText('java-springboot')

  // 先打开带 SERVER_PORT 参数的模板预览，修改值后关闭
  await userEvent.click(screen.getAllByRole('button', { name: /预\s*览/ })[0])
  const portInput = await screen.findByRole('textbox', { name: 'SERVER_PORT' })
  await userEvent.clear(portInput)
  await userEvent.type(portInput, '9999')
  await userEvent.click(screen.getByRole('button', { name: /关\s*闭/ }))

  // 再打开无参数的 node-frontend 模板预览并试渲染，不应携带上个模板的 SERVER_PORT
  const nodeRow = screen.getAllByText('node-frontend')[0].closest('tr') as HTMLElement
  await userEvent.click(within(nodeRow).getByRole('button', { name: /预\s*览/ }))
  await screen.findByText(/预览模板：node-frontend/)
  await userEvent.click(screen.getByRole('button', { name: '试渲染' }))

  await waitFor(() => expect(previewBuildTemplate).toHaveBeenCalledWith('tpl-node', {}))
})

it('删除自定义模板需确认且调用删除接口', async () => {
  show()
  const row = (await screen.findAllByText('node-frontend'))[0].closest('tr') as HTMLElement
  await userEvent.click(within(row).getByRole('button', { name: /删\s*除/ }))
  const confirmButtons = await screen.findAllByRole('button', { name: /删\s*除/ })
  await userEvent.click(confirmButtons[confirmButtons.length - 1])
  await waitFor(() => expect(deleteBuildTemplate).toHaveBeenCalledWith('tpl-node'))
})

it('版本历史展示快照列表并可展开查看历史正文', async () => {
  show()
  const row = (await screen.findAllByText('java-springboot'))[0].closest('tr') as HTMLElement
  await userEvent.click(within(row).getByRole('button', { name: /版\s*本/ }))

  await waitFor(() => expect(listBuildTemplateVersions).toHaveBeenCalledWith('tpl-java'))
  expect(await screen.findByText('版本历史：java-springboot')).toBeInTheDocument()
  expect(screen.getByText('当前')).toBeInTheDocument()
  const v1Row = screen.getByText('v1', { selector: 'span' }).closest('tr') as HTMLElement
  await userEvent.click(v1Row.querySelector('button.ant-table-row-expand-icon') as HTMLButtonElement)
  expect(await screen.findByText('FROM alpine:3.18')).toBeInTheDocument()
})