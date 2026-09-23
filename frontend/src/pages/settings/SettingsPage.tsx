import { useSearchParams } from 'react-router-dom'
import { Tabs } from 'antd'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import NotificationSettingsPage from './NotificationSettings'
import LDAPSettingsPage from './LDAPSettings'
import JenkinsSettingsPage from './JenkinsSettings'
import CredentialSettingsPage from './CredentialSettings'
import GitLabRepoSettingsPage from './GitLabRepoSettings'
import RoleManagementPage from './RoleManagement'
import SWRSettingsPage from './SWRSettings'
import UserManagementPage from './UserManagement'

const TAB_KEYS = [
  'notifications',
  'ldap',
  'jenkins',
  'credentials',
  'gitlab',
  'roles',
  'swr',
  'users',
] as const

type TabKey = (typeof TAB_KEYS)[number]

export default function SettingsPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canManage = hasPerm(user, permissions, PERM.SettingsManage)
  const canUsers = hasPerm(user, permissions, PERM.UsersManage)

  // URL ?tab= 为唯一事实源：刷新/分享链接后停留在同一设置分区
  const tabParam = searchParams.get('tab') ?? ''
  const activeKey: TabKey = (TAB_KEYS as readonly string[]).includes(tabParam)
    ? (tabParam as TabKey)
    : 'notifications'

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

  const tabs = [
    ...(canManage
      ? [
          { key: 'notifications', label: '通知配置', children: <NotificationSettingsPage /> },
          { key: 'ldap', label: 'LDAP 配置', children: <LDAPSettingsPage /> },
          { key: 'jenkins', label: 'Jenkins 配置', children: <JenkinsSettingsPage /> },
          { key: 'credentials', label: '镜像凭证', children: <CredentialSettingsPage /> },
          { key: 'gitlab', label: 'GitLab 仓库', children: <GitLabRepoSettingsPage /> },
          { key: 'roles', label: '角色管理', children: <RoleManagementPage /> },
          { key: 'swr', label: '华为云 SWR', children: <SWRSettingsPage /> },
        ]
      : []),
    ...(canUsers
      ? [{ key: 'users', label: '用户管理', children: <UserManagementPage /> }]
      : []),
  ]

  return <Tabs activeKey={activeKey} items={tabs} onChange={setTab} destroyOnHidden={false} />
}
