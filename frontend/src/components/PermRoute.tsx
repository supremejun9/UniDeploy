import { Navigate, Outlet } from 'react-router-dom'
import { Result } from 'antd'
import { useAuthStore } from '../stores/authStore'
import { hasPerm } from '../auth/permissions'

/**
 * 权限路由守卫：按权限键（而非硬编码角色）控制页面可见性，
 * 自定义角色用户看到与其权限匹配的界面。
 */
export default function PermRoute({ perm }: { perm: string }) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  if (!user) {
    return <Navigate to="/login" replace />
  }
  if (!hasPerm(user, permissions, perm)) {
    return (
      <Result
        status="403"
        title="403"
        subTitle="当前账号无权访问该页面"
      />
    )
  }
  return <Outlet />
}
