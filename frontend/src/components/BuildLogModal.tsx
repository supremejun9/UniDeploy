import type { ReactNode } from 'react'
import { Modal, Space, Typography } from 'antd'
import LogViewer from './LogViewer'
import StatusTag from './StatusTag'
import { BUILD_STATUS_TEXT } from './ui/statusMeta'
import { ui } from '../theme/tokens'

/** 终态集合：进入终态后头部显示「已结束（日志快照）」 */
const TERMINAL_STATUSES = new Set(['success', 'failed', 'aborted', 'skipped', 'rollback'])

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
  /** 一键复制的文本（默认 logs 拼接；可传诊断+日志合并文本） */
  copyText?: string
  emptyText?: string
  showLineNumbers?: boolean
  downloadName?: string
  /** 关键行高亮关键词（默认 SUCCESS 与 构建完成） */
  highlightKeywords?: string[]
}

/**
 * 全局统一构建/DAG 日志弹窗（居中模态 + 半透明模糊遮罩）：
 * - 头部：标题 + 状态徽标（● 成功 / ● 失败 / ● 构建中）+「已结束（日志快照）」+ ✕ 关闭
 * - 蓝底提示横幅位（banner）与终端上方内容位（children）由调用方注入
 * - 终端区复用共享 LogViewer：虚拟滚动、实时搜索过滤、复制全部、下载；
 *   SUCCESS / 构建完成 关键行整行绿色高亮
 * 全平台日志弹窗外壳统一收敛于此，改样式只需改这一处。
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
  copyText,
  emptyText,
  showLineNumbers,
  downloadName,
  highlightKeywords = ['SUCCESS', '构建完成'],
}: BuildLogModalProps) {
  const label = statusText ?? BUILD_STATUS_TEXT[status] ?? status
  const ended = TERMINAL_STATUSES.has(status)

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
          showLineNumbers={showLineNumbers}
          downloadName={downloadName}
          highlightKeywords={highlightKeywords}
        />
      </div>
    </Modal>
  )
}
