import type { ReactNode } from 'react'

interface PageHeaderProps {
  title: string
  subtitle?: string
  /** 标题上方的模块小字（如 DELIVERY OVERVIEW） */
  eyebrow?: string
  /** 右侧主操作区（如「＋ 发起部署」） */
  extra?: ReactNode
}

export default function PageHeader({ title, subtitle, eyebrow, extra }: PageHeaderProps) {
  return (
    <header className="ud-page-header">
      <div className="ud-page-header-copy">
        {eyebrow && <div className="ud-page-eyebrow">{eyebrow}</div>}
        <h1 className="ud-page-title">{title}</h1>
        {subtitle && <p>{subtitle}</p>}
      </div>
      {extra && <div className="ud-page-header-actions">{extra}</div>}
    </header>
  )
}
