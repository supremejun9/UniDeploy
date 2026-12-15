import { client } from './client'
import type { ApiEnvelope } from '../types/api'
import type {
  DashboardActivity,
  DashboardHealth,
  DashboardOverview,
  DashboardTrends,
  DoraSummary,
  DriftAttributionResult,
  DriftBackfillPreview,
  DriftSummary,
  EnvironmentHealth,
  FailureReasonsResult,
  HeatmapResult,
  ResourceUsage,
} from '../types/dashboard'

export async function getDashboardOverview(): Promise<DashboardOverview> {
  const res = await client.get<ApiEnvelope<DashboardOverview>, ApiEnvelope<DashboardOverview>>(
    '/v1/dashboard/overview',
  )
  return res.data
}

export async function getDashboardActivity(): Promise<DashboardActivity[]> {
  const res = await client.get<ApiEnvelope<DashboardActivity[]>, ApiEnvelope<DashboardActivity[]>>(
    '/v1/dashboard/activity',
  )
  return res.data
}

export async function getDashboardEnvironments(): Promise<EnvironmentHealth[]> {
  const res = await client.get<ApiEnvelope<EnvironmentHealth[]>, ApiEnvelope<EnvironmentHealth[]>>(
    '/v1/dashboard/environments',
  )
  return res.data
}

export async function getDashboardTrends(days = 30): Promise<DashboardTrends> {
  const res = await client.get<ApiEnvelope<DashboardTrends>, ApiEnvelope<DashboardTrends>>(
    '/v1/dashboard/trends',
    { params: { days } },
  )
  return res.data
}

export async function getDashboardDora(days = 30): Promise<DoraSummary> {
  const res = await client.get<ApiEnvelope<DoraSummary>, ApiEnvelope<DoraSummary>>(
    '/v1/dashboard/dora',
    { params: { days } },
  )
  return res.data
}

export async function getDashboardDrift(): Promise<DriftSummary> {
  const res = await client.get<ApiEnvelope<DriftSummary>, ApiEnvelope<DriftSummary>>(
    '/v1/dashboard/drift',
  )
  return res.data
}

/** 漂移归因：按 managedFields 分析漂移应用工作负载的写入来源（只读） */
export async function getDriftAttribution(params: {
  environment: string
  application: string
}): Promise<DriftAttributionResult> {
  const res = await client.get<ApiEnvelope<DriftAttributionResult>, ApiEnvelope<DriftAttributionResult>>(
    '/v1/dashboard/drift/attribution',
    { params },
  )
  return res.data
}

/** 漂移回填预览：以集群 live 反推目标 values，附管辖/渲染护栏结论（只读） */
export async function previewDriftBackfill(payload: {
  environment: string
  application: string
}): Promise<DriftBackfillPreview> {
  const res = await client.post<ApiEnvelope<DriftBackfillPreview>, ApiEnvelope<DriftBackfillPreview>>(
    '/v1/dashboard/drift/backfill/preview',
    payload,
  )
  return res.data
}

/** 漂移回填提交：target_content 必须为预览返回的目标 values 原文（集群再变化护栏） */
export async function commitDriftBackfill(payload: {
  environment: string
  application: string
  target_content: string
}): Promise<{ commit_id: string }> {
  const res = await client.post<ApiEnvelope<{ commit_id: string }>, ApiEnvelope<{ commit_id: string }>>(
    '/v1/dashboard/drift/backfill',
    payload,
  )
  return res.data
}

export async function getDashboardResources(): Promise<ResourceUsage> {
  const res = await client.get<ApiEnvelope<ResourceUsage>, ApiEnvelope<ResourceUsage>>(
    '/v1/dashboard/resources',
  )
  return res.data
}

export async function getDashboardHealth(): Promise<DashboardHealth> {
  const res = await client.get<ApiEnvelope<DashboardHealth>, ApiEnvelope<DashboardHealth>>(
    '/v1/dashboard/health',
  )
  return res.data
}

export async function getDashboardFailureReasons(): Promise<FailureReasonsResult> {
  const res = await client.get<ApiEnvelope<FailureReasonsResult>, ApiEnvelope<FailureReasonsResult>>(
    '/v1/dashboard/failure-reasons',
  )
  return res.data
}

export async function getDashboardHeatmap(days = 14): Promise<HeatmapResult> {
  const res = await client.get<ApiEnvelope<HeatmapResult>, ApiEnvelope<HeatmapResult>>(
    '/v1/dashboard/heatmap',
    { params: { days } },
  )
  return res.data
}
