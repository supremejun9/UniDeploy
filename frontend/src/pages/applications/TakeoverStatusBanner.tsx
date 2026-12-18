import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { SwapOutlined, SyncOutlined } from '@ant-design/icons'
import { Alert, Button, Space } from 'antd'
import { listApplicationMembers } from '../../api/applications'
import { PERM, hasPerm, isAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
import GraduateApplicationModal from './GraduateApplicationModal'

interface TakeoverStatusBannerProps {
  app: Application
  environmentId?: string
  environmentName?: string
}

/**
 * 接管托管状态横幅：仅在当前选中环境处于活跃接管（registered）时展示，
 * 用通俗中文说明托管状态、同步方式及毕业后的变化，并将「毕业」主入口直接前置。
 */
export default function TakeoverStatusBanner({
  app,
  environmentId,
  environmentName,
}: TakeoverStatusBannerProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const [graduateOpen, setGraduateOpen] = useState(false)

  const isTakeoverRegistered =
    app.takeover?.status === 'registered' &&
    (!environmentId || app.takeover.environment_id === environmentId)

  const canEdit = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const canTakeover = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const members = useQuery({
    queryKey: ['application-members', app.id, user?.id],
    queryFn: () => listApplicationMembers(app.id),
    enabled: !!user && !isAdminUser(user) && isTakeoverRegistered && canEdit,
  })

  if (!isTakeoverRegistered) return null

  const canGraduate =
    canEdit &&
    (isAdminUser(user) ||
      members.data?.some((member) => member.user_id === user?.id && member.role === 'owner'))

  const crossEnvGraduation = !!app.gitops || (app.gitops_bindings?.length ?? 0) > 0
  const envLabel = environmentName ? `「${environmentName}」` : '当前环境'

  return (
    <>
      <Alert
        type="info"
        showIcon
        data-testid="takeover-status-banner"
        style={{ marginBottom: 12 }}
        message={`${envLabel}正处于接管托管状态`}
        description="该环境的 GitOps 配置（ArgoCD 应用与 values.yaml）当前仍关联原接管批次，暂不支持接入新的环境。同步方式：Git 变更由 ArgoCD 自动同步，也可前往接管工作台手动同步。完成毕业后，资源将转为由本应用独立管理并解锁多环境接入（首次成功发布也会自动毕业）。"
        action={
          <Space wrap>
            {canTakeover && (
              <Button
                size="small"
                icon={<SyncOutlined />}
                onClick={() => navigate(`/takeover?q=${encodeURIComponent(app.name)}`)}
              >
                前往接管工作台同步
              </Button>
            )}
            {canGraduate && (
              <Button
                size="small"
                type="primary"
                icon={<SwapOutlined />}
                onClick={() => setGraduateOpen(true)}
              >
                完成毕业
              </Button>
            )}
          </Space>
        }
      />
      <GraduateApplicationModal
        app={app}
        open={graduateOpen}
        crossEnvGraduation={crossEnvGraduation}
        onClose={() => setGraduateOpen(false)}
      />
    </>
  )
}
