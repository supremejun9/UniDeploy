import { useEffect, useRef, useState } from 'react'
import { useBlocker, useSearchParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { Modal, Select, Tabs } from 'antd'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import { useIsMobile } from '../../theme/hooks'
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
  // 断点复用全站唯一的 useIsMobile（<992px），比 antd Grid.useBreakpoint 更可靠
  const isMobile = useIsMobile()
  const rootRef = useRef<HTMLDivElement>(null)
  const queryClient = useQueryClient()
  const [dirty, setDirty] = useState(false)

  // 未保存改动检测：只统计表单字段（搜索框/筛选器不算）
  useEffect(() => {
    const el = rootRef.current
    if (!el) return
    const onEdit = (e: Event) => {
      const target = e.target as HTMLElement | null
      if (target?.closest('.ant-form')) setDirty(true)
    }
    el.addEventListener('input', onEdit, true)
    el.addEventListener('change', onEdit, true)
    return () => {
      el.removeEventListener('input', onEdit, true)
      el.removeEventListener('change', onEdit, true)
    }
  }, [])

  // 保存成功后才清除 dirty：按 mutationKey 精确识别设置保存动作，
  // 保存失败 / 仅测试连接 / 删除等不会误清，避免带着未保存改动离开。
  useEffect(() => {
    return queryClient.getMutationCache().subscribe((event) => {
      const mutation = event.mutation
      if (
        event.type === 'updated' &&
        mutation?.state.status === 'success' &&
        mutation.options.mutationKey?.[0] === 'settings-save'
      ) {
        setDirty(false)
      }
    })
  }, [queryClient])

  // 刷新/关页兜底
  useEffect(() => {
    if (!dirty) return
    const warn = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty])

  // 站内路由离开拦截（数据路由）
  const blocker = useBlocker(dirty)
  useEffect(() => {
    if (blocker.state === 'blocked' && !dirty) blocker.proceed()
  }, [blocker, dirty])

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
    <div ref={rootRef}>
      <PageHeader title="系统设置" subtitle="通知、认证、流水线与访问控制" />
      <GlassCard>
        {isMobile ? (
          // 窄屏分区改用下拉导航：11 个分区在顶部 Tab 会收进无文字的「…」，
          // 点击不稳定且不可发现（B9 / 设计项 6）
          <div>
            <div style={{ display: 'flex', alignItems: 'center', gap: 12, marginBottom: 16 }}>
              <span style={{ fontSize: 13, color: 'var(--ud-text-secondary)', flexShrink: 0 }}>
                设置分区
              </span>
              <Select
                aria-label="设置分区"
                style={{ flex: 1, minWidth: 0 }}
                value={activeKey}
                onChange={setTab}
                options={tabs.map((t) => ({ label: t.label, value: t.key }))}
              />
            </div>
            {tabs.find((t) => t.key === activeKey)?.children}
          </div>
        ) : (
          <Tabs
            className="ud-settings-tabs"
            activeKey={activeKey}
            items={tabs}
            onChange={setTab}
            destroyOnHidden={false}
            tabPosition="left"
          />
        )}
      </GlassCard>
      <Modal
        open={blocker.state === 'blocked'}
        title="有未保存的修改"
        okText="放弃修改并离开"
        cancelText="继续编辑"
        closable={false}
        maskClosable={false}
        onOk={() => blocker.proceed?.()}
        onCancel={() => blocker.reset?.()}
      >
        离开后，当前设置分区中未保存的修改将丢失。
      </Modal>
    </div>
  )
}
