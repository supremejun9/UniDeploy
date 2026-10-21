import { useLayoutEffect, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { LockOutlined, UserOutlined } from '@ant-design/icons'
import { Alert, Button, Divider, Form, Input, Typography, message } from 'antd'
import { login, oauth2LoginURL, fetchPublicConfig } from '../api/auth'
import { extractErrorMessage } from '../api/client'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'
import HeaderIcon from '../components/ui/HeaderIcon'

// 登录页特性 chips（品牌叙事区）
const featureChips = ['灰度发布', '一键回滚', 'DORA 度量']

export default function LoginPage() {
  const navigate = useNavigate()
  const location = useLocation()
  const setAuth = useAuthStore((s) => s.setAuth)
  const [loading, setLoading] = useState(false)
  const themeMode = useThemeStore((s) => s.mode)
  const toggleTheme = useThemeStore((s) => s.toggle)
  const resetLight = useThemeStore((s) => s.resetLight)
  useLayoutEffect(() => resetLight(), [resetLight])

  const { data: publicConfig } = useQuery({
    queryKey: ['public-config'],
    queryFn: fetchPublicConfig,
  })

  const onFinish = async (values: { username: string; password: string }) => {
    setLoading(true)
    try {
      const result = await login(values.username, values.password)
      // 会话凭证已在响应 Set-Cookie（HttpOnly）中下发，前端只记录用户信息
      setAuth(result.user, result.permissions)
      message.success(`欢迎回来，${result.user.username}`)
      // 优先取 401 拦截器保留的 redirect，其次路由 state，最后回仪表盘
      const redirectParam = new URLSearchParams(window.location.search).get('redirect')
      const from =
        redirectParam ?? (location.state as { from?: string } | null)?.from ?? '/dashboard'
      navigate(from, { replace: true })
    } catch (error) {
      message.error(extractErrorMessage(error))
    } finally {
      setLoading(false)
    }
  }

  return (
    <div
      className="ud-page-bg ud-login-page"
      style={{
        minHeight: '100vh',
        display: 'flex',
        overflow: 'hidden',
      }}
    >
      <div className="ud-header-actions ud-login-actions">
        <Button
          type="text"
          className="ud-header-action"
          aria-label={themeMode === 'light' ? '切换到深色模式' : '切换到浅色模式'}
          title={themeMode === 'light' ? '切换到深色模式' : '切换到浅色模式'}
          icon={<HeaderIcon kind={themeMode === 'light' ? 'moon' : 'sun'} />}
          onClick={toggleTheme}
        />
      </div>
      {/* 左侧品牌叙事区（≥992px 显示） */}
      <div className="login-brand">
        <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
          <span className="ud-brand-mark">U</span>
          <Typography.Title level={4} className="login-wordmark" style={{ margin: 0 }}>
            UniDeploy
          </Typography.Title>
        </div>
        <div>
          <Typography.Title level={2} className="login-brand-title" style={{ lineHeight: 1.35 }}>
            让每一次发布
            <br />
            优雅且可控
          </Typography.Title>
          <Typography.Text type="secondary" style={{ fontSize: 15 }}>
            应用 · 构建 · 审批 · 部署 · 回滚，一站式云原生交付平台
          </Typography.Text>
          <div style={{ marginTop: 16 }}>
            {featureChips.map((chip) => (
              <span key={chip} className="ud-chip">
                ◉ {chip}
              </span>
            ))}
          </div>
        </div>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          © 2026 UniDeploy
        </Typography.Text>
      </div>

      {/* 右侧玻璃表单卡 */}
      <div className="login-panel">
        <div className="ud-glass login-card">
          <div style={{ marginBottom: 20 }}>
            <Typography.Title level={3} style={{ marginBottom: 2 }}>
              欢迎回来
            </Typography.Title>
            <Typography.Text type="secondary">登录你的工作台</Typography.Text>
          </div>
          <Form layout="vertical" onFinish={onFinish} autoComplete="off" size="large">
            <Form.Item name="username" rules={[{ required: true, message: '请输入用户名' }]}>
              <Input prefix={<UserOutlined />} placeholder="用户名" />
            </Form.Item>
            <Form.Item name="password" rules={[{ required: true, message: '请输入密码' }]}>
              <Input.Password prefix={<LockOutlined />} placeholder="密码" />
            </Form.Item>
            <Form.Item style={{ marginBottom: 12 }}>
              <Button
                type="primary"
                htmlType="submit"
                block
                loading={loading}
                className="ud-gradient-btn"
              >
                登 录
              </Button>
            </Form.Item>
          </Form>
          {publicConfig?.oauth2_enabled && (
            <>
              <Divider plain style={{ margin: '8px 0' }}>
                或
              </Divider>
              <Button block href={oauth2LoginURL}>
                企业 SSO（Keycloak）登录
              </Button>
            </>
          )}
          <Alert
            style={{ marginTop: 16 }}
            type="info"
            showIcon
            message="开发环境默认账号 admin / admin123"
          />
        </div>
      </div>
    </div>
  )
}
