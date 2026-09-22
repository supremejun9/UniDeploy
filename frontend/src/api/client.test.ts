import { beforeEach, describe, expect, it, vi } from 'vitest'
import { AxiosError } from 'axios'
import { client, extractErrorMessage } from './client'
import { useAuthStore } from '../stores/authStore'

const developer = {
  id: 'u1',
  username: 'alice',
  email: 'a@b.c',
  role: 'developer' as const,
}

// jsdom 不实现导航：用可配置 stub 替换 window.location 以断言跳转目标
function stubLocation() {
  const original = window.location
  const stub = {
    pathname: original.pathname,
    search: original.search,
    href: original.href,
    assign: vi.fn(),
  }
  Object.defineProperty(window, 'location', { configurable: true, value: stub })
  return {
    restore: () =>
      Object.defineProperty(window, 'location', {
        configurable: true,
        value: original,
      }),
    stub,
  }
}

describe('client 401 拦截', () => {
  beforeEach(() => {
    useAuthStore.getState().logout()
    window.history.pushState({}, '', '/deployments?tab=1')
  })

  it('收到 401 时清除本地会话，并携带 redirect 跳转登录页', async () => {
    useAuthStore.getState().setAuth(developer)
    expect(useAuthStore.getState().user?.username).toBe('alice')

    const { stub, restore } = stubLocation()
    try {
      // mock 适配器抛出携带 401 响应的 AxiosError，走真实响应拦截器
      const adapter = vi.fn().mockImplementation((config) =>
        Promise.reject(
          new AxiosError('Request failed with status code 401', 'ERR_BAD_REQUEST', config, {}, {
            status: 401,
            statusText: 'Unauthorized',
            headers: {},
            config,
            data: { code: 40101, message: '凭证已失效' },
          } as never),
        ),
      )

      await expect(client.get('/v1/profile', { adapter })).rejects.toMatchObject({
        response: { status: 401 },
      })

      // 会话已清除
      expect(useAuthStore.getState().user).toBeNull()
      // 跳转携带原地址（登录后可回跳）
      expect(stub.assign).toHaveBeenCalledTimes(1)
      const target = String(stub.assign.mock.calls[0][0])
      expect(target).toContain('/login?redirect=')
      expect(decodeURIComponent(target)).toContain('/deployments?tab=1')
    } finally {
      restore()
    }
  })

  it('登录页内的 401 不再追加 redirect', async () => {
    window.history.pushState({}, '', '/login')
    useAuthStore.getState().setAuth(developer)
    const { stub, restore } = stubLocation()
    try {
      const adapter = vi.fn().mockImplementation((config) =>
        Promise.reject(
          new AxiosError('Unauthorized', 'ERR_BAD_REQUEST', config, {}, {
            status: 401,
            statusText: 'Unauthorized',
            headers: {},
            config,
            data: {},
          } as never),
        ),
      )
      await expect(client.get('/v1/profile', { adapter })).rejects.toBeTruthy()
      expect(stub.assign).not.toHaveBeenCalled()
    } finally {
      restore()
    }
  })
})

describe('extractErrorMessage', () => {
  it('透出后端业务错误消息', () => {
    const err = new AxiosError('Request failed', 'ERR_BAD_REQUEST', {} as never, {}, {
      status: 400,
      statusText: 'Bad Request',
      headers: {},
      config: {} as never,
      data: { code: 40001, message: '镜像版本不能为空' },
    } as never)
    expect(extractErrorMessage(err)).toBe('镜像版本不能为空')
  })

  it('超时、断网、未知错误分别兜底', () => {
    const timeout = new AxiosError('timeout', 'ECONNABORTED')
    expect(extractErrorMessage(timeout)).toContain('超时')
    const offline = new AxiosError('Network Error', 'ERR_NETWORK')
    expect(extractErrorMessage(offline)).toContain('网络错误')
    expect(extractErrorMessage(new Error('boom'))).toBe('请求失败，请稍后重试')
  })
})

it('Jenkins 凭证业务错误保留平台会话', async () => {
  useAuthStore.getState().setAuth(developer)
  const adapter = vi.fn().mockImplementation((config) => Promise.reject(
    new AxiosError('Jenkins credential failed', 'ERR_BAD_REQUEST', config, {}, {
      status: 400, statusText: 'Bad Request', headers: {}, config,
      data: { code: 40001, message: 'Jenkins 认证或权限校验失败' },
    } as never),
  ))
  await expect(client.post('/v1/pipelines/p1/build', {}, { adapter })).rejects.toMatchObject({ response: { status: 400 } })
  expect(useAuthStore.getState().user?.username).toBe('alice')
})
