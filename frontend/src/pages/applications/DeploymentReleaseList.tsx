import { useNavigate } from 'react-router-dom'
import { Button, Empty, Spin } from 'antd'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import DeploymentRecordCard from '../../components/deployment/DeploymentRecordCard'
import { useDeploymentActions } from '../../components/deployment/useDeploymentActions'
import type { DeploymentRecord } from '../../types/deployment'

// 应用详情「部署历史」Tab：与部署历史页共用同一行卡（状态点/版本/Commit/耗时/原因）
// 与操作逻辑（查看日志/重试/回滚 + 40901 工作负载差异确认），仅隐藏应用名列。
export default function DeploymentReleaseList({
  records,
  loading,
}: {
  records: DeploymentRecord[]
  loading: boolean
}) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canRollback = hasPerm(user, permissions, PERM.DeploymentsRollback)
  const canCreate = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const {
    handleRetry,
    openRollback,
    retryingId,
    highlightId,
    modals: actionModals,
  } = useDeploymentActions()

  return (
    <>
      <Spin spinning={loading}>
        {records.length === 0 ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="该应用还没有部署记录" />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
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
            marginTop: 12,
          }}
        >
          <span style={{ fontSize: 12, color: 'var(--ud-text-tertiary, #94A3B8)' }}>
            仅展示最近 {records.length} 条
          </span>
          <Button type="link" size="small" onClick={() => navigate('/records?tab=deploys')}>
            查看全部部署历史
          </Button>
        </div>
      )}
      {actionModals}
    </>
  )
}
