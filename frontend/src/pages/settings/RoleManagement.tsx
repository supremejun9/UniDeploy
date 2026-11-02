import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, ReloadOutlined, SafetyCertificateOutlined } from '@ant-design/icons'
import {
  Button,
  Card,
  Checkbox,
  Divider,
  Form,
  Input,
  Modal,
  Popconfirm,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { createRole, deleteRole, listRoles, updateRole } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import { ALL_PERMISSIONS, PERMISSION_GROUPS } from '../../types/role'
import type { Role } from '../../types/role'

interface RoleFormValues {
  name: string
  description: string
  permissions: string[]
}

function PermissionMatrix({
  value,
  onChange,
}: {
  value?: string[]
  onChange?: (perms: string[]) => void
}) {
  const perms = value ?? []
  const setPerms = (next: string[]) => onChange?.(next)

  const toggle = (key: string, checked: boolean) => {
    setPerms(checked ? [...perms, key] : perms.filter((p) => p !== key))
  }
  const toggleModule = (moduleKeys: string[], checked: boolean) => {
    const rest = perms.filter((p) => !moduleKeys.includes(p))
    setPerms(checked ? [...rest, ...moduleKeys] : rest)
  }

  return (
    <div>
      <Space style={{ marginBottom: 12 }}>
        <Button
          size="small"
          onClick={() => setPerms([...ALL_PERMISSIONS])}
        >
          全选
        </Button>
        <Button size="small" onClick={() => setPerms([])}>
          清空
        </Button>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          已选 {perms.length} / {ALL_PERMISSIONS.length} 项权限
        </Typography.Text>
      </Space>
      {PERMISSION_GROUPS.map((group) => {
        const keys = group.items.map((i) => i.key)
        const checkedCount = keys.filter((k) => perms.includes(k)).length
        return (
          <div key={group.module} style={{ marginBottom: 12 }}>
            <Space>
              <Checkbox
                checked={checkedCount === keys.length}
                indeterminate={checkedCount > 0 && checkedCount < keys.length}
                onChange={(e) => toggleModule(keys, e.target.checked)}
              >
                <Typography.Text strong>{group.label}</Typography.Text>
              </Checkbox>
            </Space>
            <Space wrap style={{ marginLeft: 28 }}>
              {group.items.map((item) => (
                <Checkbox
                  key={item.key}
                  checked={perms.includes(item.key)}
                  onChange={(e) => toggle(item.key, e.target.checked)}
                >
                  {item.label}
                  <Typography.Text type="secondary" style={{ fontSize: 11, marginLeft: 4 }}>
                    {item.key}
                  </Typography.Text>
                </Checkbox>
              ))}
            </Space>
          </div>
        )
      })}
    </div>
  )
}

export default function RoleManagementPage() {
  const queryClient = useQueryClient()
  const [editorOpen, setEditorOpen] = useState(false)
  const [editing, setEditing] = useState<Role | null>(null)
  const [form] = Form.useForm<RoleFormValues>()

  const { data, isFetching, refetch } = useQuery({
    queryKey: ['roles'],
    queryFn: listRoles,
  })

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ['roles'] })
  }

  const saveMutation = useMutation({
    mutationFn: (values: RoleFormValues) => {
      const payload = {
        name: values.name,
        description: values.description,
        permissions: values.permissions,
      }
      return editing ? updateRole(editing.id, payload) : createRole(payload)
    },
    onSuccess: async () => {
      message.success(editing ? '角色已更新' : '角色已创建')
      setEditorOpen(false)
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => deleteRole(id),
    onSuccess: async () => {
      message.success('角色已删除')
      await invalidate()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const openCreate = () => {
    setEditing(null)
    form.resetFields()
    setEditorOpen(true)
  }

  const openEdit = (role: Role) => {
    setEditing(role)
    form.setFieldsValue({
      name: role.name,
      description: role.description,
      permissions: role.permissions,
    })
    setEditorOpen(true)
  }

  const columns: ColumnsType<Role> = [
    {
      title: '角色',
      dataIndex: 'name',
      width: 200,
      render: (name: string, record) => (
        <Space>
          <Typography.Text strong>{name}</Typography.Text>
          {record.is_system && <Tag color="purple">内置</Tag>}
        </Space>
      ),
    },
    { title: '描述', dataIndex: 'description', ellipsis: true },
    {
      title: '权限数',
      dataIndex: 'permissions',
      width: 100,
      render: (perms: string[]) => <Tag color="blue">{perms.length} 项</Tag>,
    },
    {
      title: '更新时间',
      dataIndex: 'updated_at',
      width: 170,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 160,
      render: (_, record) =>
        record.is_system ? (
          <Typography.Text type="secondary">内置角色不可修改</Typography.Text>
        ) : (
          <Space>
            <Button size="small" onClick={() => openEdit(record)}>
              编辑
            </Button>
            <Popconfirm
              title="确认删除该角色？"
              description="删除后已分配用户将失去该角色的权限"
              okText="删除"
              okButtonProps={{ danger: true, loading: deleteMutation.isPending }}
              onConfirm={() => deleteMutation.mutate(record.id)}
            >
              <Button danger size="small" icon={<DeleteOutlined />}>
                删除
              </Button>
            </Popconfirm>
          </Space>
        ),
    },
  ]

  const roles = useMemo(() => data ?? [], [data])

  return (
    <Card
      title={
        <Space>
          <SafetyCertificateOutlined />
          <span>角色管理</span>
        </Space>
      }
      extra={
        <Space>
          <Button icon={<ReloadOutlined />} onClick={() => refetch()} loading={isFetching} />
          <Button type="primary" onClick={openCreate}>
            新建角色
          </Button>
        </Space>
      }
    >
      <Table<Role>
        rowKey="id"
        columns={columns}
        dataSource={roles}
        loading={isFetching && !data}
        pagination={false}
        locale={{
          emptyText: <EmptyState description="还没有自定义角色，系统角色已覆盖常用场景" />,
        }}
      />

      <Modal
        title={editing ? `编辑角色：${editing.name}` : '新建角色'}
        open={editorOpen}
        onCancel={() => setEditorOpen(false)}
        onOk={async () => {
          const values = await form.validateFields()
          saveMutation.mutate(values)
        }}
        confirmLoading={saveMutation.isPending}
        okText="保存"
        cancelText="取消"
        width={720}
        destroyOnClose
      >
        <Form form={form} layout="vertical">
          <Form.Item
            name="name"
            label="角色名称"
            rules={[{ required: true, message: '角色名称不能为空' }]}
          >
            <Input
              placeholder="如 release-manager"
              disabled={!!editing}
            />
          </Form.Item>
          <Form.Item name="description" label="描述">
            <Input placeholder="角色职责说明（可选）" />
          </Form.Item>
          <Divider orientation="left" plain>
            权限矩阵
          </Divider>
          <Form.Item name="permissions" rules={[{ required: true, message: '至少勾选一项权限' }]}>
            <PermissionMatrix />
          </Form.Item>
        </Form>
      </Modal>
    </Card>
  )
}
