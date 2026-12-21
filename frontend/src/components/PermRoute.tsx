import { Navigate, Outlet, useNavigate } from 'react-router-dom'
import { Button, Result } from 'antd'
import { useAuthStore } from '../stores/authStore'
import { hasAnyPerm, hasPerm } from '../auth/permissions'

/**
 * 权限路由守卫：按权限键（而非硬编码角色）控制页面可见性，
 * 自定义角色用户看到与其权限匹配的界面。
 * perm 与 perms 二选一：perm 为单一权限；perms 为任一命中即放行。
 */
export default function PermRoute({ perm, perms }: { perm?: string; perms?: string[] }) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  if (!user) {
    return <Navigate to="/login" replace />
  }
  const allowed = perms
    ? hasAnyPerm(user, permissions, perms)
    : !!perm && hasPerm(user, permissions, perm)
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
