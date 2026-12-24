import { useEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import {
  CheckOutlined,
  LockOutlined,
  MoonOutlined,
  SafetyCertificateOutlined,
  SunOutlined,
  UserOutlined,
} from '@ant-design/icons'
import { Alert, Button, Checkbox, Divider, Form, Input, Typography, message } from 'antd'
import { login, oauth2LoginURL, fetchPublicConfig } from '../api/auth'
import { extractErrorMessage } from '../api/client'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'
import { fontMono } from '../theme/tokens'

// 登录页特性 chips（品牌叙事区）
const featureChips = ['DAG 流水线编排', '生产审批门禁', 'GitOps 漂移回填', 'DORA 效能度量']

// 品牌区四段交付闭环展示：如实呈现平台核心能力，不伪造运行流水号或在线状态
const DELIVERY_LOOP_STAGES = [
  { step: '01', title: '构建归档', tech: 'BuildKit / CI', tone: 'is-build' },
  { step: '02', title: '变更门禁', tech: 'SLA 审批把关', tone: 'is-gate' },
  { step: '03', title: '编排发布', tech: 'K8s / 主机同步', tone: 'is-deploy' },
  { step: '04', title: '漂移收敛', tech: 'Live → Git 回填', tone: 'is-drift' },
] as const

// 展示版本号：构建时可用 VITE_APP_VERSION 覆盖，默认跟随发布版本
const APP_VERSION = import.meta.env.VITE_APP_VERSION ?? 'v2.6.0'

// 「记住账号」：仅本地记住用户名（会话凭证在 HttpOnly Cookie，无法前端记住）
const REMEMBER_KEY = 'ud-login-username'

/** 只允许站内绝对路径：拒绝 https://…、//evil.com 等跨站/协议相对地址 */
function safeRedirect(target?: string | null): string {
  if (!target || !target.startsWith('/') || target.startsWith('//')) return '/dashboard'
  return target
}

type LoginPhase = 'idle' | 'loading' | 'success'

export default function LoginPage() {
  const navigate = useNavigate()
  const location = useLocation()
  const setAuth = useAuthStore((s) => s.setAuth)
  const resolvedTheme = useThemeStore((s) => s.resolvedMode)
  const setThemeMode = useThemeStore((s) => s.setMode)
  const isDark = resolvedTheme === 'dark'
  const [phase, setPhase] = useState<LoginPhase>('idle')
  const [errorMsg, setErrorMsg] = useState<string | null>(null)
  const [remember, setRemember] = useState(() => !!localStorage.getItem(REMEMBER_KEY))
  const redirectTimerRef = useRef<number | null>(null)

  useEffect(() => {
    document.title = '登录 · UniDeploy'
    return () => {
      if (redirectTimerRef.current !== null) {
        window.clearTimeout(redirectTimerRef.current)
      }
    }
  }, [])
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

  // 401 拦截器跳转时带 expired=1：明确告知被登出的原因，并清理标记避免刷新重复提示
  useEffect(() => {
    const params = new URLSearchParams(window.location.search)
    if (params.get('expired') !== '1') return
    message.warning('登录状态已失效，请重新登录')
    params.delete('expired')
    const qs = params.toString()
    window.history.replaceState({}, '', `/login${qs ? `?${qs}` : ''}`)
  }, [])

  const onFinish = async (values: { username: string; password: string }) => {
    if (phase !== 'idle') return
    setErrorMsg(null)
    setPhase('loading')
    try {
      const result = await login(values.username, values.password)
      // 会话凭证已在响应 Set-Cookie（HttpOnly）中下发，前端只记录用户信息
      setAuth(
        {
          ...result.user,
          is_admin: result.is_admin ?? result.user.is_admin,
          roles: result.roles ?? result.user.roles,
        },
        result.permissions,
      )
      if (remember) localStorage.setItem(REMEMBER_KEY, values.username)
      else localStorage.removeItem(REMEMBER_KEY)
      setPhase('success')
      // 优先取 401 拦截器保留的 redirect，其次路由 state，最后回仪表盘
      const redirectParam = new URLSearchParams(window.location.search).get('redirect')
      const from = safeRedirect(
        redirectParam ?? (location.state as { from?: string } | null)?.from,
      )
      // 短暂呈现「登录成功」状态再进入控制台
      redirectTimerRef.current = window.setTimeout(() => navigate(from, { replace: true }), 500)
    } catch (error) {
      setErrorMsg(extractErrorMessage(error))
      setPhase('idle')
    }
  }

  return (
    <div className="login-root">
      {/* 左侧品牌叙事区：深色科技感面板（窄屏自动收起为紧凑顶栏） */}
      <div className="login-brand">
        <div className="login-brand-header">
          <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
            <span className="ud-brand-mark">U</span>
            <div style={{ display: 'flex', flexDirection: 'column', lineHeight: 1.2 }}>
              <span style={{ fontWeight: 700, color: 'var(--ud-on-brand)', letterSpacing: 0.8 }}>UniDeploy</span>
              <span
                style={{
                  fontSize: 11,
                  color: 'rgba(255,255,255,0.55)',
                  fontFamily: fontMono,
                  letterSpacing: 1.8,
                  textTransform: 'uppercase',
                }}
              >
                Cloud Native CD
              </span>
            </div>
          </div>
          <span className="login-version login-version-mobile">{APP_VERSION}</span>
        </div>

        <div className="login-brand-body">
          {/* 真实交付闭环能力卡 */}
          <div className="login-loop-card">
            <div className="login-pipeline-head">
              <span className="login-pipeline-id">DELIVERY CLOSED-LOOP</span>
              <span className="login-pipeline-badge">GitOps · 全链路可追溯</span>
            </div>
            <div className="login-loop-grid">
              {DELIVERY_LOOP_STAGES.map((s) => (
                <div key={s.step} className={`login-loop-step ${s.tone}`}>
                  <span className="login-loop-num">{s.step}</span>
                  <div className="login-loop-copy">
                    <strong>{s.title}</strong>
                    <small>{s.tech}</small>
                  </div>
                </div>
              ))}
            </div>
          </div>

          <div>
            <Typography.Title level={2} className="login-brand-title" style={{ lineHeight: 1.28, marginBottom: 10 }}>
              让每一次发布
              <br />
              <span className="login-slogan-accent">优雅且可控</span>
            </Typography.Title>
            <Typography.Text type="secondary" style={{ fontSize: 12.5, lineHeight: 1.65, display: 'block' }}>
              整合 Kubernetes、ArgoCD、BuildKit 与主机编排，提供从构建归档、生产门禁到漂移回填的云原生交付闭环。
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
          <div className="login-security-meta">
            <SafetyCertificateOutlined />
            <span>HttpOnly 会话保护 · RBAC 细粒度鉴权</span>
          </div>
          <span className="login-version">{APP_VERSION}</span>
        </div>
      </div>

      {/* 右侧表单区：跟随浅/暗主题 */}
      <div className="login-panel">
        <div className="login-theme-bar">
          <Button
            type="text"
            size="small"
            data-testid="login-theme-toggle"
            aria-label={isDark ? '切换为浅色主题' : '切换为暗色主题'}
            icon={isDark ? <SunOutlined /> : <MoonOutlined />}
            onClick={() => setThemeMode(isDark ? 'light' : 'dark')}
            className="login-theme-btn"
          >
            {isDark ? '浅色模式' : '暗色模式'}
          </Button>
        </div>

        <div className="login-form-col">
          <div style={{ marginBottom: 24 }}>
            <Typography.Title level={3} style={{ marginBottom: 6 }}>
              控制台登录
            </Typography.Title>
            <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
              请输入您的账号凭证进入 UniDeploy 工作台
            </Typography.Text>
          </div>

          {errorMsg && (
            <Alert
              type="error"
              showIcon
              closable
              onClose={() => setErrorMsg(null)}
              message={errorMsg}
              className="login-error-alert"
            />
          )}

          <Form
            form={form}
            layout="vertical"
            onFinish={onFinish}
            onValuesChange={() => {
              if (errorMsg) setErrorMsg(null)
            }}
            size="large"
            className="login-form"
            requiredMark={false}
          >
            <Form.Item
              name="username"
              label={<span className="login-field-label">账号</span>}
              rules={[{ required: true, message: '请输入用户名' }]}
            >
              <Input
                prefix={<UserOutlined />}
                placeholder="用户名"
                autoComplete="username"
                autoFocus
              />
            </Form.Item>
            <Form.Item
              name="password"
              label={<span className="login-field-label">密码</span>}
              rules={[{ required: true, message: '请输入密码' }]}
            >
              <Input.Password
                prefix={<LockOutlined />}
                placeholder="密码"
                autoComplete="current-password"
              />
            </Form.Item>
            <Form.Item style={{ marginBottom: 20 }}>
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                <Checkbox checked={remember} onChange={(e) => setRemember(e.target.checked)}>
                  <span style={{ fontSize: 12 }}>记住账号</span>
                </Checkbox>
                <span style={{ fontSize: 11.5, color: 'var(--ud-text-tertiary)' }}>仅记住本机用户名</span>
              </div>
            </Form.Item>
            <Form.Item style={{ marginBottom: 12 }}>
              <Button
                type="primary"
                htmlType="submit"
                block
                loading={phase === 'loading'}
                disabled={phase !== 'idle'}
                className={`login-submit-btn ${phase === 'success' ? 'login-submit-success' : 'ud-primary-btn'}`}
              >
                {phase === 'loading' ? (
                  '正在验证身份...'
                ) : phase === 'success' ? (
                  <>
                    <CheckOutlined /> 登录成功，正在进入控制台
                  </>
                ) : (
                  '登 录'
                )}
              </Button>
            </Form.Item>
          </Form>

          {publicConfig?.oauth2_enabled && (
            <>
              <Divider plain style={{ margin: '12px 0' }}>
                <span style={{ fontSize: 12, color: 'var(--ud-text-tertiary)' }}>或使用企业身份认证</span>
              </Divider>
              <Button block href={oauth2LoginURL} className="login-sso-btn">
                企业 SSO 登录
              </Button>
            </>
          )}

          <div
            style={{
              textAlign: 'center',
              fontSize: 12,
              color: 'var(--ud-text-tertiary)',
              marginTop: 36,
            }}
          >
            UniDeploy Cloud Native Delivery Platform
          </div>
        </div>
      </div>
    </div>
  )
}
