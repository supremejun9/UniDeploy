import { useEffect, useRef, useState } from 'react'
import { VerticalAlignBottomOutlined } from '@ant-design/icons'
import { Button, Space, Typography, message } from 'antd'
import { terminal } from '../theme/tokens'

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
}

/**
 * 共享日志查看器：
 * - 内容变化时自动滚动到底部（受控模式下由 follow 决定）
 * - 用户手动上滚后暂停自动跟随，出现“滚动到底部”按钮
 * - 一键复制全部日志
 */
export default function LogViewer({ lines, emptyText, height = 420, extra, follow, copyText }: LogViewerProps) {
  const boxRef = useRef<HTMLPreElement>(null)
  const followRef = useRef(true)
  const [showJump, setShowJump] = useState(false)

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

  const copyAll = async () => {
    const text = copyText ?? lines.join('\n')
    if (!text) {
      message.warning('暂无可复制的内容')
      return
    }
    try {
      await navigator.clipboard.writeText(text)
      message.success('已复制全部内容')
    } catch {
      message.error('复制失败，请手动选择复制')
    }
  }

  return (
    <div style={{ position: 'relative' }}>
      <Space style={{ position: 'absolute', top: 8, right: 12, zIndex: 2 }}>
        {extra}
        {showJump && (
          <Button size="small" icon={<VerticalAlignBottomOutlined />} onClick={scrollToBottom}>
            滚动到底部
          </Button>
        )}
        <Button size="small" onClick={copyAll} disabled={(copyText ?? lines.join('\n')) === ''}>
          复制全部
        </Button>
      </Space>
      <pre
        ref={boxRef}
        onScroll={handleScroll}
        style={{
          background: terminal.background,
          color: terminal.foreground,
          padding: 16,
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
        {lines.length > 0 ? lines.join('\n') : (
          <Typography.Text type="secondary" style={{ color: 'rgba(201,209,217,0.6)' }}>
            {emptyText ?? '暂无日志输出…'}
          </Typography.Text>
        )}
      </pre>
    </div>
  )
}
