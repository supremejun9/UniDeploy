import type { AuthUser } from '../types/auth'

// 权限键与后端 model.AllPermissions 对齐（<模块>:<动作>）
export const PERM = {
  ApplicationsView: 'applications:view',
  ApplicationsCreate: 'applications:create',
  ApplicationsEdit: 'applications:edit',
  ApplicationsDelete: 'applications:delete',
  EnvironmentsView: 'environments:view',
  EnvironmentsManage: 'environments:manage',
  DeploymentsView: 'deployments:view',
  DeploymentsCreate: 'deployments:create',
  DeploymentsRollback: 'deployments:rollback',
  ApprovalsView: 'approvals:view',
  ApprovalsApprove: 'approvals:approve',
  ApprovalsReject: 'approvals:reject',
  PipelinesView: 'pipelines:view',
  PipelinesTrigger: 'pipelines:trigger',
  PipelinesConfigure: 'pipelines:configure',
  UsersView: 'users:view',
  UsersManage: 'users:manage',
  SettingsView: 'settings:view',
  SettingsManage: 'settings:manage',
  ArtifactsView: 'artifacts:view',
  ArtifactsUpload: 'artifacts:upload',
  ArtifactsDelete: 'artifacts:delete',
  PodsLogs: 'pods:logs',
  PodsExec: 'pods:exec',
} as const

// 内置角色权限映射（与后端 model.BuiltinPermissions 保持一致；
// 仅当后端未返回 permissions（旧版本后端）时回退使用）
const ALL_PERMS = Object.values(PERM)

const BUILTIN_ROLE_PERMISSIONS: Record<string, string[]> = {
  admin: ALL_PERMS,
  ops: [
    PERM.ApplicationsView, PERM.ApplicationsCreate, PERM.ApplicationsEdit, PERM.ApplicationsDelete,
    PERM.EnvironmentsView, PERM.EnvironmentsManage,
    PERM.DeploymentsView, PERM.DeploymentsCreate, PERM.DeploymentsRollback,
    PERM.ApprovalsView, PERM.ApprovalsApprove, PERM.ApprovalsReject,
    PERM.PipelinesView, PERM.PipelinesTrigger, PERM.PipelinesConfigure,
    PERM.UsersView,
    PERM.SettingsView,
    PERM.ArtifactsView, PERM.ArtifactsUpload, PERM.ArtifactsDelete,
    PERM.PodsLogs, PERM.PodsExec,
  ],
  developer: [
    PERM.ApplicationsView, PERM.ApplicationsCreate, PERM.ApplicationsEdit,
    PERM.EnvironmentsView,
    PERM.DeploymentsView, PERM.DeploymentsCreate, PERM.DeploymentsRollback,
    PERM.ApprovalsView,
    PERM.PipelinesView, PERM.PipelinesTrigger,
    PERM.ArtifactsView,
  ],
  qa: [
    PERM.ApplicationsView,
    PERM.EnvironmentsView,
    PERM.DeploymentsView, PERM.DeploymentsCreate, PERM.DeploymentsRollback,
    PERM.ApprovalsView,
    PERM.PipelinesView, PERM.PipelinesTrigger,
    PERM.ArtifactsView,
    PERM.PodsLogs,
  ],
}

/**
 * 管理员判定：优先用后端下发的有效角色标记 is_admin（兼容多角色与自定义管理员角色），
 * 旧会话/测试数据缺该字段时回退内置主角色名 admin。
 */
export function isAdminUser(user: AuthUser | null | undefined): boolean {
  if (!user) return false
  if (typeof user.is_admin === 'boolean') return user.is_admin
  return user.role === 'admin'
}

/**
 * 运维或管理员判定：有效角色含 admin 或 ops（兼容多角色；旧会话缺 roles 时回退主角色名）。
 */
export function isOpsOrAdminUser(user: AuthUser | null | undefined): boolean {
  if (!user) return false
  if (isAdminUser(user)) return true
  if (Array.isArray(user.roles) && user.roles.length > 0) {
    return user.roles.includes('ops') || user.roles.includes('admin')
  }
  return user.role === 'ops'
}

/**
 * 计算用户有效权限集合：
 * 优先使用后端返回的 permissions（含显式空数组 [] 表示零权限），
 * 仅在缺失（null / undefined，如旧会话）时回退内置角色映射。
 */
export function effectivePermissions(user: AuthUser | null | undefined, stored: string[] | null | undefined): string[] {
  if (Array.isArray(stored)) return stored
  if (user) return BUILTIN_ROLE_PERMISSIONS[user.role] ?? BUILTIN_ROLE_PERMISSIONS.developer
  return []
}

/** 判断用户是否拥有指定权限（按钮级显隐统一入口） */
export function hasPerm(user: AuthUser | null | undefined, stored: string[] | null | undefined, perm: string): boolean {
  return effectivePermissions(user, stored).includes(perm)
}

/** 判断用户是否拥有任一权限 */
export function hasAnyPerm(user: AuthUser | null | undefined, stored: string[] | null | undefined, perms: string[]): boolean {
  const owned = new Set(effectivePermissions(user, stored))
  return perms.some((p) => owned.has(p))
}
