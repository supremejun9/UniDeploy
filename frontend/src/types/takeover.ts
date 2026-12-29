/** 接管存量应用相关类型（与后端 takeover 包 JSON 字段对齐） */

/** 扫描结果中的单个 Deployment */
export interface ScannedDeployment {
  name: string
  namespace: string
  image: string
  replicas: number
  status: string
  /** 已被 ArgoCD 纳管 */
  already_managed: boolean
  /** 被 ownerReferences 等其它资源管理 */
  owner_referenced: boolean
  /** 历史字段兼容（v2.0 原生 YAML 不再强依赖模板匹配） */
  matched_template?: string
  confidence?: number
  /** 容器列表与默认目标主容器（v2.0 多容器显式锚定） */
  containers?: string[]
  target_container?: string
  /** 同名应用管理当前扫描环境（占用），或他环境接管中（暂锁） */
  platform_managed?: boolean
  /** 占用/关联应用的绑定所在环境名 */
  platform_managed_env?: string
  /** 占用应用的接管绑定状态 */
  platform_binding_status?: string
  /** 同名应用正在其他环境接管中 */
  platform_cross_env_locked?: boolean
  /** 同名应用已在其他环境纳管，可挂靠为该应用的新增环境 */
  platform_cross_env_available?: boolean
  /** 存在指向本 Deployment 的 HPA（v2.0 以 HPA 副本免管态安全兼容纳管） */
  has_hpa?: boolean
  hpa_managed?: boolean
  has_service?: boolean
  has_ingress?: boolean
  /** 明文敏感环境变量（容器/键名，阻断级） */
  plaintext_sensitive_env?: string[]
  /** 同应用伴生工作负载（StatefulSet/CronJob，告警级） */
  companion_workloads?: string[]
  /** sidecar 容器名（信息级，接管后原样保留） */
  sidecars?: string[]
}

export interface ScanResult {
  env_id: string
  deployments: ScannedDeployment[]
}

/** 渲染差异明细项 */
export interface TakeoverDiffDetail {
  path: string
  existing: unknown
  rendered: unknown
}

/** 存量导入预览中的单个应用（v2.0 原生 K8s YAML + Kustomize） */
export interface TakeoverPreviewItem {
  app: string
  namespace: string
  workload_name?: string
  workload_kind?: string
  containers?: string[]
  target_container?: string
  hpa_managed?: boolean
  deployment_yaml?: string
  kustomization_yaml?: string
  service_yaml?: string
  ingress_yaml?: string
  rendered_yaml?: string
  files?: Record<string, string>
  plaintext_sensitive_env?: string[]
  error?: string
  // 兼容旧字段
  template?: string
  confidence?: number
  chart_yaml?: string
  values_yaml?: string
  meta_yaml?: string
  render_consistent?: boolean | null
  severity?: string
  diff?: string
  diff_details?: TakeoverDiffDetail[]
}

export interface PreviewResult {
  previews: TakeoverPreviewItem[]
}

export interface TakeoverExecuteOptions {
  auto_sync: boolean
  create_mr: boolean
  commit_message: string
  /** 清单文件已存在且内容不同时允许覆盖 */
  overwrite: boolean
  /** 仅非生产环境允许显式确认后放行明文敏感环境变量护栏 */
  allow_plaintext_sensitive_env?: boolean
  /** 各应用选定的目标主容器（key: namespace/name -> containerName） */
  target_containers?: Record<string, string>
  include_services?: boolean
  include_ingresses?: boolean
}

export interface TakeoverExecuteResult {
  task_id: string
  status: string
  total: number
  completed: number
}

/** 任务/明细共用的状态：pending/running/success/failed/skipped/rolled_back */
export type TakeoverStatus =
  | 'pending'
  | 'running'
  | 'success'
  | 'failed'
  | 'skipped'
  | 'rolled_back'

export interface TakeoverTask {
  id: string
  env_id: string
  status: TakeoverStatus
  sync_status?: 'pending' | 'syncing' | 'synced' | 'unknown' | ''
  total: number
  completed: number
  failed: number
  /** 已重试次数（上限 3） */
  retry_count: number
  options: TakeoverExecuteOptions
  created_by: string
  created_at: string
  updated_at: string
  finished_at: string | null
}

export interface TakeoverTaskItem {
  application_id?: string
  registration_error?: string
  registration_review_required?: boolean
  cleanup_argo_status?: 'sent' | 'acknowledged' | 'verified_absent'
  id: string
  task_id: string
  app_name: string
  namespace: string
  template: string
  confidence: number
  status: TakeoverStatus
  render_consistent: boolean | null
  severity: string
  diff: string
  error: string
  /** 成功后记录的 ArgoCD Application 名 */
  argocd_app_name: string
  git_commit_sha: string
  sync_status?: 'pending' | 'syncing' | 'synced' | 'failed' | 'unknown' | ''
  sync_error?: string
  synced_at?: string | null
  /** 毕业时间（批次 A）：归属转移后 ArgoCD/模板仓资源归应用生命周期，整批回滚跳过 */
  graduated_at?: string | null
  /** 接管后是否存在新增发布或运行配置变更（后端运行期对比 GitOps 绑定最新提交得出） */
  has_subsequent_changes?: boolean
  created_at: string
  updated_at: string
  finished_at: string | null
}

export interface TakeoverTaskDetail {
  task: TakeoverTask
  items: TakeoverTaskItem[]
}

/** 任务列表统一分页信封（与 deployment/artifact 列表一致） */
export interface TakeoverTaskListResult {
  items: TakeoverTask[]
  total: number
  page: number
  page_size: number
}
