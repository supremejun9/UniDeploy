import { useEffect, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { LockOutlined, UserOutlined } from '@ant-design/icons'
import { Button, Checkbox, Divider, Form, Input, Typography, message } from 'antd'
import { login, oauth2LoginURL, fetchPublicConfig } from '../api/auth'
import { extractErrorMessage } from '../api/client'
import { useAuthStore } from '../stores/authStore'

// 登录页特性 chips（品牌叙事区）
const featureChips = ['灰度发布', '一键回滚', 'DORA 度量']

// 「记住登录状态」：仅本地记住用户名（会话凭证在 HttpOnly Cookie，无法前端记住）
const REMEMBER_KEY = 'ud-login-username'

// 品牌区 DAG 拓扑示意卡：clone → buildkit → argocd 流转
const pipelineStages = [
  { name: 'clone', cls: 'login-stage' },
  { name: 'buildkit', cls: 'login-stage login-stage-active' },
  { name: 'argocd', cls: 'login-stage login-stage-downstream' },
]

type LoginPhase = 'idle' | 'loading' | 'success'

export default function LoginPage() {
  const navigate = useNavigate()
  const location = useLocation()
  const setAuth = useAuthStore((s) => s.setAuth)
  const [phase, setPhase] = useState<LoginPhase>('idle')
  const [remember, setRemember] = useState(() => !!localStorage.getItem(REMEMBER_KEY))
  const [form] = Form.useForm()

  const { data: publicConfig } = useQuery({
    queryKey: ['public-config'],
    queryFn: fetchPublicConfig,
  })

  // 记住的用户名回填登录框
  useEffect(() => {
    const saved = localStorage.getItem(REMEMBER_KEY)
    if (saved) form.setFieldsValue({ username: saved })
  }, [form])

  const onFinish = async (values: { username: string; password: string }) => {
    setPhase('loading')
    try {
      const result = await login(values.username, values.password)
      // 会话凭证已在响应 Set-Cookie（HttpOnly）中下发，前端只记录用户信息
      setAuth(result.user, result.permissions)
      if (remember) localStorage.setItem(REMEMBER_KEY, values.username)
      else localStorage.removeItem(REMEMBER_KEY)
      setPhase('success')
      // 优先取 401 拦截器保留的 redirect，其次路由 state，最后回仪表盘
      const redirectParam = new URLSearchParams(window.location.search).get('redirect')
      const from =
        redirectParam ?? (location.state as { from?: string } | null)?.from ?? '/dashboard'
      // 短暂呈现「登录成功」状态再进入控制台
      window.setTimeout(() => navigate(from, { replace: true }), 600)
    } catch (error) {
      message.error(extractErrorMessage(error))
      setPhase('idle')
    }
  }

  return (
    <div className="login-root">
      {/* 左侧品牌叙事区：深色科技感面板 */}
      <div className="login-brand">
        <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
          <span className="ud-brand-mark">U</span>
          <div style={{ display: 'flex', flexDirection: 'column', lineHeight: 1.2 }}>
            <span style={{ fontWeight: 700, color: '#fff', letterSpacing: 1 }}>UniDeploy</span>
            <span
              style={{
                fontSize: 10,
                color: 'rgba(255,255,255,0.4)',
                fontFamily: "'JetBrains Mono', 'SF Mono', Consolas, monospace",
                letterSpacing: 2,
                textTransform: 'uppercase',
              }}
            >
              Cloud Native CD
            </span>
          </div>
        </div>

        <div style={{ margin: 'auto 0', display: 'flex', flexDirection: 'column', gap: 24 }}>
          {/* 浮动 DAG 拓扑示意卡 */}
          <div className="login-pipeline-card">
            <div className="login-pipeline-head">
              <span className="login-pipeline-id">DAG Pipeline #1024</span>
              <span className="login-pipeline-badge">● Running</span>
            </div>
            <div className="login-pipeline-flow">
              {pipelineStages.map((s, i) => (
                <span key={s.name} style={{ display: 'inline-flex', alignItems: 'center', gap: 12 }}>
                  {i > 0 && <span className="login-pipeline-arrow">➔</span>}
                  <span className={s.cls}>{s.name}</span>
                </span>
              ))}
            </div>
          </div>

          <div>
            <Typography.Title level={2} className="login-brand-title" style={{ lineHeight: 1.3, marginBottom: 8 }}>
              让每一次发布
              <br />
              <span className="login-slogan-accent">优雅且可控</span>
            </Typography.Title>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              整合 Kubernetes、ArgoCD 与 Jenkins 全链路，提供云原生应用全生命周期自动化部署管控。
            </Typography.Text>
          </div>

          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }}>
            {featureChips.map((chip) => (
              <span key={chip} className="ud-chip">
                {chip}
              </span>
            ))}
          </div>
        </div>

        <div className="login-footer">
          <div className="login-status">
            <span className="login-status-dot" aria-hidden="true" />
            all systems operational
          </div>
          <span className="login-version">v2.6.0</span>
        </div>
      </div>

      {/* 右侧表单区：纯白 */}
      <div className="login-panel">
        <div className="login-form-col">
          <div style={{ marginBottom: 24 }}>
            <Typography.Title level={3} style={{ marginBottom: 4 }}>
              控制台登录
            </Typography.Title>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              请输入您的凭证进入 UniDeploy 工作台
            </Typography.Text>
          </div>

          <Form
            form={form}
            layout="vertical"
            onFinish={onFinish}
            size="large"
            className="login-form"
            requiredMark={false}
          >
            <Form.Item
              name="username"
              label={<span className="login-field-label">账号 / Username</span>}
              rules={[{ required: true, message: '请输入用户名' }]}
            >
              <Input prefix={<UserOutlined />} placeholder="用户名" autoComplete="username" />
            </Form.Item>
            <Form.Item
              name="password"
              label={<span className="login-field-label">密码 / Password</span>}
              rules={[{ required: true, message: '请输入密码' }]}
            >
              <Input.Password
                prefix={<LockOutlined />}
                placeholder="密码"
                autoComplete="current-password"
              />
            </Form.Item>
            <Form.Item style={{ marginBottom: 20 }}>
              <Checkbox checked={remember} onChange={(e) => setRemember(e.target.checked)}>
                <span style={{ fontSize: 12 }}>记住登录状态</span>
              </Checkbox>
            </Form.Item>
            <Form.Item style={{ marginBottom: 12 }}>
              <Button
                type="primary"
                htmlType="submit"
                block
                loading={phase === 'loading'}
                disabled={phase !== 'idle'}
                className={phase === 'success' ? 'login-submit-success' : 'ud-gradient-btn'}
              >
                {phase === 'loading' ? '正在验证身份...' : phase === 'success' ? '✓ 登录成功，正在进入控制台' : '登 录'}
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

          <div
            style={{
              textAlign: 'center',
              fontSize: 11,
              color: 'rgba(0,0,0,0.4)',
              marginTop: 40,
            }}
          >
            UniDeploy Cloud Native Management Platform
          </div>
        </div>
      </div>
    </div>
  )
}
