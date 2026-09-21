export interface Pipeline {
  id: string
  application_id: string
  jenkins_job_name: string
  jenkins_params: Record<string, string>
  auto_trigger: boolean
  created_at: string
  updated_at: string
  application?: { id: string; name: string } | null
}

export type PipelineRunStatus = 'pending' | 'running' | 'success' | 'failed' | 'aborted'

/** 失败诊断：source=jenkins 时摘要来自 Jenkins 原文；platform 为平台推断 */
export interface PipelineFailureDetail {
  stage: string
  category: string
  summary: string
  evidence?: string
  suggestion?: string
  upstream_status?: number
  method?: string
  path?: string
  request_id?: string
  source: 'jenkins' | 'platform'
  truncated?: boolean
  occurred_at: string
}

export interface PipelineRun {
  id: string
  pipeline_id: string
  jenkins_build_id: number
  status: PipelineRunStatus
  triggered_by: string
  parameters: Record<string, string>
  started_at: string | null
  finished_at: string | null
  duration_seconds: number | null
  failure_detail?: PipelineFailureDetail | null
  created_at: string
  pipeline?: Pipeline | null
}

export interface PipelineRunListResult {
  items: PipelineRun[]
  total: number
  page: number
  page_size: number
}

export interface PipelineRunLogs {
  lines: string[]
  next: number
  status: PipelineRunStatus
  finished: boolean
  /** 失败诊断行：与引擎日志字节偏移互不影响，单独渲染 */
  diagnostics?: string[]
  /** 拉取引擎日志失败的原因（非空时明确展示） */
  log_fetch_error?: string
}

/** 触发失败错误响应的 data 负载：前端凭 run_id 直接打开失败记录 */
export interface TriggerFailureData {
  run_id: string
  request_id?: string
  failure_detail?: PipelineFailureDetail
}

export interface UpsertPipelinePayload {
  jenkins_job_name: string
  jenkins_params?: Record<string, string>
  auto_trigger?: boolean
}
