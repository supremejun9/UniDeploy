import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import {
  Button,
  Card,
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
import { addApplicationMember, listApplicationMembers, removeApplicationMember } from '../../api/applications'
import { listUsers } from '../../api/users'
import { extractErrorMessage } from '../../api/client'
import { isAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import EmptyState from '../EmptyState'
import type { ApplicationMember } from '../../types/application'

interface MemberPanelProps {
  applicationId: string
}

// MemberPanel 应用成员管理卡片（R01 归属模型）：
// 成员列表应用内可见；增删仅 owner 与 admin（canManage 由「admin 或我是 owner」推导）。
// owner 判定来自成员列表中当前用户的 role，成员变更由后端即时生效
export default function MemberPanel({ applicationId }: MemberPanelProps) {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const [addOpen, setAddOpen] = useState(false)
  const [targetUser, setTargetUser] = useState<string | undefined>()
  const [role, setRole] = useState<'owner' | 'member'>('member')
  const [submitting, setSubmitting] = useState(false)

  const membersQuery = useQuery({
    queryKey: ['application-members', applicationId],
    queryFn: () => listApplicationMembers(applicationId),
  })
  const members = membersQuery.data ?? []

  const isAdmin = isAdminUser(user)
  const myRole = members.find((m) => m.user_id === user?.id)?.role
  const canManage = isAdmin || myRole === 'owner'

  // 目标用户下拉：需要 users:view 权限；无权限时回退为手动输入用户 ID
  const usersQuery = useQuery({
    queryKey: ['users'],
    queryFn: () => listUsers(),
    enabled: addOpen && canManage,
    retry: false,
  })
  const userOptions = (usersQuery.data ?? []).map((u) => ({
    value: u.id,
    label: `${u.username}${u.role ? `（${u.role}）` : ''}`,
  }))

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ['application-members', applicationId] })
  }

  const submitAdd = async () => {
    if (!targetUser) {
      message.warning('请选择或输入要添加的用户')
      return
    }
    setSubmitting(true)
    try {
      await addApplicationMember(applicationId, { user_id: targetUser, role })
      message.success('成员已添加')
      setAddOpen(false)
      setTargetUser(undefined)
      await invalidate()
    } catch (error) {
      message.error(extractErrorMessage(error))
    } finally {
      setSubmitting(false)
    }
  }

  const removeMember = async (member: ApplicationMember) => {
    try {
      await removeApplicationMember(applicationId, member.user_id)
      message.success('成员已移除')
      await invalidate()
    } catch (error) {
      message.error(extractErrorMessage(error))
    }
  }

  const columns: ColumnsType<ApplicationMember> = [
    { title: '用户名', dataIndex: 'username', width: 200 },
    {
      title: '角色',
      dataIndex: 'role',
      width: 120,
      render: (r: ApplicationMember['role']) =>
        r === 'owner' ? <Tag color="gold">所有者</Tag> : <Tag color="blue">成员</Tag>,
    },
    {
      title: '加入时间',
      dataIndex: 'created_at',
      width: 180,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '操作',
      width: 100,
      render: (_, record) =>
        canManage && record.role !== 'owner' ? (
          <Popconfirm
            title={`确认移除成员 ${record.username}？`}
            onConfirm={() => removeMember(record)}
          >
            <Button type="link" danger size="small" icon={<DeleteOutlined />}>
              移除
            </Button>
          </Popconfirm>
        ) : null,
    },
  ]

  return (
    <Card
      title="成员管理"
      extra={
        canManage ? (
          <Button
            type="primary"
            icon={<PlusOutlined />}
            onClick={() => {
              setRole('member')
              setTargetUser(undefined)
              setAddOpen(true)
            }}
          >
            添加成员
          </Button>
        ) : undefined
      }
    >
      <Table<ApplicationMember>
        rowKey="user_id"
        size="middle"
        scroll={{ x: 'max-content' }}
        columns={columns}
        dataSource={members}
        loading={membersQuery.isFetching && !membersQuery.data}
        pagination={false}
        locale={{ emptyText: <EmptyState description="暂无成员" /> }}
      />

      <Modal
        title="添加成员"
        open={addOpen}
        onCancel={() => setAddOpen(false)}
        onOk={submitAdd}
        confirmLoading={submitting}
        okText="添加"
        cancelText="取消"
        destroyOnHidden
        width={440}
      >
        <Space direction="vertical" style={{ width: '100%' }} size="middle">
          {usersQuery.isError ? (
            <>
              <Typography.Text type="secondary">
                用户列表需要 users:view 权限，无权限时可直接输入用户 ID
              </Typography.Text>
              <Input
                placeholder="用户 ID（UUID）"
                value={targetUser}
                onChange={(e) => setTargetUser(e.target.value)}
              />
            </>
          ) : (
            <Select
              showSearch
              optionFilterProp="label"
              placeholder="选择用户"
              style={{ width: '100%' }}
              loading={usersQuery.isLoading}
              value={targetUser}
              onChange={setTargetUser}
              options={userOptions}
            />
          )}
          <Select
            style={{ width: '100%' }}
            value={role}
            onChange={setRole}
            options={[
              { value: 'member', label: 'member（成员）' },
              { value: 'owner', label: 'owner（可管理成员）' },
            ]}
          />
        </Space>
      </Modal>
    </Card>
  )
}
