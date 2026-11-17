import { useNavigate } from 'react-router-dom'
import { RedoOutlined, RollbackOutlined } from '@ant-design/icons'
import { Button, Tooltip, Typography } from 'antd'
import dayjs from 'dayjs'
import DisabledWithReason from '../DisabledWithReason'
import StatusTag from '../StatusTag'
import { colors, fontMono, ui } from '../../theme/tokens'
import { formatDuration } from '../../utils/format'
import type { DeploymentRecord, DeploymentStatus } from '../../types/deployment'
import { queuePositionText } from '../../types/deployment'

// 状态圆点色：与全局语义色同源（StatusPill toneColor 同表，这里需要裸色值画圆点）
const statusDotColor: Record<DeploymentStatus, string> = {
  success: colors.success,
  failed: colors.error,
  rejected: colors.error,
  running: colors.running,
  approved: colors.running,
  pending: colors.warning,
  pending_approval: colors.warning,
  rollback: colors.warning,
}

interface DeploymentRecordCardProps {
  record: DeploymentRecord
  /** 独立列表页展示应用名，应用详情内可关闭 */
  showApplication?: boolean
  highlighted?: boolean
  retrying?: boolean
  /** 按钮级写权限：重试消费 deployments:create，回滚消费 deployments:rollback */
  canCreate: boolean
  canRollback: boolean
  onRetry: (record: DeploymentRecord) => void
  onRollback: (record: DeploymentRecord) => void
}

/** 部署记录行卡（设计稿）：状态点 + 版本/Commit + 时间/操作人/耗时/失败原因 + 右侧操作列 */
export default function DeploymentRecordCard({
  record: r,
  showApplication = true,
  highlighted = false,
  retrying = false,
  canCreate,
  canRollback,
  onRetry,
  onRollback,
}: DeploymentRecordCardProps) {
  const navigate = useNavigate()
  const reason = r.status === 'failed' && r.description ? r.description : ''

  return (
    <div className={`ud-deploy-item${highlighted ? ' deployment-row-highlight' : ''}`}>
      <div style={{ minWidth: 0 }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
          <span
            style={{
              width: 8,
              height: 8,
              borderRadius: '50%',
              background: statusDotColor[r.status] ?? ui.neutral,
              flexShrink: 0,
            }}
          />
          {showApplication && (
            <span
              style={{
                fontWeight: 700,
                fontSize: 13,
                fontFamily: fontMono,
                color: ui.textPrimary,
              }}
            >
              {r.application?.name ?? r.application_id}
            </span>
          )}
          <Typography.Text className="ud-mono" strong style={{ fontSize: 13, color: ui.textPrimary }}>
            {r.image_tag}
          </Typography.Text>
          {r.target_revision ? (
            <span style={{ fontSize: 12, color: ui.textTertiary }}>
              Commit: <span className="ud-code-chip">#{r.target_revision}</span>
            </span>
          ) : null}
          <StatusTag status={r.status} text={queuePositionText(r)} />
        </div>
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 16,
            flexWrap: 'wrap',
            paddingLeft: 20,
            marginTop: 4,
            fontSize: 12,
            color: ui.textTertiary,
          }}
        >
          <span>部署时间：{dayjs(r.created_at).format('YYYY-MM-DD HH:mm')}</span>
          <span>操作人：{r.operator}</span>
          <span>耗时：{formatDuration(r.duration_seconds)}</span>
          <span>
            环境：{r.environment?.name ?? (r.environment_id ? '环境已删除' : '-')}
            {r.namespace || r.application?.name ? (
              <span style={{ marginLeft: 4 }}>· ns: {r.namespace || r.application?.name}</span>
            ) : null}
          </span>
          {reason ? (
            <Tooltip title={reason}>
              <span
                style={{
                  color: colors.error,
                  fontWeight: 500,
                  maxWidth: 320,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
              >
                原因：{reason}
              </span>
            </Tooltip>
          ) : null}
        </div>
      </div>
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 }}>
        <Button size="small" onClick={() => navigate(`/deployments?deployment=${r.id}`)}>
          查看日志
        </Button>
        {r.status === 'failed' &&
          (canCreate ? (
            <Button
              type="primary"
              size="small"
              icon={<RedoOutlined />}
              loading={retrying}
              onClick={() => onRetry(r)}
            >
              重试
            </Button>
          ) : (
            <DisabledWithReason reason="当前账号无部署权限（deployments:create），请联系管理员">
              <Button type="primary" size="small" icon={<RedoOutlined />} disabled>
                重试
              </Button>
            </DisabledWithReason>
          ))}
        {r.status === 'success' &&
          (canRollback ? (
            <Button size="small" icon={<RollbackOutlined />} onClick={() => onRollback(r)}>
              回滚到此版本
            </Button>
          ) : (
            <DisabledWithReason reason="当前账号无回滚权限（deployments:rollback），请联系管理员">
              <Button size="small" icon={<RollbackOutlined />} disabled>
                回滚到此版本
              </Button>
            </DisabledWithReason>
          ))}
      </div>
    </div>
  )
}
