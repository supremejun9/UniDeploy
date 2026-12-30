import { useEffect, useMemo, useRef, useState } from 'react'
import { Link, useLocation, useNavigate, useParams } from 'react-router-dom'
import {
  ArrowLeftOutlined,
  ArrowRightOutlined,
  BookOutlined,
  CheckOutlined,
  ClockCircleOutlined,
  CopyOutlined,
  FileSearchOutlined,
  HomeOutlined,
  RocketOutlined,
  SearchOutlined,
} from '@ant-design/icons'
import { Alert, Button, Empty, Input, Space, Tag, Typography, message } from 'antd'
import type { InputRef } from 'antd'
import PortalNavbar from '../components/portal/PortalNavbar'
import { DOC_CHAPTERS } from '../data/docsCatalog'
import type { DocChapter, DocSection } from '../data/docsCatalog'
import { useAuthStore } from '../stores/authStore'
import { fontMono } from '../theme/tokens'
import '../theme/portal.css'

const CATEGORY_ORDER: DocChapter['category'][] = [
  '入门与核心',
  '交付与编排',
  '治理与安全',
  '运维与集成',
]

interface SectionSearchHit {
  chapterSlug: string
  chapterTitle: string
  sectionId: string
  sectionTitle: string
  snippet: string
}

function collectSectionHits(query: string): SectionSearchHit[] {
  const q = query.trim().toLowerCase()
  if (!q) return []
  const hits: SectionSearchHit[] = []
  for (const chapter of DOC_CHAPTERS) {
    for (const sec of chapter.sections) {
      let matchedSnippet = ''
      if (sec.title.toLowerCase().includes(q)) {
        matchedSnippet = sec.paragraphs?.[0] ?? sec.bullets?.[0] ?? chapter.description
      } else {
        const pHit = sec.paragraphs?.find((p) => p.toLowerCase().includes(q))
        const bHit = sec.bullets?.find((b) => b.toLowerCase().includes(q))
        const sHit = sec.steps?.find(
          (st) => st.title.toLowerCase().includes(q) || st.detail.toLowerCase().includes(q),
        )
        const tHit = sec.tables?.find((tb) =>
          tb.rows.some((r) => r.some((cell) => cell.toLowerCase().includes(q))),
        )
        const cHit = sec.codeBlocks?.find((cb) => cb.code.toLowerCase().includes(q))
        matchedSnippet =
          pHit ??
          bHit ??
          (sHit ? `${sHit.title}：${sHit.detail}` : '') ??
          (tHit ? `参数/排查表：${tHit.title ?? sec.title}` : '')
        if (!matchedSnippet && tHit) {
          matchedSnippet = `匹配表格：${tHit.title ?? sec.title}`
        }
        if (!matchedSnippet && cHit) {
          matchedSnippet = `匹配命令/代码：${cHit.title ?? cHit.lang}`
        }
      }
      if (matchedSnippet) {
        hits.push({
          chapterSlug: chapter.slug,
          chapterTitle: chapter.shortTitle,
          sectionId: sec.id,
          sectionTitle: sec.title,
          snippet: matchedSnippet.slice(0, 88),
        })
      }
    }
  }
  return hits.slice(0, 8)
}

export default function DocsPage() {
  const { slug } = useParams<{ slug?: string }>()
  const location = useLocation()
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const searchRef = useRef<InputRef | null>(null)
  const [keyword, setKeyword] = useState('')
  const [copiedKey, setCopiedKey] = useState<string | null>(null)
  const [activeSectionId, setActiveSectionId] = useState<string>('')

  const activeChapter = useMemo(
    () => DOC_CHAPTERS.find((c) => c.slug === slug) ?? DOC_CHAPTERS[0],
    [slug],
  )

  useEffect(() => {
    document.title = `${activeChapter.title} · UniDeploy 文档中心`
    setActiveSectionId(activeChapter.sections[0]?.id ?? '')
    if (location.hash) {
      const targetId = location.hash.replace(/^#/, '')
      const el = document.getElementById(targetId)
      if (el && typeof el.scrollIntoView === 'function') {
        el.scrollIntoView({ behavior: 'smooth', block: 'start' })
        setActiveSectionId(targetId)
        return
      }
    }
    if (typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
      try {
        window.scrollTo({ top: 0, behavior: 'smooth' })
      } catch {
        // jsdom fallback
      }
    }
  }, [activeChapter.slug, activeChapter.title, activeChapter.sections, location.hash])

  // 按 "/" 快捷键聚焦文档搜索框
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

  // 滚动高亮当前阅读小节（Scroll-spy）
  useEffect(() => {
    if (typeof IntersectionObserver === 'undefined') return
    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries.find((entry) => entry.isIntersecting)
        if (visible?.target?.id) {
          setActiveSectionId(visible.target.id)
        }
      },
      { rootMargin: '-96px 0px -65% 0px', threshold: 0.1 },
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
    return DOC_CHAPTERS.filter((chapter) => {
      if (
        chapter.title.toLowerCase().includes(q) ||
        chapter.description.toLowerCase().includes(q) ||
        chapter.keywords.some((k) => k.toLowerCase().includes(q))
      ) {
        return true
      }
      return chapter.sections.some((sec: DocSection) => {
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
          sec.tables?.some((tb) =>
            tb.rows.some((row) => row.some((cell) => cell.toLowerCase().includes(q))),
          )
        ) {
          return true
        }
        return Boolean(sec.codeBlocks?.some((cb) => cb.code.toLowerCase().includes(q)))
      })
    })
  }, [keyword])

  const sectionHits = useMemo(() => collectSectionHits(keyword), [keyword])

  const activeIndex = DOC_CHAPTERS.findIndex((c) => c.slug === activeChapter.slug)
  const prevChapter = activeIndex > 0 ? DOC_CHAPTERS[activeIndex - 1] : null
  const nextChapter =
    activeIndex >= 0 && activeIndex < DOC_CHAPTERS.length - 1
      ? DOC_CHAPTERS[activeIndex + 1]
      : null

  const copyCode = async (code: string, blockKey: string) => {
    try {
      await navigator.clipboard.writeText(code)
      setCopiedKey(blockKey)
      message.success('已复制到剪贴板')
      window.setTimeout(() => {
        setCopiedKey((cur) => (cur === blockKey ? null : cur))
      }, 1800)
    } catch {
      message.info('请手动选中复制')
    }
  }

  const jumpToHit = (hit: SectionSearchHit) => {
    navigate(`/docs/${hit.chapterSlug}#${hit.sectionId}`)
    const el = document.getElementById(hit.sectionId)
    if (el && hit.chapterSlug === activeChapter.slug && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ behavior: 'smooth', block: 'start' })
    }
  }

  return (
    <div className="ud-portal-root">
      <PortalNavbar />

      <div className="ud-docs-layout">
        {/* 左侧章节导航与全文深度检索 */}
        <aside className="ud-docs-sidebar" aria-label="文档目录">
          <Input
            ref={searchRef}
            allowClear
            prefix={<SearchOutlined style={{ color: 'var(--portal-text-muted)' }} />}
            suffix={
              !keyword ? (
                <kbd
                  style={{
                    fontSize: 11,
                    padding: '1px 6px',
                    borderRadius: 4,
                    border: '1px solid var(--portal-border)',
                    color: 'var(--portal-text-muted)',
                    fontFamily: fontMono,
                  }}
                >
                  /
                </kbd>
              ) : null
            }
            placeholder="检索文档关键词、参数、报错码…"
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            style={{ marginBottom: 8 }}
          />

          {/* 快捷检索热词 */}
          {!keyword && (
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 4, marginBottom: 10 }}>
              {['buildkit', '组合发版单', '0 重启', 'Secret', '409', 'unideployctl'].map((hot) => (
                <Tag
                  key={hot}
                  style={{
                    marginInlineEnd: 0,
                    cursor: 'pointer',
                    fontSize: 11.5,
                    borderRadius: 999,
                  }}
                  onClick={() => setKeyword(hot)}
                >
                  {hot}
                </Tag>
              ))}
            </div>
          )}

          {/* 小节级精准直达结果 */}
          {sectionHits.length > 0 && (
            <div className="ud-docs-hits-box">
              <div className="ud-docs-hits-title">
                <FileSearchOutlined /> 命中具体小节（{sectionHits.length}）
              </div>
              {sectionHits.map((hit) => (
                <button
                  key={`${hit.chapterSlug}-${hit.sectionId}`}
                  type="button"
                  className="ud-docs-hit-item"
                  onClick={() => jumpToHit(hit)}
                >
                  <div className="ud-docs-hit-head">
                    <span className="ud-docs-hit-badge">{hit.chapterTitle}</span>
                    <span className="ud-docs-hit-sec">{hit.sectionTitle}</span>
                  </div>
                  <div className="ud-docs-hit-snip">{hit.snippet}</div>
                </button>
              ))}
            </div>
          )}

          {filteredChapters.length === 0 ? (
            <Empty
              image={Empty.PRESENTED_IMAGE_SIMPLE}
              description="未找到匹配章节或参数"
              style={{ marginTop: 24 }}
            />
          ) : (
            CATEGORY_ORDER.map((category) => {
              const list = filteredChapters.filter((c) => c.category === category)
              if (list.length === 0) return null
              return (
                <div key={category}>
                  <div className="ud-docs-cat">{category}</div>
                  {list.map((chapter) => {
                    const isActive = chapter.slug === activeChapter.slug
                    return (
                      <button
                        key={chapter.slug}
                        type="button"
                        className={`ud-docs-nav-item${isActive ? ' is-active' : ''}`}
                        onClick={() => navigate(`/docs/${chapter.slug}`)}
                      >
                        <span>{chapter.shortTitle}</span>
                        <span style={{ fontSize: 11, opacity: 0.7 }}>{chapter.readingMinutes}m</span>
                      </button>
                    )
                  })}
                </div>
              )
            })
          )}

          <div
            style={{
              marginTop: 20,
              padding: 12,
              borderRadius: 10,
              border: '1px solid var(--portal-border)',
              background: 'var(--portal-surface)',
              fontSize: 12.5,
            }}
          >
            <Typography.Text strong style={{ display: 'block', marginBottom: 4 }}>
              浏览可视化架构与沙盘演练
            </Typography.Text>
            <Link to="/home" style={{ color: 'var(--portal-accent)', fontWeight: 500 }}>
              <HomeOutlined style={{ marginRight: 5 }} />
              返回官方产品主页
            </Link>
          </div>
        </aside>

        {/* 中间正文内容区 */}
        <main className="ud-docs-article">
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: 8,
              marginBottom: 10,
            }}
          >
            <Space size={8} wrap>
              <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                <BookOutlined style={{ marginRight: 4 }} />
                {activeChapter.category}
              </Tag>
              <Tag style={{ marginInlineEnd: 0 }}>
                <ClockCircleOutlined style={{ marginRight: 4 }} />
                预计阅读 {activeChapter.readingMinutes} 分钟
              </Tag>
              <Tag color="cyan" style={{ marginInlineEnd: 0 }}>
                共 {activeChapter.sections.length} 小节
              </Tag>
            </Space>
            <Typography.Text type="secondary" style={{ fontSize: 12, fontFamily: fontMono }}>
              更新于 {activeChapter.updatedAt}
            </Typography.Text>
          </div>

          <Typography.Title level={2} style={{ marginTop: 4, marginBottom: 10 }}>
            {activeChapter.title}
          </Typography.Title>
          <Typography.Paragraph
            style={{
              fontSize: 15,
              lineHeight: 1.75,
              color: 'var(--portal-text-secondary)',
              paddingBottom: 18,
              borderBottom: '1px solid var(--portal-border)',
            }}
          >
            {activeChapter.description}
          </Typography.Paragraph>

          <Space direction="vertical" size={34} style={{ width: '100%', marginTop: 20 }}>
            {activeChapter.sections.map((section) => (
              <section key={section.id} id={section.id} style={{ scrollMarginTop: 88 }}>
                <Typography.Title level={4} style={{ marginTop: 0, marginBottom: 12 }}>
                  {section.title}
                </Typography.Title>

                {section.paragraphs?.map((para, idx) => (
                  <Typography.Paragraph
                    key={idx}
                    style={{
                      fontSize: 14,
                      lineHeight: 1.82,
                      color: 'var(--portal-text-secondary)',
                    }}
                  >
                    {para}
                  </Typography.Paragraph>
                ))}

                {/* 步骤化 SOP 时间轴 */}
                {section.steps && section.steps.length > 0 && (
                  <div className="ud-docs-steps">
                    {section.steps.map((st, idx) => (
                      <div key={idx} className="ud-docs-step-row">
                        <div className="ud-docs-step-num" style={{ fontFamily: fontMono }}>
                          {String(idx + 1).padStart(2, '0')}
                        </div>
                        <div className="ud-docs-step-body">
                          <div className="ud-docs-step-title">{st.title}</div>
                          <div className="ud-docs-step-detail">{st.detail}</div>
                          {st.code && (
                            <pre className="ud-docs-inline-pre" style={{ fontFamily: fontMono }}>
                              {st.code}
                            </pre>
                          )}
                        </div>
                      </div>
                    ))}
                  </div>
                )}

                {section.bullets && section.bullets.length > 0 && (
                  <ul
                    style={{
                      margin: '10px 0 14px',
                      paddingLeft: 20,
                      color: 'var(--portal-text-secondary)',
                      fontSize: 14,
                      lineHeight: 1.86,
                    }}
                  >
                    {section.bullets.map((item, idx) => (
                      <li key={idx} style={{ marginBottom: 6 }}>
                        {item}
                      </li>
                    ))}
                  </ul>
                )}

                {/* 结构化参数表 / 排障速查表 */}
                {section.tables?.map((tbl, tIdx) => (
                  <div key={tIdx} className="ud-docs-table-wrap">
                    {tbl.title && <div className="ud-docs-table-caption">{tbl.title}</div>}
                    <div className="ud-docs-table-scroll">
                      <table className="ud-docs-table">
                        <thead>
                          <tr>
                            {tbl.headers.map((h, hIdx) => (
                              <th key={hIdx}>{h}</th>
                            ))}
                          </tr>
                        </thead>
                        <tbody>
                          {tbl.rows.map((row, rIdx) => (
                            <tr key={rIdx}>
                              {row.map((cell, cIdx) => (
                                <td
                                  key={cIdx}
                                  style={cIdx === 0 ? { fontFamily: fontMono, fontWeight: 600 } : undefined}
                                >
                                  {cell}
                                </td>
                              ))}
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  </div>
                ))}

                {section.codeBlocks?.map((cb, idx) => {
                  const blockKey = `${section.id}-code-${idx}`
                  const isCopied = copiedKey === blockKey
                  return (
                    <div key={idx} className="ud-docs-code-box">
                      <div className="ud-docs-code-head">
                        <Space size={8}>
                          <span className="ud-docs-lang-pill" style={{ fontFamily: fontMono }}>
                            {cb.lang.toUpperCase()}
                          </span>
                          <span style={{ fontFamily: fontMono }}>{cb.title || ''}</span>
                        </Space>
                        <Button
                          size="small"
                          type="text"
                          icon={isCopied ? <CheckOutlined /> : <CopyOutlined />}
                          style={{ color: isCopied ? '#34d399' : '#94a3b8' }}
                          onClick={() => void copyCode(cb.code, blockKey)}
                        >
                          {isCopied ? '已复制' : '复制'}
                        </Button>
                      </div>
                      <pre className="ud-docs-code-pre" style={{ fontFamily: fontMono }}>
                        {cb.code}
                      </pre>
                    </div>
                  )
                })}

                {section.callout && (
                  <Alert
                    type={section.callout.tone}
                    showIcon
                    style={{ marginTop: 14 }}
                    message={section.callout.title}
                    description={section.callout.body}
                  />
                )}

                {section.action && (
                  <div style={{ marginTop: 16 }}>
                    <Button
                      type="primary"
                      ghost
                      size="small"
                      icon={<RocketOutlined />}
                      onClick={() => navigate(user ? section.action!.to : '/login')}
                    >
                      {user ? section.action.label : `登录后${section.action.label}`}
                    </Button>
                  </div>
                )}
              </section>
            ))}
          </Space>

          {/* 上一篇 / 下一篇 */}
          <div
            style={{
              marginTop: 40,
              paddingTop: 22,
              borderTop: '1px solid var(--portal-border)',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 12,
              flexWrap: 'wrap',
            }}
          >
            {prevChapter ? (
              <Button
                icon={<ArrowLeftOutlined />}
                onClick={() => navigate(`/docs/${prevChapter.slug}`)}
              >
                上一篇：{prevChapter.shortTitle}
              </Button>
            ) : (
              <span />
            )}
            {nextChapter && (
              <Button
                type="primary"
                ghost
                onClick={() => navigate(`/docs/${nextChapter.slug}`)}
              >
                下一篇：{nextChapter.shortTitle}
                <ArrowRightOutlined />
              </Button>
            )}
          </div>
        </main>

        {/* 右侧本页目录（带当前阅读高亮） */}
        <aside className="ud-docs-toc" aria-label="本页目录">
          <div
            style={{
              fontSize: 12,
              fontWeight: 700,
              color: 'var(--portal-text)',
              marginBottom: 10,
            }}
          >
            本页目录
          </div>
          {activeChapter.sections.map((sec) => (
            <a
              key={sec.id}
              href={`#${sec.id}`}
              className={`ud-docs-toc-link${activeSectionId === sec.id ? ' is-active' : ''}`}
              onClick={() => setActiveSectionId(sec.id)}
            >
              {sec.title}
            </a>
          ))}
        </aside>
      </div>
    </div>
  )
}
