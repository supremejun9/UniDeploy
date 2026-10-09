import type { ReactNode } from 'react'
import { Flex, Row, Typography } from 'antd'
import GlassCard from './GlassCard'
import { useCountUp } from '../../theme/hooks'
import { colors } from '../../theme/tokens'

type StatTone = 'success' | 'running' | 'warning' | 'error' | 'neutral'

const toneColor: Record<StatTone, string> = {
  success: colors.success,
  running: colors.running,
  warning: colors.warning,
  error: colors.error,
  neutral: colors.neutral,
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
}

export default function StatCard({
  title,
  value,
  suffix,
  icon,
  tone = 'running',
  trend,
  onClick,
}: StatCardProps) {
  const numeric = typeof value === 'number'
  const rolled = useCountUp(numeric ? value : 0, { enabled: numeric })

  return (
    <GlassCard
      hoverable
      onClick={onClick}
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
