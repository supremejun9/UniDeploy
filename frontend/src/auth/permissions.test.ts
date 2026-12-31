import { describe, expect, it } from 'vitest'
import { PERM, effectivePermissions, hasPerm, isAdminUser, isOpsOrAdminUser } from './permissions'
import type { AuthUser } from '../types/auth'

const user = (partial: Partial<AuthUser>): AuthUser => ({
  id: 'u1',
  username: 'alice',
  email: '',
  role: 'developer',
  ...partial,
})

describe('isAdminUser 有效管理员判定', () => {
  it('优先采用后端 is_admin（兼容多角色/自定义管理员角色）', () => {
    expect(isAdminUser(user({ role: 'developer', is_admin: true }))).toBe(true)
    expect(isAdminUser(user({ role: 'admin', is_admin: false }))).toBe(false)
  })

  it('旧会话缺 is_admin 时回退主角色名 admin', () => {
    expect(isAdminUser(user({ role: 'admin' }))).toBe(true)
    expect(isAdminUser(user({ role: 'ops' }))).toBe(false)
    expect(isAdminUser(null)).toBe(false)
  })
})

describe('isOpsOrAdminUser 运维或管理员判定', () => {
  it('管理员与运维角色均返回 true，支持多角色并集', () => {
    expect(isOpsOrAdminUser(user({ role: 'admin' }))).toBe(true)
    expect(isOpsOrAdminUser(user({ role: 'ops' }))).toBe(true)
    expect(isOpsOrAdminUser(user({ role: 'developer', roles: ['developer', 'ops'] }))).toBe(true)
    expect(isOpsOrAdminUser(user({ role: 'developer', is_admin: true }))).toBe(true)
  })

  it('仅开发角色或空用户返回 false', () => {
    expect(isOpsOrAdminUser(user({ role: 'developer' }))).toBe(false)
    expect(isOpsOrAdminUser(user({ role: 'developer', roles: ['developer'] }))).toBe(false)
    expect(isOpsOrAdminUser(null)).toBe(false)
  })
})

describe('hasPerm / effectivePermissions 权限键判定', () => {
  it('后端下发 permissions 优先于内置角色映射', () => {
    const u = user({ role: 'developer' })
    expect(effectivePermissions(u, ['custom:perm'])).toEqual(['custom:perm'])
    expect(hasPerm(u, ['custom:perm'], 'custom:perm')).toBe(true)
    expect(hasPerm(u, ['custom:perm'], PERM.PipelinesTrigger)).toBe(false)
  })

  it('旧会话 permissions 为 null/undefined 时回退内置角色权限；显式空数组表示零权限', () => {
    expect(hasPerm(user({ role: 'developer' }), null, PERM.PipelinesTrigger)).toBe(true)
    expect(hasPerm(user({ role: 'developer' }), null, PERM.ApprovalsApprove)).toBe(false)
    expect(hasPerm(user({ role: 'ops' }), undefined, PERM.ApprovalsApprove)).toBe(true)
    // 后端显式下发 []（零权限自定义角色/全部收权）不得回退内置角色
    expect(effectivePermissions(user({ role: 'admin' }), [])).toEqual([])
    expect(hasPerm(user({ role: 'ops' }), [], PERM.ApprovalsApprove)).toBe(false)
  })
})
