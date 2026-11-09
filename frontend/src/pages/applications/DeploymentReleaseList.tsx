import { List, Tag, Typography } from 'antd'
import dayjs from 'dayjs'
import { queuePositionText } from '../../types/deployment'
import type { DeploymentRecord, DeploymentStatus } from '../../types/deployment'

// 部署历史 Release 行卡（设计稿）：左侧状态圆点 + 等宽粗体版本号 + 时间/操作人，
// 右侧描边状态标签；状态全集与平台部署状态对齐。
const statusMeta: Record<DeploymentStatus, { text: string; color: string; dot: string }> = {
  success: { text: '成功', color: 'success', dot: '#16A34A' },
  failed: { text: '部署失败', color: 'error', dot: '#DC2626' },
  running: { text: '部署中', color: 'processing', dot: '#2563EB' },
  rollback: { text: '已回滚', color: 'warning', dot: '#D97706' },
  pending: { text: '排队中', color: 'default', dot: '#81918B' },
  pending_approval: { text: '待审批', color: 'default', dot: '#81918B' },
  approved: { text: '已批准', color: 'blue', dot: '#2563EB' },
  rejected: { text: '已拒绝', color: 'error', dot: '#DC2626' },
}

export default function DeploymentReleaseList({
  records,
  loading,
}: {
  records: DeploymentRecord[]
  loading: boolean
}) {
  return (
    <List
      loading={loading}
      dataSource={records}
      pagination={{ pageSize: 20, hideOnSinglePage: true, showTotal: (t) => `共 ${t} 条` }}
      locale={{ emptyText: '该应用还没有部署记录' }}
      renderItem={(r) => {
        const meta = statusMeta[r.status] ?? statusMeta.pending
        const statusText = queuePositionText(r) ?? meta.text
        return (
          <List.Item
            style={{
              border: 'var(--ud-glass-border)',
              borderRadius: 12,
              padding: '14px 20px',
              marginBottom: 12,
              background: '#FFFFFF',
            }}
          >
            <span style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
              <span
                style={{ width: 8, height: 8, borderRadius: '50%', background: meta.dot, display: 'inline-block' }}
              />
            </span>
            <div style={{ flex: 1, minWidth: 0, marginInlineStart: 12 }}>
              <Typography.Text className="ud-mono" strong style={{ fontSize: 15 }}>
                {r.image_tag}
                {r.target_revision ? ` (Commit: #${r.target_revision})` : ''}
              </Typography.Text>
              <Typography.Text
                type="secondary"
                style={{ fontSize: 13, display: 'block', marginTop: 4 }}
              >
                部署时间: {dayjs(r.created_at).format('YYYY-MM-DD HH:mm')} | 操作人: {r.operator}
              </Typography.Text>
            </div>
            <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>
              {statusText}
            </Tag>
          </List.Item>
        )
      }}
    />
  )
}
