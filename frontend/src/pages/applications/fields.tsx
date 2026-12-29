import type { CSSProperties, ReactNode } from 'react'
import { Space, Tooltip, Typography } from 'antd'
import { CopyOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import relativeTime from 'dayjs/plugin/relativeTime'
import 'dayjs/locale/zh-cn'

/** 详情卡共用小件：卡片标题、label/value 信息行、代码/链接值、时间值 */

dayjs.extend(relativeTime)
dayjs.locale('zh-cn')

// 卡片标题：彩色图标 + 文字
export function CardTitle({ icon, text }: { icon: ReactNode; text: string }) {
  return (
    <Space size={8}>
      <span style={{ fontSize: 15 }}>{icon}</span>
      <span style={{ fontWeight: 600 }}>{text}</span>
    </Space>
  )
}

// 信息行：固定 120px 标签列、值左对齐紧跟标签，悬停浅色高亮（index.css .ud-info-row）
export function InfoRow({
  label,
  children,
  valueStyle,
}: {
  label: string
  children: ReactNode
  valueStyle?: CSSProperties
}) {
  return (
    <div
      className="ud-info-row"
      style={{
        display: 'grid',
        gridTemplateColumns: '120px 1fr',
        gap: 12,
        alignItems: 'center',
        minHeight: 36,
        padding: '4px 12px',
        marginInline: -12,
        borderRadius: 8,
      }}
    >
      <Typography.Text type="secondary" style={{ fontSize: 13 }}>
        {label}
      </Typography.Text>
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0, ...(valueStyle ?? {}) }}>
        {children}
      </div>
    </div>
  )
}

// 等宽长值：可选链接跳转 + 悬浮复制；超长省略并以 tooltip 展示全文
export function CodeValue({
  value,
  href,
  placeholder = '-',
}: {
  value?: string | null
  href?: string
  placeholder?: string
}) {
  if (!value) return <Typography.Text type="secondary">{placeholder}</Typography.Text>
  const ellipsisStyle: CSSProperties = {
    minWidth: 0,
    flex: '1 1 auto',
    overflow: 'hidden',
    textOverflow: 'ellipsis',
    whiteSpace: 'nowrap',
    fontSize: 13,
  }
  return (
    <span
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        gap: 4,
        maxWidth: '100%',
        minWidth: 0,
      }}
    >
      <Tooltip title={value} placement="topLeft">
        {href ? (
          <a href={href} target="_blank" rel="noreferrer" className="ud-mono" style={ellipsisStyle}>
            {value}
          </a>
        ) : (
          <span className="ud-mono" style={ellipsisStyle}>
            {value}
          </span>
        )}
      </Tooltip>
      <Typography.Text
        copyable={{ text: value, icon: <CopyOutlined />, tooltips: ['复制', '已复制'] }}
        style={{ flexShrink: 0, fontSize: 13, lineHeight: 1 }}
      />
    </span>
  )
}

// 纯文本值：空值降级灰色占位
export function TextValue({ value, placeholder = '-' }: { value?: string | null; placeholder?: string }) {
  if (!value) return <Typography.Text type="secondary">{placeholder}</Typography.Text>
  return <Typography.Text style={{ fontSize: 13 }}>{value}</Typography.Text>
}

// 时间值：YYYY-MM-DD HH:mm + 灰色相对时间（原型 muted 尾注）
export function TimeValue({ value }: { value?: string | null }) {
  if (!value) return <Typography.Text type="secondary">-</Typography.Text>
  return (
    <span style={{ display: 'inline-flex', alignItems: 'baseline', gap: 6, fontVariantNumeric: 'tabular-nums' }}>
      <Typography.Text style={{ fontSize: 13 }}>{dayjs(value).format('YYYY-MM-DD HH:mm')}</Typography.Text>
      <Tooltip title={dayjs(value).format('YYYY-MM-DD HH:mm:ss')}>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {dayjs(value).fromNow()}
        </Typography.Text>
      </Tooltip>
    </span>
  )
}
