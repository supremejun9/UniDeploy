import { beforeEach, describe, expect, it, vi } from 'vitest'
import { AxiosError } from 'axios'
import { apiDelete, apiGet, apiGetBlob, apiPatch, apiPost, apiPut, client, extractErrorMessage, registerOnUnauthorized } from './client'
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

  it('登录页与 OAuth 回调页内的 401 不再触发重定向，同时通知未授权监听器', async () => {
    window.history.pushState({}, '', '/oauth2/callback?code=abc')
    useAuthStore.getState().setAuth(developer)
    const onUnauthorized = vi.fn()
    const unsubscribe = registerOnUnauthorized(onUnauthorized)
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
      expect(onUnauthorized).toHaveBeenCalledTimes(1)
    } finally {
      unsubscribe()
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

  it('超时、断网、本地 Error 与未知错误分别处理', () => {
    const timeout = new AxiosError('timeout', 'ECONNABORTED')
    expect(extractErrorMessage(timeout)).toContain('超时')
    const offline = new AxiosError('Network Error', 'ERR_NETWORK')
    expect(extractErrorMessage(offline)).toContain('网络错误')
    const emptyAxios = new AxiosError('Request failed with status code 500', 'ERR_BAD_RESPONSE', {} as never, {}, {
      status: 500,
      statusText: 'Internal Server Error',
      headers: {},
      config: {} as never,
      data: {},
    } as never)
    expect(extractErrorMessage(emptyAxios)).toBe('请求失败，请稍后重试')
    expect(extractErrorMessage(new Error('当前环境尚未配置构建流程'))).toBe('当前环境尚未配置构建流程')
    expect(extractErrorMessage(new Error(''))).toBe('请求失败，请稍后重试')
    expect(extractErrorMessage('unknown')).toBe('请求失败，请稍后重试')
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

describe('统一请求封装 apiGet/apiPost/apiPut/apiPatch/apiDelete', () => {
  // 拦截器已把 AxiosResponse 剥成 ApiEnvelope：适配器直接回信封，
  // 封装层的返回类型声明与运行时行为必须一致
  function envelopeAdapter(payload: unknown) {
    return vi.fn().mockImplementation((config) =>
      Promise.resolve({
        data: payload,
        status: 200,
        statusText: 'OK',
        headers: {},
        config,
      }),
    )
  }
  const envelope = <T,>(data: T) => ({ code: 0, message: 'ok', data, timestamp: '2026-01-01T00:00:00Z' })

  it('apiGet 直接返回 ApiEnvelope（调用方取 res.data 即业务数据）', async () => {
    const adapter = envelopeAdapter(envelope({ ticket: 't-1' }))
    const res = await apiGet<{ ticket: string }>('/v1/ws-ticket', { adapter })
    expect(res.code).toBe(0)
    expect(res.data.ticket).toBe('t-1')
    expect(adapter.mock.calls[0][0].url).toBe('/v1/ws-ticket')
  })

  it('apiPost 携带请求体并透传 config', async () => {
    const adapter = envelopeAdapter(envelope({ ok: true }))
    const res = await apiPost<{ ok: boolean }>('/v1/things', { name: 'x' }, { adapter, timeout: 1000 })
    expect(res.data.ok).toBe(true)
    expect(JSON.parse(adapter.mock.calls[0][0].data)).toEqual({ name: 'x' })
    expect(adapter.mock.calls[0][0].timeout).toBe(1000)
  })

  it('apiPut / apiPatch / apiDelete 各方法语义正确', async () => {
    const adapter = envelopeAdapter(envelope({ v: 1 }))
    await expect(apiPut<{ v: number }>('/v1/a/1', { v: 1 }, { adapter })).resolves.toMatchObject({ data: { v: 1 } })
    expect(adapter.mock.calls[0][0].method).toBe('put')
    await expect(apiPatch<{ v: number }>('/v1/a/1', { v: 2 }, { adapter })).resolves.toBeTruthy()
    expect(adapter.mock.calls[1][0].method).toBe('patch')
    await expect(apiDelete<{ v: number }>('/v1/a/1', { adapter })).resolves.toBeTruthy()
    expect(adapter.mock.calls[2][0].method).toBe('delete')
  })

  it('apiGetBlob 返回 blob 且强制 responseType=blob', async () => {
    const adapter = vi.fn().mockImplementation((config) =>
      Promise.resolve({ data: new Blob(['bin']), status: 200, statusText: 'OK', headers: {}, config }),
    )
    const blob = await apiGetBlob('/v1/artifacts/1/download', { adapter })
    expect(blob).toBeInstanceOf(Blob)
    expect(adapter.mock.calls[0][0].responseType).toBe('blob')
  })

  it('业务错误经拦截器 reject 且保留 401 之外的会话', async () => {
    useAuthStore.getState().setAuth(developer)
    const adapter = vi.fn().mockImplementation((config) =>
      Promise.reject(
        new AxiosError('bad request', 'ERR_BAD_REQUEST', config, {}, {
          status: 400, statusText: 'Bad Request', headers: {}, config,
          data: { code: 40001, message: '参数不合法' },
        } as never),
      ),
    )
    await expect(apiGet<unknown>('/v1/things', { adapter })).rejects.toMatchObject({
      response: { status: 400 },
    })
    expect(useAuthStore.getState().user?.username).toBe('alice')
  })
})
