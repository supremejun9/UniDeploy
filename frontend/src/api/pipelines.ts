import axios from 'axios'
import { apiBaseUrl, client } from './client'
import type { ApiEnvelope } from '../types/api'
import type {
  Pipeline,
  PipelineNodeDef,
  PipelineRun,
  PipelineRunListResult,
  PipelineRunLogs,
  PipelineRunNodeView,
  PipelineRunStatus,
  SavePipelineNodesPayload,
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

/**
 * 构建日志 WebSocket 地址（native 构建）：凭证为一次性短票据，
 * 浏览器 WebSocket 无法携带 Authorization 头，避免长期 JWT 进 URL
 */
export function buildRunLogsWebSocketUrl(runId: string, ticket: string): string {
  const qs = new URLSearchParams({ ticket })
  const base = apiBaseUrl.startsWith('http')
    ? apiBaseUrl.replace(/^http/, 'ws')
    : `${window.location.protocol === 'https:' ? 'wss' : 'ws'}://${window.location.host}${apiBaseUrl}`
  return `${base}/v1/pipeline-runs/${encodeURIComponent(runId)}/logs/ws?${qs.toString()}`
}

/** 构建日志 WS 帧协议（与后端 pipeline_log_ws.go 同构） */
export interface RunLogFrame {
  type: 'log' | 'status' | 'done' | 'error'
  container?: string
  content?: string
  status?: PipelineRunStatus
  reason?: string
}

/** 节点日志 WS 帧协议与构建日志同构（后端 nodeLogSession 复用同一 wsFrame） */
export type NodeLogFrame = RunLogFrame

/** 流水线编排节点列表（画布初始化数据源） */
export async function listPipelineNodes(pipelineId: string): Promise<PipelineNodeDef[]> {
  const res = await client.get<ApiEnvelope<PipelineNodeDef[]>, ApiEnvelope<PipelineNodeDef[]>>(
    `/v1/pipelines/${pipelineId}/nodes`,
  )
  return res.data
}

/** 编排全量保存：以画布当前节点集合为唯一事实源提交 */
export async function savePipelineNodes(
  pipelineId: string,
  payload: SavePipelineNodesPayload,
): Promise<PipelineNodeDef[]> {
  const res = await client.put<ApiEnvelope<PipelineNodeDef[]>, ApiEnvelope<PipelineNodeDef[]>>(
    `/v1/pipelines/${pipelineId}/nodes`,
    payload,
  )
  return res.data
}

/** 运行节点视图：运行时状态 + 定义侧依赖/坐标（DAG 运行画布初始化） */
export async function getPipelineRunNodes(runId: string): Promise<PipelineRunNodeView[]> {
  const res = await client.get<
    ApiEnvelope<PipelineRunNodeView[]>,
    ApiEnvelope<PipelineRunNodeView[]>
  >(`/v1/pipeline-runs/${runId}/nodes`)
  return res.data
}

/**
 * 节点日志 WebSocket 地址（DAG 节点）：凭证为一次性短票据，
 * 浏览器 WebSocket 无法携带 Authorization 头，避免长期 JWT 进 URL
 */
export function buildNodeLogsWebSocketUrl(nodeRunId: string, ticket: string): string {
  const qs = new URLSearchParams({ ticket })
  const base = apiBaseUrl.startsWith('http')
    ? apiBaseUrl.replace(/^http/, 'ws')
    : `${window.location.protocol === 'https:' ? 'wss' : 'ws'}://${window.location.host}${apiBaseUrl}`
  return `${base}/v1/pipeline-run-nodes/${encodeURIComponent(nodeRunId)}/logs/ws?${qs.toString()}`
}
