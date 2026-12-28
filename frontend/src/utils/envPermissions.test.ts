import { describe, expect, it } from 'vitest'
import { resolveEnvActionPermission } from './envPermissions'
import type { ApplicationEnvPermissions } from '../types/application'

describe('resolveEnvActionPermission', () => {
  it('正确解析后端真实扁平权限矩阵字段（含 recreate_pod -> can_delete_pod 映射）', () => {
    const flatPerms: ApplicationEnvPermissions = {
      effective_role: 'member',
      is_frozen: true,
      freeze_reason: '双十一封网',
      can_deploy: false,
      deploy_reason: '当前环境处于变更封网期',
      can_edit_config: true,
      can_restart: false,
      restart_reason: '仅负责人可重启',
      can_scale: false,
      scale_reason: '生产环境禁止休眠',
      can_rollback: true,
      can_unbind: false,
      unbind_reason: '仅管理员或负责人可解绑',
      can_delete_pod: false,
      delete_pod_reason: '生产环境禁止重建 Pod',
      can_pod_logs: true,
      can_pod_exec: false,
      pod_exec_reason: '无终端登录权限',
    }

    expect(resolveEnvActionPermission(flatPerms, 'deploy', true, 'fallback')).toEqual({
      allowed: false,
      reason: '当前环境处于变更封网期',
    })
    expect(resolveEnvActionPermission(flatPerms, 'edit_config', false, 'fallback')).toEqual({
      allowed: true,
      reason: 'fallback',
    })
    expect(resolveEnvActionPermission(flatPerms, 'restart', true, 'fallback')).toEqual({
      allowed: false,
      reason: '仅负责人可重启',
    })
    expect(resolveEnvActionPermission(flatPerms, 'scale', true, 'fallback')).toEqual({
      allowed: false,
      reason: '生产环境禁止休眠',
    })
    expect(resolveEnvActionPermission(flatPerms, 'rollback', false, 'fallback')).toEqual({
      allowed: true,
      reason: 'fallback',
    })
    expect(resolveEnvActionPermission(flatPerms, 'unbind', true, 'fallback')).toEqual({
      allowed: false,
      reason: '仅管理员或负责人可解绑',
    })
    expect(resolveEnvActionPermission(flatPerms, 'recreate_pod', true, 'fallback')).toEqual({
      allowed: false,
      reason: '生产环境禁止重建 Pod',
    })
    expect(resolveEnvActionPermission(flatPerms, 'pod_logs', false, 'fallback')).toEqual({
      allowed: true,
      reason: 'fallback',
    })
    expect(resolveEnvActionPermission(flatPerms, 'pod_exec', true, 'fallback')).toEqual({
      allowed: false,
      reason: '无终端登录权限',
    })
  })

  it('兼容历史嵌套字段与 actions 映射，缺失时回退本地基础权限', () => {
    const legacyPerms: ApplicationEnvPermissions = {
      deploy: { allowed: false, reason: '顶层嵌套拦截' },
      actions: {
        rollback: { allowed: true, reason: '允许回滚' },
      },
    }

    expect(resolveEnvActionPermission(legacyPerms, 'deploy', true, 'fallback')).toEqual({
      allowed: false,
      reason: '顶层嵌套拦截',
    })
    expect(resolveEnvActionPermission(legacyPerms, 'rollback', false, 'fallback')).toEqual({
      allowed: true,
      reason: '允许回滚',
    })
    expect(resolveEnvActionPermission(legacyPerms, 'scale', true, '默认原因')).toEqual({
      allowed: true,
      reason: '默认原因',
    })
    expect(resolveEnvActionPermission(undefined, 'edit_config', false, '无权限')).toEqual({
      allowed: false,
      reason: '无权限',
    })
  })
})
