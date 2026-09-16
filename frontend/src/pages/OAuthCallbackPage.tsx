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
    const userJSON = params.get('user')

    if (errorParam) {
      setError(errorParam)
      return
    }

    const finish = async () => {
      // SSO 会话凭证已在回调响应的 Set-Cookie（HttpOnly）中下发；
      // fragment 只携带展示用用户信息，权限列表随后台 profile 刷新
      if (userJSON) {
        try {
          setAuth(JSON.parse(userJSON))
        } catch {
          /* 用户信息解析失败则完全依赖 profile */
        }
      }
      try {
        const profile = await fetchProfile()
        setAuth(profile.user, profile.permissions)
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
            <Button type="primary" size="small" href="/login">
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
