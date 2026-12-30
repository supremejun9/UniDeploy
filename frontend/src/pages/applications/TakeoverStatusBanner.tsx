import { useNavigate } from 'react-router-dom'
import { SyncOutlined } from '@ant-design/icons'
import { Alert, Button } from 'antd'
import { PERM, hasPerm, isOpsOrAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'

interface TakeoverStatusBannerProps {
  app: Application
  environmentId?: string
  environmentName?: string
}

/**
 * 历史存量导入同步提示横幅：兼容旧批次待同步记录（v2.0 已下线毕业状态机，不再阻塞多环境接入）。
 */
export default function TakeoverStatusBanner({
  app,
  environmentId,
  environmentName,
}: TakeoverStatusBannerProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)

  const isTakeoverRegistered =
    app.takeover?.status === 'registered' &&
    (!environmentId || app.takeover.environment_id === environmentId)

  const canTakeover =
    (isOpsOrAdminUser(user) || hasPerm(user, permissions, PERM.EnvironmentsManage)) &&
    hasPerm(user, permissions, PERM.DeploymentsCreate)

  if (!isTakeoverRegistered) return null

  const envLabel = environmentName ? `「${environmentName}」` : '当前环境'

  return (
    <Alert
      type="info"
      showIcon
      data-testid="takeover-status-banner"
      style={{ marginBottom: 12 }}
      message={`${envLabel}已通过存量导入纳管`}
      description="该环境的 GitOps 配置由 ArgoCD 持续同步，您也可前往存量导入任务页查看初始导入记录或执行同步。"
      action={
        canTakeover ? (
          <Button
            size="small"
            icon={<SyncOutlined />}
            onClick={() => navigate(`/takeover?q=${encodeURIComponent(app.name)}`)}
          >
            前往存量导入台
          </Button>
        ) : undefined
      }
    />
  )
}
