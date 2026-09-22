import axios from 'axios'
import { client } from './client'
import type { ApiEnvelope } from '../types/api'
import type {
  Pipeline,
  PipelineRun,
  PipelineRunListResult,
  PipelineRunLogs,
  TriggerFailureData,
  UpsertPipelinePayload,
} from '../types/pipeline'

/** 从触发构建的失败响应中提取安全数据负载（run_id 与失败诊断） */
export function extractTriggerFailure(error: unknown): TriggerFailureData | null {
  if (!axios.isAxiosError(error)) return null
  const data = (error.response?.data as { data?: unknown } | undefined)?.data
  if (!data || typeof data !== 'object') return null
  const candidate = data as Partial<TriggerFailureData>
  if (typeof candidate.run_id === 'string' && candidate.run_id !== '') {
    return candidate as TriggerFailureData
  }
  return null
}

export async function getApplicationPipeline(applicationId: string): Promise<Pipeline> {
  const res = await client.get<ApiEnvelope<Pipeline>, ApiEnvelope<Pipeline>>(
    `/v1/applications/${applicationId}/pipeline`,
  )
  return res.data
}

export async function upsertApplicationPipeline(
  applicationId: string,
  payload: UpsertPipelinePayload,
): Promise<Pipeline> {
  const res = await client.post<ApiEnvelope<Pipeline>, ApiEnvelope<Pipeline>>(
    `/v1/applications/${applicationId}/pipeline`,
    payload,
  )
  return res.data
}

export async function triggerPipelineBuild(
  pipelineId: string,
  parameters?: Record<string, string>,
): Promise<PipelineRun> {
  const res = await client.post<ApiEnvelope<PipelineRun>, ApiEnvelope<PipelineRun>>(
    `/v1/pipelines/${pipelineId}/build`,
    parameters ? { parameters } : {},
  )
  return res.data
}

export async function listPipelineRuns(params: {
  pipeline_id?: string
  status?: string
  created_after?: string
  page?: number
  page_size?: number
}): Promise<PipelineRunListResult> {
  const res = await client.get<ApiEnvelope<PipelineRunListResult>, ApiEnvelope<PipelineRunListResult>>(
    '/v1/pipeline-runs',
    { params },
  )
  return res.data
}

export async function getPipelineRunStatus(runId: string): Promise<PipelineRun> {
  const res = await client.get<ApiEnvelope<PipelineRun>, ApiEnvelope<PipelineRun>>(
    `/v1/pipeline-runs/${runId}/status`,
  )
  return res.data
}

export async function getPipelineRunLogs(runId: string, since: number): Promise<PipelineRunLogs> {
  const res = await client.get<ApiEnvelope<PipelineRunLogs>, ApiEnvelope<PipelineRunLogs>>(
    `/v1/pipeline-runs/${runId}/logs`,
    { params: { since } },
  )
  return res.data
}

export interface PipelineStage {
  id: string
  name: string
  status: string
  startTimeMillis: number
  durationMillis: number
}

export interface PipelineStageLog {
  text: string
  hasMore: boolean
}

export async function getPipelineRunStages(runId: string): Promise<PipelineStage[]> {
  const res = await client.get<ApiEnvelope<PipelineStage[]>, ApiEnvelope<PipelineStage[]>>(
    `/v1/pipeline-runs/${runId}/stages`,
  )
  return res.data
}

export async function getPipelineStageLog(runId: string, stageId: string): Promise<PipelineStageLog> {
  const res = await client.get<ApiEnvelope<PipelineStageLog>, ApiEnvelope<PipelineStageLog>>(
    `/v1/pipeline-runs/${runId}/stages/${encodeURIComponent(stageId)}/log`,
  )
  return res.data
}
