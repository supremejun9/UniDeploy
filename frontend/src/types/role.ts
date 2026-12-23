export type PermissionKey = string

export interface Role {
  id: string
  name: string
  description: string
  permissions: PermissionKey[]
  is_system: boolean
  created_at: string
  updated_at: string
}

export interface PermissionGroup {
  module: string
  label: string
  items: { key: PermissionKey; label: string }[]
}

export const PERMISSION_GROUPS: PermissionGroup[] = [
  {
    module: 'applications',
    label: '应用',
    items: [
      { key: 'applications:view', label: '查看' },
      { key: 'applications:create', label: '创建' },
      { key: 'applications:edit', label: '编辑' },
      { key: 'applications:delete', label: '删除' },
    ],
  },
  {
    module: 'environments',
    label: '环境',
    items: [
      { key: 'environments:view', label: '查看' },
      { key: 'environments:manage', label: '管理' },
    ],
  },
  {
    module: 'deployments',
    label: '部署',
    items: [
      { key: 'deployments:view', label: '查看' },
      { key: 'deployments:create', label: '发起' },
      { key: 'deployments:rollback', label: '回滚' },
    ],
  },
  {
    module: 'approvals',
    label: '审批',
    items: [
      { key: 'approvals:view', label: '查看' },
      { key: 'approvals:approve', label: '通过' },
      { key: 'approvals:reject', label: '拒绝' },
    ],
  },
  {
    module: 'pipelines',
    label: '流水线',
    items: [
      { key: 'pipelines:view', label: '查看' },
      { key: 'pipelines:trigger', label: '触发构建' },
      { key: 'pipelines:configure', label: '配置' },
    ],
  },
  {
    module: 'users',
    label: '用户',
    items: [
      { key: 'users:view', label: '查看' },
      { key: 'users:manage', label: '管理' },
    ],
  },
  {
    module: 'settings',
    label: '设置',
    items: [
      { key: 'settings:view', label: '查看' },
      { key: 'settings:manage', label: '管理' },
    ],
  },
  {
    module: 'artifacts',
    label: '制品库',
    items: [
      { key: 'artifacts:view', label: '查看' },
      { key: 'artifacts:upload', label: '上传' },
      { key: 'artifacts:delete', label: '删除' },
    ],
  },
  {
    module: 'pods',
    label: 'Pod 运维',
    items: [
      { key: 'pods:logs', label: '查看日志' },
      { key: 'pods:exec', label: '终端与探测' },
    ],
  },
]

export const ALL_PERMISSIONS: PermissionKey[] = PERMISSION_GROUPS.flatMap((g) =>
  g.items.map((i) => i.key),
)
