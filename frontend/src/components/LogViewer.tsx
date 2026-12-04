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

interface LogRowProps {
  line: string
  index: number
  hit: boolean
  /** 关键行高亮（如 SUCCESS / 构建完成）：绿色底纹，与搜索命中黄色底纹区分 */
  keyHit: boolean
  showLineNumbers?: boolean
}

/** 搜索匹配计数扫描上限：超长日志只统计前 50000 行 */
const MATCH_SCAN_LIMIT = 50000

/** 单行：props 稳定时 memo 跳过重渲染；ANSI 解析走缓存 */
const LogRow = memo(function LogRow({ line, index, hit, keyHit, showLineNumbers }: LogRowProps) {
  return (
    <div
      data-log-row={index}
      style={{
        position: 'absolute',
        top: index * LINE_HEIGHT,
        left: 0,
        width: 'max-content',
        minWidth: '100%',
        height: LINE_HEIGHT,
        display: 'flex',
        whiteSpace: 'pre',
        ...(keyHit ? { background: 'rgba(52, 211, 153, 0.12)', borderRadius: 2 } : {}),
        ...(hit ? { background: 'rgba(229, 192, 123, 0.14)', borderRadius: 2 } : {}),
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
          {index + 1}
        </span>
      )}
      <span style={{ flex: 1, minWidth: 0 }}>
        {parseAnsiLineCached(line).map((span, j) => (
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
  /** 关闭内置悬浮工具栏：操作收敛到外部统一工具栏时使用（默认 true 保持内嵌工具栏） */
  toolbar?: boolean
  /** 受控搜索关键字（与 toolbar=false 搭配；未传入时用内部输入态） */
  keyword?: string
  /** 匹配计数上报：供外部工具栏展示「N 行匹配」 */
  onMatchCount?: (count: number, capped: boolean) => void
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
    toolbar = true,
    keyword: keywordProp,
    onMatchCount,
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

  const plainText = useMemo(() => copyText ?? lines.join('\n'), [copyText, lines])

  const kw = deferredKw.trim().toLowerCase()

  // 可视区间：clientHeight 是布局值，从 ref 读取，scrollTop/挂载后变化驱动重算
  const range = useMemo(
    () => visibleRange(scrollTop, viewportH, lines.length),
    [scrollTop, viewportH, lines.length],
  )

  const rows = useMemo(() => {
    const out: React.ReactNode[] = []
    for (let i = range.start; i < range.end; i++) {
      out.push(
        <LogRow
          key={i}
          index={i}
          line={lines[i]}
          hit={kw !== '' && lines[i].toLowerCase().includes(kw)}
          keyHit={!!highlightKeywords?.some((k) => k !== '' && lines[i].includes(k))}
          showLineNumbers={showLineNumbers}
        />,
      )
    }
    return out
  }, [range, lines, kw, showLineNumbers, highlightKeywords])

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

  // Enter 跳转：定位当前视口之后的下一条匹配，末尾回绕到第一条；无匹配不动作
  const jumpToNextMatch = () => {
    const el = boxRef.current
    if (!el || match.lineIdxs.length === 0) return
    const currentLine = Math.floor(el.scrollTop / LINE_HEIGHT)
    const next = match.lineIdxs.find((i) => i > currentLine) ?? match.lineIdxs[0]
    followRef.current = false
    el.scrollTop = next * LINE_HEIGHT
    setScrollTop(el.scrollTop)
    setShowJump(true)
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
    copyAll,
    download,
  }))

  return (
    <div style={{ position: 'relative', height }}>
      {toolbar && (
        <Space style={{ position: 'absolute', top: 8, right: 12, zIndex: 2 }} size={8}>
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
          padding: toolbar ? 16 : 12,
          paddingTop: toolbar ? 40 : 12,
          borderRadius: toolbar ? 8 : 0,
          height: '100%',
          overflow: 'auto',
          fontSize: 12,
          lineHeight: '20px',
          margin: 0,
          whiteSpace: 'pre',
        }}
      >
        {lines.length > 0 ? (
          <div style={{ position: 'relative', height: lines.length * LINE_HEIGHT }}>{rows}</div>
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
