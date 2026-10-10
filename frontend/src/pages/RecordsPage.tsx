import { useSearchParams } from 'react-router-dom'
import { Tabs } from 'antd'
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
      ? [{ key: 'builds', label: '构建记录', children: <PipelineConsolePage embedded /> }]
      : []),
    ...(canDeploys
      ? [{ key: 'deploys', label: '部署记录', children: <DeploymentHistoryPage embedded /> }]
      : []),
  ]
  const requested = searchParams.get('tab') ?? 'builds'
  const activeKey = items.some((i) => i.key === requested) ? requested : (items[0]?.key ?? 'builds')
  const onTabChange = (key: string) => {
    // 仅改 tab 键，保留子页面各自的筛选参数（status/start_time 等）
    const next = new URLSearchParams(searchParams)
    next.set('tab', key)
    setSearchParams(next, { replace: true })
  }

  return (
    <div>
      <PageHeader title="发布记录" subtitle="构建与部署全链路记录检索" />
      <Tabs activeKey={activeKey} onChange={onTabChange} items={items} />
    </div>
  )
}
