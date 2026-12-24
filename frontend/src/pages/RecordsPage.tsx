import { useSearchParams } from 'react-router-dom'
import { Alert, Tabs } from 'antd'
import { CloudUploadOutlined, CodeOutlined } from '@ant-design/icons'
import { updateRecordFilters } from '../utils/params'
import PageHeader from '../components/ui/PageHeader'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm } from '../auth/permissions'
import PipelineConsolePage from './PipelineConsole'
import DeploymentHistoryPage from './DeploymentHistory'

// 发布记录聚合页：构建与部署两类记录以子页签切换（?tab=builds|deploys 同步 URL）
export default function RecordsPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canBuilds = hasPerm(user, permissions, PERM.PipelinesView)
  const canDeploys = hasPerm(user, permissions, PERM.DeploymentsView)

  const items = [
    ...(canBuilds
      ? [
          {
            key: 'builds' as const,
            icon: <CodeOutlined />,
            label: '构建记录',
            children: <PipelineConsolePage embedded />,
          },
        ]
      : []),
    ...(canDeploys
      ? [
          {
            key: 'deploys' as const,
            icon: <CloudUploadOutlined />,
            label: '部署记录',
            children: <DeploymentHistoryPage embedded />,
          },
        ]
      : []),
  ]
  const requested = searchParams.get('tab') ?? 'builds'
  const activeKey = items.find((item) => item.key === requested)?.key ?? items[0]?.key
  const onTabChange = (key: string) => {
    if (!activeKey) return
    const next = updateRecordFilters(searchParams, activeKey, {}, true)
    next.set('tab', key)
    setSearchParams(next)
  }

  return (
    <div className="ud-records">
      <PageHeader title="发布记录" subtitle="追踪构建与部署，定位失败并继续处理。" />
      {activeKey ? (
        <Tabs
          className="ud-records-tabs"
          activeKey={activeKey}
          onChange={onTabChange}
          items={items}
          destroyOnHidden
        />
      ) : (
        <Alert type="info" showIcon message="当前账号没有查看构建或部署记录的权限。" />
      )}
    </div>
  )
}
