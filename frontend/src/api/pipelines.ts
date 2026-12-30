import { apiBaseUrl, apiGet, apiGetBlob, apiPost, apiPut } from './client'
import axios from 'axios'

import type { Paged } from '../types/api'
import type { PipelineTemplate, PipelineTemplateScene, PipelineTemplateTargetEnvType } from '../types/setting'
import type { ApplicationGitRefs } from './applications'
import type {
  Pipeline,
  PipelineApprovalItem,
  PipelineNodeApproval,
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

/** 编排保存请求体：在既有节点集合上附带乐观锁版本（后端比对 updated_at，冲突回 409） */
export interface SavePipelineNodesRequest extends SavePipelineNodesPayload {
  /** 页面加载到的编排版本；首次加载拿不到时传空（undefined），保存成功后从响应记忆 */
  expected_updated_at?: string
}

/** 编排保存响应：保存后的全量定义 + 新版本号 + 非致命告警（如空阶段忽略） */
export interface SavePipelineNodesResult {
  nodes: PipelineNodeDef[]
  updated_at: string
  warnings?: string[]
}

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

/** 识别上一轮发布仅剩投产后旁路安全扫描时的 409 抢占提示负载 */
export interface PostScanConflictDetail {
  can_supersede_post_scan: boolean
  active_run_id?: string
}

export function extractPostScanConflict(error: unknown): PostScanConflictDetail | null {
  if (!axios.isAxiosError(error) || error.response?.status !== 409) return null
  const detail = (error.response.data as { detail?: unknown } | undefined)?.detail
  if (!detail || typeof detail !== 'object') return null
  const candidate = detail as Partial<PostScanConflictDetail>
  if (candidate.can_supersede_post_scan === true) {
    return {
      can_supersede_post_scan: true,
      active_run_id: typeof candidate.active_run_id === 'string' ? candidate.active_run_id : undefined,
    }
  }
  return null
}

/** 构造 DAG 运行节点的 CodeQL SARIF 2.1.0 报告鉴权下载链接 */
export function buildNodeSarifDownloadUrl(nodeRunId: string): string {
  return `${apiBaseUrl}/v1/pipeline-run-nodes/${encodeURIComponent(nodeRunId)}/sarif`
}

export async function downloadNodeSarif(nodeRunId: string): Promise<Blob> {
  return apiGetBlob(`/v1/pipeline-run-nodes/${encodeURIComponent(nodeRunId)}/sarif`)
}

export async function getApplicationPipeline(
  applicationId: string,
  environmentId?: string,
): Promise<Pipeline> {
  const res = await apiGet<Pipeline>(
    `/v1/applications/${applicationId}/pipeline`,
    environmentId ? { params: { environment_id: environmentId } } : undefined,
  )
  return res.data
}

export async function upsertApplicationPipeline(
  applicationId: string,
  payload: UpsertPipelinePayload,
): Promise<Pipeline> {
  const res = await apiPost<Pipeline>(
    `/v1/applications/${applicationId}/pipeline`,
    payload,
  )
  return res.data
}

export async function triggerPipelineBuild(
  pipelineId: string,
  parameters?: Record<string, string>,
): Promise<PipelineRun> {
  const res = await apiPost<PipelineRun>(
    `/v1/pipelines/${pipelineId}/build`,
    parameters ? { parameters } : {},
  )
  return res.data
}

export async function listPipelineRuns(params: {
  pipeline_id?: string
  application_id?: string
  status?: string
  search?: string
  created_after?: string
  created_before?: string
  /** 环境过滤：返回归属该环境流水线或经 DAG 部署节点部署到该环境的 run */
  environment_id?: string
  page?: number
  page_size?: number
}): Promise<PipelineRunListResult> {
  const res = await apiGet<PipelineRunListResult>(
    '/v1/pipeline-runs',
    { params },
  )
  return res.data
}

export async function getPipelineRunStatus(runId: string): Promise<PipelineRun> {
  const res = await apiGet<PipelineRun>(
    `/v1/pipeline-runs/${runId}/status`,
  )
  return res.data
}

export async function getPipelineRunLogs(runId: string, since: number): Promise<PipelineRunLogs> {
  const res = await apiGet<PipelineRunLogs>(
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
  const res = await apiGet<PipelineStage[]>(
    `/v1/pipeline-runs/${runId}/stages`,
  )
  return res.data
}

export async function getPipelineStageLog(runId: string, stageId: string): Promise<PipelineStageLog> {
  const res = await apiGet<PipelineStageLog>(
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
  const res = await apiGet<PipelineNodeDef[]>(
    `/v1/pipelines/${pipelineId}/nodes`,
  )
  return res.data
}

/** 流水线应用源码仓分支/Tag 列表（编辑器 git_clone 节点下拉数据源；复用应用 git-refs 链路） */
export async function listPipelineGitRefs(pipelineId: string): Promise<ApplicationGitRefs> {
  const res = await apiGet<ApplicationGitRefs>(
    `/v1/pipelines/${pipelineId}/git-refs`,
  )
  return res.data
}

/** 编排全量保存：以画布当前节点集合为唯一事实源提交（携带乐观锁版本，冲突回 409） */
export async function savePipelineNodes(
  pipelineId: string,
  payload: SavePipelineNodesRequest,
): Promise<SavePipelineNodesResult> {
  const res = await apiPut<SavePipelineNodesResult | PipelineNodeDef[]>(
    `/v1/pipelines/${pipelineId}/nodes`,
    payload,
  )
  // 兼容旧响应形态（裸数组）：升级窗口期内按无版本号处理
  if (Array.isArray(res.data)) return { nodes: res.data, updated_at: '' }
  return res.data
}

/** 取消运行：仅 pending/running 状态可调（后端校验，其余状态回错误） */
export async function cancelPipelineRun(runId: string): Promise<void> {
  await apiPost<null>(
    `/v1/pipeline-runs/${encodeURIComponent(runId)}/cancel`,
  )
}

/** 重试运行：仅 failed/aborted 可调；后端断点续跑已成功节点 */
export async function retryPipelineRun(runId: string): Promise<PipelineRun> {
  const res = await apiPost<PipelineRun>(
    `/v1/pipeline-runs/${encodeURIComponent(runId)}/retry`,
  )
  return res.data
}

/** 运行节点视图：运行时状态 + 定义侧依赖/坐标（DAG 运行画布初始化） */
export async function getPipelineRunNodes(runId: string): Promise<PipelineRunNodeView[]> {
  const res = await apiGet<PipelineRunNodeView[]>(`/v1/pipeline-runs/${runId}/nodes`)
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

/** 统一待审批中心：分页查询当前用户可见的 DAG approval 节点审批单 */
export async function listPipelineApprovals(params?: {
  status?: 'pending' | 'approved' | 'rejected' | 'expired'
  page?: number
  page_size?: number
}): Promise<Paged<PipelineApprovalItem>> {
  const res = await apiGet<Paged<PipelineApprovalItem>>('/v1/pipeline-approvals', { params })
  return res.data
}

/** DAG approval 节点审批单详情 */
export async function getNodeApproval(runId: string, nodeRunId: string): Promise<PipelineNodeApproval> {
  const res = await apiGet<PipelineNodeApproval>(
    `/v1/pipeline-runs/${encodeURIComponent(runId)}/nodes/${encodeURIComponent(nodeRunId)}/approval`,
  )
  return res.data
}

/** 审批通过：流水线继续执行下游节点 */
export async function approveNodeApproval(runId: string, nodeRunId: string, attempt: number, comment?: string): Promise<PipelineNodeApproval> {
  const res = await apiPost<PipelineNodeApproval>(
    `/v1/pipeline-runs/${encodeURIComponent(runId)}/nodes/${encodeURIComponent(nodeRunId)}/approval/approve`,
    { attempt, comment: comment ?? '' },
  )
  return res.data
}

/** 审批拒绝：节点转 failed（意见必填，后端校验） */
export async function rejectNodeApproval(runId: string, nodeRunId: string, attempt: number, comment: string): Promise<PipelineNodeApproval> {
  const res = await apiPost<PipelineNodeApproval>(
    `/v1/pipeline-runs/${encodeURIComponent(runId)}/nodes/${encodeURIComponent(nodeRunId)}/approval/reject`,
    { attempt, comment },
  )
  return res.data
}

/** 通知节点测试发送（编辑器配置时直发一次验证 Webhook 可达性） */
export async function testNotifyWebhook(payload: { webhook_url: string; format: string; message: string }): Promise<void> {
  await apiPost<null>('/v1/pipelines/notify/test', payload)
}

/** SSH 部署节点连通性测试：后端起临时 K8s Job 试连一次目标机（探测最长 2 分钟，超时单独放宽） */
export async function testSSHConnection(config: Record<string, string>): Promise<{ success: boolean }> {
  const res = await apiPost<{ success: boolean }>(
    '/v1/pipelines/ssh/test',
    { config },
    { timeout: 150000 },
  )
  return res.data
}

/** 套用 DAG 模板到指定流水线（服务端上下文回填 + 归档旧节点 + 记录溯源） */
export async function applyPipelineTemplate(
  pipelineId: string,
  templateId: string,
): Promise<SavePipelineNodesResult> {
  const res = await apiPost<SavePipelineNodesResult>(
    `/v1/pipelines/${encodeURIComponent(pipelineId)}/apply-template`,
    { template_id: templateId },
  )
  return res.data
}

/** 将指定流水线的当前画布另存为团队自定义模板（后端自动脱敏并占位符化） */
export async function savePipelineAsTemplate(
  pipelineId: string,
  payload: {
    name: string
    scene?: PipelineTemplateScene
    target_env_type?: PipelineTemplateTargetEnvType
    description?: string
  },
): Promise<PipelineTemplate> {
  const res = await apiPost<PipelineTemplate>(
    `/v1/pipelines/${encodeURIComponent(pipelineId)}/save-as-template`,
    payload,
  )
  return res.data
}
