import { describe, expect, it, vi, beforeEach } from 'vitest'
import { client } from './client'
import { updateTakeoverIgnoreFields } from './applications'
import type { TakeoverBinding } from '../types/application'

describe('applications API response unwrapping (P0-14)', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('updateTakeoverIgnoreFields 正确解包 client 拦截器返回的 ApiEnvelope，不返回 undefined', async () => {
    const binding: TakeoverBinding = {
      status: 'registered',
      argocd_application: 'demo-dev',
      project: 'dev',
      repo_url: 'https://git.example.com/team/config.git',
      revision: 'main',
      chart_path: 'templates/generic',
      values_path: 'apps/dev/demo/values.yaml',
      namespace: 'demo',
      environment_id: 'env-1',
      ignore_fields: ['/spec/replicas'],
    }
    // 模拟 client.ts:31 响应拦截器已解包 response.data 后的返回值（即 ApiEnvelope）
    const putSpy = vi.spyOn(client, 'put').mockResolvedValue({
      code: 0,
      message: 'success',
      data: binding,
    } as never)

    const result = await updateTakeoverIgnoreFields('app-1', ['/spec/replicas'])
    expect(putSpy).toHaveBeenCalledWith(
      '/v1/applications/app-1/takeover/ignore-fields',
      { fields: ['/spec/replicas'] },
      { timeout: 40_000 },
    )
    expect(result).toEqual(binding)
  })
})
