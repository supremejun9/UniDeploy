import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest'
import { client } from './client'
import { downloadArtifact } from './artifacts'
import type { Artifact } from '../types/artifact'

vi.mock('./client', () => ({
  client: {
    get: vi.fn(),
    post: vi.fn(),
    delete: vi.fn(),
  },
}))

const artifact: Artifact = {
  id: 'art-1',
  repository_id: 'repo-1',
  application_id: null,
  file_name: 'app.tar.gz',
  version: 'v1.0.0',
  size: 1024,
  sha256: 'deadbeef',
  content_type: 'application/gzip',
  uploaded_by: 'admin',
  created_at: '2026-09-11T00:00:00Z',
}

describe('downloadArtifact', () => {
  const createObjectURLMock = vi.fn()
  const revokeObjectURLMock = vi.fn()
  let clickSpy: MockInstance<typeof HTMLAnchorElement.prototype.click>
  let appendChildSpy: MockInstance<typeof document.body.appendChild>
  let removeChildSpy: MockInstance<typeof document.body.removeChild>

  beforeEach(() => {
    vi.useFakeTimers()
    vi.mocked(client.get).mockResolvedValue(new Blob(['data']))
    // jsdom 未实现 createObjectURL/revokeObjectURL，直接赋值 stub 以断言调用
    URL.createObjectURL = createObjectURLMock.mockReturnValue('blob:mock-url')
    URL.revokeObjectURL = revokeObjectURLMock
    clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => {})
    appendChildSpy = vi.spyOn(document.body, 'appendChild')
    removeChildSpy = vi.spyOn(document.body, 'removeChild')
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('应创建下载节点并触发 a.click()（F-03：缺失 click 时不产生文件下载）', async () => {
    await downloadArtifact(artifact)

    expect(clickSpy).toHaveBeenCalledTimes(1)
    expect(appendChildSpy).toHaveBeenCalledTimes(1)
    const node = appendChildSpy.mock.calls[0][0] as HTMLAnchorElement
    expect(node.href).toContain('blob:mock-url')
    expect(node.download).toBe('app.tar.gz')
  })

  it('下载路径相对 client baseURL，不重复 /api 前缀', async () => {
    await downloadArtifact(artifact)
    expect(client.get).toHaveBeenCalledWith('/v1/artifacts/art-1/download', expect.objectContaining({ responseType: 'blob' }))
  })

  it('触发下载后应移除节点并 revokeObjectURL 清理内存', async () => {
    await downloadArtifact(artifact)
    // 触发点击后清理在 setTimeout 中执行
    expect(revokeObjectURLMock).not.toHaveBeenCalled()

    vi.runAllTimers()

    expect(removeChildSpy).toHaveBeenCalledTimes(1)
    expect(revokeObjectURLMock).toHaveBeenCalledWith('blob:mock-url')
  })

  it('请求失败时应向上抛错且不触发下载', async () => {
    vi.mocked(client.get).mockRejectedValue(new Error('network down'))
    await expect(downloadArtifact(artifact)).rejects.toThrow('network down')
    expect(clickSpy).not.toHaveBeenCalled()
  })
})
