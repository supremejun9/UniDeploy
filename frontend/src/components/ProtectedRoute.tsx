import { Navigate, Outlet } from 'react-router-dom'
import { useAuthStore } from '../stores/authStore'

export default function ProtectedRoute() {
  // 登录态以用户信息是否在（会话凭证在 HttpOnly Cookie 中，无法直接探测）
  const user = useAuthStore((s) => s.user)
  if (!user) {
    return <Navigate to="/login" replace />
  }
  return <Outlet />
}
