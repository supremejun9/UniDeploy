import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import {
  CloseOutlined,
  CopyOutlined,
  DownloadOutlined,
  DownOutlined,
  FilterOutlined,
  FullscreenExitOutlined,
  FullscreenOutlined,
  MenuOutlined,
  UpOutlined,
} from '@ant-design/icons'
import { Button, Input, Modal, Space, Tooltip, Typography } from 'antd'
import LogViewer, { type LogViewerHandle } from './LogViewer'
import StatusTag from './StatusTag'
import { BUILD_STATUS_TEXT } from './ui/statusMeta'
import { ui } from '../theme/tokens'

/** 终态集合：进入终态后头部显示「已结束（日志快照）」 */
const TERMINAL_STATUSES = new Set(['success', 'failed', 'aborted', 'skipped', 'rollback'])
/** 默认关键行高亮：常量引用避免每次渲染触发 LogViewer 行重算 */
const DEFAULT_HIGHLIGHT_KEYWORDS = ['SUCCESS', '构建完成']

export interface BuildLogModalProps {
  isOpen: boolean
  onClose: () => void
  /** 头部标题（默认「构建详情 · DAG 运行」） */
  title?: string
  /** 运行状态：驱动头部状态徽标与「已结束（日志快照）」说明 */
  status: string
  /** 覆盖状态徽标文案（如构建 pending 显示「排队中」、节点状态自定义文案） */
  statusText?: string
  /** 终端输出的日志文本数组 */
  logs: string[]
  /** 蓝底提示横幅（如 DAG 运行的「无 Jenkins 阶段视图」说明） */
  banner?: ReactNode
  /** 终端上方的附加内容（阶段视图 / 失败诊断 / 审批面板等） */
  children?: ReactNode
  /** 头部右侧附加徽标（实时 / 轮询中） */
  liveBadge?: ReactNode
  /** 模态窗标题行附加操作（如 S6「独立页打开」/「查看 DAG 画布」） */
  headerExtra?: ReactNode
  /** 一键复制的文本（默认 logs 拼接；可传诊断+日志合并文本） */
  copyText?: string
  emptyText?: string
  showLineNumbers?: boolean
  downloadName?: string
  /** 关键行高亮关键词（默认 SUCCESS 与 构建完成） */
  highlightKeywords?: string[]
  /** 错误行高亮关键词（命中后整行红底 + 左侧标记） */
  errorKeywords?: string[]
  /** 弹窗（默认）或内嵌右侧 Dock */
  variant?: 'modal' | 'dock'
  /** Dock 底部附加信息（如上下游节点） */
  footer?: ReactNode
  /** Dock 标题行右侧主体（节点名 · 耗时） */
  dockSubject?: ReactNode
  /** Dock 标题下方元信息行（类型 / ref / 结束态） */
  dockMeta?: ReactNode
  /** Dock 宽度加宽态控制（用于运行页同屏读长日志） */
  dockExpanded?: boolean
  onToggleDockExpand?: () => void
}

/**
 * 全局统一构建/DAG 日志外壳：
 * - variant="modal"（默认）：居中模态 + 半透明模糊遮罩
 * - variant="dock"：运行页右侧内嵌 Dock，保持画布/时间线与日志同屏
 * - 头部：标题 + 状态徽标（● 成功 / ● 失败 / ● 构建中）+「已结束（日志快照）」+ 关闭/返回
 * - 蓝底提示横幅位（banner）与终端上方内容位（children）由调用方注入
 * - 终端区复用共享 LogViewer：虚拟滚动、实时搜索过滤、复制全部、下载；
 *   SUCCESS / 构建完成 关键行整行绿色高亮，错误行红底并支持跳转
 * 全平台日志外壳统一收敛于此，改样式只需改这一处。
 */
export default function BuildLogModal({
  isOpen,
  onClose,
  title = '构建详情 · DAG 运行',
  status,
  statusText,
  logs,
  banner,
  children,
  liveBadge,
  headerExtra,
  copyText,
  emptyText,
  showLineNumbers,
  downloadName,
  highlightKeywords = DEFAULT_HIGHLIGHT_KEYWORDS,
  errorKeywords,
  variant = 'modal',
  footer,
  dockSubject,
  dockMeta,
  dockExpanded,
  onToggleDockExpand,
}: BuildLogModalProps) {
  const label = statusText ?? BUILD_STATUS_TEXT[status] ?? status
  const ended = TERMINAL_STATUSES.has(status)
  const viewerRef = useRef<LogViewerHandle>(null)
  const [keyword, setKeyword] = useState('')
  const [matchCount, setMatchCount] = useState(0)
  const [errorsOnly, setErrorsOnly] = useState(false)
  const [wrap, setWrap] = useState(false)
  useEffect(() => {
    if (!isOpen) {
      setKeyword('')
      setMatchCount(0)
      setErrorsOnly(false)
    }
  }, [isOpen])
  const handleMatchCount = useCallback((count: number) => setMatchCount(count), [])
  const errorKeys = useMemo(
    () => (errorKeywords ?? []).map((k) => k.toLowerCase()).filter(Boolean),
    [errorKeywords],
  )
  const errorIndices = useMemo(() => {
    if (errorKeys.length === 0) return [] as number[]
    const out: number[] = []
    logs.forEach((line, i) => {
      const lower = line.toLowerCase()
      if (errorKeys.some((k) => lower.includes(k))) out.push(i)
    })
    return out
  }, [logs, errorKeys])
  const shownLogs = errorsOnly ? errorIndices.map((i) => logs[i]) : logs
  const shownLineNumbers = errorsOnly ? errorIndices.map((i) => i + 1) : undefined

  if (variant === 'dock') {
    if (!isOpen) return null
    return (
      <section className="ud-log-dock" data-testid="node-log-dock" aria-label={dockSubject ? `${title} · ${dockSubject}` : title}>
        <header className="ud-log-dock-head">
          <div className="ud-log-dock-heading">
            <div className="ud-log-dock-title">
              <h2>{title}</h2>
              <StatusTag status={status} text={label} />
              {dockSubject && <span className="ud-log-dock-subject">{dockSubject}</span>}
              {liveBadge}
              {dockMeta && <span className="ud-log-dock-meta">{dockMeta}</span>}
            </div>
          </div>
          <Space size={2}>
            {onToggleDockExpand && (
              <Tooltip title={dockExpanded ? '恢复默认宽度' : '展开宽屏日志'}>
                <Button
                  type="text"
                  size="small"
                  icon={dockExpanded ? <FullscreenExitOutlined /> : <FullscreenOutlined />}
                  onClick={onToggleDockExpand}
                  aria-label={dockExpanded ? '恢复日志面板宽度' : '展开宽屏日志'}
                />
              </Tooltip>
            )}
            <Button
              type="text"
              size="small"
              icon={<CloseOutlined />}
              onClick={onClose}
              aria-label="返回节点详情"
              title="关闭日志抽屉（ESC）"
            />
          </Space>
        </header>
        <div className="ud-log-dock-body">
          {(banner || children) && (
            <div className="ud-log-dock-notices">
              {banner}
              {children}
            </div>
          )}
          <div className="ud-log-dock-tools">
            <Input.Search
              size="small"
              allowClear
              placeholder="搜索日志…"
              aria-label="搜索日志"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
              onSearch={() => viewerRef.current?.jumpToNextMatch()}
            />
            {matchCount > 0 && (
              <>
                <span className="ud-log-dock-match">{matchCount} 行</span>
                <Space.Compact size="small">
                  <Button
                    size="small"
                    aria-label="上一处匹配"
                    icon={<UpOutlined />}
                    onClick={() => viewerRef.current?.jumpToPrevMatch()}
                  />
                  <Button
                    size="small"
                    aria-label="下一处匹配"
                    icon={<DownOutlined />}
                    onClick={() => viewerRef.current?.jumpToNextMatch()}
                  />
                </Space.Compact>
              </>
            )}
            <Button
              size="small"
              icon={<FilterOutlined />}
              type={errorsOnly ? 'primary' : 'default'}
              disabled={!errorsOnly && errorIndices.length === 0}
              onClick={() => setErrorsOnly((v) => !v)}
              title="只显示命中错误关键词的行"
            >
              仅看错误 {errorIndices.length}
            </Button>
            {!errorsOnly && errorIndices.length > 0 && (
              <button
                type="button"
                className="ud-log-dock-jump"
                onClick={() => viewerRef.current?.jumpToNextError()}
                title="滚动到下一个错误行"
              >
                跳到错误（{errorIndices.length}）
              </button>
            )}
            <Button
              size="small"
              icon={<MenuOutlined />}
              type={wrap ? 'primary' : 'default'}
              onClick={() => setWrap((v) => !v)}
              title="切换自动换行"
            >
              换行
            </Button>
            <span className="ud-log-dock-spacer" />
            <Button size="small" icon={<CopyOutlined />} onClick={() => viewerRef.current?.copyAll()} disabled={logs.length === 0} title="复制全部日志">
              复制
            </Button>
            <Button size="small" icon={<DownloadOutlined />} onClick={() => viewerRef.current?.download()} disabled={logs.length === 0}>
              下载
            </Button>
          </div>
          <div className="ud-log-dock-viewer">
            <LogViewer
              ref={viewerRef}
              lines={shownLogs}
              lineNumbers={shownLineNumbers}
              wrap={wrap}
              height="100%"
              toolbar={false}
              keyword={keyword}
              onMatchCount={handleMatchCount}
              copyText={copyText ?? logs.join('\n')}
              emptyText={errorsOnly ? '没有命中错误关键词的行' : emptyText}
              showLineNumbers={showLineNumbers}
              showTimestamp
              downloadName={downloadName}
              highlightKeywords={highlightKeywords}
              errorKeywords={errorKeywords}
            />
          </div>
          {footer && <div className="ud-log-dock-foot">{footer}</div>}
        </div>
      </section>
    )
  }

  return (
    <Modal
      open={isOpen}
      onCancel={onClose}
      centered
      width="min(1100px, 92vw)"
      footer={null}
      destroyOnHidden
      title={
        <Space size={8} wrap>
          <span>{title}</span>
          <StatusTag status={status} text={label} />
          {ended && (
            <Typography.Text type="secondary" style={{ fontSize: 12, color: ui.textTertiary }}>
              已结束（日志快照）
            </Typography.Text>
          )}
          {liveBadge}
          {headerExtra}
        </Space>
      }
      styles={{
        mask: { backdropFilter: 'blur(4px)' },
        body: { paddingTop: 12 },
      }}
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
        {banner}
        {children}
        <Typography.Title level={5} style={{ marginBottom: 0 }}>
          完整构建日志
        </Typography.Title>
        <LogViewer
          lines={logs}
          height="min(56vh, 540px)"
          copyText={copyText}
          emptyText={emptyText}
          showLineNumbers={showLineNumbers ?? true}
          showTimestamp
          downloadName={downloadName}
          highlightKeywords={highlightKeywords}
          errorKeywords={errorKeywords ?? ['error', 'failed', '失败', '异常', 'exception', 'traceback', 'fatal']}
        />
      </div>
    </Modal>
  )
}
