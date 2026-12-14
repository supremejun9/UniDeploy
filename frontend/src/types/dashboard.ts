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
  /** 来源流水线运行短号：DAG 触发的部署为 #xxxxxxxx，人工部署/构建行为空 */
  pipeline_name?: string | null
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
  /** ArgoCD 应用列表拉取失败的环境名：这些环境不在 total_apps 口径内 */
  unavailable_envs?: string[]
}

export interface ResourceUsage {
  cpu_percent: number | null
  cpu_pending: boolean
  memory_rss_bytes: number | null
  sampled_at: string
  sample_interval_seconds: number
}

/** 交付健康度单维度（value=null 表示窗口内无样本，不参与合成；sample<5 时样本不足同样不合成） */
export interface HealthDimension {
  key: 'build' | 'deploy' | 'approval' | 'gitops'
  label: string
  value: number | null
  weight: number
  /** 参与该维度比率的样本数（0 表示无样本） */
  sample?: number
  /** 口径说明（如 "4h SLA · 3 单"、"1/3 漂移"） */
  detail?: string
}

export interface DashboardHealth {
  /** 0-100，全部维度无样本时为 null */
  score: number | null
  /** 上一个 30 天窗口的健康分（无样本为 null），展示「较上一周期」 */
  prev_score: number | null
  /** 优秀 / 良好 / 中等 / 需关注，score 为 null 时空串 */
  grade: string
  window_days: number
  dimensions: HealthDimension[]
}

export interface FailureReasonItem {
  reason: string
  count: number
}

export interface FailureReasonsResult {
  window_hours: number
  total: number
  items: FailureReasonItem[]
}

export interface HeatCell {
  /** 0=周日（PostgreSQL DOW 口径，UTC） */
  dow: number
  /** 0..5，对应 00-04 / 04-08 / 08-12 / 12-16 / 16-20 / 20-24（UTC） */
  bucket: number
  count: number
}

export interface HeatmapResult {
  days: number
  cells: HeatCell[]
}
