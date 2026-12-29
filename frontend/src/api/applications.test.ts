import { describe, expect, it, vi, beforeEach } from 'vitest'
import { client } from './client'
import { updateTakeoverIgnoreFields, type GitOpsIgnoreFieldsResult } from './applications'

describe('applications API response unwrapping (P0-14)', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('updateTakeoverIgnoreFields 正确解包 client 拦截器返回的 ApiEnvelope，返回 GitOpsIgnoreFieldsResult', async () => {
    const payload: GitOpsIgnoreFieldsResult = {
      environment_id: 'env-1',
      argocd_application: 'demo-dev',
      fields: ['/spec/replicas'],
      checksum_fields: ['/spec/template/metadata/annotations/checksum~1config'],
    }
    // 模拟 client.ts:31 响应拦截器已解包 response.data 后的返回值（即 ApiEnvelope）
    const putSpy = vi.spyOn(client, 'put').mockResolvedValue({
      code: 0,
      message: 'success',
      data: payload,
    } as never)

    const result = await updateTakeoverIgnoreFields('app-1', ['/spec/replicas'])
    expect(putSpy).toHaveBeenCalledWith(
      '/v1/applications/app-1/takeover/ignore-fields',
      { fields: ['/spec/replicas'] },
      { timeout: 40_000 },
    )
    expect(result).toEqual(payload)
  })
})
