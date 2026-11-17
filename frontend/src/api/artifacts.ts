import { client } from './client'
import type { ApiEnvelope, Paged } from '../types/api'
import type { Artifact, ArtifactRepository } from '../types/artifact'

export async function listArtifactRepositories(): Promise<ArtifactRepository[]> {
  const res = await client.get<
    ApiEnvelope<ArtifactRepository[]>,
    ApiEnvelope<ArtifactRepository[]>
  >('/v1/artifact-repositories')
  return res.data
}

export async function createArtifactRepository(payload: {
  name: string
  description: string
  storage_path?: string
}): Promise<ArtifactRepository> {
  const res = await client.post<
    ApiEnvelope<ArtifactRepository>,
    ApiEnvelope<ArtifactRepository>
  >('/v1/artifact-repositories', payload)
  return res.data
}

export async function deleteArtifactRepository(id: string): Promise<void> {
  await client.delete(`/v1/artifact-repositories/${id}`)
}

export async function listArtifacts(
  repositoryId: string,
  params: { search?: string; application_id?: string; page?: number; page_size?: number } = {},
): Promise<Paged<Artifact>> {
  const res = await client.get<ApiEnvelope<Paged<Artifact>>, ApiEnvelope<Paged<Artifact>>>(
    `/v1/artifact-repositories/${repositoryId}/artifacts`,
    { params },
  )
  return res.data
}

export async function uploadArtifact(
  repositoryId: string,
  payload: { file: File; version?: string; application_id?: string },
): Promise<Artifact> {
  const form = new FormData()
  form.append('file', payload.file)
  if (payload.version) form.append('version', payload.version)
  if (payload.application_id) form.append('application_id', payload.application_id)
  const res = await client.post<ApiEnvelope<Artifact>, ApiEnvelope<Artifact>>(
    `/v1/artifact-repositories/${repositoryId}/artifacts`,
    form,
    { headers: { 'Content-Type': 'multipart/form-data' }, timeout: 300000 },
  )
  return res.data
}

export function artifactDownloadURL(id: string): string {
  return `/api/v1/artifacts/${id}/download`
}

export async function downloadArtifact(artifact: Artifact): Promise<void> {
  const blob = await client.get<Blob, Blob>(artifactDownloadURL(artifact.id), {
    responseType: 'blob',
    timeout: 300000,
  })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = artifact.file_name
  document.body.appendChild(a)
  // 触发浏览器下载（缺失该调用会导致提示成功但无文件下载）
  a.click()
  // 等待下载触发后清理节点与对象 URL，防止内存泄漏
  setTimeout(() => {
    document.body.removeChild(a)
    URL.revokeObjectURL(url)
  }, 0)
}

export async function deleteArtifact(id: string): Promise<void> {
  await client.delete(`/v1/artifacts/${id}`)
}
