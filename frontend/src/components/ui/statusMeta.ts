import type { PillTone } from './StatusPill'

// 状态语义单一口径（spec §3.1）：部署 / 构建 / 审批 / 活动流 / ArgoCD / 环境胶囊
// 全部收敛到本文件，页面不再各自维护 tone 与文案映射。

/** 部署语境状态 → pill tone；approved 归 running（已批准待执行），终态中性色 */
export const STATUS_TONE: Record<string, PillTone> = {
  success: 'success',
  failed: 'error',
  running: 'running',
  pending: 'running',
  pending_approval: 'warning',
  rollback: 'warning',
  rolled_back: 'warning',
  cancelled: 'neutral',
  error: 'error',
  rejected: 'neutral',
  expired: 'neutral',
  approved: 'running',
  aborted: 'warning',
  queued: 'neutral',
}

/** 部署语境默认文案 */
export const STATUS_TEXT: Record<string, string> = {
  success: '成功',
  failed: '失败',
  running: '部署中',
  pending: '等待中',
  pending_approval: '等待审批',
  rollback: '已回滚',
  rolled_back: '已回滚',
  cancelled: '已取消',
  error: '异常',
  rejected: '已拒绝',
  expired: '已过期',
  approved: '已批准',
  aborted: '已中止',
  queued: '排队中',
}

/** 构建语境覆盖文案：全局 running 默认是部署语义，构建记录以此表覆盖 */
export const BUILD_STATUS_TEXT: Record<string, string> = {
  pending: '排队中',
  running: '构建中',
  success: '成功',
  failed: '失败',
  aborted: '已中止',
}

/** 活动流（构建 + 部署混排）文案与 tone */
export const ACTIVITY_STATUS_META: Record<string, { tone: PillTone; text: string }> = {
  success: { tone: 'success', text: '成功' },
  failed: { tone: 'error', text: '失败' },
  aborted: { tone: 'warning', text: '中止' },
  rollback: { tone: 'warning', text: '回滚' },
  rolled_back: { tone: 'warning', text: '已回滚' },
  cancelled: { tone: 'neutral', text: '已取消' },
  error: { tone: 'error', text: '异常' },
  running: { tone: 'running', text: '进行中' },
  pending: { tone: 'running', text: '排队中' },
  pending_approval: { tone: 'warning', text: '待审批' },
  approved: { tone: 'running', text: '已批准' },
  rejected: { tone: 'neutral', text: '已拒绝' },
}

const ARGO_HEALTH_TONE: Record<string, PillTone> = {
  Healthy: 'success',
  Degraded: 'error',
  Progressing: 'running',
  Missing: 'warning',
  Suspended: 'warning',
  Unknown: 'neutral',
}

const ARGO_SYNC_TONE: Record<string, PillTone> = {
  Synced: 'success',
  OutOfSync: 'warning',
  Progressing: 'running',
  Unknown: 'neutral',
}

/** ArgoCD 健康 / 同步状态 → tone；未知名回 neutral，避免误标为进行中 */
export function argoTone(kind: 'health' | 'sync', value?: string | null): PillTone {
  if (!value) return 'neutral'
  return (kind === 'health' ? ARGO_HEALTH_TONE[value] : ARGO_SYNC_TONE[value]) ?? 'neutral'
}

/**
 * 环境胶囊语义：生产与否以 is_production 为准（不再按名称猜 prod）；
 * 非生产环境保留 staging 橙 / dev 蓝的区分，仅作视觉辅助。
 * isProduction 未加载时按非生产处理，避免误报生产红。
 */
export function environmentTone(name: string, isProduction?: boolean): PillTone {
  if (isProduction) return 'error'
  const n = name.toLowerCase()
  if (n.includes('stag')) return 'warning'
  if (n.includes('dev')) return 'running'
  return 'neutral'
}

/** DAG / 构建失败类别中文映射（消灭线上裸露的 "server" / "exec" 等英文枚举） */
export const FAILURE_CATEGORY_TEXT: Record<string, string> = {
  server: '平台服务异常',
  user: '配置或参数错误',
  client: '请求或配置错误',
  params: '参数校验失败',
  validation: '参数校验失败',
  exec: '脚本或构建执行失败',
  build: '构建编译失败',
  deploy: '部署同步失败',
  infra: '基础设施异常',
  network: '网络或连接异常',
  timeout: '执行超时',
  auth: '凭证或鉴权失败',
  permission: '权限不足',
  forbidden: '无权执行操作',
  not_found: '目标资源不存在',
  rejected: '审批已驳回',
  conflict: '状态冲突',
  external: '外部服务异常',
  dependency: '依赖或产物缺失',
  quota: '资源配额不足',
  cancelled: '人工取消',
  aborted: '运行已中止',
}

export function translateFailureCategory(category?: string | null): string {
  if (!category) return ''
  const key = category.trim().toLowerCase()
  return FAILURE_CATEGORY_TEXT[key] ?? category
}

/** SonarQube 质量门禁状态中文映射 */
export const SONAR_QUALITY_GATE_TEXT: Record<string, string> = {
  OK: '通过',
  WARN: '告警',
  ERROR: '未通过',
  NONE: '未配置门禁',
  UNCONFIGURED: '未配置',
  NOT_WAITED: '未等待门禁',
  SKIPPED: '已跳过',
}

export function translateSonarQualityGate(gate?: string | null): string {
  if (!gate) return ''
  const key = gate.trim().toUpperCase()
  return SONAR_QUALITY_GATE_TEXT[key] ?? gate
}

/** 流水线执行引擎统一中文名（消除 Native vs 平台内建构建混用） */
export function formatPipelineProvider(provider?: string | null): string {
  if (provider === 'dag') return 'DAG 编排'
  if (provider === 'native') return '平台内建构建'
  return 'Jenkins'
}
