import { beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import BuildCredentialSettingsPage from './BuildCredentialSettings'
import {
  createBuildCredential,
  deleteBuildCredential,
  listBuildCredentials,
  updateBuildCredential,
} from '../../api/settings'
import type { BuildCredential } from '../../types/setting'

vi.mock('../../api/settings', async (original) => ({
  ...(await original<typeof import('../../api/settings')>()),
  listBuildCredentials: vi.fn(),
  createBuildCredential: vi.fn(),
  updateBuildCredential: vi.fn(),
  deleteBuildCredential: vi.fn(),
}))

const maven: BuildCredential = {
  id: 'cred-mvn',
  name: 'nexus-maven',
  type: 'maven_settings',
  remarks: '公司 Nexus',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-02T00:00:00Z',
}
const gitTok: BuildCredential = {
  id: 'cred-git',
  name: 'gitlab-token',
  type: 'git_token',
  host: 'gitlab.company.com',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-02T00:00:00Z',
}

function show() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <BuildCredentialSettingsPage />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listBuildCredentials).mockResolvedValue([maven, gitTok])
  vi.mocked(createBuildCredential).mockResolvedValue(maven)
  vi.mocked(updateBuildCredential).mockResolvedValue(maven)
  vi.mocked(deleteBuildCredential).mockResolvedValue(undefined)
})

it('列表展示类型徽标与仅 Git Token 的 Host 列', async () => {
  show()
  expect(await screen.findByText('nexus-maven')).toBeInTheDocument()
  expect(screen.getByText('gitlab-token')).toBeInTheDocument()
  expect(screen.getByText('Maven Settings')).toBeInTheDocument()
  expect(screen.getByText('Git Token')).toBeInTheDocument()
  // host 仅 git_token 行有值，maven 行显示 -
  expect(screen.getByText('gitlab.company.com')).toBeInTheDocument()
})

it('创建 Git Token 凭证时 Host 必填且随 payload 提交', async () => {
  show()
  await userEvent.click(await screen.findByRole('button', { name: /新增凭证/ }))

  await userEvent.type(screen.getByRole('textbox', { name: '名称' }), 'inner-git')
  await userEvent.click(screen.getByRole('combobox', { name: '类型' }))
  await userEvent.click(await screen.findByTitle('Git Token'))

  const hostInput = screen.getByRole('textbox', { name: /私仓 Host/ })
  expect(hostInput).toBeInTheDocument()
  // 未填 Host 时表单校验拦截
  await userEvent.click(screen.getByRole('button', { name: /创\s*建/ }))
  expect(await screen.findByText('Git 令牌必须填写私仓 Host')).toBeInTheDocument()

  await userEvent.type(hostInput, 'gitlab.company.com')
  await userEvent.type(screen.getByRole('textbox', { name: '凭证内容' }), 'glpat-xxx')
  await userEvent.click(screen.getByRole('button', { name: /创\s*建/ }))
  await waitFor(() => expect(createBuildCredential).toHaveBeenCalledWith({
    name: 'inner-git',
    type: 'git_token',
    secret: 'glpat-xxx',
    host: 'gitlab.company.com',
    remarks: undefined,
  }))
})

it('非 Git Token 类型不渲染 Host 字段且不提交 host', async () => {
  show()
  await userEvent.click(await screen.findByRole('button', { name: /新增凭证/ }))
  // 默认类型 maven_settings：无 Host 输入框
  expect(screen.queryByRole('textbox', { name: /私仓 Host/ })).not.toBeInTheDocument()

  await userEvent.type(screen.getByRole('textbox', { name: '名称' }), 'settings-prod')
  await userEvent.type(screen.getByRole('textbox', { name: '凭证内容' }), '<settings></settings>')
  await userEvent.click(screen.getByRole('button', { name: /创\s*建/ }))
  await waitFor(() => expect(createBuildCredential).toHaveBeenCalledWith({
    name: 'settings-prod',
    type: 'maven_settings',
    secret: '<settings></settings>',
    host: undefined,
    remarks: undefined,
  }))
})

it('编辑时内容留空沿用已保存值', async () => {
  show()
  const row = await screen.findByText('nexus-maven')
  await userEvent.click(row)
  await userEvent.click(screen.getAllByRole('button', { name: /编\s*辑/ })[0])

  const contentInput = screen.getByRole('textbox', { name: '凭证内容' }) as HTMLTextAreaElement
  expect(contentInput).toHaveValue('')
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(updateBuildCredential).toHaveBeenCalledWith('cred-mvn', {
    name: 'nexus-maven',
    type: 'maven_settings',
    secret: '',
    host: undefined,
    remarks: '公司 Nexus',
  }))
})

it('删除需确认且调用删除接口', async () => {
  show()
  const row = (await screen.findByText('gitlab-token')).closest('tr')
  expect(row).not.toBeNull()
  const { within } = await import('@testing-library/react')
  await userEvent.click(within(row as HTMLElement).getByRole('button', { name: /删\s*除/ }))
  // Popconfirm 确认键与行内按钮同名（antd 两字按钮插空格），取弹层中最后挂载的一个
  const confirmButtons = await screen.findAllByRole('button', { name: /删\s*除/ })
  await userEvent.click(confirmButtons[confirmButtons.length - 1])
  await waitFor(() => expect(deleteBuildCredential).toHaveBeenCalledWith('cred-git'))
})
