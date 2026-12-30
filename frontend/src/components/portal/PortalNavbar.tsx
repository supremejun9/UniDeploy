import { useEffect, useState } from 'react'
import { Link, useLocation, useNavigate } from 'react-router-dom'
import {
  ArrowRightOutlined,
  MoonOutlined,
  SearchOutlined,
  SunOutlined,
} from '@ant-design/icons'
import { PORTAL_APP_VERSION } from '../../data/docsCatalog'
import { useAuthStore } from '../../stores/authStore'
import { useThemeStore } from '../../stores/themeStore'
import DocsSearchModal from './DocsSearchModal'

interface PortalNavbarProps {
  /** 是否在顶部栏展示文档快捷搜索触发器（⌘K） */
  showDocsSearch?: boolean
}

export default function PortalNavbar({ showDocsSearch = false }: PortalNavbarProps) {
  const navigate = useNavigate()
  const location = useLocation()
  const user = useAuthStore((s) => s.user)
  const resolvedTheme = useThemeStore((s) => s.resolvedMode)
  const setThemeMode = useThemeStore((s) => s.setMode)
  const [searchOpen, setSearchOpen] = useState(false)

  const isDark = resolvedTheme === 'dark'
  const isHome = location.pathname === '/home'
  const isDocs = location.pathname === '/docs' || location.pathname.startsWith('/docs/')

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setSearchOpen(true)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  const scrollToSection = (sectionId: string) => {
    if (!isHome) {
      navigate(`/home#${sectionId}`)
      return
    }
    const el = document.getElementById(sectionId)
    if (el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ behavior: 'smooth', block: 'start' })
    }
  }

  return (
    <>
      <header className="ud-nav">
        <div className="ud-nav-inner">
          <div className="ud-nav-left">
            <Link to="/home" className="ud-brand" aria-label="UniDeploy 产品主页">
              <span className="ud-brand-mark" aria-hidden="true">
                <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2">
                  <polygon points="12 2 22 7.5 22 16.5 12 22 2 16.5 2 7.5 12 2" />
                  <polyline points="2 7.5 12 13 22 7.5" />
                  <line x1="12" y1="22" x2="12" y2="13" />
                </svg>
              </span>
              <span className="ud-brand-name">UniDeploy</span>
              <span className="ud-brand-ver">{PORTAL_APP_VERSION}</span>
            </Link>

            <nav className="ud-nav-links" aria-label="门户导航">
              <Link to="/home" className={`ud-nav-link${isHome ? ' is-active' : ''}`}>
                概览
              </Link>
              <button
                type="button"
                className="ud-nav-link"
                onClick={() => scrollToSection('capabilities')}
              >
                能力矩阵
              </button>
              <button
                type="button"
                className="ud-nav-link"
                onClick={() => scrollToSection('guardrail-lab')}
              >
                门禁实验室
              </button>
              <button
                type="button"
                className="ud-nav-link"
                onClick={() => scrollToSection('architecture')}
              >
                系统架构
              </button>
              <Link to="/docs" className={`ud-nav-link${isDocs ? ' is-active' : ''}`}>
                文档中心
              </Link>
            </nav>
          </div>

          <div className="ud-nav-right">
            {(showDocsSearch || isDocs) && (
              <button
                type="button"
                className="ud-nav-search"
                onClick={() => setSearchOpen(true)}
                aria-label="打开文档搜索"
              >
                <SearchOutlined />
                <span>搜索文档…</span>
                <kbd>⌘K</kbd>
              </button>
            )}

            <button
              type="button"
              className="ud-nav-iconbtn"
              aria-label={isDark ? '切换为浅色主题' : '切换为暗色主题'}
              onClick={() => setThemeMode(isDark ? 'light' : 'dark')}
            >
              {isDark ? <SunOutlined /> : <MoonOutlined />}
            </button>

            {user ? (
              <>
                <span className="ud-nav-user">{user.username}</span>
                <button
                  type="button"
                  className="ud-btn-ink"
                  onClick={() => navigate('/dashboard')}
                >
                  进入控制台
                  <ArrowRightOutlined style={{ fontSize: 11 }} />
                </button>
              </>
            ) : (
              <button
                type="button"
                className="ud-btn-ink"
                onClick={() => navigate('/login')}
              >
                控制台登录
                <ArrowRightOutlined style={{ fontSize: 11 }} />
              </button>
            )}
          </div>
        </div>
      </header>

      <DocsSearchModal open={searchOpen} onClose={() => setSearchOpen(false)} />
    </>
  )
}
