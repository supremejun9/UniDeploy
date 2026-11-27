import { useNavigate } from 'react-router-dom'
import { ArrowRightOutlined, BugOutlined, RedoOutlined, RollbackOutlined } from '@ant-design/icons'
import { Button, Tooltip, Typography } from 'antd'
import dayjs from 'dayjs'
import DisabledWithReason from '../DisabledWithReason'
import StatusTag from '../StatusTag'
import type { DiagnosticsMode } from './DeploymentDiagnosticsModal'
import { formatDuration } from '../../utils/format'
import type { DeploymentRecord } from '../../types/deployment'
import { queuePositionText } from '../../types/deployment'

interface DeploymentRecordCardProps {
  record: DeploymentRecord
  applicationName?: string
  showApplication?: boolean
  highlighted?: boolean
  retrying?: boolean
  canCreate: boolean
  canRollback: boolean
  onRetry: (record: DeploymentRecord) => void
  onRollback: (record: DeploymentRecord) => void
  onDiagnose?: (record: DeploymentRecord, mode?: DiagnosticsMode) => void
}

export default function DeploymentRecordCard({
  record: r,
  applicationName,
  showApplication = true,
  highlighted = false,
  retrying = false,
  canCreate,
  canRollback,
  onRetry,
  onRollback,
  onDiagnose,
}: DeploymentRecordCardProps) {
  const navigate = useNavigate()
  const failed = r.status === 'failed'
  const name = r.application?.name || applicationName
  const namespace = r.namespace || name
  const environment = r.environment?.name ?? (r.environment_id ? '环境已删除' : '未知环境')
  const duration = formatDuration(r.duration_seconds)
  const retry = (
    <Button
      icon={<RedoOutlined />}
      loading={retrying}
      disabled={!canCreate}
      onClick={() => onRetry(r)}
    >
      重试
    </Button>
  )
  const rollback = (
    <Button icon={<RollbackOutlined />} disabled={!canRollback} onClick={() => onRollback(r)}>
      回滚到此版本
    </Button>
  )

  return (
    <article className={`ud-deploy-item${highlighted ? ' deployment-row-highlight' : ''}`}>
      <div className="ud-deploy-content">
        <div className="ud-deploy-title">
          {showApplication ? (
            name ? (
              <strong>{name}</strong>
            ) : (
              <strong>
                已删除应用{' '}
                <Typography.Text
                  className="ud-mono"
                  title={r.application_id}
                  copyable={{
                    text: r.application_id,
                    tooltips: ['复制应用 ID', '已复制应用 ID'],
                  }}
                >
                  {r.application_id.slice(0, 8)}
                </Typography.Text>
              </strong>
            )
          ) : (
            <strong className="ud-mono">{r.image_tag}</strong>
          )}
          <StatusTag status={r.status} text={queuePositionText(r)} />
        </div>
        <div className="ud-deploy-meta">
          <span>
            {environment}
            {namespace && (
              <>
                {' '}
                / <span className="ud-mono">{namespace}</span>
              </>
            )}
          </span>
          {showApplication && (
            <span className="ud-code-chip" title={r.image_tag}>
              {r.image_tag}
            </span>
          )}
          {r.target_revision && (
            <Tooltip title={`Git 版本：${r.target_revision}`}>
              <span className="ud-code-chip">{r.target_revision.slice(0, 16)}</span>
            </Tooltip>
          )}
        </div>
        <div className="ud-deploy-byline">
          <time dateTime={r.created_at} className="ud-mono">
            {dayjs(r.created_at).format('YYYY-MM-DD HH:mm')}
          </time>
          {r.operator && <span>操作人：{r.operator}</span>}
          {r.duration_seconds != null && <span>耗时：{duration}</span>}
        </div>
        {failed && r.description && (
          <div className="ud-deploy-reason" title={r.description}>
            原因：{r.description}
          </div>
        )}
      </div>
      <div className="ud-deploy-actions">
        <Button
          type={failed ? 'primary' : 'default'}
          icon={<ArrowRightOutlined />}
          onClick={() => {
            navigate(`/deployments?${new URLSearchParams({ deployment: r.id })}#deployment-details`)
          }}
        >
          {failed ? '查看失败详情' : '查看部署详情'}
        </Button>
        {failed && onDiagnose && (
          <Tooltip title="打开运行时诊断（Pod 日志与 Events）">
            <Button icon={<BugOutlined />} onClick={() => onDiagnose(r, 'logs')}>
              诊断
            </Button>
          </Tooltip>
        )}
        {failed &&
          (canCreate ? (
            retry
          ) : (
            <DisabledWithReason reason="当前账号无部署权限（deployments:create），请联系管理员">
              {retry}
            </DisabledWithReason>
          ))}
        {r.status === 'success' &&
          (canRollback ? (
            rollback
          ) : (
            <DisabledWithReason reason="当前账号无回滚权限（deployments:rollback），请联系管理员">
              {rollback}
            </DisabledWithReason>
          ))}
      </div>
    </article>
  )
}
