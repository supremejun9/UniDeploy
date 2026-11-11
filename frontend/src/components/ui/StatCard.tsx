import type { CSSProperties, ReactNode } from 'react'
import { Flex, Row, Typography } from 'antd'
import GlassCard from './GlassCard'
import { useCountUp } from '../../theme/hooks'
import { colors, ui } from '../../theme/tokens'

type StatTone = 'success' | 'running' | 'warning' | 'error' | 'neutral'

const toneColor: Record<StatTone, string> = {
  success: colors.success,
  running: colors.running,
  warning: colors.warning,
  error: colors.error,
  neutral: ui.neutral,
}

interface StatCardProps {
  title: string
  /** 数字自动滚动；字符串（如 "--"）直接展示 */
  value: number | string
  suffix?: string
  icon?: ReactNode
  tone?: StatTone
  /** 数值下方的趋势行（如「较昨日 +25%」），色由调用方给 */
  trend?: ReactNode
  /** 整卡可点击导航，自动获得 hover 浮起 */
  onClick?: () => void
  /** 分组指标使用无外框布局，避免卡片嵌套。 */
  variant?: 'card' | 'inline'
}

export default function StatCard({
  title,
  value,
  suffix,
  icon,
  tone = 'running',
  trend,
  onClick,
  variant = 'card',
}: StatCardProps) {
  const numeric = typeof value === 'number'
  const rolled = useCountUp(numeric ? value : 0, { enabled: numeric })

  if (variant === 'inline') {
    const content = (
      <>
        {icon && (
          <span className="ud-stat-icon" aria-hidden="true">
            {icon}
          </span>
        )}
        <span className="ud-stat-copy">
          <span className="ud-stat-label">{title}</span>
          <span className="ud-stat-number" data-testid="stat-value">
            {numeric ? rolled : value}
            {suffix && <span className="ud-stat-suffix">{suffix}</span>}
          </span>
          {trend && <span className="ud-stat-trend">{trend}</span>}
        </span>
      </>
    )
    const style = { '--ud-stat-color': toneColor[tone] } as CSSProperties
    return onClick ? (
      <button
        type="button"
        className="ud-stat-inline"
        style={style}
        onClick={onClick}
        aria-label={title}
      >
        {content}
      </button>
    ) : (
      <div className="ud-stat-inline" style={style}>
        {content}
      </div>
    )
  }

  return (
    <GlassCard
      hoverable
      onClick={onClick}
      className={onClick ? 'ud-clickable' : undefined}
      style={onClick ? { cursor: 'pointer' } : undefined}
    >
      <Row align="middle" justify="space-between">
        <Typography.Text type="secondary">{title}</Typography.Text>
        {icon}
      </Row>
      <Flex align="baseline" gap={4} style={{ marginTop: 4 }}>
        <span
          data-testid="stat-value"
          className="ud-mono"
          style={{ fontSize: 26, fontWeight: 700, lineHeight: 1.2 }}
        >
          {numeric ? rolled : value}
        </span>
        {suffix && <span style={{ color: toneColor[tone], fontWeight: 600 }}>{suffix}</span>}
        <span
          className="ud-pill-dot"
          style={{ background: toneColor[tone], marginLeft: 8, display: 'inline-block' }}
        />
      </Flex>
      {trend && <div style={{ marginTop: 2, fontSize: 12 }}>{trend}</div>}
    </GlassCard>
  )
}
