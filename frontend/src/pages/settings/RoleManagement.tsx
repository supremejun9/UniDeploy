import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, ReloadOutlined, SafetyCertificateOutlined } from '@ant-design/icons'
import {
  Button,
  Checkbox,
  Col,
  Form,
  Input,
  Modal,
  Popconfirm,
  Row,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { createRole, deleteRole, listRoles, updateRole } from '../../api/settings'
import { usePlatformFeatures } from '../../api/features'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import { ALL_PERMISSIONS, PERMISSION_GROUPS } from '../../types/role'
import type { Role } from '../../types/role'
import { ui } from '../../theme/tokens'
import SettingsSection from './SettingsSection'

interface RoleFormValues {
  name: string
  description: string
  permissions: string[]
}

// 权限网格矩阵（设计稿）：左列模块 + 整行一键勾选，右列该模块动作 Checkbox 组合；
// 表头 slate-50 小字，行间细分割线，隔行浅灰底
function PermissionMatrix({
  value,
  onChange,
  showArtifacts = true,
}: {
  value?: string[]
  onChange?: (perms: string[]) => void
  showArtifacts?: boolean
}) {
  const perms = useMemo(() => value ?? [], [value])
  const setPerms = (next: string[]) => onChange?.(next)

  const visibleGroups = useMemo(
    () =>
      PERMISSION_GROUPS.filter(
        (g) =>
          g.module !== 'artifacts' ||
          showArtifacts ||
          g.items.some((item) => perms.includes(item.key)),
      ),
    [showArtifacts, perms],
  )

  const toggle = (key: string, checked: boolean) => {
    setPerms(checked ? [...perms, key] : perms.filter((p) => p !== key))
  }
  const toggleModule = (moduleKeys: string[], checked: boolean) => {
    const rest = perms.filter((p) => !moduleKeys.includes(p))
    setPerms(checked ? [...rest, ...moduleKeys] : rest)
  }

  return (
    <div
      style={{
        border: '1px solid var(--ud-border)',
        borderRadius: 12,
        overflow: 'hidden',
        fontSize: 12,
      }}
    >
      <div
        style={{
          background: 'var(--ud-bg-faint)',
          padding: '8px 16px',
          fontWeight: 700,
          color: ui.textSecondary,
          borderBottom: '1px solid var(--ud-border)',
          display: 'flex',
          justifyContent: 'space-between',
        }}
      >
        <span>模块</span>
        <span>操作权限（多选，勾选模块名整行全选）</span>
      </div>
      {visibleGroups.map((group, idx) => {
        const keys = group.items.map((i) => i.key)
        const checkedCount = keys.filter((k) => perms.includes(k)).length
        const allChecked = checkedCount === keys.length
        return (
          <div
            key={group.module}
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: 12,
              padding: '10px 14px',
              background: idx % 2 === 1 ? 'var(--ud-bg-faint)' : 'var(--ud-glass-bg)',
              borderTop: idx === 0 ? 'none' : '1px solid var(--ud-bg-subtle)',
            }}
          >
            <span style={{ width: 104, flexShrink: 0 }}>
              <Checkbox
                checked={allChecked}
                indeterminate={checkedCount > 0 && !allChecked}
                onChange={(e) => toggleModule(keys, e.target.checked)}
              >
                <Typography.Text strong style={{ fontSize: 13, color: ui.textPrimary }}>
                  {group.label}
                </Typography.Text>
              </Checkbox>
            </span>
            <div
              style={{
                flex: 1,
                minWidth: 0,
                display: 'grid',
                gridTemplateColumns: 'repeat(2, minmax(0, 1fr))',
                gap: '8px 12px',
              }}
            >
              {group.items.map((item) => (
                <Checkbox
                  key={item.key}
                  checked={perms.includes(item.key)}
                  onChange={(e) => toggle(item.key, e.target.checked)}
                  style={{ marginInlineStart: 0 }}
                >
                  <span>{item.label}</span>
                  <Typography.Text
                    type="secondary"
                    style={{ fontSize: 12, marginLeft: 6, fontFamily: 'var(--ud-font-mono)' }}
                  >
                    {item.key}
                  </Typography.Text>
                </Checkbox>
              ))}
            </div>
          </div>
        )
      })}
    </div>
  )
}

export default function RoleManagementPage() {
  const queryClient = useQueryClient()
  const features = usePlatformFeatures(true)
  const [editorOpen, setEditorOpen] = useState(false)
  const [editing, setEditing] = useState<Role | null>(null)
  const [form] = Form.useForm<RoleFormValues>()
  const selectedPerms = Form.useWatch('permissions', form)

  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['roles'],
    queryFn: listRoles,
  })

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ['roles'] })
  }

  const saveMutation = useMutation({
    mutationKey: ['settings-save'],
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
      responsive: ['xxl'],
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 136,
      fixed: 'right',
      render: (_, record) =>
        record.is_system ? (
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            内置只读
          </Typography.Text>
        ) : (
          <Space size={6}>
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
    <SettingsSection
      icon={<SafetyCertificateOutlined />}
      title="角色管理"
      description="基于 RBAC 权限矩阵精细化管控模块读写与生产审批授权。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新角色列表"
            onClick={() => void refetch()}
            loading={isFetching}
          />
          <Button type="primary" onClick={openCreate}>
            新建角色
          </Button>
        </Space>
      }
    >
      <QueryState
        isError={isError && !data}
        error={error}
        errorTitle="角色列表加载失败"
        onRetry={() => void refetch()}
        retrying={isFetching}
      >
        <Table<Role>
          rowKey="id"
          tableLayout="fixed"
          scroll={{ x: 680 }}
          columns={columns}
          dataSource={roles}
          loading={isFetching && !data}
          pagination={false}
          locale={{
            emptyText: <EmptyState description="还没有自定义角色，系统角色已覆盖常用场景" />,
          }}
        />
      </QueryState>

      <Modal
        title={
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', paddingRight: 36 }}>
            <span>{editing ? `编辑角色：${editing.name}` : '新建角色'}</span>
            <Typography.Text style={{ fontSize: 12, color: ui.primaryText, fontWeight: 500 }}>
              已选 {selectedPerms?.length ?? 0} /{' '}
              {features.artifacts_enabled
                ? ALL_PERMISSIONS.length
                : ALL_PERMISSIONS.filter((p) => !p.startsWith('artifacts:')).length}{' '}
              项权限
            </Typography.Text>
          </div>
        }
        centered
        styles={{ body: { maxHeight: 'calc(100vh - 220px)', overflowY: 'auto', paddingRight: 4 } }}
        open={editorOpen}
        onCancel={() => setEditorOpen(false)}
        onOk={() => {
          void form
            .validateFields()
            .then((values) => saveMutation.mutate(values))
            .catch(() => undefined)
        }}
        confirmLoading={saveMutation.isPending}
        okText="保存角色"
        cancelText="取消"
        width={760}
        destroyOnHidden
      >
        <Form form={form} layout="vertical">
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                name="name"
                label="角色名称"
                style={{ marginBottom: 14 }}
                rules={[{ required: true, message: '角色名称不能为空' }]}
              >
                <Input placeholder="如 release-manager" disabled={!!editing} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="description" label="描述说明" style={{ marginBottom: 14 }}>
                <Input placeholder="角色职责说明（可选）" />
              </Form.Item>
            </Col>
          </Row>
          <Form.Item
            name="permissions"
            style={{ marginBottom: 0 }}
            rules={[{ required: true, message: '至少勾选一项权限' }]}
          >
            <PermissionMatrix showArtifacts={features.artifacts_enabled} />
          </Form.Item>
        </Form>
      </Modal>
    </SettingsSection>
  )
}
