import { Button, Empty } from 'antd'
import GlassCard from '../../components/ui/GlassCard'
import RelativeTime from '../../components/ui/RelativeTime'
import StatusTag from '../../components/StatusTag'
import DeploymentOriginTags from '../../components/deployment/DeploymentOriginTags'
import type { DeploymentRecord } from '../../types/deployment'
import { ui } from '../../theme/tokens'

interface RecentDeploymentsCardProps {
  records: DeploymentRecord[]
  /** 环境切换占位期：记录属于上一环境，需标注 */
  stale?: boolean
  /** 跳转部署历史 tab（行点击与「查看全部」共用） */
  onOpenAll: () => void
}

/** 环境概览左列「最近部署」：当前环境最近 3 条记录摘要（状态/tag/操作人/时间），平衡左右列高度 */
export default function RecentDeploymentsCard({ records, stale, onOpenAll }: RecentDeploymentsCardProps) {
  const items = records.slice(0, 3)
  return (
    <GlassCard
      title={<span style={{ fontWeight: 600 }}>最近部署</span>}
      extra={
        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
          {stale ? (
            <span style={{ fontSize: 12, color: ui.neutral }}>更新中（上一环境数据）</span>
          ) : null}
          <Button type="link" size="small" style={{ paddingInline: 0 }} onClick={onOpenAll}>
            查看全部
          </Button>
        </span>
      }
      styles={{ body: { paddingTop: 8 } }}
    >
      {items.length === 0 ? (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="本环境还没有部署记录" />
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
          {items.map((r) => (
            <button
              key={r.id}
              type="button"
              onClick={onOpenAll}
              className="ud-info-row"
              title="查看部署历史"
              style={{
                display: 'grid',
                gridTemplateColumns: '88px minmax(0, 1fr) auto',
                gap: 12,
                alignItems: 'center',
                border: 'none',
                background: 'transparent',
                cursor: 'pointer',
                textAlign: 'left',
                padding: '6px 12px',
                marginInline: -12,
                borderRadius: 8,
                minHeight: 36,
                font: 'inherit',
                color: 'inherit',
                width: 'calc(100% + 24px)',
              }}
            >
              <span>
                <StatusTag status={r.status} />
              </span>
              <span style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
                <span
                  className="ud-mono"
                  style={{ fontSize: 12.5, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}
                >
                  {r.image_tag}
                </span>
                <DeploymentOriginTags record={r} compact />
                <span
                  style={{
                    color: ui.textTertiary,
                    fontSize: 12,
                    overflow: 'hidden',
                    textOverflow: 'ellipsis',
                    whiteSpace: 'nowrap',
                    minWidth: 0,
                  }}
                >
                  {r.operator || '-'}
                </span>
              </span>
              <span style={{ color: ui.textTertiary, fontSize: 12, whiteSpace: 'nowrap' }}>
                <RelativeTime value={r.created_at} />
              </span>
            </button>
          ))}
        </div>
      )}
    </GlassCard>
  )
}
