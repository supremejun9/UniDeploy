import type { ReactNode } from 'react'
import { Col, Row, Typography } from 'antd'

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
        <Typography.Title level={4} className="ud-page-title" style={{ margin: 0 }}>
          {title}
        </Typography.Title>
        {subtitle && (
          <Typography.Text type="secondary" style={{ fontSize: 13 }}>
            {subtitle}
          </Typography.Text>
        )}
      </Col>
      {extra && <Col>{extra}</Col>}
    </Row>
  )
}
