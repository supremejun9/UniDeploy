import { useEffect, useMemo, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import {
  ArrowLeftOutlined,
  ArrowRightOutlined,
  BookOutlined,
  ClockCircleOutlined,
  CopyOutlined,
  HomeOutlined,
  RocketOutlined,
  SearchOutlined,
} from '@ant-design/icons'
import { Alert, Button, Empty, Input, Space, Tag, Typography, message } from 'antd'
import PortalNavbar from '../components/portal/PortalNavbar'
import { DOC_CHAPTERS } from '../data/docsCatalog'
import type { DocChapter } from '../data/docsCatalog'
import { useAuthStore } from '../stores/authStore'
import { fontMono } from '../theme/tokens'
import '../theme/portal.css'

const CATEGORY_ORDER: DocChapter['category'][] = [
  '入门与核心',
  '交付与编排',
  '治理与安全',
  '运维与集成',
]

export default function DocsPage() {
  const { slug } = useParams<{ slug?: string }>()
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const [keyword, setKeyword] = useState('')

  const activeChapter = useMemo(
    () => DOC_CHAPTERS.find((c) => c.slug === slug) ?? DOC_CHAPTERS[0],
    [slug],
  )

  useEffect(() => {
    document.title = `${activeChapter.title} · UniDeploy 文档中心`
    window.scrollTo({ top: 0, behavior: 'smooth' })
  }, [activeChapter.slug, activeChapter.title])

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
      return chapter.sections.some(
        (sec) =>
          sec.title.toLowerCase().includes(q) ||
          sec.paragraphs?.some((p) => p.toLowerCase().includes(q)) ||
          sec.bullets?.some((b) => b.toLowerCase().includes(q)) ||
          sec.codeBlocks?.some((cb) => cb.code.toLowerCase().includes(q)),
      )
    })
  }, [keyword])

  const activeIndex = DOC_CHAPTERS.findIndex((c) => c.slug === activeChapter.slug)
  const prevChapter = activeIndex > 0 ? DOC_CHAPTERS[activeIndex - 1] : null
  const nextChapter =
    activeIndex >= 0 && activeIndex < DOC_CHAPTERS.length - 1
      ? DOC_CHAPTERS[activeIndex + 1]
      : null

  const copyCode = async (code: string) => {
    try {
      await navigator.clipboard.writeText(code)
      message.success('代码已复制到剪贴板')
    } catch {
      message.info('请手动选中复制')
    }
  }

  return (
    <div className="ud-portal-root">
      <PortalNavbar />

      <div className="ud-docs-layout">
        {/* 左侧章节导航与全文检索 */}
        <aside className="ud-docs-sidebar" aria-label="文档目录">
          <Input
            allowClear
            prefix={<SearchOutlined style={{ color: 'var(--portal-text-muted)' }} />}
            placeholder="检索文档关键词、命令或节点…"
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            style={{ marginBottom: 12 }}
          />

          {filteredChapters.length === 0 ? (
            <Empty
              image={Empty.PRESENTED_IMAGE_SIMPLE}
              description="未找到匹配章节"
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
              需要快速预览平台能力？
            </Typography.Text>
            <Link to="/home" style={{ color: 'var(--portal-accent)', fontWeight: 500 }}>
              <HomeOutlined style={{ marginRight: 5 }} />
              返回官方产品主页
            </Link>
          </div>
        </aside>

        {/* 中间正文内容区 */}
        <main className="ud-docs-article">
          <Space size={8} wrap style={{ marginBottom: 10 }}>
            <Tag color="blue" style={{ marginInlineEnd: 0 }}>
              <BookOutlined style={{ marginRight: 4 }} />
              {activeChapter.category}
            </Tag>
            <Tag style={{ marginInlineEnd: 0 }}>
              <ClockCircleOutlined style={{ marginRight: 4 }} />
              预计阅读 {activeChapter.readingMinutes} 分钟
            </Tag>
          </Space>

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

          <Space direction="vertical" size={28} style={{ width: '100%', marginTop: 18 }}>
            {activeChapter.sections.map((section) => (
              <section key={section.id} id={section.id} style={{ scrollMarginTop: 88 }}>
                <Typography.Title level={4} style={{ marginTop: 0, marginBottom: 10 }}>
                  {section.title}
                </Typography.Title>

                {section.paragraphs?.map((para, idx) => (
                  <Typography.Paragraph
                    key={idx}
                    style={{
                      fontSize: 14,
                      lineHeight: 1.8,
                      color: 'var(--portal-text-secondary)',
                    }}
                  >
                    {para}
                  </Typography.Paragraph>
                ))}

                {section.bullets && section.bullets.length > 0 && (
                  <ul
                    style={{
                      margin: '8px 0 12px',
                      paddingLeft: 20,
                      color: 'var(--portal-text-secondary)',
                      fontSize: 14,
                      lineHeight: 1.85,
                    }}
                  >
                    {section.bullets.map((item, idx) => (
                      <li key={idx} style={{ marginBottom: 4 }}>
                        {item}
                      </li>
                    ))}
                  </ul>
                )}

                {section.codeBlocks?.map((cb, idx) => (
                  <div key={idx} className="ud-docs-code-box">
                    <div className="ud-docs-code-head">
                      <span style={{ fontFamily: fontMono }}>
                        {cb.title || cb.lang.toUpperCase()}
                      </span>
                      <Button
                        size="small"
                        type="text"
                        icon={<CopyOutlined />}
                        style={{ color: '#94a3b8' }}
                        onClick={() => void copyCode(cb.code)}
                      >
                        复制
                      </Button>
                    </div>
                    <pre className="ud-docs-code-pre" style={{ fontFamily: fontMono }}>
                      {cb.code}
                    </pre>
                  </div>
                ))}

                {section.callout && (
                  <Alert
                    type={section.callout.tone}
                    showIcon
                    style={{ marginTop: 12 }}
                    message={section.callout.title}
                    description={section.callout.body}
                  />
                )}

                {section.action && (
                  <div style={{ marginTop: 14 }}>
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
              marginTop: 36,
              paddingTop: 20,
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

        {/* 右侧本页大纲 */}
        <aside className="ud-docs-toc" aria-label="本页目录">
          <div
            style={{
              fontSize: 12,
              fontWeight: 700,
              color: 'var(--portal-text)',
              marginBottom: 8,
            }}
          >
            本页目录
          </div>
          {activeChapter.sections.map((sec) => (
            <a key={sec.id} href={`#${sec.id}`} className="ud-docs-toc-link">
              {sec.title}
            </a>
          ))}
        </aside>
      </div>
    </div>
  )
}
