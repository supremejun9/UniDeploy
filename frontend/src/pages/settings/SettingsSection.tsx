import type { ReactNode } from 'react'

export interface SettingsSectionProps {
  icon?: ReactNode
  title: string
  badge?: ReactNode
  description?: ReactNode
  extra?: ReactNode
  children: ReactNode
}

/**
 * 系统设置子页统一的无边框扁平容器：
 * 消除在 SettingsPage <GlassCard> 内再次嵌套 AntD <Card> 造成的双层/三层边框与水平有效宽度折损。
 */
export default function SettingsSection({
  icon,
  title,
  badge,
  description,
  extra,
  children,
}: SettingsSectionProps) {
  return (
    <section className="ud-settings-section">
      <div className="ud-settings-section-head">
        <div className="ud-settings-section-title-wrap">
          <div className="ud-settings-section-title-row">
            {icon ? <span className="ud-settings-section-icon">{icon}</span> : null}
            <h2 className="ud-settings-section-title">{title}</h2>
            {badge}
          </div>
          {description ? <div className="ud-settings-section-desc">{description}</div> : null}
        </div>
        {extra ? <div className="ud-settings-section-extra">{extra}</div> : null}
      </div>
      <div className="ud-settings-section-body">{children}</div>
    </section>
  )
}
