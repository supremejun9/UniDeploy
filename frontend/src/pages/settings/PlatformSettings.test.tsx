import { beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import PlatformSettingsPage from './PlatformSettings'
import { getPlatformSettings, updatePlatformSettings } from '../../api/settings'
import type { PlatformSettingsView } from '../../types/setting'

vi.mock('../../api/settings', async (original) => ({
  ...(await original<typeof import('../../api/settings')>()),
  getPlatformSettings: vi.fn(),
  updatePlatformSettings: vi.fn(),
}))

const defaults = {
  max_inflight: 10,
  approval_expire_hours: 48,
  build_timeout_minutes: 30,
  stale_active_days: 7,
  health_weight_build: 25,
  health_weight_deploy: 25,
  health_weight_approval: 25,
  health_weight_gitops: 25,
}

const view = (overridden: boolean): PlatformSettingsView => ({
  effective: overridden
    ? {
        max_inflight: 20,
        approval_expire_hours: 72,
        build_timeout_minutes: 60,
        stale_active_days: 14,
        health_weight_build: 30,
        health_weight_deploy: 30,
        health_weight_approval: 20,
        health_weight_gitops: 20,
      }
    : defaults,
  defaults,
  overridden,
})

function show() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <PlatformSettingsPage />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(getPlatformSettings).mockResolvedValue(view(false))
  vi.mocked(updatePlatformSettings).mockResolvedValue(view(true))
})

function spinners() {
  return screen.getAllByRole('spinbutton')
}

it('无覆盖时回显引导默认值', async () => {
  show()
  await screen.findByText('发布并发上限')
  await waitFor(() =>
    expect(spinners().map((el) => (el as HTMLInputElement).value)).toEqual([
      '10', '48', '30', '7', '25', '25', '25', '25',
    ]),
  )
  expect(screen.queryByText(/页面覆盖配置/)).not.toBeInTheDocument()
})

it('有覆盖时回显生效值并提示覆盖状态', async () => {
  vi.mocked(getPlatformSettings).mockResolvedValue(view(true))
  show()
  expect(await screen.findByText(/页面覆盖配置/)).toBeInTheDocument()
  await waitFor(() =>
    expect(spinners().map((el) => (el as HTMLInputElement).value)).toEqual([
      '20', '72', '60', '14', '30', '30', '20', '20',
    ]),
  )
})

it('保存提交全部运行参数与健康分权重', async () => {
  show()
  await waitFor(() => expect(spinners().length).toBe(8))
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() =>
    expect(updatePlatformSettings).toHaveBeenCalledWith({
      max_inflight: 10,
      approval_expire_hours: 48,
      build_timeout_minutes: 30,
      stale_active_days: 7,
      health_weight_build: 25,
      health_weight_deploy: 25,
      health_weight_approval: 25,
      health_weight_gitops: 25,
    }),
  )
})

it('恢复默认回填默认值需保存才生效', async () => {
  vi.mocked(getPlatformSettings).mockResolvedValue(view(true))
  show()
  await waitFor(() => expect(spinners()).toHaveLength(8))
  // 等接口回填完成后断言，避免全量并发下仅以「出现输入框」作为就绪条件
  await waitFor(() => expect(spinners()[0]).toHaveValue('20'))
  await userEvent.click(screen.getByRole('button', { name: /恢复默认/ }))
  await waitFor(() => expect(spinners()[0]).toHaveValue('10'))
  expect(updatePlatformSettings).not.toHaveBeenCalled()
})
