import { useNavigate, useParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Button, Space } from 'antd'
import { ArrowLeftOutlined, ReloadOutlined, RiseOutlined, UndoOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import { getDeploymentStatus } from '../api/deployments'
import { useDeploymentActions } from '../components/deployment/useDeploymentActions'
import DeploymentDetailPanel from '../components/deployment/DeploymentDetailPanel'
import PageHeader from '../components/ui/PageHeader'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'

/** 部署详情独立页：/deployments/:id，页面内不再出现发起表单 */
export default function DeploymentDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canCreate = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const canRollback = hasPerm(user, permissions, PERM.DeploymentsRollback)
  const { handleRetry, openRollback, openPromote, retryingId, modals } = useDeploymentActions()
  // 与详情面板共用 queryKey，数据只请求一次
  const { data, isError } = useQuery({
    queryKey: ['deployment-status', id],
    queryFn: () => getDeploymentStatus(id!),
    enabled: !!id,
  })
  if (!id) return null
  const record = data?.record
  const appDeleted = !!record && !record.application
  const appName = record ? record.application?.name ?? `已删除应用 ${record.application_id.slice(0, 8)}` : ''
  const subtitle = record
    ? [
        `#${record.id.slice(0, 8)}`,
        record.environment?.name,
        `镜像 ${record.image_tag}`,
        record.created_at ? dayjs(record.created_at).format('YYYY-MM-DD HH:mm:ss') : '',
      ]
        .filter(Boolean)
        .join(' · ')
    : isError
      ? '部署记录加载失败'
      : '加载部署记录…'
  return (
    <div>
      <PageHeader
        title={appName ? `${appName} · 部署详情` : '部署详情'}
        subtitle={subtitle}
        extra={
          <Space>
            <Button icon={<ArrowLeftOutlined />} onClick={() => navigate('/records?tab=deploys')}>
              返回发布记录
            </Button>
            {record?.status === 'failed' && canCreate && !appDeleted && (
              <Button
                icon={<ReloadOutlined />}
                loading={retryingId === record.id}
                onClick={() => handleRetry(record)}
              >
                重试部署
              </Button>
            )}
            {record?.status === 'success' && canCreate && !appDeleted && (
              <Button type="primary" icon={<RiseOutlined />} onClick={() => openPromote(record)}>
                晋升到其他环境
              </Button>
            )}
            {record?.status === 'success' && canRollback && !appDeleted && (
              <Button danger icon={<UndoOutlined />} onClick={() => openRollback(record)}>
                回滚到此版本
              </Button>
            )}
          </Space>
        }
      />
      <DeploymentDetailPanel deploymentId={id} />
      {modals}
    </div>
  )
}
