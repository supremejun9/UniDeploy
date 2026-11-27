export interface DashboardOverview {
  total_applications: number
  total_deployments_today: number
  deployments_yesterday: number
  /** 无终态样本时为 null（显示「—」） */
  deployment_success_rate: number | null
  total_builds_today: number
  builds_yesterday: number
  build_success_rate: number | null
  avg_deployment_duration: number | null
  avg_build_duration: number | null
}

export type ActivityType = 'deployment' | 'build'

export interface DashboardActivity {
  id: string
  type: ActivityType
  application_name: string
  environment: string | null
  image_tag: string | null
  status: string
  operator: string
  duration_seconds: number | null
  build_number: number | null
  created_at: string
  detail_url: string
  /** 失败简报：仅 failed/aborted 非空（部署取 description，构建取 failure_detail.summary） */
  error_summary?: string | null
}

export interface EnvironmentHealth {
  environment: string
  is_active: boolean
  cluster_status: 'healthy' | 'unhealthy' | 'unknown'
  total_pods: number
  deployments_last_24h: number
  /** 24h 无部署时为 null（显示「—」） */
  deployment_success_rate: number | null
  degraded_apps: number
  /** Degraded 应用的平台应用名（拓扑节点红点标记） */
  degraded_app_names?: string[]
}

export interface TrendPoint {
  date: string
  count: number
}

export interface DashboardTrends {
  deployments: TrendPoint[]
  builds: TrendPoint[]
}

export interface DoraDailyPoint {
  date: string
  deployments: number
  failures: number
}

export interface DoraSummary {
  days: number
  deployment_frequency: number
  lead_time_seconds: number | null
  mttr_seconds: number | null
  change_failure_rate: number
  methodology: string
  daily: DoraDailyPoint[]
}

export interface DriftItem {
  application: string
  environment: string
  sync_status: string
  checked_at: string
}

export interface DriftSummary {
  total_apps: number
  drift_apps: number
  items: DriftItem[]
}

export interface ResourceUsage {
  cpu_percent: number | null
  cpu_pending: boolean
  memory_rss_bytes: number | null
  sampled_at: string
  sample_interval_seconds: number
}
