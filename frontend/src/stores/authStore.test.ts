import { beforeEach, describe, expect, it } from 'vitest'
import { useAuthStore } from './authStore'
import { effectivePermissions, hasAnyPerm, hasPerm } from '../auth/permissions'
import { PERM } from '../auth/permissions'

const admin = { id: 'u1', username: 'root', email: 'r@a.b', role: 'admin' as const }
const developer = { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' as const }

describe('authStore', () => {
  beforeEach(() => {
    useAuthStore.getState().logout()
  })

  it('setAuth 写入用户/权限，logout 全部清空', () => {
    useAuthStore.getState().setAuth(developer, [PERM.ApplicationsView])
    expect(useAuthStore.getState().user?.username).toBe('dev')
    expect(useAuthStore.getState().permissions).toEqual([PERM.ApplicationsView])

    useAuthStore.getState().logout()
    expect(useAuthStore.getState().user).toBeNull()
    expect(useAuthStore.getState().permissions).toBeNull()
  })

  it('会话持久化在 sessionStorage（凭证在 HttpOnly Cookie，前端不落任何 token）', () => {
    useAuthStore.getState().setAuth(admin)
    const raw = sessionStorage.getItem('unideploy-auth') ?? ''
    expect(raw).toBeTruthy()
    expect(raw).not.toContain('token')
    expect(localStorage.getItem('unideploy-auth')).toBeNull()
  })
})

describe('权限回退与判断', () => {
  it('后端未下发 permissions 时按内置角色映射回退', () => {
    // developer 不含 users:manage
    expect(hasPerm(developer, null, PERM.UsersManage)).toBe(false)
    expect(hasPerm(developer, null, PERM.ApplicationsView)).toBe(true)
    // admin 全量
    expect(hasPerm(admin, null, PERM.PodsExec)).toBe(true)
  })

  it('后端下发 permissions 时以服务端为准（自定义角色）', () => {
    const custom = [PERM.ApplicationsView, PERM.PipelinesTrigger]
    expect(hasPerm(developer, custom, PERM.ApplicationsView)).toBe(true)
    expect(hasPerm(developer, custom, PERM.DeploymentsCreate)).toBe(false)
  })

  it('hasAnyPerm 任一命中即通过；无用户时一律拒绝', () => {
    expect(hasAnyPerm(developer, null, [PERM.UsersManage, PERM.ApplicationsView])).toBe(true)
    expect(hasAnyPerm(developer, null, [PERM.UsersManage])).toBe(false)
    expect(hasPerm(null, null, PERM.ApplicationsView)).toBe(false)
    expect(effectivePermissions(null, null)).toEqual([])
  })
})
