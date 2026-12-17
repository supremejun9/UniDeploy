import {
  forwardRef,
  memo,
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
} from 'react'
import { DownloadOutlined, VerticalAlignBottomOutlined } from '@ant-design/icons'
import { Button, Input, Space, Typography, message } from 'antd'
import dayjs from 'dayjs'
import { terminal } from '../theme/tokens'
import { LINE_HEIGHT, visibleRange } from '../utils/logWindowing'
import { parseAnsiLineCached } from '../utils/ansi'
import { localizeLogTimestamp } from '../utils/format'

interface LogRowProps {
  line: string
  index: number
  hit: boolean
  /** 关键行高亮（如 SUCCESS / 构建完成）：绿色底纹，与搜索命中黄色底纹区分 */
  keyHit: boolean
  /** 错误行：红色底纹 + 左侧标记 */
  errorHit: boolean
  /** 展示行号（可自定义，如过滤后保留原始行号） */
  lineNo: number
  /** 自动换行模式：关闭虚拟定位，按文档流渲染 */
  wrapped?: boolean
  showLineNumbers?: boolean
  /** 拆分行首 [YYYY-MM-DD HH:mm:ss] 为弱化时间戳列（Dock 终端语义） */
  showTimestamp?: boolean
}

/** 搜索匹配计数扫描上限：超长日志只统计前 50000 行 */
const MATCH_SCAN_LIMIT = 50000

/** 行首时间戳：[2026-12-03 02:50:58] 或 [2026-12-03T02:50:58Z] */
const TS_PREFIX = /^\[(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:[^\]]*)?)\]\s?(.*)$/

/** 单行：props 稳定时 memo 跳过重渲染；ANSI 解析走缓存 */
const LogRow = memo(function LogRow({ line, index, lineNo, hit, keyHit, errorHit, showLineNumbers, wrapped, showTimestamp }: LogRowProps) {
  // 日志时间戳统一换算浏览器本地时区（后端带偏移的新日志；旧日志保持原样）
  const localized = localizeLogTimestamp(line)
  const ts = showTimestamp ? TS_PREFIX.exec(localized) : null
  const body = ts ? ts[2] : localized
  return (
    <div
      data-log-row={index}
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
        ...(keyHit ? { background: 'rgba(52, 211, 153, 0.12)', borderRadius: 2 } : {}),
        ...(hit ? { background: 'rgba(229, 192, 123, 0.14)', borderRadius: 2 } : {}),
        ...(errorHit ? { background: 'rgba(220, 38, 38, 0.18)', boxShadow: 'inset 2px 0 0 #EF4444', borderRadius: 2 } : {}),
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
            width: 44,
            textAlign: 'right',
            marginRight: 12,
            color: 'rgba(201,209,217,0.35)',
            background: terminal.background,
            userSelect: 'none',
          }}
        >
          {lineNo}
        </span>
      )}
      <span style={{ flex: 1, minWidth: 0 }}>
        {ts && <span className="ud-log-ts">{ts[1]}</span>}
        {parseAnsiLineCached(body).map((span, j) => (
          <span key={j} style={span.color ? { color: span.color } : undefined}>
            {span.text}
          </span>
        ))}
      </span>
    </div>
  )
})

/** 命令式句柄：外部统一工具栏接管复制/下载/跳转下一匹配时经 ref 调用 */
export interface LogViewerHandle {
  jumpToNextMatch: () => void
  jumpToNextError: () => void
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
  /** 错误行高亮关键词：命中后整行红底 + 左侧标记，工具栏出现「跳到错误」 */
  errorKeywords?: string[]
  /** 自动换行：关闭虚拟滚动，按文档流渲染全部行（适合右侧 Dock 窄栏） */
  wrap?: boolean
  /** 自定义行号（如「仅错误」过滤后保留原始行号） */
  lineNumbers?: number[]
  /** 关闭内置工具栏：操作收敛到外部统一工具栏时使用（默认 true，工具栏渲染在日志区上方不遮挡内容） */
  toolbar?: boolean
  /** 拆分行首时间戳为弱化列（DAG 日志 Dock 使用） */
  showTimestamp?: boolean
  /** 受控搜索关键字（与 toolbar=false 搭配；未传入时用内部输入态） */
  keyword?: string
  /** 匹配计数上报：供外部工具栏展示「N 行匹配」 */
  onMatchCount?: (count: number, capped: boolean) => void
  /** 错误行计数上报：供外部工具栏展示「错误 N」 */
  onErrorCount?: (count: number) => void
}

/**
 * 共享日志查看器（虚拟滚动）：
 * - 等高 windowing：只渲染可视行 + overscan，万行级日志实时流不再整表重渲染
 * - 长行不折行（whiteSpace: pre），容器横向滚动——终端语义，行号依赖等高对齐
 * - ANSI 颜色码渲染走 parseAnsiLineCached，解析结果按行内容缓存
 * - 关键词搜索 200ms debounce；匹配计数封顶前 50000 行
 * - Enter（搜索框）跳当前视口之后下一条匹配，末尾回绕
 * - 内容变化时自动滚动到底部（受控模式下由 follow 决定）
 * - 用户手动上滚后暂停自动跟随，出现"滚动到底部"按钮
 * - 一键复制 / 下载全部日志
 * - 虚拟滚动限制：鼠标选区复制仅覆盖可视窗口行；全量复制请用「复制全部」按钮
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
    showLineNumbers,
    highlightKeywords,
    errorKeywords,
    wrap = false,
    lineNumbers,
    toolbar = true,
    showTimestamp = false,
    keyword: keywordProp,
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
  const keyword = keywordProp ?? ownKeyword
  const setKeyword = setOwnKeyword
  const [deferredKw, setDeferredKw] = useState('')

  useEffect(() => {
    if (follow !== undefined) {
      followRef.current = follow
    }
  }, [follow])

  // 关键词 200ms debounce：流式日志下每击键全量计数太贵
  useEffect(() => {
    const t = setTimeout(() => setDeferredKw(keyword), 200)
    return () => clearTimeout(t)
  }, [keyword])

  // 视口高度：挂载后补测一次（首帧 ref 未挂载时拿不到 clientHeight），
  // 并随容器 resize 重算（抽屉高度/窗口尺寸变化）
  useEffect(() => {
    const el = boxRef.current
    if (!el) return
    setViewportH(el.clientHeight)
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => setViewportH(el.clientHeight))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  // 自动跟随：仅行数变化时滚动（依赖收窄到长度，避免每帧触发）
  useEffect(() => {
    const el = boxRef.current
    if (el && followRef.current && lines.length > 0) {
      el.scrollTop = el.scrollHeight
    }
  }, [lines.length])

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
    el.scrollTop = lines.length * LINE_HEIGHT
    setScrollTop(el.scrollTop)
    setShowJump(false)
  }

  const plainText = useMemo(
    () => copyText ?? lines.map(localizeLogTimestamp).join('\n'),
    [copyText, lines],
  )

  const kw = deferredKw.trim().toLowerCase()

  // 错误行扫描：与关键词搜索共用 50000 行上限，命中行整行红底并提供跳转
  // 以字符串作为 memo key，避免调用方每次渲染传入新数组导致滚动时重复全量扫描
  const errorKey = (errorKeywords ?? []).join('\u0000')
  const errKeys = useMemo(
    () => errorKey.split('\u0000').map((k) => k.toLowerCase()).filter(Boolean),
    [errorKey],
  )
  const errorMatch = useMemo(() => {
    if (errKeys.length === 0) return { count: 0, lineIdxs: [] as number[] }
    const n = Math.min(lines.length, MATCH_SCAN_LIMIT)
    const lineIdxs: number[] = []
    for (let i = 0; i < n; i++) {
      const line = lines[i].toLowerCase()
      if (errKeys.some((k) => line.includes(k))) lineIdxs.push(i)
    }
    return { count: lineIdxs.length, lineIdxs }
  }, [errKeys, lines])
  const errorSet = useMemo(() => new Set(errorMatch.lineIdxs), [errorMatch])

  // 可视区间：clientHeight 是布局值，从 ref 读取，scrollTop/挂载后变化驱动重算
  const range = useMemo(
    () => visibleRange(scrollTop, viewportH, lines.length),
    [scrollTop, viewportH, lines.length],
  )

  const rows = useMemo(() => {
    const out: React.ReactNode[] = []
    const start = wrap ? 0 : range.start
    const end = wrap ? lines.length : range.end
    for (let i = start; i < end; i++) {
      out.push(
        <LogRow
          key={i}
          index={i}
          lineNo={lineNumbers?.[i] ?? i + 1}
          line={lines[i]}
          hit={kw !== '' && lines[i].toLowerCase().includes(kw)}
          keyHit={!!highlightKeywords?.some((k) => k !== '' && lines[i].includes(k))}
          errorHit={errorSet.has(i)}
          showLineNumbers={showLineNumbers}
          showTimestamp={showTimestamp}
          wrapped={wrap}
        />,
      )
    }
    return out
  }, [range, lines, kw, showLineNumbers, highlightKeywords, errorSet, wrap, lineNumbers, showTimestamp])

  // 匹配扫描封顶：超长日志只扫前 50000 行；行号数组供 Enter 跳转复用
  const match = useMemo(() => {
    if (!kw) return { count: 0, capped: false, lineIdxs: [] as number[] }
    const n = Math.min(lines.length, MATCH_SCAN_LIMIT)
    const lineIdxs: number[] = []
    for (let i = 0; i < n; i++) {
      if (lines[i].toLowerCase().includes(kw)) lineIdxs.push(i)
    }
    return { count: lineIdxs.length, capped: lines.length > MATCH_SCAN_LIMIT, lineIdxs }
  }, [lines, kw])

  // 匹配计数上报：外部统一工具栏展示「N 行匹配」
  useEffect(() => {
    onMatchCount?.(match.count, match.capped)
  }, [match.count, match.capped, onMatchCount])

  // 错误行计数上报：外部工具栏决定是否展示「错误 N」跳转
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

  // Enter 跳转：定位当前视口之后的下一条匹配，末尾回绕到第一条；无匹配不动作
  const jumpToNextMatch = () => {
    const el = boxRef.current
    if (!el || match.lineIdxs.length === 0) return
    const currentLine = Math.floor(el.scrollTop / LINE_HEIGHT)
    const next = match.lineIdxs.find((i) => i > currentLine) ?? match.lineIdxs[0]
    followRef.current = false
    scrollToLine(next)
  }

  // 跳到下一条错误行：与关键词跳转同语义，末尾回绕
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
    jumpToNextError,
    copyAll,
    download,
  }))

  return (
    <div style={{ position: 'relative', height, display: 'flex', flexDirection: 'column' }}>
      {toolbar && (
        <Space
          style={{
            flex: 'none',
            justifyContent: 'flex-end',
            padding: '6px 12px',
            background: terminal.background,
            borderBottom: '1px solid rgba(255, 255, 255, 0.08)',
            borderTopLeftRadius: 8,
            borderTopRightRadius: 8,
          }}
          size={8}
          wrap
        >
          {kw !== '' && (
            <span
              style={{
                fontSize: 12,
                color: 'rgba(201,209,217,0.7)',
                fontFamily: "'JetBrains Mono', 'SF Mono', Consolas, monospace",
              }}
            >
              {match.count} 行匹配{match.capped ? `（前 ${MATCH_SCAN_LIMIT} 行）` : ''}
            </span>
          )}
          <Input.Search
            size="small"
            allowClear
            aria-label="搜索日志"
            placeholder="搜索日志…"
            prefix={<Typography.Text style={{ fontSize: 12, color: 'rgba(201,209,217,0.45)' }}>⌕</Typography.Text>}
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            onSearch={jumpToNextMatch}
            style={{ width: 200 }}
          />
          {extra}
          {errorMatch.count > 0 && (
            <Button size="small" danger onClick={jumpToNextError} title="跳到下一条错误行">
              错误 {errorMatch.count}
            </Button>
          )}
          {showJump && (
            <Button size="small" icon={<VerticalAlignBottomOutlined />} onClick={scrollToBottom}>
              滚动到底部
            </Button>
          )}
          <Button size="small" onClick={copyAll} disabled={plainText === ''}>
            复制全部
          </Button>
          <Button size="small" icon={<DownloadOutlined />} onClick={download} disabled={plainText === ''}>
            下载
          </Button>
        </Space>
      )}
      <pre
        ref={boxRef}
        onScroll={handleScroll}
        style={{
          background: terminal.background,
          color: terminal.foreground,
          boxSizing: 'border-box',
          padding: 12,
          borderRadius: toolbar ? '0 0 8px 8px' : 0,
          flex: 1,
          minHeight: 0,
          overflow: 'auto',
          fontSize: 12,
          lineHeight: '20px',
          margin: 0,
          whiteSpace: wrap ? 'pre-wrap' : 'pre',
          wordBreak: wrap ? 'break-all' : undefined,
        }}
      >
        {lines.length > 0 ? (
          <div style={{ position: 'relative', height: wrap ? 'auto' : lines.length * LINE_HEIGHT }}>{rows}</div>
        ) : (
          <Typography.Text style={{ color: 'rgba(201,209,217,0.6)' }}>
            {emptyText ?? '暂无日志输出…'}
          </Typography.Text>
        )}
      </pre>
    </div>
  )
})

export default LogViewer
