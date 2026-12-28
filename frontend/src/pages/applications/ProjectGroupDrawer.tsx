import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  DeleteOutlined,
  EditOutlined,
  FolderOutlined,
  PlusOutlined,
  TeamOutlined,
  UserAddOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Drawer,
  Form,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  addProjectGroupMember,
  createProjectGroup,
  deleteProjectGroup,
  listProjectGroupMembers,
  listProjectGroups,
  removeProjectGroupMember,
  updateProjectGroup,
} from '../../api/projectGroups'
import { listUserOptions } from '../../api/users'
import { extractErrorMessage } from '../../api/client'
import { invalidateProjectGroups } from '../../api/queryKeys'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import EmptyState from '../../components/EmptyState'
import type { ProjectGroup, ProjectGroupMember, ProjectGroupPayload } from '../../types/projectGroup'

interface ProjectGroupDrawerProps {
  open: boolean
  onClose: () => void
  onChanged?: () => void
}

function GroupMembersPanel({ group, canManage }: { group: ProjectGroup; canManage: boolean }) {
  const queryClient = useQueryClient()
  const [searchTerm, setSearchTerm] = useState('')
  const [debouncedQuery, setDebouncedQuery] = useState('')
  const [selectedUserId, setSelectedUserId] = useState<string | undefined>()
  const [role, setRole] = useState<'owner' | 'member'>('member')

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedQuery(searchTerm.trim()), 250)
    return () => window.clearTimeout(timer)
  }, [searchTerm])

  const membersQuery = useQuery({
    queryKey: ['project-group-members', group.id],
    queryFn: () => listProjectGroupMembers(group.id),
  })

  const usersQuery = useQuery({
    queryKey: ['user-options', 'project-group', debouncedQuery],
    queryFn: () => listUserOptions(debouncedQuery || undefined),
    enabled: canManage,
    retry: false,
  })

  const members = membersQuery.data ?? []
  const existingIds = new Set(members.map((m) => m.user_id))
  const userOptions = (usersQuery.data ?? []).map((u) => {
    const exists = existingIds.has(u.id)
    return {
      value: u.id,
      disabled: exists,
      label: `${u.username}${u.email ? `（${u.email}）` : ''}${exists ? ' · 已在组内' : ''}`,
    }
  })

  const addMutation = useMutation({
    mutationFn: () => addProjectGroupMember(group.id, { user_id: selectedUserId!, role }),
    onSuccess: async () => {
      message.success('已添加项目组成员')
      setSelectedUserId(undefined)
      setSearchTerm('')
      setDebouncedQuery('')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['project-group-members', group.id] }),
        invalidateProjectGroups(queryClient),
      ])
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const removeMutation = useMutation({
    mutationFn: (userId: string) => removeProjectGroupMember(group.id, userId),
    onSuccess: async () => {
      message.success('已移除项目组成员')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['project-group-members', group.id] }),
        invalidateProjectGroups(queryClient),
      ])
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const columns: ColumnsType<ProjectGroupMember> = [
    {
      title: '成员',
      dataIndex: 'username',
      render: (username: string, record) => (
        <Space size={6}>
          <Typography.Text strong>{username}</Typography.Text>
          {record.email ? (
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {record.email}
            </Typography.Text>
          ) : null}
        </Space>
      ),
    },
    {
      title: '组内角色',
      dataIndex: 'role',
      width: 136,
      render: (r: 'owner' | 'member') =>
        r === 'owner' ? <Tag color="gold">负责人（owner）</Tag> : <Tag color="blue">成员（member）</Tag>,
    },
    {
      title: '加入时间',
      dataIndex: 'created_at',
      width: 152,
      render: (v: string) => (v ? dayjs(v).format('YYYY-MM-DD HH:mm') : '-'),
    },
    ...(canManage
      ? [
          {
            title: '操作',
            key: 'actions',
            width: 82,
            render: (_: unknown, record: ProjectGroupMember) => (
              <Popconfirm
                title={`确认将 ${record.username} 移出项目组「${group.name}」？`}
                description="移除后该成员将不再通过本项目组继承组内应用权限"
                okText="移除"
                cancelText="取消"
                onConfirm={() => removeMutation.mutate(record.user_id)}
              >
                <Button type="link" size="small" danger icon={<DeleteOutlined />}>
                  移除
                </Button>
              </Popconfirm>
            ),
          },
        ]
      : []),
  ]

  return (
    <div style={{ padding: '8px 4px' }}>
      <Alert
        type="info"
        showIcon
        style={{ marginBottom: 12 }}
        message="成员将自动批量继承该组下全部应用的权限"
        description="项目组 owner / member 权限会自动继承到该组下的所有应用；有效角色取「单应用直属角色」与「项目组继承角色」中的较高者。"
      />
      {canManage && (
        <Space wrap style={{ marginBottom: 12, width: '100%' }}>
          <Select
            aria-label="选择要添加的组内成员"
            showSearch
            filterOption={false}
            placeholder="输入用户名或邮箱搜索用户"
            style={{ width: 240 }}
            loading={usersQuery.isFetching}
            value={selectedUserId}
            onSearch={setSearchTerm}
            onChange={setSelectedUserId}
            options={userOptions}
            notFoundContent={usersQuery.isFetching ? '搜索中…' : '未找到匹配用户'}
          />
          <Select
            aria-label="选择组内角色"
            style={{ width: 156 }}
            value={role}
            onChange={setRole}
            options={[
              { value: 'member', label: '成员（member）' },
              { value: 'owner', label: '负责人（owner）' },
            ]}
          />
          <Button
            type="primary"
            icon={<UserAddOutlined />}
            disabled={!selectedUserId}
            loading={addMutation.isPending}
            onClick={() => addMutation.mutate()}
          >
            添加成员
          </Button>
        </Space>
      )}
      <Table<ProjectGroupMember>
        rowKey="user_id"
        size="small"
        columns={columns}
        dataSource={members}
        loading={membersQuery.isLoading}
        pagination={false}
        locale={{ emptyText: <EmptyState description="该项目组暂无成员" /> }}
      />
    </div>
  )
}

export default function ProjectGroupDrawer({ open, onClose, onChanged }: ProjectGroupDrawerProps) {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canManage =
    hasPerm(user, permissions, PERM.ApplicationsCreate) ||
    hasPerm(user, permissions, PERM.ApplicationsEdit)

  const [formOpen, setFormOpen] = useState(false)
  const [editing, setEditing] = useState<ProjectGroup | null>(null)
  const [expandedGroupId, setExpandedGroupId] = useState<string | null>(null)
  const [form] = Form.useForm<ProjectGroupPayload>()

  const groupsQuery = useQuery({
    queryKey: ['project-groups'],
    queryFn: listProjectGroups,
    enabled: open,
  })

  useEffect(() => {
    if (!formOpen) return
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        code: editing.code ?? '',
        description: editing.description ?? '',
      })
    } else {
      form.resetFields()
    }
  }, [editing, form, formOpen])

  const saveMutation = useMutation({
    mutationFn: async (values: ProjectGroupPayload) => {
      const payload: ProjectGroupPayload = {
        name: values.name.trim(),
        code: values.code?.trim() || undefined,
        description: values.description?.trim() || undefined,
      }
      if (editing) return updateProjectGroup(editing.id, payload)
      return createProjectGroup(payload)
    },
    onSuccess: async () => {
      message.success(editing ? '项目组已更新' : '项目组已创建')
      setFormOpen(false)
      setEditing(null)
      await invalidateProjectGroups(queryClient)
      onChanged?.()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => deleteProjectGroup(id),
    onSuccess: async (_, deletedId) => {
      message.success('项目组已删除（原有应用已转为未分组）')
      if (expandedGroupId === deletedId) setExpandedGroupId(null)
      await invalidateProjectGroups(queryClient)
      onChanged?.()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const columns: ColumnsType<ProjectGroup> = [
    {
      title: '项目组名称',
      dataIndex: 'name',
      render: (name: string, record) => (
        <Space direction="vertical" size={2}>
          <Space size={6}>
            <FolderOutlined style={{ color: 'var(--ud-primary)' }} />
            <Typography.Text strong>{name}</Typography.Text>
            {record.code ? (
              <Tag style={{ marginInlineEnd: 0, fontFamily: 'var(--ud-font-mono)' }}>{record.code}</Tag>
            ) : null}
          </Space>
          {record.description ? (
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {record.description}
            </Typography.Text>
          ) : null}
        </Space>
      ),
    },
    {
      title: '应用数',
      dataIndex: 'application_count',
      width: 78,
      align: 'right',
      render: (v?: number) => <Tag style={{ marginInlineEnd: 0 }}>{v ?? 0}</Tag>,
    },
    {
      title: '成员数',
      dataIndex: 'member_count',
      width: 78,
      align: 'right',
      render: (v?: number) => <Tag color="blue" style={{ marginInlineEnd: 0 }}>{v ?? 0}</Tag>,
    },
    {
      title: '操作',
      key: 'actions',
      width: 196,
      align: 'right',
      render: (_, record) => {
        const isExpanded = expandedGroupId === record.id
        return (
          <Space size={4}>
            <Button
              size="small"
              type={isExpanded ? 'primary' : 'default'}
              ghost={isExpanded}
              icon={<TeamOutlined />}
              onClick={() => setExpandedGroupId(isExpanded ? null : record.id)}
            >
              成员
            </Button>
            {canManage && (
              <>
                <Tooltip title="编辑项目组">
                  <Button
                    size="small"
                    icon={<EditOutlined />}
                    aria-label={`编辑项目组-${record.name}`}
                    onClick={() => {
                      setEditing(record)
                      setFormOpen(true)
                    }}
                  />
                </Tooltip>
                <Popconfirm
                  title={`确认删除项目组「${record.name}」？`}
                  description="删除项目组仅解除应用归属，绝不删除应用"
                  okText="确认删除"
                  okButtonProps={{ danger: true }}
                  cancelText="取消"
                  onConfirm={() => deleteMutation.mutate(record.id)}
                >
                  <Tooltip title="删除项目组">
                    <Button
                      size="small"
                      danger
                      icon={<DeleteOutlined />}
                      aria-label={`删除项目组-${record.name}`}
                    />
                  </Tooltip>
                </Popconfirm>
              </>
            )}
          </Space>
        )
      },
    },
  ]

  return (
    <>
      <Drawer
        title="项目 / 业务组管理"
        open={open}
        onClose={onClose}
        width="min(720px, 95vw)"
        extra={
          canManage ? (
            <Button
              type="primary"
              size="small"
              icon={<PlusOutlined />}
              onClick={() => {
                setEditing(null)
                setFormOpen(true)
              }}
            >
              新建项目组
            </Button>
          ) : undefined
        }
      >
        <Typography.Paragraph type="secondary" style={{ marginBottom: 14, fontSize: 12.5 }}>
          按业务域归类微服务应用，用于顶部快速筛选及批量继承组内成员权限；点击任意项目组的「成员」按钮可展开维护组内成员。
        </Typography.Paragraph>
        <Table<ProjectGroup>
          rowKey="id"
          size="middle"
          columns={columns}
          dataSource={groupsQuery.data ?? []}
          loading={groupsQuery.isLoading}
          pagination={false}
          expandable={{
            expandedRowKeys: expandedGroupId ? [expandedGroupId] : [],
            onExpand: (expanded, record) => setExpandedGroupId(expanded ? record.id : null),
            expandedRowRender: (record) => <GroupMembersPanel group={record} canManage={canManage} />,
          }}
          locale={{ emptyText: <EmptyState description="还没有项目组，点击右上角新建第一个项目组" /> }}
        />
      </Drawer>

      <Modal
        title={editing ? '编辑项目组' : '新建项目组'}
        open={formOpen}
        onCancel={() => {
          setFormOpen(false)
          setEditing(null)
        }}
        onOk={async () => {
          try {
            const vals = await form.validateFields()
            saveMutation.mutate(vals)
          } catch {
            // validation error
          }
        }}
        confirmLoading={saveMutation.isPending}
        okText={editing ? '保存' : '创建'}
        cancelText="取消"
        destroyOnHidden
        width={480}
      >
        <Form form={form} layout="vertical" autoComplete="off">
          <Form.Item
            name="name"
            label="项目组名称"
            rules={[{ required: true, whitespace: true, message: '请输入项目组名称' }]}
          >
            <Input maxLength={120} placeholder="如：电商交易域 / 支付中心" />
          </Form.Item>
          <Form.Item name="code" label="标识编码（可选）">
            <Input maxLength={100} placeholder="如：trade / payment" />
          </Form.Item>
          <Form.Item name="description" label="描述说明（可选）">
            <Input.TextArea rows={3} maxLength={500} placeholder="说明该业务组包含的服务范围与负责人" />
          </Form.Item>
        </Form>
      </Modal>
    </>
  )
}
