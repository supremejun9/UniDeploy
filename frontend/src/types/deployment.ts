export type DeploymentStatus =
  | 'pending'
  | 'running'
  | 'success'
  | 'failed'
  | 'rollback'
  | 'pending_approval'
  | 'approved'
  | 'rejected'

export interface ApprovalStep {
  id: string
  approval_id: string
  step_order: number
  approver_user_ids: string[]
  approver_roles: string[]
  mode: 'any' | 'all'
  status: 'pending' | 'approved' | 'rejected' | 'expired' | 'skipped'
  approved_by_list: string[]
  decided_by: string | null
  decided_at: string | null
  comment: string | null
}

export interface DeploymentApproval {
  id: string
  deployment_id: string
  status: 'pending' | 'approved' | 'rejected' | 'expired'
  approvers: string[]
  approved_by: string | null
  rejected_by: string | null
  comment: string | null
  expires_at: string
  created_at: string
  current_step?: number | null
  steps?: ApprovalStep[]
}

export type DeploymentChangeType =
  | 'image'
  | 'config'
  | 'restart'
  | 'drift_backfill'
  | 'rollback'
  | 'scale'
  | 'canary'

export interface DeploymentDiagnosis {
  category: 'oom' | 'crash' | 'image_pull' | 'scheduling' | 'probe' | 'timeout' | 'unknown' | string
  summary: string
  evidence?: string
  suggestion?: string
  diagnosed_at: string
}

export interface DeploymentPendingFile {
  path: string
  content?: string
  delete?: boolean
}

export interface DeploymentRecord {
  id: string
  application_id: string
  environment_id: string
  image_tag: string
  change_type?: DeploymentChangeType | string
  trigger_source?: string
  base_commit_sha?: string
  pending_files?: DeploymentPendingFile[]
  rendered_diff?: string
  status: DeploymentStatus
  description: string
  /** 系统写入的失败原因（error_message），与用户发布备注 description 分离 */
  error_message?: string
  /** 部署失败自动根因诊断 */
  diagnosis?: DeploymentDiagnosis | null
  /** 是否为轻量金丝雀发布 */
  canary_enabled?: boolean
  /** 金丝雀状态：verifying | promoted | aborted */
  canary_status?: 'verifying' | 'promoted' | 'aborted' | ''
  /** 金丝雀临时工作负载名称 */
  canary_workload_name?: string
  /** 上线后 5 分钟稳定观察窗状态：watching | healthy | alerted */
  post_watch_status?: 'watching' | 'healthy' | 'alerted' | ''
  /** 上线后观察窗截止时间 */
  post_watch_until?: string | null
  /** 上线后观察窗告警摘要 */
  post_watch_message?: string
  operator: string
  started_at: string | null
  finished_at: string | null
  duration_seconds: number | null
  argocd_application_name: string
  /** 部署目标命名空间（旧记录为空串） */
  namespace: string
  rollback_from: string | null
  /** GitOps 提交的镜像引用（GitOps 形态，omitempty） */
  gitops_image?: string
  /** 镜像不可变摘要（sha256:...，omitempty） */
  image_digest?: string
  /** 本次发布落库/命中的 GitOps values.yaml Commit SHA（omitempty） */
  git_commit_sha?: string
  /** 环境晋升来源部署记录 ID（omitempty） */
  promoted_from_id?: string | null
  /** GitOps 提交目标 revision（ArgoCD 形态，可空） */
  target_revision?: string | null
  /** GitOps 仓库内应用路径（ArgoCD 形态，可空） */
  path?: string | null
  /** 工作负载差异确认后强制提交（40901 链路，omitempty） */
  force?: boolean
  /** DAG 部署节点创建幂等键 dag:<node_run_id>:<attempt>（普通部署为空，omitempty） */
  idempotency_key?: string
  /** 来源流水线运行 ID（DAG 部署由后端从幂等键反查装配，人工部署为空） */
  pipeline_run_id?: string
  /** 排队位次（仅 pending 且未开始执行时非 0，批次 3.5） */
  queue_position?: number
  created_at: string
  updated_at: string
  application?: { id: string; name: string } | null
  environment?: { id: string; name: string } | null
}

export interface DeploymentListParams {
  application_id?: string
  environment_id?: string
  status?: string
  /** 按关联审批单状态筛选（pending/approved/rejected/expired） */
  approval_status?: 'pending' | 'approved' | 'rejected' | 'expired'
  /** 模糊匹配操作人/镜像 Tag/revision/说明（部署历史工具栏搜索框） */
  search?: string
  start_time?: string
  end_time?: string
  page?: number
  page_size?: number
}

/** 部署活动期状态：日志/事件查询按此提高轮询频率 */
export function deploymentActive(status: string): boolean {
  return ['pending', 'running', 'pending_approval', 'approved'].includes(status)
}

/** 排队位次展示文案（批次 3.5）：仅 pending 且未开始执行时返回「排队中 #N」，
 *  其余（含 queue_position 为 0/undefined）返回 undefined 走默认文案 */
export function queuePositionText(r: DeploymentRecord): string | undefined {
  return r.status === 'pending' && r.started_at == null && r.queue_position
    ? `排队中 #${r.queue_position}`
    : undefined
}

export interface CreateDeploymentPayload {
  application_id: string
  environment_id: string
  image_tag: string
  target_revision?: string
  path?: string
  description?: string
  /** 用户确认接管应用迁移首部署的工作负载差异后重提交（40901 确认链路） */
  force?: boolean
  /** 先发 1 台轻量金丝雀验证 */
  canary?: boolean
}

export interface PromoteDeploymentPayload {
  target_environment_id: string
  description?: string
  force?: boolean
  auto_sync_image?: boolean
}

export type RollbackMode = 'image_only' | 'full_directory'

export interface PromotePreviewResult {
  source_environment_id?: string
  source_environment_name?: string
  source_env_name?: string
  target_environment_id?: string
  target_environment_name?: string
  target_env_name?: string
  source_image?: string
  target_image?: string
  image_tag?: string
  image_digest?: string
  missing_env_keys?: string[]
  port_diffs?: Array<string | { service_name?: string; diff_type?: string; message?: string }>
  probe_diffs?: Array<string | { field?: string; message?: string }>
  cross_registry_sync_needed?: boolean
  source_registry?: string
  target_registry?: string
  target_hpa_managed?: boolean
  warnings?: string[]
}

export interface RollbackPreviewResult {
  deployment_id?: string
  target_image_tag?: string
  target_image?: string
  target_commit_sha?: string
  mode?: RollbackMode
  rendered_diff?: string
  changed_files?: Array<string | { path: string; action?: string }>
  affected_files?: string[]
  warning?: string
  warnings?: string[]
}

/** 40901 detail.diff 单条差异：JSON 路径 + 集群现有值 / 渲染目标值 */
export interface WorkloadDiffEntry {
  path: string
  existing: unknown
  rendered: unknown
}

/** 40901 detail：接管应用迁移首部署将变更工作负载，需用户确认后带 force 重提交 */
export interface WorkloadChangeDetail {
  type: 'workload_change_requires_confirmation'
  target_image: string
  diff: WorkloadDiffEntry[]
}

export interface ArgoCDLiveStatus {
  health: string
  sync: string
}

export interface ResourceNode {
  group: string
  kind: string
  namespace: string
  name: string
  health: string
}

export interface DeploymentSnapshotResource {
  group?: string
  kind: string
  namespace?: string
  name: string
  health?: string
}

export interface DeploymentSnapshotContainer {
  name: string
  image?: string
  ready: boolean
  restarts: number
  state?: string
  state_reason?: string
}

export interface DeploymentSnapshotPod {
  name: string
  status: string
  restarts: number
  start_time?: string | null
  containers?: DeploymentSnapshotContainer[]
}

export interface DeploymentSnapshotEvent {
  first_seen: string
  last_seen: string
  type: string
  reason: string
  message: string
  count: number
  object_name: string
}

export interface DeploymentSnapshotPodLog {
  pod: string
  container?: string
  previous?: boolean
  tail_lines?: number
  truncated?: boolean
  log: string
}

export interface DeploymentTerminalSnapshot {
  captured_at: string
  final_status: string
  namespace?: string
  argocd_health?: string
  argocd_sync?: string
  sync_revision?: string
  desired_replicas?: number | null
  ready_replicas?: number | null
  available_replicas?: number | null
  resources?: DeploymentSnapshotResource[]
  pods?: DeploymentSnapshotPod[]
  events?: DeploymentSnapshotEvent[]
  pod_logs?: DeploymentSnapshotPodLog[]
  logs_restricted?: boolean
  capture_errors?: string[]
}

export interface DeploymentStatusResult {
  record: DeploymentRecord
  argocd?: ArgoCDLiveStatus | null
  resources?: ResourceNode[] | null
  snapshot?: DeploymentTerminalSnapshot | null
  approval?: DeploymentApproval | null
  error?: string
  applied_at?: string
  unconfirmed_write?: 'application_create' | 'rollback_sync'
}
