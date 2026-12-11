import { client } from './client'
import type { ApiEnvelope } from '../types/api'
import type {
  DashboardActivity,
  DashboardHealth,
  DashboardOverview,
  DashboardTrends,
  DoraSummary,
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
