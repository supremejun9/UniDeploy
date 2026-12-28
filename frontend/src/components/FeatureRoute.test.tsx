import { render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import FeatureRoute from './FeatureRoute'
import { useAuthStore } from '../stores/authStore'
import { usePlatformFeaturesQuery } from '../api/features'

vi.mock('../api/features', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/features')>()),
  usePlatformFeaturesQuery: vi.fn(),
}))

function renderRoute() {
  return render(
    <MemoryRouter initialEntries={['/artifacts']}>
      <Routes>
        <Route element={<FeatureRoute feature="artifacts_enabled" />}>
          <Route path="/artifacts" element={<div>ARTIFACTS-PAGE</div>} />
        </Route>
      </Routes>
    </MemoryRouter>,
  )
}

describe('FeatureRoute', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
  })

  it('特性开关加载中展示 Spin，不闪烁 403', () => {
    vi.mocked(usePlatformFeaturesQuery).mockReturnValue({
      isLoading: true,
      data: undefined,
    } as never)
    const { container } = renderRoute()
    expect(container.querySelector('.ant-spin')).not.toBeNull()
    expect(screen.queryByText('该功能模块未开启')).not.toBeInTheDocument()
    expect(screen.queryByText('ARTIFACTS-PAGE')).not.toBeInTheDocument()
  })

  it('加载完成后特性关闭则渲染 403 提示', () => {
    vi.mocked(usePlatformFeaturesQuery).mockReturnValue({
      isLoading: false,
      data: { ssh_deploy_enabled: false, artifacts_enabled: false },
    } as never)
    renderRoute()
    expect(screen.getByText('该功能模块未开启')).toBeInTheDocument()
  })

  it('加载完成后特性开启则正常渲染子路由', () => {
    vi.mocked(usePlatformFeaturesQuery).mockReturnValue({
      isLoading: false,
      data: { ssh_deploy_enabled: false, artifacts_enabled: true },
    } as never)
    renderRoute()
    expect(screen.getByText('ARTIFACTS-PAGE')).toBeInTheDocument()
  })
})
