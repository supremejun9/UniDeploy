export interface PodContainerSummary {
  name: string
  image: string
  ready: boolean
  restarts: number
  state: string
  state_reason?: string
  cpu_usage_milli?: number
  memory_usage_bytes?: number
  cpu_request_milli?: number
  memory_request_bytes?: number
  cpu_limit_milli?: number
  memory_limit_bytes?: number
  cpu_usage_percent?: number
  memory_usage_percent?: number
}

export interface PodSummary {
  name: string
  namespace: string
  environment: string
  status: string
  reason?: string
  ip?: string
  node: string
  restarts: number
  created_at: string
  containers: PodContainerSummary[]
  init_containers?: PodContainerSummary[]
  cpu_usage?: string
  memory_usage?: string
  cpu_usage_milli?: number
  memory_usage_bytes?: number
  cpu_request_milli?: number
  memory_request_bytes?: number
  cpu_limit_milli?: number
  memory_limit_bytes?: number
  cpu_usage_percent?: number
  memory_usage_percent?: number
}

export interface PodLogResult {
  pod: string
  container: string
  environment: string
  namespace: string
  fetched_at: string
  log: string
}

export interface NetworkTestResult {
  success: boolean
  host: string
  port: number
  latency_ms: number
  output: string
  error?: string
  environment: string
  pod: string
  namespace: string
}

