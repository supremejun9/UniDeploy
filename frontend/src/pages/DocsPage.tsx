import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Link, useLocation, useNavigate, useParams } from 'react-router-dom'
import {
  ArrowLeftOutlined,
  ArrowRightOutlined,
  SearchOutlined,
} from '@ant-design/icons'
import CodeBlock from '../components/portal/CodeBlock'
import DocsVisual from '../components/portal/DocsVisuals'
import PortalNavbar from '../components/portal/PortalNavbar'
import { DOC_CHAPTERS, type DocChapter, type DocSection } from '../data/docsCatalog'
import { useAuthStore } from '../stores/authStore'
import '../theme/portal.css'

const CATEGORY_ORDER: DocChapter['category'][] = [
  '入门与核心',
  '交付与编排',
  '治理与安全',
  '运维与集成',
]

const QUICKSTART_CARDS = [
  {
    slug: 'onboarding',
    title: '应用接入与多环境隔离',
    desc: '全新 K8s 创建、存量 0 重启原地收编、Docker 主机池与伴生 Service/Ingress 安全补录。',
  },
  {
    slug: 'pipelines',
    title: 'DAG 流水线与常驻 BuildKit',
    desc: '7 种标准节点完整参数字典、内置上下文变量与非特权 50Gi PVC 缓存构建池。',
  },
  {
    slug: 'delivery',
    title: '组合发版单与 1-Pod 金丝雀',
    desc: '多服务「先构建再按波次发」状态机、逆序联动回滚与上线 5 分钟稳定观察窗。',
  },
  {
    slug: 'takeover',
    title: '存量业务 0 重启批量纳管',
    desc: 'HPA 副本自动免管、跨页全选批量同步、漂移双层回填与 --cascade=false 无损退场。',
  },
  {
    slug: 'config-secrets',
    title: '配置、加密 Secret 与封网',
    desc: 'ConfigMap 与零读权限 SSA Secret 边界、9 张含密表主密钥轮换与 FinOps 定时休眠。',
  },
  {
    slug: 'deployment',
    title: '一键部署与离线内网装机',
    desc: 'unideployctl.sh 全命令字典、纯离线镜像包导入与生产安全基线环境变量。',
  },
] as const

interface SectionHit {
  chapterSlug: string
  chapterTitle: string
  sectionId: string
  sectionTitle: string
}

function collectSectionHits(query: string): SectionHit[] {
  const q = query.trim().toLowerCase()
  if (!q) return []
  const hits: SectionHit[] = []
  for (const ch of DOC_CHAPTERS) {
    for (const sec of ch.sections) {
      const matched =
        sec.title.toLowerCase().includes(q) ||
        sec.paragraphs?.some((p) => p.toLowerCase().includes(q)) ||
        sec.bullets?.some((b) => b.toLowerCase().includes(q)) ||
        sec.steps?.some(
          (st) => st.title.toLowerCase().includes(q) || st.detail.toLowerCase().includes(q),
        ) ||
        sec.tables?.some(
          (tb) =>
            (tb.title ?? '').toLowerCase().includes(q) ||
            tb.rows.some((r) => r.some((cell) => cell.toLowerCase().includes(q))),
        ) ||
        sec.codeBlocks?.some((cb) => cb.code.toLowerCase().includes(q))
      if (matched) {
        hits.push({
          chapterSlug: ch.slug,
          chapterTitle: ch.shortTitle,
          sectionId: sec.id,
          sectionTitle: sec.title,
        })
      }
    }
  }
  return hits.slice(0, 8)
}

/** 轻量级行内技术词高亮：把常见路径、环境变量、文件名、CLI 标志渲染为内联代码胶囊 */
const INLINE_TOKEN_RE =
  /(`[^`]+`|envs\/<env>\/<app>\/[A-Za-z0-9_.*-]*|deploy\/[A-Za-z0-9_.-]+|cmd\/[A-Za-z0-9_.-]+|[a-z0-9_-]+\.(?:yaml|yml|sh|json|conf|xml|dump)|--[a-z0-9-]+(?:=[a-z0-9_-]+)?|\b[A-Z][A-Z0-9_]{3,}(?:=[a-z0-9]+)?\b|\bapplication_[a-z_]+\b|\bkrusty\b|\bconfigMapGenerator\b)/g

function renderRichText(text: string): ReactNode[] {
  const parts: ReactNode[] = []
  let last = 0
  let match: RegExpExecArray | null
  let key = 0
  INLINE_TOKEN_RE.lastIndex = 0
  while ((match = INLINE_TOKEN_RE.exec(text)) !== null) {
    if (match.index > last) {
      parts.push(text.slice(last, match.index))
    }
    const raw = match[0]
    const clean = raw.startsWith('`') && raw.endsWith('`') ? raw.slice(1, -1) : raw
    parts.push(
      <code key={`ic-${key++}`} className="ud-inline-code">
        {clean}
      </code>,
    )
    last = INLINE_TOKEN_RE.lastIndex
  }
  if (last < text.length) parts.push(text.slice(last))
  return parts
}

export default function DocsPage() {
  const { slug } = useParams<{ slug?: string }>()
  const location = useLocation()
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const searchRef = useRef<HTMLInputElement | null>(null)
  const [keyword, setKeyword] = useState('')
  const [activeSectionId, setActiveSectionId] = useState('')

  const activeChapter = useMemo(
    () => DOC_CHAPTERS.find((c) => c.slug === slug) ?? DOC_CHAPTERS[0],
    [slug],
  )

  useLayoutEffect(() => {
    document.title = `${activeChapter.title} · UniDeploy 文档中心`
    setActiveSectionId(activeChapter.sections[0]?.id ?? '')
    if (location.hash) {
      const targetId = location.hash.replace(/^#/, '')
      const el = document.getElementById(targetId)
      if (el && typeof el.scrollIntoView === 'function') {
        el.scrollIntoView({ behavior: 'auto', block: 'start' })
        setActiveSectionId(targetId)
        return
      }
    }
    if (typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
      try {
        window.scrollTo({ top: 0, behavior: 'auto' })
      } catch {
        // jsdom fallback
      }
    }
  }, [activeChapter.slug, activeChapter.title, activeChapter.sections, location.hash])

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const tag = (e.target as HTMLElement | null)?.tagName
      if (e.key === '/' && tag !== 'INPUT' && tag !== 'TEXTAREA') {
        e.preventDefault()
        searchRef.current?.focus()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  useEffect(() => {
    if (typeof IntersectionObserver === 'undefined') return
    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries.find((entry) => entry.isIntersecting)
        if (visible?.target?.id) {
          setActiveSectionId(visible.target.id)
        }
      },
      { rootMargin: '-88px 0px -65% 0px', threshold: 0.1 },
    )
    for (const sec of activeChapter.sections) {
      const el = document.getElementById(sec.id)
      if (el) observer.observe(el)
    }
    return () => observer.disconnect()
  }, [activeChapter])

  const filteredChapters = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    if (!q) return DOC_CHAPTERS
    return DOC_CHAPTERS.filter((ch) => {
      if (
        ch.title.toLowerCase().includes(q) ||
        ch.description.toLowerCase().includes(q) ||
        ch.keywords.some((k) => k.toLowerCase().includes(q))
      ) {
        return true
      }
      return ch.sections.some((sec: DocSection) => {
        if (sec.title.toLowerCase().includes(q)) return true
        if (sec.paragraphs?.some((p) => p.toLowerCase().includes(q))) return true
        if (sec.bullets?.some((b) => b.toLowerCase().includes(q))) return true
        if (
          sec.steps?.some(
            (st) => st.title.toLowerCase().includes(q) || st.detail.toLowerCase().includes(q),
          )
        ) {
          return true
        }
        if (
          sec.tables?.some(
            (tb) =>
              (tb.title ?? '').toLowerCase().includes(q) ||
              tb.rows.some((r) => r.some((cell) => cell.toLowerCase().includes(q))),
          )
        ) {
          return true
        }
        return sec.codeBlocks?.some((cb) => cb.code.toLowerCase().includes(q)) ?? false
      })
    })
  }, [keyword])

  const sectionHits = useMemo(() => collectSectionHits(keyword), [keyword])

  const currentIndex = DOC_CHAPTERS.findIndex((c) => c.slug === activeChapter.slug)
  const prevChapter = currentIndex > 0 ? DOC_CHAPTERS[currentIndex - 1] : null
  const nextChapter =
    currentIndex >= 0 && currentIndex < DOC_CHAPTERS.length - 1
      ? DOC_CHAPTERS[currentIndex + 1]
      : null

  const jumpToHit = (hit: SectionHit) => {
    navigate(`/docs/${hit.chapterSlug}#${hit.sectionId}`)
    if (hit.chapterSlug === activeChapter.slug) {
      const el = document.getElementById(hit.sectionId)
      if (el && typeof el.scrollIntoView === 'function') {
        el.scrollIntoView({ behavior: 'auto', block: 'start' })
      }
    }
  }

  return (
    <div className="ud-portal-root">
      <PortalNavbar showDocsSearch />

      <div className="ud-docs-shell">
        {/* ==================== 左侧 Mintlify 目录栏 ==================== */}
        <aside className="ud-docs-left" aria-label="文档目录">
          <div className="ud-docs-searchbox">
            <SearchOutlined className="ud-docs-searchicon" />
            <input
              ref={searchRef}
              type="text"
              className="ud-docs-searchinput"
              placeholder="检索文档或参数…"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
            />
            {!keyword && <kbd className="ud-docs-searchkbd">/</kbd>}
          </div>

          {sectionHits.length > 0 && (
            <div className="ud-docs-hits">
              <div className="ud-docs-hits-head">命中具体小节（{sectionHits.length}）</div>
              {sectionHits.map((hit) => (
                <button
                  key={`${hit.chapterSlug}-${hit.sectionId}`}
                  type="button"
                  className="ud-docs-hit-btn"
                  onClick={() => jumpToHit(hit)}
                >
                  <span className="ud-docs-hit-ch">{hit.chapterTitle}</span>
                  <span className="ud-docs-hit-title">{hit.sectionTitle}</span>
                </button>
              ))}
            </div>
          )}

          {filteredChapters.length === 0 ? (
            <div style={{ padding: '24px 8px', fontSize: 13, color: 'var(--p-ink-muted)' }}>
              未找到匹配章节或参数，可按 <kbd>⌘K</kbd> 尝试全局检索。
            </div>
          ) : (
            CATEGORY_ORDER.map((category) => {
              const list = filteredChapters.filter((c) => c.category === category)
              if (list.length === 0) return null
              return (
                <div key={category}>
                  <div className="ud-docs-cat">{category}</div>
                  <div className="ud-docs-navlist">
                    {list.map((ch) => {
                      const active = ch.slug === activeChapter.slug
                      return (
                        <button
                          key={ch.slug}
                          type="button"
                          className={`ud-docs-navbtn${active ? ' is-active' : ''}`}
                          onClick={() => navigate(`/docs/${ch.slug}`)}
                        >
                          <span>{ch.shortTitle}</span>
                        </button>
                      )
                    })}
                  </div>
                </div>
              )
            })
          )}
        </aside>

        {/* ==================== 中间编辑级阅读区 ==================== */}
        <main className="ud-docs-main">
          <div className="ud-docs-crumb">
            <span>文档中心</span>
            <span>/</span>
            <span className="ud-docs-crumb-cat">{activeChapter.category}</span>
          </div>

          <h1 className="ud-docs-h1">{activeChapter.title}</h1>
          <p className="ud-docs-lead">{renderRichText(activeChapter.description)}</p>

          <div className="ud-docs-meta">
            <span>阅读约 {activeChapter.readingMinutes} 分钟</span>
            <span>·</span>
            <span>更新于 {activeChapter.updatedAt}</span>
            <span>·</span>
            <span>共 {activeChapter.sections.length} 个小节</span>
          </div>

          {/* 首页快速开始提供 Mintlify 风格双列主题导览卡片 */}
          {activeChapter.slug === 'quickstart' && (
            <div className="ud-docs-cardgrid" aria-label="文档快速导览">
              {QUICKSTART_CARDS.map((card) => (
                <button
                  key={card.slug}
                  type="button"
                  className="ud-docs-qcard"
                  onClick={() => navigate(`/docs/${card.slug}`)}
                >
                  <div className="ud-docs-qcard-title">
                    <span>{card.title}</span>
                    <ArrowRightOutlined style={{ fontSize: 12, color: 'var(--p-ink-muted)' }} />
                  </div>
                  <div className="ud-docs-qcard-desc">{card.desc}</div>
                </button>
              ))}
            </div>
          )}

          {activeChapter.sections.map((section) => (
            <section key={section.id} id={section.id} className="ud-docs-section">
              <h2 className="ud-docs-h2">{section.title}</h2>

              {section.paragraphs?.map((para, idx) => (
                <p key={idx} className="ud-docs-p">
                  {renderRichText(para)}
                </p>
              ))}

              {section.visual && <DocsVisual visual={section.visual} />}

              {section.steps && section.steps.length > 0 && (
                <div className="ud-docs-steps">
                  {section.steps.map((st, idx) => (
                    <div key={idx} className="ud-docs-step">
                      <span className="ud-docs-step-dot">{idx + 1}</span>
                      <div className="ud-docs-step-title">{st.title}</div>
                      <div className="ud-docs-step-desc">{renderRichText(st.detail)}</div>
                    </div>
                  ))}
                </div>
              )}

              {section.bullets && section.bullets.length > 0 && (
                <ul className="ud-docs-ul">
                  {section.bullets.map((bullet, idx) => {
                    const splitIdx = bullet.indexOf('：')
                    const hasLead = splitIdx > 0 && splitIdx <= 28
                    return (
                      <li key={idx}>
                        {hasLead ? (
                          <>
                            <strong style={{ color: 'var(--p-ink)', fontWeight: 600 }}>
                              {bullet.slice(0, splitIdx + 1)}
                            </strong>
                            {renderRichText(bullet.slice(splitIdx + 1))}
                          </>
                        ) : (
                          renderRichText(bullet)
                        )}
                      </li>
                    )
                  })}
                </ul>
              )}

              {section.tables?.map((tbl, tIdx) => (
                <div key={tIdx} className="ud-docs-tablewrap">
                  {tbl.title && <div className="ud-docs-tablecap">{tbl.title}</div>}
                  <div className="ud-docs-tablescroll">
                    <table className="ud-docs-table">
                      <thead>
                        <tr>
                          {tbl.headers.map((h) => (
                            <th key={h}>{h}</th>
                          ))}
                        </tr>
                      </thead>
                      <tbody>
                        {tbl.rows.map((row, rIdx) => (
                          <tr key={rIdx}>
                            {row.map((cell, cIdx) => (
                              <td key={cIdx}>{cIdx === 0 ? cell : renderRichText(cell)}</td>
                            ))}
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>
              ))}

              {section.callout && (
                <div className={`ud-callout is-${section.callout.tone}`}>
                  <div className="ud-callout-title">{section.callout.title}</div>
                  <div className="ud-callout-body">{renderRichText(section.callout.body)}</div>
                </div>
              )}

              {section.codeBlocks && section.codeBlocks.length > 0 && (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 14, margin: '18px 0' }}>
                  {section.codeBlocks.map((block, bIdx) => (
                    <CodeBlock
                      key={bIdx}
                      lang={block.lang}
                      title={block.title}
                      code={block.code}
                      showLineNumbers={block.code.split('\n').length >= 4}
                    />
                  ))}
                </div>
              )}

              {section.action && (
                <button
                  type="button"
                  className="ud-docs-actionlink"
                  onClick={() => navigate(user ? section.action!.to : '/login')}
                >
                  <span>{user ? section.action.label : `登录后${section.action.label}`}</span>
                  <ArrowRightOutlined style={{ fontSize: 11 }} />
                </button>
              )}
            </section>
          ))}

          {/* 底部上下章导览卡 */}
          <nav className="ud-docs-pager" aria-label="章节翻页">
            {prevChapter ? (
              <button
                type="button"
                className="ud-docs-pager-card"
                onClick={() => navigate(`/docs/${prevChapter.slug}`)}
              >
                <div className="ud-docs-pager-dir">
                  <ArrowLeftOutlined style={{ marginRight: 5 }} />
                  上一章
                </div>
                <div className="ud-docs-pager-name">{prevChapter.shortTitle}</div>
              </button>
            ) : (
              <div />
            )}

            {nextChapter ? (
              <button
                type="button"
                className="ud-docs-pager-card is-next"
                onClick={() => navigate(`/docs/${nextChapter.slug}`)}
              >
                <div className="ud-docs-pager-dir">
                  下一章
                  <ArrowRightOutlined style={{ marginLeft: 5 }} />
                </div>
                <div className="ud-docs-pager-name">{nextChapter.shortTitle}</div>
              </button>
            ) : (
              <div />
            )}
          </nav>
        </main>

        {/* ==================== 右侧在本页目录（Scroll-spy） ==================== */}
        <aside className="ud-docs-right" aria-label="本页目录">
          <div className="ud-toc-head">在本页</div>
          <div className="ud-toc-rail">
            {activeChapter.sections.map((sec) => {
              const active = activeSectionId === sec.id
              return (
                <a
                  key={sec.id}
                  href={`#${sec.id}`}
                  className={`ud-toc-link${active ? ' is-active' : ''}`}
                  onClick={(e) => {
                    e.preventDefault()
                    setActiveSectionId(sec.id)
                    const el = document.getElementById(sec.id)
                    if (el && typeof el.scrollIntoView === 'function') {
                      el.scrollIntoView({ behavior: 'auto', block: 'start' })
                    }
                  }}
                >
                  {sec.title}
                </a>
              )
            })}
          </div>

          <div className="ud-toc-box">
            <Link to="/home">返回官方产品主页 →</Link>
            <Link to="/docs/troubleshooting">线上故障急救字典 →</Link>
            <Link to={user ? '/dashboard' : '/login'}>
              {user ? '进入控制台工作台 →' : '登录控制台 →'}
            </Link>
          </div>
        </aside>
      </div>
    </div>
  )
}
