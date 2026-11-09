import type { ReactNode } from 'react'
import { Col, Row } from 'antd'
import { colors } from '../../theme/tokens'

interface PageHeaderProps {
  title: string
  subtitle?: string
  /** 右侧主操作区（如「＋ 发起部署」） */
  extra?: ReactNode
}

export default function PageHeader({ title, subtitle, extra }: PageHeaderProps) {
  return (
    <Row justify="space-between" align="bottom" style={{ marginBottom: 16 }}>
      <Col>
        {/* 原型字号：页面标题 18px（text-lg）粗体，副标题 12px（text-xs） */}
        <div style={{ fontSize: 18, fontWeight: 700, lineHeight: '26px', color: colors.textPrimary }}>
          {title}
        </div>
        {subtitle && (
          <div style={{ fontSize: 12, color: colors.textSecondary, marginTop: 2 }}>{subtitle}</div>
        )}
      </Col>
      {extra && <Col>{extra}</Col>}
    </Row>
  )
}
