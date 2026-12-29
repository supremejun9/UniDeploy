import { apiDelete, apiGet, apiPost } from './client'
import type { CreateReleaseTrainPayload, ReleaseTrain } from '../types/releaseTrain'

export interface ReleaseTrainListParams {
  environment_id?: string
  status?: string
  page?: number
  page_size?: number
}

export interface ReleaseTrainListResult {
  items: ReleaseTrain[]
  total: number
}

export async function listReleaseTrains(
  params?: ReleaseTrainListParams,
): Promise<ReleaseTrainListResult> {
  const res = await apiGet<ReleaseTrainListResult>('/v1/release-trains', { params })
  return res.data
}

export async function createReleaseTrain(
  payload: CreateReleaseTrainPayload,
): Promise<ReleaseTrain> {
  const res = await apiPost<ReleaseTrain>('/v1/release-trains', payload)
  return res.data
}

export async function getReleaseTrain(id: string): Promise<ReleaseTrain> {
  const res = await apiGet<ReleaseTrain>(`/v1/release-trains/${id}`)
  return res.data
}

export async function deleteReleaseTrain(id: string): Promise<{ deleted: boolean }> {
  const res = await apiDelete<{ deleted: boolean }>(`/v1/release-trains/${id}`)
  return res.data
}

export async function startReleaseTrain(id: string): Promise<ReleaseTrain> {
  const res = await apiPost<ReleaseTrain>(`/v1/release-trains/${id}/start`)
  return res.data
}

export async function advanceReleaseTrain(id: string): Promise<ReleaseTrain> {
  const res = await apiPost<ReleaseTrain>(`/v1/release-trains/${id}/advance`)
  return res.data
}

export async function pauseReleaseTrain(id: string): Promise<ReleaseTrain> {
  const res = await apiPost<ReleaseTrain>(`/v1/release-trains/${id}/pause`)
  return res.data
}

export async function rollbackReleaseTrain(id: string): Promise<ReleaseTrain> {
  const res = await apiPost<ReleaseTrain>(`/v1/release-trains/${id}/rollback`)
  return res.data
}
