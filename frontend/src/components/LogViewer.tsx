import { useEffect, useMemo, useRef, useState } from 'react'
import { DownloadOutlined, VerticalAlignBottomOutlined } from '@ant-design/icons'
import { Button, Input, Space, Typography, message } from 'antd'
import dayjs from 'dayjs'
import { terminal } from '../theme/tokens'
import { parseAnsiLine } from '../utils/ansi'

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
  /** 每行前置行号（节点日志用；折行行不重复计数） */
  showLineNumbers?: boolean
}

/**
 * 共享日志查看器：
 * - ANSI 颜色码渲染（Jenkins 构建日志彩色输出）
 * - 关键词搜索：匹配行整行高亮并计数
 * - 内容变化时自动滚动到底部（受控模式下由 follow 决定）
 * - 用户手动上滚后暂停自动跟随，出现“滚动到底部”按钮
 * - 一键复制 / 下载全部日志
 */
export default function LogViewer({
  lines,
  emptyText,
  height = 420,
  extra,
  follow,
  copyText,
  downloadName,
  showLineNumbers,
}: LogViewerProps) {
  const boxRef = useRef<HTMLPreElement>(null)
  const followRef = useRef(true)
  const [showJump, setShowJump] = useState(false)
  const [keyword, setKeyword] = useState('')

  useEffect(() => {
    if (follow !== undefined) {
      followRef.current = follow
    }
  }, [follow])

  useEffect(() => {
    const el = boxRef.current
    if (el && followRef.current) {
      el.scrollTop = el.scrollHeight
    }
  }, [lines])

  const handleScroll = () => {
    const el = boxRef.current
    if (!el) return
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 40
    followRef.current = follow !== undefined ? follow && atBottom : atBottom
    setShowJump(!atBottom)
  }

  const scrollToBottom = () => {
    const el = boxRef.current
    if (!el) return
    followRef.current = true
    el.scrollTop = el.scrollHeight
    setShowJump(false)
  }

  const plainText = useMemo(() => copyText ?? lines.join('\n'), [copyText, lines])

  const matchCount = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    if (!kw) return 0
    return lines.filter((l) => l.toLowerCase().includes(kw)).length
  }, [lines, keyword])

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

  const kw = keyword.trim().toLowerCase()

  return (
    <div style={{ position: 'relative' }}>
      <Space style={{ position: 'absolute', top: 8, right: 12, zIndex: 2 }} size={8}>
        {kw !== '' && (
          <span
            style={{
              fontSize: 12,
              color: 'rgba(201,209,217,0.7)',
              fontFamily: "'JetBrains Mono', 'SF Mono', Consolas, monospace",
            }}
          >
            {matchCount} 行匹配
          </span>
        )}
        <Input
          size="small"
          allowClear
          placeholder="搜索日志…"
          prefix={<Typography.Text style={{ fontSize: 12, color: 'rgba(201,209,217,0.45)' }}>⌕</Typography.Text>}
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          style={{ width: 180 }}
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
      <pre
        ref={boxRef}
        onScroll={handleScroll}
        style={{
          background: terminal.background,
          color: terminal.foreground,
          padding: 16,
          paddingTop: 40,
          borderRadius: 8,
          height,
          overflow: 'auto',
          fontSize: 12,
          lineHeight: 1.7,
          margin: 0,
          whiteSpace: 'pre-wrap',
          wordBreak: 'break-all',
        }}
      >
        {lines.length > 0
          ? lines.map((line, i) => {
              const hit = kw !== '' && line.toLowerCase().includes(kw)
              return (
                <div
                  key={i}
                  style={
                    hit
                      ? { background: 'rgba(229, 192, 123, 0.14)', borderRadius: 2, display: 'flex' }
                      : { display: 'flex' }
                  }
                >
                  {showLineNumbers && (
                    <span
                      className="ud-log-lineno"
                      style={{
                        flexShrink: 0,
                        width: 44,
                        textAlign: 'right',
                        marginRight: 12,
                        color: 'rgba(201,209,217,0.35)',
                        userSelect: 'none',
                      }}
                    >
                      {i + 1}
                    </span>
                  )}
                  <span style={{ flex: 1, minWidth: 0 }}>
                    {parseAnsiLine(line).map((span, j) => (
                      <span
                        key={j}
                        style={span.color ? { color: span.color } : undefined}
                      >
                        {span.text}
                      </span>
                    ))}
                  </span>
                  {'\n'}
                </div>
              )
            })
          : (
            <Typography.Text style={{ color: 'rgba(201,209,217,0.6)' }}>
              {emptyText ?? '暂无日志输出…'}
            </Typography.Text>
          )}
      </pre>
    </div>
  )
}
