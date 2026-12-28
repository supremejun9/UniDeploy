import { apiGet, apiPost } from './client'
import axios from 'axios'

import type { ApiErrorEnvelope, Paged } from '../types/api'
import type {
  CreateDeploymentPayload,
  DeploymentApproval,
  DeploymentDiagnosis,
  DeploymentListParams,
  DeploymentRecord,
  DeploymentStatusResult,
  PromoteDeploymentPayload,
  PromotePreviewResult,
  RollbackMode,
  RollbackPreviewResult,
  WorkloadChangeDetail,
} from '../types/deployment'

export async function createDeployment(
  payload: CreateDeploymentPayload,
): Promise<DeploymentRecord> {
  const res = await apiPost<DeploymentRecord>(
    '/v1/deployments',
    payload,
  )
  return res.data
}

/**
 * 提取接管应用迁移首部署的工作负载差异确认详情（40901）。
 * 命中时调用方弹确认 Modal，用户确认后带 force: true 重提交；
 * 其余错误返回 null，走常规错误提示。
 */
export function extractWorkloadChangeDetail(error: unknown): WorkloadChangeDetail | null {
  if (!axios.isAxiosError(error)) return null
  const body = error.response?.data as ApiErrorEnvelope | undefined
  if (body?.code !== 40901) return null
  const detail = body.detail as Partial<WorkloadChangeDetail> | undefined
  if (detail?.type !== 'workload_change_requires_confirmation' || !Array.isArray(detail.diff)) {
    return null
  }
  return detail as WorkloadChangeDetail
}

export async function listDeployments(
  params: DeploymentListParams,
): Promise<Paged<DeploymentRecord>> {
  const res = await apiGet<Paged<DeploymentRecord>>(
    '/v1/deployments',
    { params },
  )
  return res.data
}

export async function rollbackDeployment(
  id: string,
  reason: string,
  options?: boolean | { restoreValues?: boolean; mode?: RollbackMode },
): Promise<DeploymentRecord> {
  let body: { reason: string; restore_values?: boolean; mode?: RollbackMode } = { reason }
  if (typeof options === 'boolean') {
    if (options) body = { reason, restore_values: true, mode: 'full_directory' }
  } else if (options) {
    const mode = options.mode ?? (options.restoreValues ? 'full_directory' : 'image_only')
    body = {
      reason,
      mode,
      ...(mode === 'full_directory' || options.restoreValues ? { restore_values: true } : {}),
    }
  }
  const res = await apiPost<DeploymentRecord>(
    `/v1/deployments/${id}/rollback`,
    body,
  )
  return res.data
}

export async function getRollbackPreview(
  deploymentId: string,
  mode: RollbackMode,
): Promise<RollbackPreviewResult> {
  const res = await apiGet<RollbackPreviewResult>(
    `/v1/deployments/${deploymentId}/rollback-preview`,
    { params: { mode } },
  )
  return res.data
}

export async function getPromotePreview(
  deploymentId: string,
  targetEnvironmentId: string,
): Promise<PromotePreviewResult> {
  const res = await apiGet<PromotePreviewResult>(
    `/v1/deployments/${deploymentId}/promote-preview`,
    { params: { target_environment_id: targetEnvironmentId } },
  )
  return res.data
}

export async function promoteDeployment(
  id: string,
  payload: PromoteDeploymentPayload,
): Promise<DeploymentRecord> {
  const res = await apiPost<DeploymentRecord>(
    `/v1/deployments/${id}/promote`,
    payload,
  )
  return res.data
}

export async function cancelDeployment(id: string): Promise<DeploymentRecord> {
  const res = await apiPost<DeploymentRecord>(
    `/v1/deployments/${id}/cancel`,
  )
  return res.data
}

export async function getDeploymentApproval(id: string): Promise<DeploymentApproval> {
  const res = await apiGet<DeploymentApproval>(
    `/v1/deployments/${id}/approval`,
  )
  return res.data
}

export async function approveDeployment(id: string, comment?: string): Promise<DeploymentRecord> {
  const res = await apiPost<DeploymentRecord>(
    `/v1/deployments/${id}/approval/approve`,
    comment ? { comment } : {},
  )
  return res.data
}

export async function rejectDeployment(id: string, comment: string): Promise<DeploymentRecord> {
  const res = await apiPost<DeploymentRecord>(
    `/v1/deployments/${id}/approval/reject`,
    { comment },
  )
  return res.data
}

// ---- 运行时详情（资源树 / 事件 / Pod 日志） ----

export interface WorkloadDeployment {
  name: string
  replicas: number
  ready: number
  available: number
  pods: Array<{
    name: string
    status: string
    restarts: number
    start_time: string | null
    containers: Array<{
      name: string
      image: string
      ready: boolean
      restarts: number
      state: string
      state_reason?: string
    }>
  }>
}

export interface PodEvent {
  first_seen: string
  last_seen: string
  type: string
  reason: string
  message: string
  count: number
  object_name: string
}

export interface PodLogResult {
  pod: string
  container: string
  fetched_at: string
  log: string
}

export async function getDeploymentResources(id: string): Promise<WorkloadDeployment[]> {
  const res = await apiGet<WorkloadDeployment[]>(`/v1/deployments/${id}/resources`)
  return res.data
}

export async function getDeploymentEvents(id: string, pod?: string): Promise<PodEvent[]> {
  const res = await apiGet<PodEvent[]>(
    `/v1/deployments/${id}/events`,
    { params: pod ? { pod } : undefined },
  )
  return res.data
}

export async function getDeploymentPodLog(
  id: string,
  pod: string,
  container?: string,
  tail = 1000,
  previous = false,
): Promise<PodLogResult> {
  const res = await apiGet<PodLogResult>(
    `/v1/deployments/${id}/pod-logs`,
    { params: { pod, container, tail, ...(previous ? { previous: true } : undefined) } },
  )
  return res.data
}

export async function syncDeployment(id: string): Promise<DeploymentRecord> {
  const res = await apiPost<DeploymentRecord>(
    `/v1/deployments/${id}/sync`,
  )
  return res.data
}

export async function confirmDeploymentWrite(id: string, reason: string): Promise<DeploymentRecord> {
  const res = await apiPost<DeploymentRecord>(
    `/v1/deployments/${id}/confirm-argo-write`,
    { reason },
  )
  return res.data
}

export async function getDeploymentStatus(id: string): Promise<DeploymentStatusResult> {
  const res = await apiGet<DeploymentStatusResult>(
    `/v1/deployments/${id}/status`,
  )
  return res.data
}

export async function getDeploymentDiagnosis(id: string): Promise<DeploymentDiagnosis> {
  const res = await apiGet<DeploymentDiagnosis>(`/v1/deployments/${id}/diagnosis`)
  return res.data
}

export interface CanaryPromoteResult {
  canary_record: DeploymentRecord
  rollout_deployment: DeploymentRecord
}

export interface CanaryAbortResult {
  canary_record: DeploymentRecord
}

export async function promoteCanary(id: string): Promise<CanaryPromoteResult> {
  const res = await apiPost<CanaryPromoteResult>(`/v1/deployments/${id}/canary/promote`)
  return res.data
}

export async function abortCanary(id: string): Promise<CanaryAbortResult> {
  const res = await apiPost<CanaryAbortResult>(`/v1/deployments/${id}/canary/abort`)
  return res.data
}
