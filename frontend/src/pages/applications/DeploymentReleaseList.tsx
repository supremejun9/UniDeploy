import { useNavigate } from 'react-router-dom'
import { Button, Empty, Spin } from 'antd'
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
}: {
  records: DeploymentRecord[]
  /** 服务端统计的总数；大于本页条数时提示仅展示最近 N 条 */
  total?: number
  loading: boolean
  environmentId?: string
}) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canRollback = hasPerm(user, permissions, PERM.DeploymentsRollback)
  const canCreate = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const {
    handleRetry,
    openRollback,
    openDiagnosis,
    retryingId,
    highlightId,
    modals: actionModals,
  } = useDeploymentActions()

  return (
    <>
      <Spin spinning={loading}>
        {records.length === 0 ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={
            environmentId ? '当前环境还没有部署记录' : '该应用还没有部署记录'
          } />
        ) : (
          <div className="ud-deploy-list">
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
