import type { ActionPermission, ApplicationEnvPermissions } from '../types/application'

export type EnvPermissionActionKey =
  | 'deploy'
  | 'rollback'
  | 'edit_config'
  | 'restart'
  | 'scale'
  | 'unbind'
  | 'recreate_pod'
  | 'pod_logs'
  | 'pod_exec'

export interface ResolvedActionPermission {
  allowed: boolean
  reason: string
}

/**
 * 统一解析后端 /v1/applications/:id/permissions?environment_id=... 返回的环境级动作权限：
 * - 兼容顶层字段（perms.deploy）与 actions 映射（perms.actions.deploy）两种返回形态；
 * - 若后端尚未返回该动作字段或接口未返回，回退前端本地基础权限判定。
 */
export function resolveEnvActionPermission(
  perms: ApplicationEnvPermissions | undefined,
  action: EnvPermissionActionKey,
  fallbackAllowed: boolean,
  fallbackReason: string,
): ResolvedActionPermission {
  const fromMap = perms?.actions?.[action]
  const fromTop = perms?.[action] as ActionPermission | undefined
  const entry = fromTop ?? fromMap
  if (entry && typeof entry.allowed === 'boolean') {
    return {
      allowed: entry.allowed,
      reason: entry.reason || fallbackReason,
    }
  }
  return {
    allowed: fallbackAllowed,
    reason: fallbackReason,
  }
}
