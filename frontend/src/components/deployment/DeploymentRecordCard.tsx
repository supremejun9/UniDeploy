import { Fragment, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  ArrowRightOutlined,
  BugOutlined,
  CaretDownOutlined,
  CaretUpOutlined,
  RedoOutlined,
  RiseOutlined,
  RollbackOutlined,
} from '@ant-design/icons'
import { Button, Space, Tag, Tooltip, Typography } from 'antd'
import dayjs from 'dayjs'
import DisabledWithReason from '../DisabledWithReason'
import StatusTag from '../StatusTag'
import { PostWatchStatusTag } from './DeploymentDiagnosisAlert'
import DeploymentOriginTags from './DeploymentOriginTags'
import type { DiagnosticsMode } from './DeploymentDiagnosticsModal'
import { formatDuration } from '../../utils/format'
import type { DeploymentRecord } from '../../types/deployment'
import { queuePositionText } from '../../types/deployment'

interface DeploymentRecordCardProps {
  record: DeploymentRecord
  applicationName?: string
  showApplication?: boolean
  /** 卡片形态（发布记录「卡片」视图）：无表头三段式卡片，与构建记录卡片视觉统一；默认 tableRow 用于应用详情部署历史表 */
  variant?: 'tableRow' | 'card'
  highlighted?: boolean
  retrying?: boolean
  canCreate: boolean
  canRollback: boolean
  onRetry: (record: DeploymentRecord) => void
  onRollback: (record: DeploymentRecord) => void
  onPromote?: (record: DeploymentRecord) => void
  onDiagnose?: (record: DeploymentRecord, mode?: DiagnosticsMode) => void
}

export default function DeploymentRecordCard({
  record: r,
  applicationName,
  showApplication = true,
  variant = 'tableRow',
  highlighted = false,
  retrying = false,
  canCreate,
  canRollback,
  onRetry,
  onRollback,
  onPromote,
  onDiagnose,
}: DeploymentRecordCardProps) {
  const navigate = useNavigate()
  // 失败原因默认折叠成一行，展开后才显示操作，避免失败行占满列表
  const [detailOpen, setDetailOpen] = useState(false)
  const failed = r.status === 'failed'
  const name = r.application?.name || applicationName
  const namespace = r.namespace || name
  const environment = r.environment?.name ?? (r.environment_id ? '环境已删除' : '未知环境')
  const duration = formatDuration(r.duration_seconds)
  const created = dayjs(r.created_at)
  const timeText = created.isSame(dayjs(), 'year')
    ? created.format('MM-DD HH:mm')
    : created.format('YYYY-MM-DD HH:mm')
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
  const appName = name ? (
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

  const openDetail = () => {
    navigate(`/deployments/${r.id}`)
  }

  const rollbackBtn = (
    <Button
      size="small"
      icon={<RollbackOutlined />}
      disabled={!canRollback}
      onClick={() => onRollback(r)}
    >
      回滚
    </Button>
  )

  const promoteBtn =
    r.status === 'success' && canCreate && onPromote ? (
      <Button size="small" icon={<RiseOutlined />} onClick={() => onPromote(r)}>
        晋升
      </Button>
    ) : null

  const actionNodes = (
    <>
      <Button type="link" size="small" onClick={openDetail}>
        详情
      </Button>
      {promoteBtn}
      {failed ? (
        <Button
          size="small"
          icon={detailOpen ? <CaretUpOutlined /> : <CaretDownOutlined />}
          aria-expanded={detailOpen}
          aria-label={detailOpen ? '收起失败详情' : '展开失败详情'}
          onClick={() => setDetailOpen((v) => !v)}
        />
      ) : r.status === 'success' ? (
        canRollback ? (
          rollbackBtn
        ) : (
          <DisabledWithReason reason="当前账号无回滚权限（deployments:rollback），请联系管理员">
            {rollbackBtn}
          </DisabledWithReason>
        )
      ) : null}
    </>
  )

  if (variant === 'card') {
    return (
      <div
        role="listitem"
        className={`ud-deploy-item ud-deploy-trow ud-deploy-card${failed ? ' ud-deploy-trow-failed' : ''}${
          highlighted ? ' deployment-row-highlight' : ''
        }`}
      >
        <div className="ud-deploy-card-main">
          <div className="ud-deploy-card-left">
            <div className="ud-deploy-title">
              {showApplication && appName}
              <strong className="ud-mono">{r.image_tag}</strong>
              <StatusTag status={r.status} text={queuePositionText(r)} />
              <PostWatchStatusTag
                status={r.post_watch_status}
                until={r.post_watch_until}
                message={r.post_watch_message}
                compact
              />
              {r.canary_enabled && (
                <Tag color="gold" style={{ marginInlineEnd: 0, fontSize: 11, lineHeight: '18px', paddingInline: 5 }}>
                  金丝雀
                </Tag>
              )}
              <DeploymentOriginTags record={r} compact />
            </div>
            <div className="ud-deploy-card-sub">
              <span>
                {environment}
                {namespace && (
                  <>
                    {' '}
                    / <span className="ud-mono">{namespace}</span>
                  </>
                )}
              </span>
              <span aria-hidden="true">·</span>
              <Typography.Text
                type="secondary"
                className="ud-mono ud-deploy-id"
                title={r.id}
                copyable={{ text: r.id, tooltips: ['复制部署 ID', '已复制部署 ID'] }}
              >
                #{r.id.slice(0, 6)}
              </Typography.Text>
            </div>
          </div>
          <div className="ud-deploy-card-meta">
            <span title={r.operator || undefined}>{r.operator || '—'}</span>
            <span aria-hidden="true">·</span>
            <time dateTime={r.created_at} className="ud-mono" title={created.format('YYYY-MM-DD HH:mm:ss')}>
              {timeText}
            </time>
            {r.duration_seconds != null && (
              <>
                <span aria-hidden="true">·</span>
                <span>{duration}</span>
              </>
            )}
          </div>
          <div className="ud-deploy-actions">{actionNodes}</div>
        </div>
        {failed && detailOpen && (
          <div className="ud-deploy-detail-body" style={{ marginTop: 8 }}>
            <div className="ud-deploy-detail-info">
              {r.description ? (
                <div className="ud-deploy-reason" title={r.description}>
                  原因：{r.description}
                </div>
              ) : (
                <div className="ud-deploy-reason">原因：暂无失败摘要，详见部署详情</div>
              )}
              {r.target_revision && (
                <Tooltip title={`Git 版本：${r.target_revision}`}>
                  <span className="ud-code-chip">{r.target_revision.slice(0, 16)}</span>
                </Tooltip>
              )}
            </div>
            <div className="ud-deploy-actions">
              <Button type="primary" icon={<ArrowRightOutlined />} onClick={openDetail}>
                查看失败详情
              </Button>
              {onDiagnose && (
                <Tooltip title="打开运行时诊断（Pod 日志与 Events）">
                  <Button icon={<BugOutlined />} onClick={() => onDiagnose(r, 'logs')}>
                    诊断
                  </Button>
                </Tooltip>
              )}
              {canCreate ? (
                retry
              ) : (
                <DisabledWithReason reason="当前账号无部署权限（deployments:create），请联系管理员">
                  {retry}
                </DisabledWithReason>
              )}
            </div>
          </div>
        )}
      </div>
    )
  }

  return (
    <Fragment>
      <div
        role="row"
        className={`ud-deploy-item ud-deploy-trow${failed ? ' ud-deploy-trow-failed' : ''}${
          highlighted ? ' deployment-row-highlight' : ''
        }`}
      >
        <div role="cell" className="ud-deploy-c-app">
          {showApplication && appName}
          <strong className="ud-mono">{r.image_tag}</strong>
          <DeploymentOriginTags record={r} compact />
          <Typography.Text
            type="secondary"
            className="ud-mono ud-deploy-id"
            title={r.id}
            copyable={{ text: r.id, tooltips: ['复制部署 ID', '已复制部署 ID'] }}
          >
            #{r.id.slice(0, 6)}
          </Typography.Text>
        </div>
        <div role="cell">
          <Space size={4} wrap>
            <StatusTag status={r.status} text={queuePositionText(r)} />
            <PostWatchStatusTag
              status={r.post_watch_status}
              until={r.post_watch_until}
              message={r.post_watch_message}
              compact
            />
            {r.canary_enabled && (
              <Tag color="gold" style={{ marginInlineEnd: 0, fontSize: 11, lineHeight: '18px', paddingInline: 5 }}>
                金丝雀
              </Tag>
            )}
          </Space>
        </div>
        <div role="cell" className="ud-deploy-c-env">
          {environment}
          {namespace && (
            <>
              {' '}
              / <span className="ud-mono">{namespace}</span>
            </>
          )}
        </div>
        <div role="cell" className="ud-deploy-c-op" title={r.operator || undefined}>
          {r.operator || '—'}
        </div>
        <div role="cell" className="ud-deploy-c-time">
          <time dateTime={r.created_at} className="ud-mono" title={created.format('YYYY-MM-DD HH:mm:ss')}>
            {timeText}
          </time>
          {r.duration_seconds != null && <span> · {duration}</span>}
        </div>
        <div role="cell" className="ud-deploy-actions">
          {actionNodes}
        </div>
      </div>
      {failed && detailOpen && (
        <div role="row" className="ud-deploy-detail">
          <div role="cell" className="ud-deploy-detail-body">
            <div className="ud-deploy-detail-info">
              {r.description ? (
                <div className="ud-deploy-reason" title={r.description}>
                  原因：{r.description}
                </div>
              ) : (
                <div className="ud-deploy-reason">原因：暂无失败摘要，详见部署详情</div>
              )}
              {r.target_revision && (
                <Tooltip title={`Git 版本：${r.target_revision}`}>
                  <span className="ud-code-chip">{r.target_revision.slice(0, 16)}</span>
                </Tooltip>
              )}
            </div>
            <div className="ud-deploy-actions">
              <Button type="primary" icon={<ArrowRightOutlined />} onClick={openDetail}>
                查看失败详情
              </Button>
              {onDiagnose && (
                <Tooltip title="打开运行时诊断（Pod 日志与 Events）">
                  <Button icon={<BugOutlined />} onClick={() => onDiagnose(r, 'logs')}>
                    诊断
                  </Button>
                </Tooltip>
              )}
              {canCreate ? (
                retry
              ) : (
                <DisabledWithReason reason="当前账号无部署权限（deployments:create），请联系管理员">
                  {retry}
                </DisabledWithReason>
              )}
            </div>
          </div>
        </div>
      )}
    </Fragment>
  )
}
