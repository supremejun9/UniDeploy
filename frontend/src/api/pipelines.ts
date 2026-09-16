import { client } from './client'
import type { ApiEnvelope } from '../types/api'
import type {
  Pipeline,
  PipelineRun,
  PipelineRunListResult,
  PipelineRunLogs,
  UpsertPipelinePayload,
} from '../types/pipeline'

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
