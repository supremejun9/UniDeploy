export interface Pipeline {
  id: string
  application_id: string
  /** 归属环境 ID（按应用 × 环境隔离，缺省表示历史未绑定环境的默认行） */
  environment_id?: string | null
  jenkins_job_name: string
  jenkins_params: Record<string, string>
  /** 构建引擎：jenkins（默认）/ native（平台内建构建）/ dag（DAG 编排引擎） */
  provider?: 'jenkins' | 'native' | 'dag'
  /** native 引擎私有配置：dockerfile_path（流水线级覆盖）、context_dir 等 */
  native_config?: Record<string, string>
  auto_trigger: boolean
  auto_trigger_tag?: boolean
  tag_filter?: string
  watch_paths?: string[]
  /** 流水线级变量（触发时并入参数基底，后端 pipeline.variables） */
  variables: Record<string, unknown>
  /** 套用 DAG 模板时的溯源信息（快照复制，不随模板升级自动覆盖） */
  source_template_id?: string | null
  source_template_version?: number | null
  created_at: string
  updated_at: string
  application?: { id: string; name: string } | null
}

export type PipelineRunStatus = 'pending' | 'running' | 'success' | 'failed' | 'aborted'

/** 失败诊断：后端 FailureDetail 的前端镜像 */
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
  /** 触发时的应用名快照：应用删除后仍可展示历史构建所属应用 */
  application_name?: string
  jenkins_build_id: number
  /** 触发时的引擎快照：native 构建走 WS 日志流，jenkins 走增量轮询 */
  provider?: 'jenkins' | 'native' | 'dag'
  /** 引擎侧外部引用：native 存 K8s Job 名，jenkins 为空串 */
  external_ref?: string
  status: PipelineRunStatus
  triggered_by: string
  parameters: Record<string, string>
  started_at: string | null
  finished_at: string | null
  duration_seconds: number | null
  failure_detail?: PipelineFailureDetail | null
  /** 目标环境快照：触发时按编排部署节点定死；纯构建 run 为空 */
  environment_ids?: string[]
  /** 是否存在旁路安全/质量告警节点（对齐 Jenkins UNSTABLE） */
  has_warning?: boolean
  /** 旁路告警节点数量 */
  warning_count?: number
  created_at: string
  updated_at: string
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
  /** 归属环境 ID（按应用 × 环境隔离） */
  environment_id?: string
  jenkins_job_name: string
  jenkins_params?: Record<string, string>
  /** 构建引擎：空视为 jenkins（向后兼容）；dag 时表单需原样回传避免引擎被改写 */
  provider?: 'jenkins' | 'native' | 'dag'
  /** native 引擎 Dockerfile 路径（仓库内绝对路径），jenkins 引擎忽略 */
  native_dockerfile_path?: string
  /** native 引擎基础镜像：注入 build-arg BUILD_BASE_IMAGE，Dockerfile 首行须为 FROM ${BUILD_BASE_IMAGE} */
  native_base_image?: string
  /** 绑定的构建凭证 ID 列表（Maven/NPM/Git 私仓），触发构建时挂载为 deps Secret */
  native_build_credential_ids?: string[]
  auto_trigger?: boolean
  auto_trigger_tag?: boolean
  tag_filter?: string
  watch_paths?: string[]
  /** 流水线全局变量（节点 config 以 ${KEY} 插值，触发参数优先级更高）；
   * 缺省表示不修改存量变量（向后兼容），传 {} 即清空 */
  variables?: Record<string, string>
}

/** DAG 节点类型（与后端 model 常量、executors 执行器注册一致） */
export type PipelineNodeType =
  | 'shell'
  | 'git_clone'
  | 'java_compile'
  | 'buildkit'
  | 'murphysec_scan'
  | 'codeql_scan'
  | 'sonarqube_scan'
  | 'argocd_deploy'
  | 'ssh_deploy'
  | 'notify'
  | 'approval'

/** DAG 节点定义（pipeline_nodes 行，画布编排的持久化形态） */
export interface PipelineNodeDef {
  id: string
  pipeline_id: string
  node_name: string
  node_type: PipelineNodeType
  /** 节点类型私有参数，结构由 node_type 决定 */
  config: Record<string, unknown>
  /** 前置节点 node_name 数组；[] 即根节点 */
  depends_on: string[]
  timeout_seconds?: number | null
  position_x?: number | null
  position_y?: number | null
  created_at: string
  updated_at: string
}

/** 编排全量保存请求体：nodes 即画布上的全部节点（后端以请求体为唯一事实源） */
export interface SavePipelineNodesPayload {
  nodes: Array<{
    node_name: string
    node_type: PipelineNodeType
    config: Record<string, unknown>
    depends_on: string[]
    timeout_seconds?: number | null
    position_x?: number | null
    position_y?: number | null
  }>
}

/** DAG 节点运行状态（与后端 NodeStatus* 常量一致） */
export type PipelineNodeRunStatus =
  | 'pending'
  | 'running'
  | 'success'
  | 'warning'
  | 'failed'
  | 'skipped'
  | 'aborted'

/** 运行节点视图：运行时状态行 + 定义侧 depends_on/画布坐标（一次请求初始化运行画布） */
export interface PipelineRunNodeView {
  id: string
  run_id: string
  node_id: string
  node_name: string
  node_type: PipelineNodeType
  config_snapshot: Record<string, unknown>
  status: PipelineNodeRunStatus
  /** K8s Job 名（shell/buildkit）或部署记录 ID（argocd_deploy），日志流定位用 */
  external_ref: string
  started_at: string | null
  finished_at: string | null
  duration_seconds: number | null
  outputs: Record<string, unknown>
  failure_detail?: PipelineFailureDetail | null
  depends_on?: string[] | null
  position_x?: number | null
  position_y?: number | null
}

/** DAG approval 节点的审批单（pipeline_approvals 行） */
export interface PipelineNodeApproval {
  id: string
  run_id: string
  node_run_id: string
  attempt: number
  status: 'pending' | 'approved' | 'rejected' | 'expired'
  approvers: string[]
  approved_by: string | null
  rejected_by: string | null
  comment: string | null
  expires_at: string
  created_at: string
  updated_at: string
}

/** 统一待审批中心使用的 DAG 审批单行（含应用/节点/触发人上下文） */
export interface PipelineApprovalItem extends PipelineNodeApproval {
  application_id: string
  application_name: string
  node_name: string
  triggered_by: string
  run_status: PipelineRunStatus
}
