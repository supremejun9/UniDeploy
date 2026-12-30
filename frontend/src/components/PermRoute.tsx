import { Navigate, Outlet, useNavigate } from 'react-router-dom'
import { Button, Result } from 'antd'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasAnyPerm, hasPerm, isOpsOrAdminUser } from '../auth/permissions'

/**
 * 权限路由守卫：按权限键（而非硬编码角色）控制页面可见性，
 * 自定义角色用户看到与其权限匹配的界面。
 * perm 与 perms 二选一：perm 为单一权限；perms 为任一命中即放行；
 * opsOrEnvManageOnly 为 true 时额外要求运维/管理员角色或 environments:manage 权限（与侧栏运维专属菜单口径一致）。
 */
export default function PermRoute({
  perm,
  perms,
  opsOrEnvManageOnly = false,
}: {
  perm?: string
  perms?: string[]
  opsOrEnvManageOnly?: boolean
}) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  if (!user) {
    return <Navigate to="/login" replace />
  }
  const baseAllowed = perms
    ? hasAnyPerm(user, permissions, perms)
    : !!perm && hasPerm(user, permissions, perm)
  const opsGateAllowed =
    !opsOrEnvManageOnly ||
    isOpsOrAdminUser(user) ||
    hasPerm(user, permissions, PERM.EnvironmentsManage)
  const allowed = baseAllowed && opsGateAllowed
  if (!allowed) {
    return (
      <Result
        status="403"
        title="403"
        subTitle="当前账号无权访问该页面，如需访问请联系管理员开通对应权限。"
        extra={
          <Button type="primary" onClick={() => navigate('/', { replace: true })}>
            返回首页
          </Button>
        }
      />
    )
  }
  return <Outlet />
}
