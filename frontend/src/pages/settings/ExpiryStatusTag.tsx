import { Tag, Tooltip, Typography } from 'antd'
import dayjs from 'dayjs'

export default function ExpiryStatusTag({ expiresAt }: { expiresAt?: string | null }) {
  if (!expiresAt) {
    return <Typography.Text type="secondary">永不过期</Typography.Text>
  }
  const target = dayjs(expiresAt)
  if (!target.isValid()) {
    return <Typography.Text type="secondary">-</Typography.Text>
  }
  const formatted = target.format('YYYY-MM-DD')
  const isExpired = target.isBefore(dayjs())
  const daysLeft = target.startOf('day').diff(dayjs().startOf('day'), 'day')

  if (isExpired) {
    return (
      <Tooltip title={`已于 ${target.format('YYYY-MM-DD HH:mm')} 过期`}>
        <Tag color="error" style={{ marginInlineEnd: 0 }}>
          已过期
        </Tag>
      </Tooltip>
    )
  }
  if (daysLeft <= 7) {
    return (
      <Tooltip title={`到期时间：${target.format('YYYY-MM-DD HH:mm')}`}>
        <Tag color="warning" style={{ marginInlineEnd: 0 }}>
          {daysLeft <= 0 ? '今日到期' : `${daysLeft} 天后到期`}
        </Tag>
      </Tooltip>
    )
  }
  return (
    <Tooltip title={`到期时间：${target.format('YYYY-MM-DD HH:mm')}`}>
      <Tag style={{ marginInlineEnd: 0 }}>{formatted}</Tag>
    </Tooltip>
  )
}
