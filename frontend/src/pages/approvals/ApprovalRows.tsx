import { CheckOutlined, CloseOutlined, PartitionOutlined } from '@ant-design/icons'
import { Button, Tag, Typography } from 'antd'
import dayjs from 'dayjs'
import DisabledWithReason from '../../components/DisabledWithReason'
import StatusPill from '../../components/ui/StatusPill'
import type { DeploymentRecord } from '../../types/deployment'
import type { PipelineApprovalItem } from '../../types/pipeline'
import {
  expiryRemaining,
  formatApprovalAppName,
  resolveDeploymentChangeTypeMeta,
  slaWarning,
  type ApprovalTab,
} from './approvalHelpers'

/** 单条部署审批申请行：补齐自审隔离（SoD）、去重冗余状态/应用标签，统一「拒绝 → 批准」按钮序 */
export function ApprovalRow({
  record,
  tab,
  expiresAt,
  canApprove,
  canReject,
  currentUsername,
  onOpen,
  onDecide,
}: {
  record: DeploymentRecord
  tab: ApprovalTab
  expiresAt?: string
  canApprove: boolean
  canReject: boolean
  currentUsername?: string
  onOpen: () => void
  onDecide: (action: 'approve' | 'reject') => void
}) {
  const pending = tab === 'pending'
  const isSelfInitiated = !!currentUsername && !!record.operator && record.operator === currentUsername
  const expiry = expiryRemaining(expiresAt)
  const sla = pending ? slaWarning(record.created_at) : null
  const appName = formatApprovalAppName(record.application?.name, record.application_id)
  const envName = record.environment?.name ?? `环境 ${record.environment_id.slice(0, 8)}`
  const tone = tab === 'approved' ? 'success' : tab === 'rejected' ? 'error' : 'warning'
  const toneText = tab === 'approved' ? '已通过' : tab === 'rejected' ? '已拒绝' : '待审批'
  const changeMeta = resolveDeploymentChangeTypeMeta(record)

  return (
    <div className="ud-approval-row">
      <div className="ud-approval-state" onClick={onOpen} style={{ cursor: 'pointer' }}>
        <StatusPill tone={tone}>{toneText}</StatusPill>
      </div>
      <div
        className="ud-approval-main"
        role="button"
        tabIndex={0}
        aria-label={`查看 ${appName} 的审批详情`}
        onClick={onOpen}
        onKeyDown={(event) => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault()
            onOpen()
          }
        }}
        style={{ cursor: 'pointer' }}
      >
        <div className="ud-approval-title">
          <Tag color={changeMeta.color} style={{ marginInlineEnd: 2 }}>
            {changeMeta.label}
          </Tag>
          <strong>{appName}</strong>
          <span className="ud-approval-sep">·</span>
          <span>{envName}</span>
          <span className="ud-approval-sep">·</span>
          <span className="ud-approval-diff-pill">{changeMeta.summary}</span>
          {pending && isSelfInitiated && (
            <span className="ud-approval-sod-tag">本人发起 · 职责分离</span>
          )}
        </div>
        <div className="ud-approval-meta">
          <span>申请人 {record.operator || '—'}</span>
          <span>{dayjs(record.created_at).format('MM-DD HH:mm')} 提交</span>
          {pending ? (
            <>
              {expiry && (
                <span
                  className={expiry.expired ? 'ud-approval-overdue' : expiry.urgent ? 'ud-approval-urgent' : undefined}
                >
                  {expiry.text}
                </span>
              )}
              {sla && (
                <Tag color={sla.breached ? 'orange' : 'gold'} style={{ marginInlineEnd: 0 }}>
                  {sla.text}
                </Tag>
              )}
            </>
          ) : (
            <span>{dayjs(record.updated_at).format('MM-DD HH:mm')} 处理</span>
          )}
        </div>
        <div className="ud-approval-change">
          目标环境 {envName}
          {record.description?.trim() ? (
            <span className="ud-approval-desc">说明“{record.description.trim()}”</span>
          ) : (
            <span className="ud-approval-desc ud-approval-nodesc">暂无变更说明</span>
          )}
        </div>
        <div className="ud-approval-tags">
          <span className="ud-approval-tag">部署审批</span>
          {record.rendered_diff && (
            <Tag color="geekblue" style={{ margin: 0 }}>
              含渲染态 YAML Diff
            </Tag>
          )}
          {record.promoted_from_id && (
            <Tag color="blue" style={{ margin: 0 }}>
              晋升自 #{record.promoted_from_id.slice(0, 8)}
            </Tag>
          )}
          {record.image_digest && (
            <Tag style={{ margin: 0 }} title={record.image_digest}>
              Digest {record.image_digest.replace(/^sha256:/, '').slice(0, 12)}
            </Tag>
          )}
          {record.git_commit_sha && (
            <Tag style={{ margin: 0 }}>Commit {record.git_commit_sha.slice(0, 7)}</Tag>
          )}
          {record.namespace && <span className="ud-approval-tag">目标 ns {record.namespace}</span>}
        </div>
      </div>
      {pending && (
        <div className="ud-approval-actions" onClick={(event) => event.stopPropagation()}>
          {canReject ? (
            <Button size="small" icon={<CloseOutlined />} onClick={() => onDecide('reject')}>
              拒绝
            </Button>
          ) : (
            <DisabledWithReason reason="当前账号无审批权限（approvals:reject），请联系管理员">
              <Button size="small" icon={<CloseOutlined />} disabled>
                拒绝
              </Button>
            </DisabledWithReason>
          )}
          {canApprove && !isSelfInitiated ? (
            <Button type="primary" size="small" icon={<CheckOutlined />} onClick={() => onDecide('approve')}>
              批准
            </Button>
          ) : (
            <DisabledWithReason
              reason={
                isSelfInitiated
                  ? '不允许审批自己发起的部署（职责分离）'
                  : '当前账号无审批权限（approvals:approve），请联系管理员'
              }
            >
              <Button type="primary" size="small" icon={<CheckOutlined />} disabled>
                批准
              </Button>
            </DisabledWithReason>
          )}
        </div>
      )}
    </div>
  )
}

/** 单条 DAG 流水线审批节点申请行 */
export function PipelineApprovalRow({
  item,
  tab,
  canApprove,
  canReject,
  currentUsername,
  onOpen,
  onOpenRun,
  onDecide,
}: {
  item: PipelineApprovalItem
  tab: ApprovalTab
  canApprove: boolean
  canReject: boolean
  currentUsername?: string
  onOpen: () => void
  onOpenRun: () => void
  onDecide: (action: 'approve' | 'reject') => void
}) {
  const pending = tab === 'pending'
  const isSelfInitiated = !!currentUsername && !!item.triggered_by && item.triggered_by === currentUsername
  const appName = formatApprovalAppName(item.application_name, item.application_id)
  const tone = tab === 'approved' ? 'success' : tab === 'rejected' ? 'error' : 'warning'
  const toneText = tab === 'approved' ? '已通过' : tab === 'rejected' ? '已拒绝' : '待审批'
  const expiry = expiryRemaining(item.expires_at)
  const sla = pending ? slaWarning(item.created_at) : null

  return (
    <div className="ud-approval-row">
      <div className="ud-approval-state" onClick={onOpen} style={{ cursor: 'pointer' }}>
        <StatusPill tone={tone}>{toneText}</StatusPill>
      </div>
      <div
        className="ud-approval-main"
        role="button"
        tabIndex={0}
        aria-label={`查看流水线 ${appName} · ${item.node_name} 的审批详情`}
        onClick={onOpen}
        onKeyDown={(event) => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault()
            onOpen()
          }
        }}
        style={{ cursor: 'pointer' }}
      >
        <div className="ud-approval-title">
          <Tag color="cyan" icon={<PartitionOutlined />} style={{ marginRight: 2 }}>
            流水线审批
          </Tag>
          <strong>{appName}</strong>
          <span className="ud-approval-sep">·</span>
          <Typography.Text code className="ud-mono">
            {item.node_name}
          </Typography.Text>
          {pending && isSelfInitiated && (
            <span className="ud-approval-sod-tag">本人发起 · 职责分离</span>
          )}
        </div>
        <div className="ud-approval-meta">
          <span>触发人 {item.triggered_by || '—'}</span>
          <span>{dayjs(item.created_at).format('MM-DD HH:mm')} 提交</span>
          {pending ? (
            <>
              {expiry && (
                <span className={expiry.expired ? 'ud-approval-overdue' : expiry.urgent ? 'ud-approval-urgent' : undefined}>
                  {expiry.text}
                </span>
              )}
              {sla && (
                <Tag color={sla.breached ? 'orange' : 'gold'} style={{ marginInlineEnd: 0 }}>
                  {sla.text}
                </Tag>
              )}
            </>
          ) : (
            <span>{dayjs(item.updated_at).format('MM-DD HH:mm')} 处理</span>
          )}
        </div>
        <div className="ud-approval-change">
          审批人：{item.approvers.length > 0 ? item.approvers.join('、') : '—'}
          {item.comment?.trim() ? (
            <span className="ud-approval-desc">意见“{item.comment.trim()}”</span>
          ) : null}
        </div>
        <div className="ud-approval-tags">
          <span className="ud-approval-tag">DAG 节点卡点 · 第 {item.attempt} 次尝试</span>
        </div>
      </div>
      <div className="ud-approval-actions" onClick={(event) => event.stopPropagation()}>
        <Button size="small" icon={<PartitionOutlined />} onClick={onOpenRun}>
          查看运行
        </Button>
        {pending && (
          <>
            {canReject ? (
              <Button size="small" icon={<CloseOutlined />} onClick={() => onDecide('reject')}>
                拒绝
              </Button>
            ) : (
              <DisabledWithReason reason="当前账号无审批权限（approvals:reject），请联系管理员">
                <Button size="small" icon={<CloseOutlined />} disabled>
                  拒绝
                </Button>
              </DisabledWithReason>
            )}
            {canApprove && !isSelfInitiated ? (
              <Button type="primary" size="small" icon={<CheckOutlined />} onClick={() => onDecide('approve')}>
                批准
              </Button>
            ) : (
              <DisabledWithReason
                reason={
                  isSelfInitiated
                    ? '不允许审批自己发起的流水线运行（职责分离）'
                    : '当前账号无审批权限（approvals:approve），请联系管理员'
                }
              >
                <Button type="primary" size="small" icon={<CheckOutlined />} disabled>
                  批准
                </Button>
              </DisabledWithReason>
            )}
          </>
        )}
      </div>
    </div>
  )
}
