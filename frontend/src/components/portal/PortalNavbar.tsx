import { Link, useLocation, useNavigate } from 'react-router-dom'
import {
  ArrowRightOutlined,
  BookOutlined,
  DashboardOutlined,
  LoginOutlined,
  MoonOutlined,
  SunOutlined,
} from '@ant-design/icons'
import { Button, Tag } from 'antd'
import { PORTAL_APP_VERSION } from '../../data/docsCatalog'
import { useAuthStore } from '../../stores/authStore'
import { useThemeStore } from '../../stores/themeStore'

interface PortalNavbarProps {
  /** 首页深海极光 Hero 顶部使用暗色透明导航 */
  heroOverlay?: boolean
}

export default function PortalNavbar({ heroOverlay = false }: PortalNavbarProps) {
  const navigate = useNavigate()
  const location = useLocation()
  const user = useAuthStore((s) => s.user)
  const resolvedTheme = useThemeStore((s) => s.resolvedMode)
  const setThemeMode = useThemeStore((s) => s.setMode)
  const isDark = resolvedTheme === 'dark'
  const isHome = location.pathname === '/home'
  const isDocs = location.pathname === '/docs' || location.pathname.startsWith('/docs/')

  const scrollToSection = (sectionId: string) => {
    if (!isHome) {
      navigate(`/home#${sectionId}`)
      return
    }
    const el = document.getElementById(sectionId)
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'start' })
    }
  }

  return (
    <header className={`ud-portal-nav${heroOverlay ? ' is-hero-overlay' : ''}`}>
      <div className="ud-portal-nav-inner">
        <Link to="/home" className="ud-portal-brand" aria-label="UniDeploy 产品主页">
          <span className="ud-portal-brand-mark" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2">
              <polygon points="12 2 22 8.5 22 15.5 12 22 2 15.5 2 8.5 12 2" />
              <polyline points="2 8.5 12 15 22 8.5" />
              <line x1="12" y1="22" x2="12" y2="15" />
            </svg>
          </span>
          <span className="ud-portal-brand-name">UniDeploy</span>
          <span className="ud-portal-version-pill">{PORTAL_APP_VERSION}</span>
        </Link>

        <nav className="ud-portal-links" aria-label="门户导航">
          <Link to="/home" className={`ud-portal-link${isHome ? ' is-active' : ''}`}>
            产品主页
          </Link>
          <button
            type="button"
            className="ud-portal-link"
            onClick={() => scrollToSection('capabilities')}
          >
            核心能力
          </button>
          <button
            type="button"
            className="ud-portal-link"
            onClick={() => scrollToSection('guardrail-lab')}
          >
            门禁实验室
          </button>
          <button
            type="button"
            className="ud-portal-link"
            onClick={() => scrollToSection('architecture')}
          >
            架构全景
          </button>
          <button
            type="button"
            className="ud-portal-link"
            onClick={() => scrollToSection('cli-deploy')}
          >
            快速部署
          </button>
          <Link to="/docs" className={`ud-portal-link${isDocs ? ' is-active' : ''}`}>
            <BookOutlined style={{ marginRight: 5 }} />
            使用文档
          </Link>
        </nav>

        <div className="ud-portal-actions">
          <Button
            type="text"
            size="small"
            aria-label={isDark ? '切换为浅色主题' : '切换为暗色主题'}
            icon={isDark ? <SunOutlined /> : <MoonOutlined />}
            onClick={() => setThemeMode(isDark ? 'light' : 'dark')}
            style={{ color: heroOverlay ? 'rgba(226,232,240,0.88)' : 'var(--portal-text-secondary)' }}
          />
          {user ? (
            <>
              <Tag
                color="blue"
                style={{ marginInlineEnd: 0, borderRadius: 999, paddingInline: 10 }}
              >
                {user.username}
              </Tag>
              <Button
                type="primary"
                icon={<DashboardOutlined />}
                onClick={() => navigate('/dashboard')}
              >
                进入控制台
              </Button>
            </>
          ) : (
            <Button
              type="primary"
              icon={<LoginOutlined />}
              onClick={() => navigate('/login')}
            >
              控制台登录
              <ArrowRightOutlined style={{ fontSize: 12 }} />
            </Button>
          )}
        </div>
      </div>
    </header>
  )
}
