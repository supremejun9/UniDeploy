import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Alert, Button, Spin } from 'antd'
import { fetchProfile } from '../api/auth'
import { useAuthStore } from '../stores/authStore'

export default function OAuthCallbackPage() {
  const navigate = useNavigate()
  const setAuth = useAuthStore((s) => s.setAuth)
  const [error, setError] = useState<string | null>(null)
  const handled = useRef(false)

  useEffect(() => {
    if (handled.current) return
    handled.current = true

    const params = new URLSearchParams(window.location.hash.replace(/^#/, ''))
    const errorParam = params.get('error')
    if (window.location.hash) {
      window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search)
    }

    if (errorParam) {
      setError(errorParam)
      return
    }

    const finish = async () => {
      // SSO 会话凭证已在回调响应的 Set-Cookie（HttpOnly）中下发，用户与权限一律读 profile
      try {
        const profile = await fetchProfile()
        setAuth(
          {
            ...profile.user,
            is_admin: profile.is_admin ?? profile.user.is_admin,
            roles: profile.roles ?? profile.user.roles,
          },
          profile.permissions,
        )
        navigate('/dashboard', { replace: true })
      } catch {
        setError('登录成功但获取用户信息失败，请重试')
      }
    }
    void finish()
  }, [navigate, setAuth])

  if (error) {
    return (
      <div
        style={{
          minHeight: '100vh',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
        }}
      >
        <Alert
          type="error"
          showIcon
          message="SSO 登录失败"
          description={error}
          action={
            <Button type="primary" size="small" onClick={() => navigate('/login')}>
              返回登录
            </Button>
          }
        />
      </div>
    )
  }

  return (
    <div
      style={{
        minHeight: '100vh',
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'center',
        justifyContent: 'center',
        gap: 16,
      }}
    >
      <Spin size="large" />
      <span>正在完成 SSO 登录…</span>
    </div>
  )
}
