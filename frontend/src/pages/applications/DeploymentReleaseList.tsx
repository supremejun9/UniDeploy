import { useNavigate } from 'react-router-dom'
import { Alert, Button, Empty, Spin } from 'antd'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import DeploymentRecordCard from '../../components/deployment/DeploymentRecordCard'
import { useDeploymentActions } from '../../components/deployment/useDeploymentActions'
import type { DeploymentRecord } from '../../types/deployment'

export default function DeploymentReleaseList({
  records,
  total,
  loading,
  environmentId,
  error,
  onRetry,
  stale,
}: {
  records: DeploymentRecord[]
  /** 服务端统计的总数；大于本页条数时提示仅展示最近 N 条 */
  total?: number
  loading: boolean
  environmentId?: string
  /** 加载失败：展示错误与重试，不能伪装成「还没有部署记录」 */
  error?: boolean
  onRetry?: () => void
  /** 环境切换占位期：数据来自上一环境，需标注 */
  stale?: boolean
}) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canRollback = hasPerm(user, permissions, PERM.DeploymentsRollback)
  const canCreate = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const {
    handleRetry,
    openRollback,
    openPromote,
    openDiagnosis,
    retryingId,
    highlightId,
    modals: actionModals,
  } = useDeploymentActions()

  return (
    <>
      <Spin spinning={loading}>
        {error ? (
          <Alert
            type="error"
            showIcon
            message="部署记录加载失败"
            description="请检查网络或稍后重试；已有数据不会被展示为空记录。"
            action={onRetry ? <Button onClick={onRetry}>重试</Button> : undefined}
          />
        ) : records.length === 0 ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={
            environmentId ? '当前环境还没有部署记录' : '该应用还没有部署记录'
          } />
        ) : (
          <div className="ud-deploy-table" role="table" aria-label="部署历史">
            <div className="ud-deploy-thead" role="row">
              <span role="columnheader">版本</span>
              <span role="columnheader">状态</span>
              <span role="columnheader">环境 / 命名空间</span>
              <span role="columnheader">操作人</span>
              <span role="columnheader">时间 · 耗时</span>
              <span role="columnheader">操作</span>
            </div>
            {records.map((r) => (
              <DeploymentRecordCard
                key={r.id}
                record={r}
                showApplication={false}
                highlighted={r.id === highlightId}
                retrying={retryingId === r.id}
                canCreate={canCreate}
                canRollback={canRollback}
                onRetry={handleRetry}
                onRollback={openRollback}
                onPromote={openPromote}
                onDiagnose={openDiagnosis}
              />
            ))}
          </div>
        )}
      </Spin>
      {records.length > 0 && (
        <div
          style={{
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            flexWrap: 'wrap',
            gap: 4,
            marginTop: 12,
          }}
        >
          <span style={{ fontSize: 12, color: 'var(--ud-text-tertiary)' }}>
            {total && total > records.length
              ? `共 ${total} 条，展示最近 ${records.length} 条`
              : `共 ${records.length} 条`}
            {stale ? ' · 切换环境中，以下为上一环境数据' : ''}
          </span>
          <Button type="link" size="small" onClick={() => {
            const params = new URLSearchParams({
              tab: 'deploys',
              deploys_application_id: records[0].application_id,
            })
            if (environmentId) params.set('deploys_environment_id', environmentId)
            navigate(`/records?${params.toString()}`)
          }}>
            查看本应用全部部署记录
          </Button>
        </div>
      )}
      {actionModals}
    </>
  )
}
