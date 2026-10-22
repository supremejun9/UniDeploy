import { beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import BaseImageSettingsPage from './BaseImageSettings'
import {
  createBaseImage,
  deleteBaseImage,
  listBaseImages,
  updateBaseImage,
} from '../../api/settings'
import type { BaseImage } from '../../types/setting'

vi.mock('../../api/settings', async (original) => ({
  ...(await original<typeof import('../../api/settings')>()),
  listBaseImages: vi.fn(),
  createBaseImage: vi.fn(),
  updateBaseImage: vi.fn(),
  deleteBaseImage: vi.fn(),
}))

const jdk17: BaseImage = {
  id: 'img-jdk17',
  name: 'jdk17-native',
  image_ref: 'harbor.example.com/base/jdk:17',
  remarks: 'JDK 17 构建镜像',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-02T00:00:00Z',
}
const jdk21: BaseImage = {
  id: 'img-jdk21',
  name: 'jdk21-native',
  image_ref: 'harbor.example.com/base/jdk:21',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-02T00:00:00Z',
}

function show() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <BaseImageSettingsPage />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listBaseImages).mockResolvedValue([jdk17, jdk21])
  vi.mocked(createBaseImage).mockResolvedValue(jdk17)
  vi.mocked(updateBaseImage).mockResolvedValue(jdk17)
  vi.mocked(deleteBaseImage).mockResolvedValue(undefined)
})

it('列表展示名称、镜像地址与备注', async () => {
  show()
  expect(await screen.findByText('jdk17-native')).toBeInTheDocument()
  expect(screen.getByText('jdk21-native')).toBeInTheDocument()
  expect(screen.getByText('harbor.example.com/base/jdk:17')).toBeInTheDocument()
  expect(screen.getByText('JDK 17 构建镜像')).toBeInTheDocument()
  // 无备注行显示 -
  const row = screen.getByText('jdk21-native').closest('tr')
  expect(row).toHaveTextContent('-')
})

it('创建基础镜像随 payload 提交名称与镜像地址', async () => {
  show()
  await userEvent.click(await screen.findByRole('button', { name: /新增镜像/ }))

  await userEvent.type(screen.getByRole('textbox', { name: '名称' }), 'jre21-prod')
  await userEvent.type(
    screen.getByRole('textbox', { name: /镜像地址/ }),
    'harbor.example.com/base/jre:21',
  )
  await userEvent.type(screen.getByRole('textbox', { name: /备注/ }), '生产 JRE 21')
  await userEvent.click(screen.getByRole('button', { name: /创\s*建/ }))
  await waitFor(() => expect(createBaseImage).toHaveBeenCalledWith({
    name: 'jre21-prod',
    image_ref: 'harbor.example.com/base/jre:21',
    remarks: '生产 JRE 21',
  }))
})

it('镜像地址含空白时表单校验拦截', async () => {
  show()
  await userEvent.click(await screen.findByRole('button', { name: /新增镜像/ }))

  await userEvent.type(screen.getByRole('textbox', { name: '名称' }), 'bad-image')
  await userEvent.type(
    screen.getByRole('textbox', { name: /镜像地址/ }),
    'harbor.example.com/base/jdk 21',
  )
  await userEvent.click(screen.getByRole('button', { name: /创\s*建/ }))
  expect(await screen.findByText('镜像地址不允许空白或引号')).toBeInTheDocument()
  expect(createBaseImage).not.toHaveBeenCalled()
})

it('编辑回显后修改备注随 payload 提交', async () => {
  show()
  await screen.findByText('jdk17-native')
  await userEvent.click(screen.getAllByRole('button', { name: /编\s*辑/ })[0])

  expect(screen.getByRole('textbox', { name: /镜像地址/ })).toHaveValue(
    'harbor.example.com/base/jdk:17',
  )
  const remarks = screen.getByRole('textbox', { name: /备注/ })
  await userEvent.clear(remarks)
  await userEvent.type(remarks, '已升级')
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(updateBaseImage).toHaveBeenCalledWith('img-jdk17', {
    name: 'jdk17-native',
    image_ref: 'harbor.example.com/base/jdk:17',
    remarks: '已升级',
  }))
})

it('删除需确认且调用删除接口', async () => {
  show()
  const row = (await screen.findByText('jdk21-native')).closest('tr')
  expect(row).not.toBeNull()
  const { within } = await import('@testing-library/react')
  await userEvent.click(within(row as HTMLElement).getByRole('button', { name: /删\s*除/ }))
  // Popconfirm 确认键与行内按钮同名（antd 两字按钮插空格），取弹层中最后挂载的一个
  const confirmButtons = await screen.findAllByRole('button', { name: /删\s*除/ })
  await userEvent.click(confirmButtons[confirmButtons.length - 1])
  await waitFor(() => expect(deleteBaseImage).toHaveBeenCalledWith('img-jdk21'))
})
