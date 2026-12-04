import { useSearchParams } from 'react-router-dom'
import { Grid, Tabs } from 'antd'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import GlassCard from '../../components/ui/GlassCard'
import PageHeader from '../../components/ui/PageHeader'
import NotificationSettingsPage from './NotificationSettings'
import LDAPSettingsPage from './LDAPSettings'
import JenkinsSettingsPage from './JenkinsSettings'
import PlatformSettingsPage from './PlatformSettings'
import CredentialSettingsPage from './CredentialSettings'
import BuildCredentialSettingsPage from './BuildCredentialSettings'
import BaseImageSettingsPage from './BaseImageSettings'
import BuildTemplateSettingsPage from './BuildTemplateSettings'
import GitLabRepoSettingsPage from './GitLabRepoSettings'
import RoleManagementPage from './RoleManagement'
import UserManagementPage from './UserManagement'
import TakeoverPage from '../takeover/TakeoverPage'

export default function SettingsPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canManage = hasPerm(user, permissions, PERM.SettingsManage)
  const canUsers = hasPerm(user, permissions, PERM.UsersManage)
  // 接管存量是业务动作，权限沿用主导航时期的 deployments:create
  const canTakeover = hasPerm(user, permissions, PERM.DeploymentsCreate)
  // 设置分区多达 11 个：桌面改左侧分区导航避免顶部拥挤，窄屏仍回退顶部标签
  const screens = Grid.useBreakpoint()

  const tabs = [
    ...(canManage
      ? [
          { key: 'notifications', label: '通知配置', children: <NotificationSettingsPage /> },
          { key: 'platform', label: '平台设置', children: <PlatformSettingsPage /> },
          { key: 'ldap', label: 'LDAP 配置', children: <LDAPSettingsPage /> },
          { key: 'jenkins', label: 'Jenkins 配置', children: <JenkinsSettingsPage /> },
          { key: 'credentials', label: '镜像凭证', children: <CredentialSettingsPage /> },
          { key: 'build-credentials', label: '构建凭证', children: <BuildCredentialSettingsPage /> },
          { key: 'base-images', label: '基础镜像', children: <BaseImageSettingsPage /> },
          { key: 'build-templates', label: '构建模板', children: <BuildTemplateSettingsPage /> },
          { key: 'gitlab', label: 'GitLab 仓库', children: <GitLabRepoSettingsPage /> },
          { key: 'roles', label: '角色管理', children: <RoleManagementPage /> },
        ]
      : []),
    ...(canUsers
      ? [{ key: 'users', label: '用户管理', children: <UserManagementPage /> }]
      : []),
    ...(canTakeover
      ? [{ key: 'takeover', label: '接管存量应用', children: <TakeoverPage /> }]
      : []),
  ]

  // URL ?tab= 为唯一事实源：刷新/分享链接后停留在同一设置分区；
  // 无权限访问该分区或未指定时回退到第一个可见分区
  const tabParam = searchParams.get('tab') ?? ''
  const visibleKeys = tabs.map((t) => t.key)
  const activeKey: string = visibleKeys.includes(tabParam) ? tabParam : visibleKeys[0]

  const setTab = (key: string) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        next.set('tab', key)
        return next
      },
      { replace: true },
    )
  }

  return (
    <div>
      <PageHeader title="系统设置" subtitle="通知、认证、流水线与访问控制" />
      <GlassCard>
        <Tabs
          className="ud-settings-tabs"
          activeKey={activeKey}
          items={tabs}
          onChange={setTab}
          destroyOnHidden={false}
          tabPosition={screens.lg ? 'left' : 'top'}
        />
      </GlassCard>
    </div>
  )
}
