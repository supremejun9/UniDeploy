import { type MouseEvent as ReactMouseEvent, useEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import {
  BookOutlined,
  CheckOutlined,
  HomeOutlined,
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

// 视窗顶栏四拍实时节拍轨（与下方光纤彗星脉冲同频）
const RELAY_STEPS = [
  { key: 's1', label: '01 构建', cls: 'is-s1' },
  { key: 's2', label: '02 门禁', cls: 'is-s2' },
  { key: 's3', label: '03 编排', cls: 'is-s3' },
  { key: 's4', label: '04 回填', cls: 'is-s4' },
] as const

const DEFAULT_STAGE_HINT = '悬停节点查看交付链路职责'

const STAGE_HINTS = {
  build: 'BuildKit 容器镜像隔离构建与可追溯制品版本归档',
  gate: '生产环境多级人工审批、SLA 策略准入与发布窗口管控',
  k8s: 'ArgoCD 声明式多集群应用同步与工作负载健康收敛',
  host: '主机集群批次滚动发布、脚本编排与服务探活校验',
  drift: '实时比对集群实态与 Git 清单差异，双向回填收敛漂移',
} as const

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
  const [stageHint, setStageHint] = useState<string>(DEFAULT_STAGE_HINT)
  const redirectTimerRef = useRef<number | null>(null)
  const brandRef = useRef<HTMLDivElement | null>(null)

  const handleBrandMouseMove = (e: ReactMouseEvent<HTMLDivElement>) => {
    const el = brandRef.current
    if (!el) return
    if (typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) {
      return
    }
    const rect = el.getBoundingClientRect()
    if (!rect.width || !rect.height) return
    const x = e.clientX - rect.left
    const y = e.clientY - rect.top
    const nx = (x / rect.width - 0.5) * 2
    const ny = (y / rect.height - 0.5) * 2
    el.style.setProperty('--mx', `${x.toFixed(1)}px`)
    el.style.setProperty('--my', `${y.toFixed(1)}px`)
    el.style.setProperty('--px-card', `${(-nx * 3).toFixed(1)}px`)
    el.style.setProperty('--py-card', `${(-ny * 3).toFixed(1)}px`)
  }

  const handleBrandMouseLeave = () => {
    const el = brandRef.current
    if (!el) return
    el.style.setProperty('--px-card', '0px')
    el.style.setProperty('--py-card', '0px')
  }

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

  // 记住的用户名回填登录框（自动剥离复制粘贴遗留的首尾空格）
  useEffect(() => {
    const saved = localStorage.getItem(REMEMBER_KEY)?.trim()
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
    const cleanUsername = values.username.trim()
    if (cleanUsername !== values.username) {
      form.setFieldsValue({ username: cleanUsername })
    }
    setErrorMsg(null)
    setPhase('loading')
    try {
      const result = await login(cleanUsername, values.password)
      // 会话凭证已在响应 Set-Cookie（HttpOnly）中下发，前端只记录用户信息
      setAuth(
        {
          ...result.user,
          is_admin: result.is_admin ?? result.user.is_admin,
          roles: result.roles ?? result.user.roles,
        },
        result.permissions,
      )
      if (remember) localStorage.setItem(REMEMBER_KEY, cleanUsername)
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
      {/* 左侧深海极光暗夜交互画布：双层 3D 视差 DAG 交付闭环视窗（窄屏自动收起为紧凑顶栏） */}
      <div
        ref={brandRef}
        className="login-brand"
        onMouseMove={handleBrandMouseMove}
        onMouseLeave={handleBrandMouseLeave}
      >
        <div className="login-aurora-tl" aria-hidden="true" />
        <div className="login-aurora-br" aria-hidden="true" />
        <div className="login-star-dots" aria-hidden="true" />
        <div className="login-fine-grid" aria-hidden="true" />
        <div className="login-cursor-spotlight" aria-hidden="true" />

        <div className="login-brand-header login-stagger-1">
          <div className="login-brand-identity">
            <span className="ud-brand-mark">U</span>
            <div className="login-brand-name">
              <span className="login-brand-wordmark">UniDeploy</span>
              <span className="login-brand-sub" style={{ fontFamily: fontMono }}>
                Cloud Native CD
              </span>
            </div>
          </div>
          <span className="login-engine-pill">
            <span className="login-engine-dot" aria-hidden="true" />
            <span>GitOps Closed-Loop</span>
          </span>
          <span className="login-version login-version-mobile">{APP_VERSION}</span>
        </div>

        <div className="login-brand-body">
          {/* 主张置顶：大字标题 + 凝练定位 */}
          <div className="login-hero login-stagger-2">
            <Typography.Title level={2} className="login-brand-title">
              让每一次发布
              <br />
              <span className="login-slogan-accent">优雅且可控</span>
            </Typography.Title>
            <Typography.Text type="secondary" className="login-hero-desc">
              整合 Kubernetes、ArgoCD、BuildKit 与主机编排，提供从制品归档、生产门禁到漂移回填的云原生交付闭环。
            </Typography.Text>
          </div>

          {/* 一体化规整 DAG 闭环拓扑卡（冷石板蓝 + 翡翠绿克制配色，0 误差锁死光纤端口 + 悬停链路职责交互） */}
          <div className="login-showcase-stage login-stagger-3">
            <div className="login-parallax-card login-border-beam">
              <div
                className="login-dag-window"
                onMouseLeave={() => setStageHint(DEFAULT_STAGE_HINT)}
              >
                <div className="login-window-bar">
                  <div className="login-window-title">
                    <svg
                      width="14"
                      height="14"
                      viewBox="0 0 24 24"
                      fill="none"
                      stroke="currentColor"
                      strokeWidth="2"
                      aria-hidden="true"
                    >
                      <circle cx="6" cy="6" r="3" />
                      <circle cx="18" cy="6" r="3" />
                      <circle cx="18" cy="18" r="3" />
                      <path d="M9 6h6" />
                      <path d="M9 6c3 0 3 12 6 12" />
                    </svg>
                    <span>delivery-closed-loop</span>
                  </div>

                  <div className="login-step-rail" aria-hidden="true">
                    {RELAY_STEPS.map((s) => (
                      <span key={s.key} className={`login-step-pill ${s.cls}`}>
                        {s.label}
                      </span>
                    ))}
                  </div>
                </div>

                <div className="login-dag-viewport">
                  <div className="login-dag-stage">
                    <svg
                      viewBox="0 0 446 188"
                      className="login-dag-svg"
                      role="img"
                      aria-label="交付闭环拓扑：构建归档、变更门禁、K8s 与主机编排、漂移自动收敛回填"
                    >
                      {/* 1. 静态暗底光纤轨道 */}
                      <path d="M 124 59 L 154 59" className="login-fiber-base" />
                      <path d="M 280 59 C 295 59, 295 28, 310 28" className="login-fiber-base" />
                      <path d="M 280 59 C 295 59, 295 90, 310 90" className="login-fiber-base" />
                      <path
                        d="M 434 28 Q 443 28 443 38 L 443 149 Q 443 159 434 159"
                        className="login-fiber-base is-bus"
                      />
                      <path
                        d="M 434 90 Q 443 90 443 100 L 443 149 Q 443 159 434 159"
                        className="login-fiber-base is-bus"
                      />
                      <path
                        d="M 186 159 L 76 159 Q 62 159 62 145 L 62 82"
                        className="login-fiber-return-base"
                      />

                      {/* 2. 四拍动态单彗星流光脉冲（冷蓝 → 翡翠绿闭环） */}
                      <path
                        d="M 124 59 L 154 59"
                        pathLength={100}
                        className="login-fiber-comet is-c1"
                      />
                      <path
                        d="M 280 59 C 295 59, 295 28, 310 28"
                        pathLength={100}
                        className="login-fiber-comet is-c2-k8s"
                      />
                      <path
                        d="M 280 59 C 295 59, 295 90, 310 90"
                        pathLength={100}
                        className="login-fiber-comet is-c2-host"
                      />
                      <path
                        d="M 434 28 Q 443 28 443 38 L 443 149 Q 443 159 434 159"
                        pathLength={100}
                        className="login-fiber-comet is-c3"
                      />
                      <path
                        d="M 434 90 Q 443 90 443 100 L 443 149 Q 443 159 434 159"
                        pathLength={100}
                        className="login-fiber-comet is-c3"
                      />
                      <path
                        d="M 186 159 L 76 159 Q 62 159 62 145 L 62 82"
                        pathLength={100}
                        className="login-fiber-comet is-c4"
                      />

                      {/* 3. 精工双环光纤端口（Socket Ports） */}
                      <circle cx="124" cy="59" r="3.3" className="login-socket is-blue" />
                      <circle cx="124" cy="59" r="1.3" fill="#60a5fa" />
                      <circle cx="62" cy="82" r="3.3" className="login-socket is-emerald" />
                      <circle cx="62" cy="82" r="1.3" fill="#34d399" />

                      <circle cx="154" cy="59" r="3.3" className="login-socket is-amber" />
                      <circle cx="154" cy="59" r="1.3" fill="#fbbf24" />
                      <circle cx="280" cy="59" r="3.3" className="login-socket is-amber" />
                      <circle cx="280" cy="59" r="1.3" fill="#fbbf24" />

                      <circle cx="310" cy="28" r="3.3" className="login-socket is-emerald" />
                      <circle cx="310" cy="28" r="1.3" fill="#34d399" />
                      <circle cx="434" cy="28" r="3" className="login-socket is-emerald" />

                      <circle cx="310" cy="90" r="3.3" className="login-socket is-sky" />
                      <circle cx="310" cy="90" r="1.3" fill="#38bdf8" />
                      <circle cx="434" cy="90" r="3" className="login-socket is-sky" />

                      <circle cx="434" cy="159" r="3.3" className="login-socket is-emerald" />
                      <circle cx="434" cy="159" r="1.3" fill="#34d399" />
                      <circle cx="186" cy="159" r="3.3" className="login-socket is-emerald" />
                      <circle cx="186" cy="159" r="1.3" fill="#34d399" />

                      <text x="72" y="149" className="login-return-caption">
                        ↺ GitOps 回填闭环
                      </text>
                    </svg>

                    {/* 节点 01：构建归档 */}
                    <div
                      className="login-dag-node is-n1"
                      onMouseEnter={() => setStageHint(STAGE_HINTS.build)}
                    >
                      <div className="login-node-icon is-blue" aria-hidden="true">
                        <svg width="13.5" height="13.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                          <path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z" />
                          <polyline points="3.27 6.96 12 12.01 20.73 6.96" />
                          <line x1="12" y1="22.08" x2="12" y2="12" />
                        </svg>
                      </div>
                      <div className="login-node-copy">
                        <strong>构建归档</strong>
                        <small>BuildKit / CI</small>
                      </div>
                    </div>

                    {/* 节点 02：变更门禁 */}
                    <div
                      className="login-dag-node is-n2"
                      onMouseEnter={() => setStageHint(STAGE_HINTS.gate)}
                    >
                      <div className="login-node-icon is-amber" aria-hidden="true">
                        <svg width="13.5" height="13.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                          <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
                          <path d="m9 12 2 2 4-4" />
                        </svg>
                      </div>
                      <div className="login-node-copy">
                        <strong>变更门禁</strong>
                        <small>SLA 审批策略</small>
                      </div>
                    </div>

                    {/* 节点 03A：K8s 编排 */}
                    <div
                      className="login-dag-node is-n3-k8s"
                      onMouseEnter={() => setStageHint(STAGE_HINTS.k8s)}
                    >
                      <div className="login-node-icon is-emerald" aria-hidden="true">
                        <svg width="13.5" height="13.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                          <circle cx="12" cy="12" r="3" />
                          <path d="M12 3v6" />
                          <path d="M12 15v6" />
                          <path d="m4.2 7.5 5.2 3" />
                          <path d="m14.6 13.5 5.2 3" />
                        </svg>
                      </div>
                      <div className="login-node-copy">
                        <strong>K8s 编排</strong>
                        <small className="is-emerald-text">ArgoCD 同步</small>
                      </div>
                    </div>

                    {/* 节点 03B：主机同步 */}
                    <div
                      className="login-dag-node is-n3-host"
                      onMouseEnter={() => setStageHint(STAGE_HINTS.host)}
                    >
                      <div className="login-node-icon is-sky" aria-hidden="true">
                        <svg width="13.5" height="13.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                          <rect x="2" y="3" width="20" height="7" rx="2" />
                          <rect x="2" y="14" width="20" height="7" rx="2" />
                          <circle cx="6" cy="6.5" r="1" />
                          <circle cx="6" cy="17.5" r="1" />
                        </svg>
                      </div>
                      <div className="login-node-copy">
                        <strong>主机同步</strong>
                        <small>批次滚动编排</small>
                      </div>
                    </div>

                    {/* 节点 04：收拢在卡片右下网格内的翡翠绿漂移自动收敛节点 */}
                    <div
                      className="login-dag-node is-n4-drift"
                      onMouseEnter={() => setStageHint(STAGE_HINTS.drift)}
                    >
                      <div className="login-node-icon is-emerald" aria-hidden="true">
                        <svg width="13.5" height="13.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                          <path d="M17 2l4 4-4 4" />
                          <path d="M3 11v-1a4 4 0 0 1 4-4h14" />
                          <path d="M7 22l-4-4 4-4" />
                          <path d="M21 13v1a4 4 0 0 1-4 4H3" />
                        </svg>
                      </div>
                      <div className="login-node-copy is-flex-1">
                        <strong>漂移自动收敛</strong>
                        <small>实态巡检与声明清单回填</small>
                      </div>
                      <span className="login-drift-tag">Live → Git</span>
                    </div>
                  </div>
                </div>

                {/* 底栏：左侧能力锚点 + 右侧悬停动态职责说明 */}
                <div className="login-window-foot">
                  <div className="login-foot-metrics">
                    <span className="login-foot-metric">
                      <i className="is-blue" aria-hidden="true" />
                      DAG 编排
                    </span>
                    <span className="login-foot-sep" aria-hidden="true">
                      ·
                    </span>
                    <span className="login-foot-metric">
                      <i className="is-emerald" aria-hidden="true" />
                      DORA 效能度量
                    </span>
                  </div>
                  <span className="login-foot-hint">{stageHint}</span>
                </div>
              </div>
            </div>
          </div>
        </div>

        <div className="login-footer login-stagger-4">
          <div className="login-security-meta">
            <SafetyCertificateOutlined />
            <span>HttpOnly 会话保护 · RBAC 细粒度鉴权</span>
          </div>
          <span className="login-version-badge">{APP_VERSION}</span>
        </div>
      </div>

      {/* 右侧表单区（46%）：对称底栏收口 + 右下分段式浅/暗主题切换器 */}
      <div className="login-panel">
        <div className="login-panel-ambient" aria-hidden="true" />
        <div
          className="login-panel-top-spacer"
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'flex-end',
            gap: 6,
            width: '100%',
            padding: '16px 24px 0',
          }}
        >
          <Button
            type="text"
            size="small"
            data-testid="login-home-link"
            icon={<HomeOutlined />}
            onClick={() => navigate('/home')}
            style={{ color: 'var(--ud-text-secondary)', fontSize: 12.5 }}
          >
            产品主页
          </Button>
          <Button
            type="text"
            size="small"
            data-testid="login-docs-link"
            icon={<BookOutlined />}
            onClick={() => navigate('/docs')}
            style={{ color: 'var(--ud-text-secondary)', fontSize: 12.5 }}
          >
            使用文档
          </Button>
        </div>

        <div className="login-form-col login-stagger-2">
          <div className="login-form-head">
            <div className="login-console-badge">
              <span className="login-console-dot" aria-hidden="true" />
              <span>CONSOLE ACCESS</span>
            </div>
            <Typography.Title level={3} className="login-form-title">
              控制台登录
            </Typography.Title>
            <Typography.Text type="secondary" className="login-form-subtitle">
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
              rules={[{ required: true, whitespace: true, message: '请输入用户名' }]}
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
            <Form.Item style={{ marginBottom: 22 }}>
              <div className="login-remember-row">
                <Checkbox checked={remember} onChange={(e) => setRemember(e.target.checked)}>
                  <span style={{ fontSize: 12.5 }}>记住账号</span>
                </Checkbox>
                <span className="login-session-hint">仅填充本机用户名，不保存凭据</span>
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
                  <span className="login-submit-inner">
                    <span>登 录</span>
                    <svg
                      className="login-btn-arrow"
                      width="15"
                      height="15"
                      viewBox="0 0 24 24"
                      fill="none"
                      stroke="currentColor"
                      strokeWidth="2"
                      aria-hidden="true"
                    >
                      <path d="M5 12h14" />
                      <path d="m12 5 7 7-7 7" />
                    </svg>
                  </span>
                )}
              </Button>
            </Form.Item>
          </Form>

          {publicConfig?.oauth2_enabled && (
            <>
              <Divider plain style={{ margin: '16px 0 14px' }}>
                <span style={{ fontSize: 12, color: 'var(--ud-text-tertiary)' }}>或使用企业身份认证</span>
              </Divider>
              <Button block href={oauth2LoginURL} className="login-sso-btn">
                企业 SSO 登录
              </Button>
            </>
          )}
        </div>

        <footer className="login-panel-footer">
          <span className="login-platform-name">UniDeploy Cloud Native Delivery Platform</span>

          <div className="login-theme-segmented" role="group" aria-label="主题模式切换">
            <button
              type="button"
              data-testid={isDark ? 'login-theme-toggle' : undefined}
              aria-pressed={!isDark}
              aria-label="切换为浅色主题"
              onClick={() => setThemeMode('light')}
              className={`login-theme-seg-btn ${!isDark ? 'is-active' : ''}`}
            >
              <SunOutlined />
              <span>浅色</span>
            </button>
            <button
              type="button"
              data-testid={!isDark ? 'login-theme-toggle' : undefined}
              aria-pressed={isDark}
              aria-label="切换为暗色主题"
              onClick={() => setThemeMode('dark')}
              className={`login-theme-seg-btn ${isDark ? 'is-active' : ''}`}
            >
              <MoonOutlined />
              <span>暗色</span>
            </button>
          </div>
        </footer>
      </div>
    </div>
  )
}
