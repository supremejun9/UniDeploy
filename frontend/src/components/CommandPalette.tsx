import { useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { Input, Modal } from 'antd'
import type { InputRef } from 'antd'
import {
  AppstoreOutlined,
  AuditOutlined,
  CloudServerOutlined,
  DashboardOutlined,
  EnvironmentOutlined,
  FileZipOutlined,
  HistoryOutlined,
  RocketOutlined,
  SearchOutlined,
  SettingOutlined,
} from '@ant-design/icons'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm } from '../auth/permissions'
import { listAllApplications } from '../api/applications'
import { listEnvironments } from '../api/environments'

interface CommandItem {
  key: string
  group: '页面' | '应用' | '环境'
  icon: ReactNode
  label: string
  path: string
  /** 任一权限命中即展示；不填则始终展示 */
  permAny?: string[]
}

const PAGE_ITEMS: CommandItem[] = [
  { key: 'nav-dashboard', group: '页面', icon: <DashboardOutlined />, label: '仪表盘', path: '/dashboard', permAny: [PERM.DeploymentsView] },
  { key: 'nav-apps', group: '页面', icon: <AppstoreOutlined />, label: '应用管理', path: '/applications' },
  { key: 'nav-deploy', group: '页面', icon: <RocketOutlined />, label: '部署控制台', path: '/deployments' },
  { key: 'nav-records', group: '页面', icon: <HistoryOutlined />, label: '发布记录', path: '/records' },
  { key: 'nav-approvals', group: '页面', icon: <AuditOutlined />, label: '待审批', path: '/deployments/pending-approvals', permAny: [PERM.ApprovalsView] },
  { key: 'nav-artifacts', group: '页面', icon: <FileZipOutlined />, label: '制品管理', path: '/artifacts' },
  { key: 'nav-envs', group: '页面', icon: <CloudServerOutlined />, label: '环境管理', path: '/environments', permAny: [PERM.EnvironmentsView] },
  {
    key: 'nav-settings',
    group: '页面',
    icon: <SettingOutlined />,
    label: '系统设置',
    path: '/settings',
    permAny: [PERM.SettingsManage, PERM.UsersManage],
  },
]

const GROUP_ORDER: CommandItem['group'][] = ['页面', '应用', '环境']

interface CommandPaletteProps {
  open: boolean
  onOpen: () => void
  onClose: () => void
}

export default function CommandPalette({ open, onOpen, onClose }: CommandPaletteProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const [keyword, setKeyword] = useState('')
  const [active, setActive] = useState(0)
  const inputRef = useRef<InputRef>(null)
  const activeRef = useRef<HTMLDivElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const keyboardSelection = useRef(false)

  // 全局快捷键 ⌘K / Ctrl+K 开面板
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        onOpen()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onOpen])

  const apps = useQuery({
    queryKey: ['palette-applications'],
    queryFn: listAllApplications,
    enabled: open,
  })
  const envs = useQuery({
    queryKey: ['palette-environments'],
    queryFn: () => listEnvironments(),
    enabled: open,
  })

  const items = useMemo<CommandItem[]>(() => {
    const ctx = { user, permissions }
    const visiblePages = PAGE_ITEMS.filter(
      (it) => !it.permAny || it.permAny.some((p) => hasPerm(ctx.user, ctx.permissions, p)),
    )
    const appItems: CommandItem[] = (apps.data ?? []).map((a) => ({
      key: `app-${a.id}`,
      group: '应用',
      icon: <AppstoreOutlined />,
      label: a.name,
      path: `/applications/${a.id}`,
    }))
    const envItems: CommandItem[] = (envs.data ?? []).map((e) => ({
      key: `env-${e.id}`,
      group: '环境',
      icon: <EnvironmentOutlined />,
      label: e.name,
      path: '/environments',
    }))
    return [...visiblePages, ...appItems, ...envItems]
  }, [user, permissions, apps.data, envs.data])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    if (!kw) return items
    return items.filter((it) => it.label.toLowerCase().includes(kw))
  }, [items, keyword])

  // 关键词变化后高亮复位；面板重开时清关键词
  useEffect(() => setActive(0), [keyword])
  useEffect(() => {
    if (open) {
      setKeyword('')
      setActive(0)
      if (listRef.current) listRef.current.scrollTop = 0
    }
  }, [open])
  useEffect(() => {
    // 只滚动结果列表；鼠标悬停不触发滚动，避免弹层内容跳动或带动页面。
    if (!open || !keyboardSelection.current) return
    keyboardSelection.current = false
    const list = listRef.current
    const item = activeRef.current
    if (!list || !item) return
    const listBox = list.getBoundingClientRect()
    const itemBox = item.getBoundingClientRect()
    if (itemBox.top < listBox.top) list.scrollTop -= listBox.top - itemBox.top
    else if (itemBox.bottom > listBox.bottom) list.scrollTop += itemBox.bottom - listBox.bottom
  }, [active, filtered.length, open])

  const run = (item: CommandItem | undefined) => {
    if (!item) return
    onClose()
    navigate(item.path)
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      keyboardSelection.current = true
      setActive((i) => (filtered.length ? (i + 1) % filtered.length : 0))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      keyboardSelection.current = true
      setActive((i) => (filtered.length ? (i - 1 + filtered.length) % filtered.length : 0))
    } else if (e.key === 'Enter') {
      e.preventDefault()
      run(filtered[active])
    }
  }

  // 分组渲染：保持 页面 → 应用 → 环境 顺序，组内为过滤后子集
  const groups = GROUP_ORDER.map((g) => ({ group: g, list: filtered.filter((it) => it.group === g) })).filter(
    (g) => g.list.length > 0,
  )

  return (
    <Modal
      open={open}
      onCancel={onClose}
      afterOpenChange={(visible) => {
        if (visible) {
          inputRef.current?.focus({ preventScroll: true })
          if (listRef.current) listRef.current.scrollTop = 0
        }
      }}
      footer={null}
      closable={false}
      width={560}
      styles={{ body: { padding: 0 } }}
      style={{ top: 96 }}
    >
      <div style={{ padding: '12px 16px 0' }}>
        <Input
          ref={inputRef}
          size="large"
          variant="borderless"
          prefix={<SearchOutlined style={{ color: 'var(--ud-text-tertiary)' }} />}
          placeholder="搜索页面、应用、环境…（↑↓ 选择，Enter 跳转）"
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          onKeyDown={onKeyDown}
        />
      </div>
      <div ref={listRef} data-testid="command-results" style={{ maxHeight: 360, overflowY: 'auto', padding: '8px 8px 12px' }}>
        {groups.length === 0 && (
          <div style={{ padding: '24px 0', textAlign: 'center', color: 'var(--ud-text-tertiary)', fontSize: 13 }}>
            无匹配结果
          </div>
        )}
        {groups.map(({ group, list }) => (
          <div key={group}>
            <div
              style={{
                padding: '8px 12px 4px',
                fontSize: 12,
                color: 'var(--ud-text-tertiary)',
                fontWeight: 500,
              }}
            >
              {group}
            </div>
            {list.map((item) => {
              const idx = filtered.indexOf(item)
              const isActive = idx === active
              return (
                <div
                  key={item.key}
                  ref={isActive ? activeRef : undefined}
                  onClick={() => run(item)}
                  onMouseEnter={() => setActive(idx)}
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: 10,
                    padding: '8px 12px',
                    borderRadius: 8,
                    cursor: 'pointer',
                    fontSize: 13,
                    color: isActive ? 'var(--ud-primary)' : 'var(--ud-text-primary)',
                    background: isActive ? 'rgba(79, 70, 229, 0.06)' : 'transparent',
                  }}
                >
                  <span style={{ color: 'var(--ud-text-tertiary)', display: 'inline-flex' }}>{item.icon}</span>
                  <span data-testid="command-label">{item.label}</span>
                </div>
              )
            })}
          </div>
        ))}
      </div>
    </Modal>
  )
}
