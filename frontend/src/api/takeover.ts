import type { Application } from '../types/application'
import { client } from './client'
import type { ApiEnvelope } from '../types/api'
import type {
  PreviewResult,
  ScanResult,
  TakeoverExecuteOptions,
  TakeoverExecuteResult,
  TakeoverTaskDetail,
  TakeoverTaskListResult,
} from '../types/takeover'

async function getWithTimeout<T>(url: string, params: Record<string, string>, timeoutMs: number): Promise<T> {
  const res = await client.get<ApiEnvelope<T>, ApiEnvelope<T>>(url, { params, timeout: timeoutMs })
  return res.data
}

/** 扫描存量 Deployment（大集群遍历较慢，单独放宽超时） */
export function scanTakeoverDeployments(envId: string): Promise<ScanResult> {
  return getWithTimeout<ScanResult>('/v1/takeover/scan', { env_id: envId }, 120_000)
}

export async function previewTakeover(
  envId: string,
  deployments: string[],
): Promise<PreviewResult> {
  const res = await client.post<ApiEnvelope<PreviewResult>, ApiEnvelope<PreviewResult>>(
    '/v1/takeover/preview',
    { env_id: envId, deployments },
    { timeout: 180_000 }, // 逐个反推 + Helm 渲染验证，放宽超时
  )
  return res.data
}

export function executeTakeover(
  envId: string,
  deployments: string[],
  options: TakeoverExecuteOptions,
): Promise<TakeoverExecuteResult> {
  return client
    .post<ApiEnvelope<TakeoverExecuteResult>, ApiEnvelope<TakeoverExecuteResult>>(
      '/v1/takeover/execute',
      { env_id: envId, deployments, options },
    )
    .then((res) => res.data)
}

export function getTakeoverTask(id: string): Promise<TakeoverTaskDetail> {
  return getWithTimeout<TakeoverTaskDetail>(`/v1/takeover/tasks/${id}`, {}, 15_000)
}

export function listTakeoverTasks(params?: {
  page?: number
  pageSize?: number
}): Promise<TakeoverTaskListResult> {
  return getWithTimeout<TakeoverTaskListResult>(
    '/v1/takeover/tasks',
    {
      ...(params?.page != null ? { page: String(params.page) } : {}),
      ...(params?.pageSize != null ? { page_size: String(params.pageSize) } : {}),
    },
    15_000,
  )
}

export function retryTakeoverTask(
  id: string,
  opts?: { include_overwrite_skipped?: boolean },
): Promise<TakeoverExecuteResult> {
  return client
    .post<ApiEnvelope<TakeoverExecuteResult>, ApiEnvelope<TakeoverExecuteResult>>(
      `/v1/takeover/tasks/${id}/retry`,
      opts?.include_overwrite_skipped ? { include_overwrite_skipped: true } : undefined,
    )
    .then((res) => res.data)
}

export function rollbackTakeoverTask(id: string): Promise<TakeoverExecuteResult> {
  return client
    .post<ApiEnvelope<TakeoverExecuteResult>, ApiEnvelope<TakeoverExecuteResult>>(
      `/v1/takeover/tasks/${id}/rollback`,
    )
    .then((res) => res.data)
}

export function registerTakeoverApplication(itemID: string): Promise<Application> {
 return client.post<ApiEnvelope<Application>, ApiEnvelope<Application>>(`/v1/takeover/items/${itemID}/register`).then(res => res.data)
}

export interface RegisterTaskFailure {
  item_id: string
  app_name: string
  reason: string
}

export interface RegisterTaskFailedResult {
  registered: number
  failures: RegisterTaskFailure[]
}

export function registerTaskFailedRegistrations(taskID: string): Promise<RegisterTaskFailedResult> {
  return client
    .post<ApiEnvelope<RegisterTaskFailedResult>, ApiEnvelope<RegisterTaskFailedResult>>(
      `/v1/takeover/tasks/${taskID}/register-failed`,
    )
    .then((res) => res.data)
}

export function syncTakeoverItem(itemID: string): Promise<void> {
  return client.post(`/v1/takeover/items/${itemID}/sync`).then(() => undefined)
}
