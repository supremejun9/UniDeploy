import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  ArrowRightOutlined,
  BookOutlined,
  CloseOutlined,
  FileTextOutlined,
  SearchOutlined,
} from '@ant-design/icons'
import { DOC_CHAPTERS } from '../../data/docsCatalog'

interface DocsSearchModalProps {
  open: boolean
  onClose: () => void
}

interface SearchResultItem {
  id: string
  chapterSlug: string
  chapterTitle: string
  category: string
  sectionId?: string
  title: string
  snippet: string
}

const HOT_QUERIES = ['buildkit', '组合发版单', '0 重启', 'Secret', 'TRUSTED_PROXIES', 'unideployctl']

function searchDocs(query: string): SearchResultItem[] {
  const q = query.trim().toLowerCase()
  if (!q) {
    return DOC_CHAPTERS.map((ch) => ({
      id: ch.slug,
      chapterSlug: ch.slug,
      chapterTitle: ch.shortTitle,
      category: ch.category,
      title: ch.title,
      snippet: ch.description,
    }))
  }

  const hits: SearchResultItem[] = []
  for (const ch of DOC_CHAPTERS) {
    for (const sec of ch.sections) {
      let snippet = ''
      if (sec.title.toLowerCase().includes(q)) {
        snippet = sec.paragraphs?.[0] ?? sec.bullets?.[0] ?? ch.description
      } else {
        const p = sec.paragraphs?.find((item) => item.toLowerCase().includes(q))
        const b = sec.bullets?.find((item) => item.toLowerCase().includes(q))
        const st = sec.steps?.find(
          (item) => item.title.toLowerCase().includes(q) || item.detail.toLowerCase().includes(q),
        )
        const tb = sec.tables?.find(
          (t) =>
            (t.title ?? '').toLowerCase().includes(q) ||
            t.rows.some((r) => r.some((cell) => cell.toLowerCase().includes(q))),
        )
        const cb = sec.codeBlocks?.find(
          (c) => (c.title ?? '').toLowerCase().includes(q) || c.code.toLowerCase().includes(q),
        )
        if (p) snippet = p
        else if (b) snippet = b
        else if (st) snippet = `${st.title} — ${st.detail}`
        else if (tb) {
          const matchedRow = tb.rows.find((r) => r.some((cell) => cell.toLowerCase().includes(q)))
          snippet = matchedRow ? matchedRow.join(' · ') : (tb.title ?? sec.title)
        } else if (cb) {
          snippet = `命令 / 配置示例：${cb.title ?? cb.lang}`
        }
      }
      if (snippet) {
        hits.push({
          id: `${ch.slug}#${sec.id}`,
          chapterSlug: ch.slug,
          chapterTitle: ch.shortTitle,
          category: ch.category,
          sectionId: sec.id,
          title: sec.title,
          snippet: snippet.slice(0, 110),
        })
      }
    }
  }
  return hits.slice(0, 12)
}

export default function DocsSearchModal({ open, onClose }: DocsSearchModalProps) {
  const navigate = useNavigate()
  const inputRef = useRef<HTMLInputElement | null>(null)
  const [query, setQuery] = useState('')
  const [selectedIndex, setSelectedIndex] = useState(0)

  const results = useMemo(() => searchDocs(query), [query])

  useEffect(() => {
    if (!open) return
    setSelectedIndex(0)
    const id = window.setTimeout(() => inputRef.current?.focus(), 20)
    return () => window.clearTimeout(id)
  }, [open])

  useEffect(() => {
    setSelectedIndex(0)
  }, [query])

  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        onClose()
      } else if (e.key === 'ArrowDown') {
        e.preventDefault()
        setSelectedIndex((cur) => (results.length ? (cur + 1) % results.length : 0))
      } else if (e.key === 'ArrowUp') {
        e.preventDefault()
        setSelectedIndex((cur) => (results.length ? (cur - 1 + results.length) % results.length : 0))
      } else if (e.key === 'Enter' && results[selectedIndex]) {
        e.preventDefault()
        const target = results[selectedIndex]
        navigate(
          target.sectionId
            ? `/docs/${target.chapterSlug}#${target.sectionId}`
            : `/docs/${target.chapterSlug}`,
        )
        onClose()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [open, results, selectedIndex, navigate, onClose])

  if (!open) return null

  const openResult = (item: SearchResultItem) => {
    navigate(
      item.sectionId ? `/docs/${item.chapterSlug}#${item.sectionId}` : `/docs/${item.chapterSlug}`,
    )
    onClose()
  }

  return (
    <div
      className="ud-cmd-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label="文档快速搜索"
      onClick={onClose}
    >
      <div className="ud-cmd-modal" onClick={(e) => e.stopPropagation()}>
        <div className="ud-cmd-input-row">
          <SearchOutlined className="ud-cmd-search-icon" />
          <input
            ref={inputRef}
            type="text"
            className="ud-cmd-input"
            placeholder="搜索章节、参数名、报错码或 CLI 命令…"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
          {query && (
            <button
              type="button"
              className="ud-cmd-clear"
              onClick={() => setQuery('')}
              aria-label="清空搜索"
            >
              <CloseOutlined />
            </button>
          )}
          <kbd className="ud-cmd-kbd">ESC</kbd>
        </div>

        {!query && (
          <div className="ud-cmd-hotbar">
            <span className="ud-cmd-hotlabel">热门检索</span>
            {HOT_QUERIES.map((hot) => (
              <button
                key={hot}
                type="button"
                className="ud-cmd-hotchip"
                onClick={() => setQuery(hot)}
              >
                {hot}
              </button>
            ))}
          </div>
        )}

        <div className="ud-cmd-results">
          {results.length === 0 ? (
            <div className="ud-cmd-empty">
              未找到与「<strong>{query}</strong>」匹配的文档内容，试试搜索 <code>buildkit</code>、
              <code>Secret</code> 或 <code>unideployctl</code>
            </div>
          ) : (
            results.map((item, idx) => (
              <button
                key={item.id}
                type="button"
                className={`ud-cmd-item${idx === selectedIndex ? ' is-selected' : ''}`}
                onMouseEnter={() => setSelectedIndex(idx)}
                onClick={() => openResult(item)}
              >
                <span className="ud-cmd-item-icon">
                  {item.sectionId ? <FileTextOutlined /> : <BookOutlined />}
                </span>
                <span className="ud-cmd-item-main">
                  <span className="ud-cmd-item-meta">
                    <span>{item.category}</span>
                    <span className="ud-cmd-dot">·</span>
                    <span>{item.chapterTitle}</span>
                  </span>
                  <span className="ud-cmd-item-title">{item.title}</span>
                  <span className="ud-cmd-item-snip">{item.snippet}</span>
                </span>
                <ArrowRightOutlined className="ud-cmd-item-arrow" />
              </button>
            ))
          )}
        </div>

        <div className="ud-cmd-footer">
          <span>
            <kbd>↑</kbd> <kbd>↓</kbd> 选择
          </span>
          <span>
            <kbd>↵</kbd> 跳转
          </span>
          <span>
            <kbd>ESC</kbd> 关闭
          </span>
        </div>
      </div>
    </div>
  )
}
