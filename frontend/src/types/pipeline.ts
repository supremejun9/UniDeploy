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
}

export interface UpsertPipelinePayload {
  jenkins_job_name: string
  jenkins_params?: Record<string, string>
  auto_trigger?: boolean
}
