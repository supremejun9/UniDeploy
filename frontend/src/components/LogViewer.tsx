import {
  forwardRef,
  memo,
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
} from 'react'
import {
  CopyOutlined,
  DownloadOutlined,
  DownOutlined,
  FullscreenExitOutlined,
  FullscreenOutlined,
  MenuOutlined,
  NumberOutlined,
  UpOutlined,
  VerticalAlignBottomOutlined,
} from '@ant-design/icons'
import { Button, Input, Space, Tooltip, Typography, message } from 'antd'
import dayjs from 'dayjs'
import { fontMono, terminal } from '../theme/tokens'
import { LINE_HEIGHT, visibleRange } from '../utils/logWindowing'
import { parseAnsiLineCached } from '../utils/ansi'
import { localizeLogTimestamp } from '../utils/format'

export type LogLevelFilter = 'all' | 'error' | 'warn_error'

interface LogRowProps {
  line: string
  index: number
  hit: boolean
  /** 当前跳转聚焦的搜索命中行 */
  activeHit: boolean
  /** 关键词（用于行内精确高亮） */
  highlightKw: string
  /** 关键行高亮（如 SUCCESS / 构建完成）：绿色底纹，与搜索命中黄色底纹区分 */
  keyHit: boolean
  /** 错误行：红色底纹 + 左侧标记 */
  errorHit: boolean
  /** 警告行：琥珀色底纹 + 左侧标记 */
  warnHit: boolean
  /** 展示行号（可自定义，如过滤后保留原始行号） */
  lineNo: number
  /** 自动换行模式：关闭虚拟定位，按文档流渲染 */
  wrapped?: boolean
  showLineNumbers?: boolean
  /** 拆分行首 [YYYY-MM-DD HH:mm:ss] 为弱化时间戳列 */
  showTimestamp?: boolean
}

/** 搜索匹配计数扫描上限：超长日志只统计前 50000 行 */
const MATCH_SCAN_LIMIT = 50000

/** 行首时间戳：[2026-12-03 02:50:58] 或 [2026-12-03T02:50:58Z] */
const TS_PREFIX = /^\[(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:[^\]]*)?)\]\s?(.*)$/

/** 常见结构化日志级别正则（用于无 ANSI 时的语义着色与级别筛选） */
const ERROR_LEVEL_RE = /\b(error|fatal|panic|exception|traceback|err)\b|失败|异常/i
const WARN_LEVEL_RE = /\b(warn|warning)\b|警告/i
const INFO_LEVEL_RE = /\binfo\b/i
const DEBUG_LEVEL_RE = /\b(debug|trace)\b/i

function semanticColorOf(body: string): string | undefined {
  if (ERROR_LEVEL_RE.test(body)) return '#FCA5A5'
  if (WARN_LEVEL_RE.test(body)) return '#FCD34D'
  if (DEBUG_LEVEL_RE.test(body)) return '#94A3B8'
  if (INFO_LEVEL_RE.test(body)) return '#E2E8F0'
  return undefined
}

function renderTextWithKeyword(text: string, kw: string, activeHit: boolean): React.ReactNode {
  if (!kw) return text
  const lower = text.toLowerCase()
  const parts: React.ReactNode[] = []
  let start = 0
  let pos = lower.indexOf(kw, start)
  if (pos === -1) return text
  let seg = 0
  while (pos !== -1) {
    if (pos > start) parts.push(text.slice(start, pos))
    parts.push(
      <mark key={seg++} className={activeHit ? 'ud-log-hl is-active' : 'ud-log-hl'}>
        {text.slice(pos, pos + kw.length)}
      </mark>,
    )
    start = pos + kw.length
    pos = lower.indexOf(kw, start)
  }
  if (start < text.length) parts.push(text.slice(start))
  return parts
}

/** 单行：props 稳定时 memo 跳过重渲染；ANSI 解析走缓存；支持行内关键词高亮与无 ANSI 语义着色 */
const LogRow = memo(function LogRow({
  line,
  index,
  lineNo,
  hit,
  activeHit,
  highlightKw,
  keyHit,
  errorHit,
  warnHit,
  showLineNumbers,
  wrapped,
  showTimestamp,
}: LogRowProps) {
  const localized = localizeLogTimestamp(line)
  const ts = showTimestamp ? TS_PREFIX.exec(localized) : null
  const body = ts ? ts[2] : localized
  const ansiSpans = parseAnsiLineCached(body)
  const hasAnsiColor = ansiSpans.some((s) => !!s.color)
  const fallbackColor = hasAnsiColor ? undefined : semanticColorOf(body)

  const rowBg = errorHit
    ? { background: 'rgba(220, 38, 38, 0.18)', boxShadow: 'inset 2px 0 0 #EF4444', borderRadius: 2 }
    : hit
      ? {
          background: activeHit ? 'rgba(245, 158, 11, 0.24)' : 'rgba(229, 192, 123, 0.14)',
          boxShadow: activeHit ? 'inset 2px 0 0 #F59E0B' : undefined,
          borderRadius: 2,
        }
      : warnHit
        ? { background: 'rgba(245, 158, 11, 0.08)', boxShadow: 'inset 2px 0 0 #F59E0B', borderRadius: 2 }
        : keyHit
          ? { background: 'rgba(52, 211, 153, 0.12)', borderRadius: 2 }
          : {}

  return (
    <div
      data-log-row={index}
      className={activeHit ? 'ud-log-row is-active-match' : 'ud-log-row'}
      style={{
        ...(wrapped
          ? { position: 'static', paddingBlock: 1 }
          : { position: 'absolute', top: index * LINE_HEIGHT, height: LINE_HEIGHT }),
        left: 0,
        width: wrapped ? 'auto' : 'max-content',
        minWidth: '100%',
        display: 'flex',
        whiteSpace: wrapped ? 'pre-wrap' : 'pre',
        wordBreak: wrapped ? 'break-all' : undefined,
        ...rowBg,
      }}
    >
      {showLineNumbers && (
        <span
          className="ud-log-lineno"
          style={{
            position: 'sticky',
            left: 0,
            zIndex: 1,
            flexShrink: 0,
            minWidth: 46,
            paddingRight: 10,
            marginRight: 12,
            borderRight: '1px solid rgba(201,209,217,0.14)',
            textAlign: 'right',
            color: 'rgba(201,209,217,0.58)',
            background: terminal.background,
            userSelect: 'none',
            fontVariantNumeric: 'tabular-nums',
          }}
        >
          {lineNo}
        </span>
      )}
      <span style={{ flex: 1, minWidth: 0, color: fallbackColor }}>
        {ts && <span className="ud-log-ts">{ts[1]}</span>}
        {ansiSpans.map((span, j) => (
          <span key={j} style={span.color ? { color: span.color } : undefined}>
            {hit && highlightKw ? renderTextWithKeyword(span.text, highlightKw, activeHit) : span.text}
          </span>
        ))}
      </span>
    </div>
  )
})

/** 命令式句柄：外部统一工具栏接管复制/下载/跳转上下匹配时经 ref 调用 */
export interface LogViewerHandle {
  jumpToNextMatch: () => void
  jumpToPrevMatch: () => void
  jumpToNextError: () => void
  scrollToBottom: () => void
  copyAll: () => void
  download: () => void
}

interface LogViewerProps {
  lines: string[]
  /** 内容为空时的占位文案 */
  emptyText?: string
  /** 日志区高度（默认撑满抽屉/容器） */
  height?: number | string
  /** 顶部右侧的附加操作 */
  extra?: React.ReactNode
  /** 可选的受控自动滚动开关（传入后由外部控制跟随行为） */
  follow?: boolean
  /** 一键复制的文本（默认 lines 拼接；可传入诊断+日志的合并文本） */
  copyText?: string
  /** 下载文件名（默认带时间戳） */
  downloadName?: string
  /** 每行前置行号 */
  showLineNumbers?: boolean
  /** 关键行高亮关键词：日志行包含任一关键词即整行绿色底纹（如 SUCCESS / 构建完成） */
  highlightKeywords?: string[]
  /** 错误行高亮关键词：命中后整行红底 + 左侧标记，工具栏出现「错误 N」跳转 */
  errorKeywords?: string[]
  /** 自动换行：关闭虚拟滚动，按文档流渲染全部行 */
  wrap?: boolean
  /** 自定义行号（如「仅错误」过滤后保留原始行号） */
  lineNumbers?: number[]
  /** 关闭内置工具栏：操作收敛到外部统一工具栏时使用（默认 true） */
  toolbar?: boolean
  /** 拆分行首时间戳为弱化列 */
  showTimestamp?: boolean
  /** 受控搜索关键字（与 toolbar=false 搭配；未传入时用内部输入态） */
  keyword?: string
  /** 受控日志级别过滤（不传时在内置工具栏中自管理） */
  levelFilter?: LogLevelFilter
  /** 匹配计数上报：供外部工具栏展示「N 行匹配」 */
  onMatchCount?: (count: number, capped: boolean) => void
  /** 错误行计数上报：供外部工具栏展示「错误 N」 */
  onErrorCount?: (count: number) => void
}

/**
 * 共享日志查看器（虚拟滚动终端）：
 * - 等高 windowing + 自动换行模式切换
 * - ANSI 颜色码 + 无 ANSI 日志自动语义分级着色（ERROR / WARN / INFO / DEBUG）
 * - 关键词行内高亮 + 上/下一处匹配跳转 + 级别筛选（全部 / 仅错误 / 告警+错误）
 * - 悬浮「回到底部」按钮（内外工具栏模式均可触发）、行号切换、全屏查看、一键复制与下载
 */
const LogViewer = forwardRef<LogViewerHandle, LogViewerProps>(function LogViewer(
  {
    lines,
    emptyText,
    height = 420,
    extra,
    follow,
    copyText,
    downloadName,
    showLineNumbers: showLineNumbersProp,
    highlightKeywords,
    errorKeywords,
    wrap: wrapProp,
    lineNumbers: lineNumbersProp,
    toolbar = true,
    showTimestamp = false,
    keyword: keywordProp,
    levelFilter: levelFilterProp,
    onMatchCount,
    onErrorCount,
  },
  ref,
) {
  const boxRef = useRef<HTMLPreElement>(null)
  const followRef = useRef(true)
  const [showJump, setShowJump] = useState(false)
  const [scrollTop, setScrollTop] = useState(0)
  const [viewportH, setViewportH] = useState(0)
  const [ownKeyword, setOwnKeyword] = useState('')
  const [ownWrap, setOwnWrap] = useState(false)
  const [ownLineNumbers, setOwnLineNumbers] = useState<boolean | undefined>(undefined)
  const [ownLevelFilter, setOwnLevelFilter] = useState<LogLevelFilter>('all')
  const [fullscreen, setFullscreen] = useState(false)
  const [activeMatchPos, setActiveMatchPos] = useState(-1)

  const keyword = keywordProp ?? ownKeyword
  const setKeyword = setOwnKeyword
  const effectiveWrap = wrapProp ?? ownWrap
  const effectiveShowLineNumbers = ownLineNumbers ?? !!showLineNumbersProp
  const effectiveLevelFilter = levelFilterProp ?? ownLevelFilter
  const [deferredKw, setDeferredKw] = useState('')

  useEffect(() => {
    if (follow !== undefined) {
      followRef.current = follow
    }
  }, [follow])

  // ESC 退出全屏
  useEffect(() => {
    if (!fullscreen) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setFullscreen(false)
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [fullscreen])

  // 关键词 200ms debounce：流式日志下每击键全量计数太贵
  useEffect(() => {
    const t = setTimeout(() => {
      setDeferredKw(keyword)
      setActiveMatchPos(-1)
    }, 200)
    return () => clearTimeout(t)
  }, [keyword])

  // 视口高度：挂载后补测一次，并随容器 resize 重算
  useEffect(() => {
    const el = boxRef.current
    if (!el) return
    setViewportH(el.clientHeight)
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => setViewportH(el.clientHeight))
    ro.observe(el)
    return () => ro.disconnect()
  }, [fullscreen])

  const errorKey = (errorKeywords ?? []).join('\u0000')
  const errKeys = useMemo(
    () => errorKey.split('\u0000').map((k) => k.toLowerCase()).filter(Boolean),
    [errorKey],
  )

  // 基于级别筛选派生可见行与原始行号
  const { visibleLines, visibleLineNumbers, totalErrorCount, totalWarnCount } = useMemo(() => {
    let errCount = 0
    let warnCount = 0
    const filtered: string[] = []
    const nums: number[] = []
    const scanLimit = Math.min(lines.length, MATCH_SCAN_LIMIT)
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i]
      let isErr = false
      let isWarn = false
      if (i < scanLimit) {
        const lower = line.toLowerCase()
        isErr = errKeys.length > 0 ? errKeys.some((k) => lower.includes(k)) : ERROR_LEVEL_RE.test(line)
        isWarn = !isErr && WARN_LEVEL_RE.test(line)
        if (isErr) errCount++
        if (isWarn) warnCount++
      }
      if (
        effectiveLevelFilter === 'all' ||
        (effectiveLevelFilter === 'error' && isErr) ||
        (effectiveLevelFilter === 'warn_error' && (isErr || isWarn))
      ) {
        filtered.push(line)
        nums.push(lineNumbersProp?.[i] ?? i + 1)
      }
    }
    return {
      visibleLines: effectiveLevelFilter === 'all' ? lines : filtered,
      visibleLineNumbers: effectiveLevelFilter === 'all' ? lineNumbersProp : nums,
      totalErrorCount: errCount,
      totalWarnCount: warnCount,
    }
  }, [lines, errKeys, effectiveLevelFilter, lineNumbersProp])

  // 自动跟随：仅行数变化时滚动
  useEffect(() => {
    const el = boxRef.current
    if (el && followRef.current && visibleLines.length > 0) {
      el.scrollTop = el.scrollHeight
    }
  }, [visibleLines.length])

  const handleScroll = () => {
    const el = boxRef.current
    if (!el) return
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 40
    followRef.current = follow !== undefined ? follow && atBottom : atBottom
    setScrollTop(el.scrollTop)
    setViewportH(el.clientHeight)
    setShowJump(!atBottom)
  }

  const scrollToBottom = () => {
    const el = boxRef.current
    if (!el) return
    followRef.current = true
    el.scrollTop = effectiveWrap ? el.scrollHeight : visibleLines.length * LINE_HEIGHT
    setScrollTop(el.scrollTop)
    setShowJump(false)
  }

  const plainText = useMemo(
    () => copyText ?? lines.map(localizeLogTimestamp).join('\n'),
    [copyText, lines],
  )

  const kw = deferredKw.trim().toLowerCase()

  // 错误行索引（用于 errorKeywords 高亮 + 跳到下一错误）
  const errorMatch = useMemo(() => {
    if (errKeys.length === 0) return { count: 0, lineIdxs: [] as number[] }
    const n = Math.min(visibleLines.length, MATCH_SCAN_LIMIT)
    const lineIdxs: number[] = []
    for (let i = 0; i < n; i++) {
      const line = visibleLines[i].toLowerCase()
      if (errKeys.some((k) => line.includes(k))) lineIdxs.push(i)
    }
    return { count: lineIdxs.length, lineIdxs }
  }, [errKeys, visibleLines])
  const errorSet = useMemo(() => new Set(errorMatch.lineIdxs), [errorMatch])

  // 匹配扫描封顶：超长日志只扫前 50000 行
  const match = useMemo(() => {
    if (!kw) return { count: 0, capped: false, lineIdxs: [] as number[] }
    const n = Math.min(visibleLines.length, MATCH_SCAN_LIMIT)
    const lineIdxs: number[] = []
    for (let i = 0; i < n; i++) {
      if (visibleLines[i].toLowerCase().includes(kw)) lineIdxs.push(i)
    }
    return { count: lineIdxs.length, capped: visibleLines.length > MATCH_SCAN_LIMIT, lineIdxs }
  }, [visibleLines, kw])

  const activeLineIdx =
    activeMatchPos >= 0 && activeMatchPos < match.lineIdxs.length
      ? match.lineIdxs[activeMatchPos]
      : -1

  // 匹配计数上报
  useEffect(() => {
    onMatchCount?.(match.count, match.capped)
  }, [match.count, match.capped, onMatchCount])

  // 错误行计数上报
  useEffect(() => {
    onErrorCount?.(errorMatch.count)
  }, [errorMatch.count, onErrorCount])

  const scrollToLine = (lineIdx: number) => {
    const el = boxRef.current
    if (!el) return
    const target = el.querySelector(`[data-log-row="${lineIdx}"]`) as HTMLElement | null
    const offset = target?.offsetTop ?? 0
    el.scrollTop = offset > 0 || lineIdx === 0 ? offset : lineIdx * LINE_HEIGHT
    setScrollTop(el.scrollTop)
    setShowJump(true)
  }

  const jumpToNextMatch = () => {
    const el = boxRef.current
    if (!el || match.lineIdxs.length === 0) return
    let nextPos: number
    if (activeMatchPos >= 0 && activeMatchPos < match.lineIdxs.length) {
      nextPos = (activeMatchPos + 1) % match.lineIdxs.length
    } else {
      const currentLine = Math.floor(el.scrollTop / LINE_HEIGHT)
      const found = match.lineIdxs.findIndex((i) => i > currentLine)
      nextPos = found >= 0 ? found : 0
    }
    setActiveMatchPos(nextPos)
    followRef.current = false
    scrollToLine(match.lineIdxs[nextPos])
  }

  const jumpToPrevMatch = () => {
    const el = boxRef.current
    if (!el || match.lineIdxs.length === 0) return
    let prevPos: number
    if (activeMatchPos >= 0 && activeMatchPos < match.lineIdxs.length) {
      prevPos = (activeMatchPos - 1 + match.lineIdxs.length) % match.lineIdxs.length
    } else {
      const currentLine = Math.floor(el.scrollTop / LINE_HEIGHT)
      let found = -1
      for (let idx = match.lineIdxs.length - 1; idx >= 0; idx--) {
        if (match.lineIdxs[idx] < currentLine) {
          found = idx
          break
        }
      }
      prevPos = found >= 0 ? found : match.lineIdxs.length - 1
    }
    setActiveMatchPos(prevPos)
    followRef.current = false
    scrollToLine(match.lineIdxs[prevPos])
  }

  const jumpToNextError = () => {
    const el = boxRef.current
    if (!el || errorMatch.lineIdxs.length === 0) return
    const currentLine = Math.floor(el.scrollTop / LINE_HEIGHT)
    const next = errorMatch.lineIdxs.find((i) => i > currentLine) ?? errorMatch.lineIdxs[0]
    followRef.current = false
    scrollToLine(next)
  }

  const copyAll = async () => {
    if (!plainText) {
      message.warning('暂无可复制的内容')
      return
    }
    try {
      await navigator.clipboard.writeText(plainText)
      message.success('已复制全部内容')
    } catch {
      message.error('复制失败，请手动选择复制')
    }
  }

  const download = () => {
    if (!plainText) {
      message.warning('暂无可下载的内容')
      return
    }
    const blob = new Blob([plainText], { type: 'text/plain;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = downloadName ?? `unideploy-log-${dayjs().format('YYYYMMDD-HHmmss')}.txt`
    a.click()
    URL.revokeObjectURL(url)
  }

  useImperativeHandle(ref, () => ({
    jumpToNextMatch,
    jumpToPrevMatch,
    jumpToNextError,
    scrollToBottom,
    copyAll,
    download,
  }))

  const range = useMemo(
    () => visibleRange(scrollTop, viewportH, visibleLines.length),
    [scrollTop, viewportH, visibleLines.length],
  )

  const rows = useMemo(() => {
    const out: React.ReactNode[] = []
    const start = effectiveWrap ? 0 : range.start
    const end = effectiveWrap ? visibleLines.length : range.end
    for (let i = start; i < end; i++) {
      const line = visibleLines[i]
      const isHit = kw !== '' && line.toLowerCase().includes(kw)
      const isErr = errorSet.has(i)
      const isWarn = !isErr && WARN_LEVEL_RE.test(line)
      out.push(
        <LogRow
          key={i}
          index={i}
          lineNo={visibleLineNumbers?.[i] ?? i + 1}
          line={line}
          hit={isHit}
          activeHit={i === activeLineIdx}
          highlightKw={kw}
          keyHit={!!highlightKeywords?.some((k) => k !== '' && line.includes(k))}
          errorHit={isErr}
          warnHit={isWarn}
          showLineNumbers={effectiveShowLineNumbers}
          showTimestamp={showTimestamp}
          wrapped={effectiveWrap}
        />,
      )
    }
    return out
  }, [
    range,
    visibleLines,
    visibleLineNumbers,
    kw,
    activeLineIdx,
    effectiveShowLineNumbers,
    highlightKeywords,
    errorSet,
    effectiveWrap,
    showTimestamp,
  ])

  const containerStyle: React.CSSProperties = fullscreen
    ? {
        position: 'fixed',
        inset: 16,
        zIndex: 1200,
        display: 'flex',
        flexDirection: 'column',
        borderRadius: 10,
        overflow: 'hidden',
        boxShadow: '0 24px 64px rgba(0, 0, 0, 0.55)',
        border: '1px solid rgba(255, 255, 255, 0.12)',
        background: terminal.background,
      }
    : { position: 'relative', height, minWidth: 0, display: 'flex', flexDirection: 'column' }

  return (
    <div style={containerStyle} className={fullscreen ? 'ud-log-fullscreen' : undefined}>
      {toolbar && (
        <div
          className="ud-log-toolbar"
          style={{
            flex: 'none',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            flexWrap: 'wrap',
            gap: 8,
            padding: '7px 12px',
            background: terminal.background,
            borderBottom: '1px solid rgba(255, 255, 255, 0.08)',
            borderTopLeftRadius: fullscreen ? 0 : 8,
            borderTopRightRadius: fullscreen ? 0 : 8,
          }}
        >
          <Space size={4} wrap>
            <button
              type="button"
              className={`ud-log-level-pill${effectiveLevelFilter === 'all' ? ' is-active' : ''}`}
              onClick={() => setOwnLevelFilter('all')}
            >
              全部 {lines.length}
            </button>
            {totalErrorCount > 0 && (
              <button
                type="button"
                className={`ud-log-level-pill is-error${effectiveLevelFilter === 'error' ? ' is-active' : ''}`}
                onClick={() => setOwnLevelFilter(effectiveLevelFilter === 'error' ? 'all' : 'error')}
              >
                仅错误 {totalErrorCount}
              </button>
            )}
            {totalWarnCount > 0 && (
              <button
                type="button"
                className={`ud-log-level-pill is-warn${effectiveLevelFilter === 'warn_error' ? ' is-active' : ''}`}
                onClick={() =>
                  setOwnLevelFilter(effectiveLevelFilter === 'warn_error' ? 'all' : 'warn_error')
                }
              >
                告警+错误 {totalErrorCount + totalWarnCount}
              </button>
            )}
            {errorMatch.count > 0 && effectiveLevelFilter === 'all' && (
              <Button size="small" danger onClick={jumpToNextError} title="跳到下一条错误行">
                定位错误
              </Button>
            )}
          </Space>

          <Space size={6} wrap>
            {kw !== '' && (
              <span
                style={{
                  fontSize: 12,
                  color: 'rgba(201,209,217,0.75)',
                  fontFamily: fontMono,
                }}
              >
                {activeMatchPos >= 0 ? `${activeMatchPos + 1}/` : ''}
                {match.count} 行匹配{match.capped ? `（前 ${MATCH_SCAN_LIMIT} 行）` : ''}
              </span>
            )}
            <Input.Search
              size="small"
              allowClear
              aria-label="搜索日志"
              placeholder="搜索日志…"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
              onSearch={jumpToNextMatch}
              style={{ width: 196 }}
            />
            {kw !== '' && match.count > 0 && (
              <Space.Compact size="small">
                <Tooltip title="上一处匹配">
                  <Button
                    size="small"
                    aria-label="上一处匹配"
                    icon={<UpOutlined />}
                    onClick={jumpToPrevMatch}
                  />
                </Tooltip>
                <Tooltip title="下一处匹配">
                  <Button
                    size="small"
                    aria-label="下一处匹配"
                    icon={<DownOutlined />}
                    onClick={jumpToNextMatch}
                  />
                </Tooltip>
              </Space.Compact>
            )}
            {extra}
            {wrapProp === undefined && (
              <Tooltip title="切换自动换行">
                <Button
                  size="small"
                  type={effectiveWrap ? 'primary' : 'default'}
                  icon={<MenuOutlined />}
                  onClick={() => setOwnWrap((v) => !v)}
                >
                  换行
                </Button>
              </Tooltip>
            )}
            <Tooltip title="切换行号">
              <Button
                size="small"
                type={effectiveShowLineNumbers ? 'primary' : 'default'}
                icon={<NumberOutlined />}
                aria-label="切换行号"
                onClick={() => setOwnLineNumbers(!effectiveShowLineNumbers)}
              />
            </Tooltip>
            {showJump && (
              <Button size="small" icon={<VerticalAlignBottomOutlined />} onClick={scrollToBottom}>
                滚动到底部
              </Button>
            )}
            <Button size="small" icon={<CopyOutlined />} onClick={copyAll} disabled={plainText === ''}>
              复制全部
            </Button>
            <Button size="small" icon={<DownloadOutlined />} onClick={download} disabled={plainText === ''}>
              下载
            </Button>
            <Tooltip title={fullscreen ? '退出全屏 (Esc)' : '全屏查看'}>
              <Button
                size="small"
                aria-label={fullscreen ? '退出全屏' : '全屏查看'}
                icon={fullscreen ? <FullscreenExitOutlined /> : <FullscreenOutlined />}
                onClick={() => setFullscreen((v) => !v)}
              />
            </Tooltip>
          </Space>
        </div>
      )}
      <div style={{ position: 'relative', flex: 1, minHeight: 0, minWidth: 0, display: 'flex', flexDirection: 'column' }}>
        <pre
          ref={boxRef}
          onScroll={handleScroll}
          style={{
            background: terminal.background,
            color: terminal.foreground,
            fontFamily: fontMono,
            boxSizing: 'border-box',
            padding: 12,
            borderRadius: toolbar && !fullscreen ? '0 0 8px 8px' : 0,
            flex: 1,
            minHeight: 0,
            minWidth: 0,
            ...(effectiveWrap
              ? { overflowX: 'hidden', overflowY: 'auto' }
              : { overflow: 'auto' }),
            fontSize: 12,
            lineHeight: '20px',
            margin: 0,
            whiteSpace: effectiveWrap ? 'pre-wrap' : 'pre',
            wordBreak: effectiveWrap ? 'break-all' : undefined,
          }}
        >
          {visibleLines.length > 0 ? (
            <div style={{ position: 'relative', height: effectiveWrap ? 'auto' : visibleLines.length * LINE_HEIGHT }}>
              {rows}
            </div>
          ) : (
            <Typography.Text style={{ color: 'rgba(201,209,217,0.6)' }}>
              {effectiveLevelFilter !== 'all' && lines.length > 0
                ? '当前级别筛选下没有匹配的日志行'
                : (emptyText ?? '暂无日志输出…')}
            </Typography.Text>
          )}
        </pre>
        {showJump && !toolbar && (
          <button
            type="button"
            className="ud-log-floating-bottom"
            onClick={scrollToBottom}
            aria-label="滚动到底部"
          >
            <VerticalAlignBottomOutlined /> 回到底部
          </button>
        )}
      </div>
    </div>
  )
})

export default LogViewer
