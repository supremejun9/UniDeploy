import { useEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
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
import { addApplicationMember, listApplicationMembers, removeApplicationMember } from '../../api/applications'
import { listUserOptions } from '../../api/users'
import { extractErrorMessage } from '../../api/client'
import { isAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import EmptyState from '../EmptyState'
import type { ApplicationMember } from '../../types/application'

interface MemberPanelProps {
  applicationId: string
}

// MemberPanel 应用成员管理卡片（R01 归属模型）：
// 成员列表应用内可见；增删仅应用负责人（owner）与管理员（canManage 由「admin 或我是 owner」推导）。
// 用户搜索走轻量目录接口 GET /api/v1/users/options?q=，任意已登录应用负责人均可按用户名/邮箱搜索。
export default function MemberPanel({ applicationId }: MemberPanelProps) {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const [addOpen, setAddOpen] = useState(false)
  const [targetUser, setTargetUser] = useState<string | undefined>()
  const [searchTerm, setSearchTerm] = useState('')
  const [debouncedQuery, setDebouncedQuery] = useState('')
  const [role, setRole] = useState<'owner' | 'member'>('member')
  const [submitting, setSubmitting] = useState(false)

  useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedQuery(searchTerm.trim())
    }, 250)
    return () => window.clearTimeout(timer)
  }, [searchTerm])

  const membersQuery = useQuery({
    queryKey: ['application-members', applicationId],
    queryFn: () => listApplicationMembers(applicationId),
  })
  const members = membersQuery.data ?? []
  const existingMemberIds = new Set(members.map((m) => m.user_id))

  const isAdmin = isAdminUser(user)
  const myRole = members.find((m) => m.user_id === user?.id)?.role
  const canManage = isAdmin || myRole === 'owner'

  // 目标用户远程搜索下拉：走 /api/v1/users/options?q=，任意已登录应用负责人可用
  const usersQuery = useQuery({
    queryKey: ['user-options', debouncedQuery],
    queryFn: () => listUserOptions(debouncedQuery || undefined),
    enabled: addOpen && canManage,
    retry: false,
  })
  const userOptions = (usersQuery.data ?? []).map((u) => {
    const alreadyMember = existingMemberIds.has(u.id)
    return {
      value: u.id,
      disabled: alreadyMember,
      label: `${u.username}${u.email ? `（${u.email}）` : ''}${alreadyMember ? ' · 已是成员' : ''}`,
    }
  })

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ['application-members', applicationId] })
  }

  const submitAdd = async () => {
    if (!targetUser) {
      message.warning('请选择要添加的用户')
      return
    }
    setSubmitting(true)
    try {
      await addApplicationMember(applicationId, { user_id: targetUser, role })
      message.success('成员已添加')
      setAddOpen(false)
      setTargetUser(undefined)
      setSearchTerm('')
      setDebouncedQuery('')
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

  const ownerCount = members.filter((m) => m.role === 'owner').length

  const columns: ColumnsType<ApplicationMember> = [
    { title: '用户名', dataIndex: 'username', width: 200 },
    {
      title: '应用角色',
      dataIndex: 'role',
      width: 170,
      render: (r: ApplicationMember['role']) =>
        r === 'owner' ? <Tag color="gold">应用负责人（owner）</Tag> : <Tag color="blue">成员（member）</Tag>,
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
      render: (_, record) => {
        if (!canManage) return null
        // 至少保留一名应用负责人：仅当应用只有 1 位 owner 时禁删该负责人，多位 owner 允许移除多余负责人
        if (record.role === 'owner' && ownerCount <= 1) {
          return (
            <Tooltip title="应用至少保留一名负责人（owner），请先添加其他负责人后再移除">
              <Button type="link" danger size="small" icon={<DeleteOutlined />} disabled>
                移除
              </Button>
            </Tooltip>
          )
        }
        return (
          <Popconfirm
            title={`确认移除${record.role === 'owner' ? '应用负责人' : '成员'} ${record.username}？`}
            onConfirm={() => removeMember(record)}
          >
            <Button type="link" danger size="small" icon={<DeleteOutlined />}>
              移除
            </Button>
          </Popconfirm>
        )
      },
    },
  ]

  return (
    <div>
      <div
        style={{
          display: 'flex',
          alignItems: 'flex-start',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 12,
          marginBottom: 14,
        }}
      >
        <div style={{ minWidth: 0, flex: 1 }}>
          <Typography.Text strong style={{ fontSize: 14, display: 'block', marginBottom: 4 }}>
            成员管理
          </Typography.Text>
          <Typography.Paragraph type="secondary" style={{ marginBottom: 0, fontSize: 12.5 }}>
            应用负责人（owner）可管理应用成员、编辑各环境运行配置与 Kustomize 部署清单（envs/&lt;env&gt;/&lt;app&gt;/）；普通成员（member）可查看应用、触发流水线与执行发布。
          </Typography.Paragraph>
        </div>
        {canManage ? (
          <Button
            type="primary"
            icon={<PlusOutlined />}
            onClick={() => {
              setRole('member')
              setTargetUser(undefined)
              setSearchTerm('')
              setDebouncedQuery('')
              setAddOpen(true)
            }}
          >
            添加成员
          </Button>
        ) : null}
      </div>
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
        onCancel={() => {
          setAddOpen(false)
          setSearchTerm('')
          setDebouncedQuery('')
        }}
        onOk={submitAdd}
        confirmLoading={submitting}
        okText="添加"
        cancelText="取消"
        destroyOnHidden
        width="min(480px, 92vw)"
      >
        <Space direction="vertical" style={{ width: '100%' }} size="middle">
          {usersQuery.isError && (
            <Alert
              type="error"
              showIcon
              message={`加载用户目录失败：${extractErrorMessage(usersQuery.error)}`}
            />
          )}
          <Select
            aria-label="搜索并选择用户"
            showSearch
            filterOption={false}
            placeholder="输入用户名或邮箱搜索用户"
            style={{ width: '100%' }}
            loading={usersQuery.isFetching}
            value={targetUser}
            onSearch={setSearchTerm}
            onChange={setTargetUser}
            options={userOptions}
            notFoundContent={
              usersQuery.isFetching
                ? '搜索中…'
                : usersQuery.isError
                  ? '用户目录加载失败'
                  : '未找到匹配用户'
            }
          />
          <Select
            aria-label="选择应用角色"
            style={{ width: '100%' }}
            value={role}
            onChange={setRole}
            options={[
              { value: 'member', label: '成员（member）— 查看应用、触发流水线与发布' },
              { value: 'owner', label: '应用负责人（owner）— 管理成员、编辑运行配置与 Kustomize 清单' },
            ]}
          />
        </Space>
      </Modal>
    </div>
  )
}
