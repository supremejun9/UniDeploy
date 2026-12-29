import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, ReloadOutlined, TeamOutlined, UserAddOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { deleteUser, inviteUser, listUsers, setUserRoles } from '../../api/users'
import { listRoles } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import EmptyState from '../../components/EmptyState'
import type { User, UserRole } from '../../types/user'
import type { Role } from '../../types/role'
import SettingsSection from './SettingsSection'

const roleMeta: Record<UserRole, { color: string; text: string }> = {
  admin: { color: 'red', text: '管理员' },
  ops: { color: 'geekblue', text: '运维' },
  qa: { color: 'cyan', text: '测试 (QA)' },
  developer: { color: 'green', text: '开发' },
}

const roleOptions = [
  { label: '管理员（全部权限）', shortLabel: '管理员', value: 'admin' },
  { label: '运维（部署/审批/环境，无用户与设置管理）', shortLabel: '运维', value: 'ops' },
  { label: '测试 (QA)（测试发布/回滚/日志查看）', shortLabel: '测试 (QA)', value: 'qa' },
  { label: '开发（只读 + 基础操作）', shortLabel: '开发', value: 'developer' },
]

function mergeRoleOptions(roles: Role[]) {
  const custom = roles
    .filter((r) => !r.is_system && !['admin', 'ops', 'qa', 'developer'].includes(r.name))
    .map((r) => ({ label: `${r.name}（自定义）`, shortLabel: r.name, value: r.name }))
  return [...roleOptions, ...custom]
}

interface InviteFormValues {
  username: string
  email?: string
  role: string
}

export default function UserManagementPage() {
  const queryClient = useQueryClient()
  const currentUser = useAuthStore((s) => s.user)
  const [roleFilter, setRoleFilter] = useState<string | undefined>(undefined)
  const [search, setSearch] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(15)
  const [inviteOpen, setInviteOpen] = useState(false)
  const [inviteForm] = Form.useForm<InviteFormValues>()
  const openInvite = () => {
    inviteForm.resetFields()
    setInviteOpen(true)
  }
  const [initialPassword, setInitialPassword] = useState<{ username: string; password: string } | null>(null)
  const [roleDraft, setRoleDraft] = useState<{ record: User; roles: string[] } | null>(null)

  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['users', roleFilter],
    queryFn: () => listUsers(roleFilter ? { role: roleFilter } : {}),
  })

  const rolesQuery = useQuery({
    queryKey: ['roles'],
    queryFn: listRoles,
  })
  const allRoleOptions = useMemo(
    () => mergeRoleOptions(rolesQuery.data ?? []),
    [rolesQuery.data],
  )

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ['users'] })
  }

  const inviteMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: (values: InviteFormValues) => inviteUser(values),
    onSuccess: async (result) => {
      message.success('用户创建成功')
      setInviteOpen(false)
      setInitialPassword({ username: result.user.username, password: result.initial_password })
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const roleMutation = useMutation({
    mutationKey: ['settings-save'],
    mutationFn: ({ id, roles }: { id: string; roles: string[] }) => setUserRoles(id, roles),
    onSuccess: async () => {
      setRoleDraft(null)
      message.success('角色已更新')
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => deleteUser(id),
    onSuccess: async () => {
      message.success('用户已删除')
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  // 列宽总和 ~744px：1440px 视口下无横向滚动；邮箱给固定宽 + ellipsis，长地址截断不挤压角色列
  const columns: ColumnsType<User> = [
    {
      title: '用户名',
      dataIndex: 'username',
      width: 168,
      ellipsis: true,
      render: (name: string, record) => (
        <Space size={6} wrap={false}>
          <Typography.Text strong style={{ whiteSpace: 'nowrap' }}>{name}</Typography.Text>
          {record.username === currentUser?.username && <Tag style={{ marginInlineEnd: 0 }}>当前登录</Tag>}
        </Space>
      ),
    },
    {
      title: '邮箱',
      dataIndex: 'email',
      width: 184,
      ellipsis: true,
      render: (v: string) => (v ? <Typography.Text ellipsis={{ tooltip: v }}>{v}</Typography.Text> : '-'),
    },
    {
      title: '角色',
      dataIndex: 'roles',
      width: 204,
      render: (_, record) => {
        const roles = record.roles?.length ? record.roles : [record.role]
        if (record.username === currentUser?.username) {
          return (
            <Space size={4} wrap>
              {roles.map((r) => (
                <Tag key={r} color={roleMeta[r as UserRole]?.color ?? 'purple'}>
                  {roleMeta[r as UserRole]?.text ?? r}
                </Tag>
              ))}
            </Space>
          )
        }
        return (
          <Select
            size="small"
            mode="multiple"
            style={{ width: '100%', maxWidth: 216 }}
            placeholder="选择角色"
            value={roles}
            options={allRoleOptions}
            optionLabelProp="shortLabel"
            popupMatchSelectWidth={320}
            maxTagCount="responsive"
            onChange={(value) => {
              if (!value.length) {
                message.warning('至少保留一个角色')
                return
              }
              setRoleDraft({ record, roles: value })
            }}
            loading={roleMutation.isPending}
          />
        )
      },
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 170,
      responsive: ['xxl'],
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 96,
      render: (_, record) =>
        record.username === currentUser?.username ? (
          <Typography.Text type="secondary">-</Typography.Text>
        ) : (
          <Popconfirm
            title="确认删除该用户？"
            description="软删除：历史记录中的操作人信息将保留"
            okText="删除"
            okButtonProps={{ danger: true, loading: deleteMutation.isPending }}
            onConfirm={() => deleteMutation.mutate(record.id)}
          >
            <Button danger size="small" icon={<DeleteOutlined />}>
              删除
            </Button>
          </Popconfirm>
        ),
    },
  ]

  const users = useMemo(() => data ?? [], [data])
  const filteredUsers = useMemo(() => {
    const q = search.trim().toLowerCase()
    if (!q) return users
    return users.filter(
      (u) =>
        u.username.toLowerCase().includes(q) ||
        (u.email ?? '').toLowerCase().includes(q),
    )
  }, [users, search])
  const hasFilter = Boolean(search.trim() || roleFilter)
  const totalPages = Math.max(1, Math.ceil(filteredUsers.length / pageSize))
  const currentPage = Math.min(page, totalPages)

  return (
    <SettingsSection
      icon={<TeamOutlined />}
      title="用户管理"
      description="管理系统成员账号、多角色授权与邀请入驻。"
      extra={
        <Space wrap data-settings-filter="true">
          <Input.Search
            style={{ width: 210 }}
            allowClear
            aria-label="搜索用户"
            placeholder="搜索用户名或邮箱"
            value={search}
            onChange={(e) => {
              setSearch(e.target.value)
              setPage(1)
            }}
            onSearch={(v) => {
              setSearch(v)
              setPage(1)
            }}
          />
          <Select
            style={{ width: 136 }}
            allowClear
            aria-label="按角色筛选"
            placeholder="按角色筛选"
            data-settings-filter="true"
            value={roleFilter}
            onChange={(v) => {
              setRoleFilter(v)
              setPage(1)
            }}
            options={allRoleOptions.map((r) => ({ label: r.shortLabel, value: r.value }))}
          />
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新用户列表"
            onClick={() => void refetch()}
            loading={isFetching}
          />
          <Button type="primary" icon={<UserAddOutlined />} onClick={openInvite}>
            邀请用户
          </Button>
        </Space>
      }
    >
      {isError && (
        <Alert
          type="error"
          showIcon
          message="用户列表加载失败"
          description={extractErrorMessage(error)}
          action={
            <Button size="small" onClick={() => void refetch()}>
              重试
            </Button>
          }
        />
      )}
      <Table<User>
        rowKey="id"
        tableLayout="fixed"
        scroll={{ x: 720 }}
        columns={columns}
        dataSource={filteredUsers}
        loading={isFetching && !data}
        pagination={{
          current: currentPage,
          pageSize,
          showSizeChanger: true,
          pageSizeOptions: [15, 30, 50, 100],
          showTotal: (t) => `共 ${t} 位用户`,
          onChange: (nextPage, nextSize) => {
            setPage(nextSize !== pageSize ? 1 : nextPage)
            setPageSize(nextSize)
          },
        }}
        locale={{
          emptyText: isError ? (
            <EmptyState description="用户列表加载失败，请稍后重试" />
          ) : hasFilter ? (
            <EmptyState
              description="未找到匹配的用户"
              action={{
                label: '重置筛选',
                onClick: () => {
                  setSearch('')
                  setRoleFilter(undefined)
                  setPage(1)
                },
              }}
            />
          ) : (
            <EmptyState
              description="还没有用户，邀请第一位成员加入"
              action={{
                label: '邀请用户',
                onClick: openInvite,
              }}
            />
          ),
        }}
      />

      <Modal
        title="确认变更角色？"
        open={!!roleDraft}
        onCancel={() => setRoleDraft(null)}
        onOk={() => {
          if (!roleDraft) return
          // onSuccess 里才关弹窗：失败时保持打开保留上下文，confirmLoading 真正生效
          roleMutation.mutate({ id: roleDraft.record.id, roles: roleDraft.roles })
        }}
        confirmLoading={roleMutation.isPending}
        okText="确认变更"
        cancelText="取消"
      >
        <Typography.Paragraph>
          将把 <Typography.Text strong>{roleDraft?.record.username}</Typography.Text> 的角色变更为：
        </Typography.Paragraph>
        <Space size={4} wrap>
          {(roleDraft?.roles ?? []).map((r) => (
            <Tag key={r} color={roleMeta[r as UserRole]?.color ?? 'purple'}>
              {roleMeta[r as UserRole]?.text ?? r}
            </Tag>
          ))}
        </Space>
      </Modal>

      <Modal
        title="邀请用户"
        open={inviteOpen}
        onCancel={() => setInviteOpen(false)}
        onOk={() => {
          void inviteForm
            .validateFields()
            .then((values) => inviteMutation.mutate(values))
            .catch(() => undefined)
        }}
        confirmLoading={inviteMutation.isPending}
        okText="创建"
        cancelText="取消"
        destroyOnHidden
      >
        <Form form={inviteForm} layout="vertical" initialValues={{ role: 'developer' }}>
          <Form.Item
            name="username"
            label="用户名"
            rules={[{ required: true, message: '用户名不能为空' }]}
          >
            <Input placeholder="如 zhangsan（登录用）" />
          </Form.Item>
          <Form.Item
            name="email"
            label="邮箱"
            rules={[{ type: 'email', message: '邮箱格式不正确' }]}
          >
            <Input placeholder="zhangsan@example.com" />
          </Form.Item>
          <Form.Item name="role" label="初始角色" rules={[{ required: true }]}>
            <Select options={allRoleOptions} />
          </Form.Item>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            创建成功后将生成一次性初始密码，请立即转交被邀请人
          </Typography.Text>
        </Form>
      </Modal>

      <Modal
        title="邀请成功"
        open={!!initialPassword}
        maskClosable={false}
        onCancel={() => setInitialPassword(null)}
        footer={
          <Button type="primary" onClick={() => setInitialPassword(null)}>
            我已保存
          </Button>
        }
      >
        {initialPassword && (
          <>
            <Typography.Paragraph>
              用户 <Typography.Text strong>{initialPassword.username}</Typography.Text> 的初始密码：
            </Typography.Paragraph>
            <Typography.Paragraph copyable={{ text: initialPassword.password }}>
              <Typography.Text code style={{ fontSize: 16 }}>
                {initialPassword.password}
              </Typography.Text>
            </Typography.Paragraph>
            <Alert
              type="warning"
              showIcon
              message="初始密码仅展示一次，关闭后无法再次查看，请立即转交被邀请人"
            />
          </>
        )}
      </Modal>
    </SettingsSection>
  )
}
