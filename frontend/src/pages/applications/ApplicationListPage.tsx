import { useState } from 'react'
import { Link } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, PlusOutlined, ReloadOutlined, RightOutlined } from '@ant-design/icons'
import { Button, Card, Input, Popconfirm, Space, Table, Tag, Tooltip, message } from 'antd'
import type { ColumnsType, TablePaginationConfig } from 'antd/es/table'
import dayjs from 'dayjs'
import { deleteApplication, listApplications } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import type { Application } from '../../types/application'
import CreateApplicationModal from './CreateApplicationModal'

export default function ApplicationListPage() {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDelete = hasPerm(user, permissions, PERM.ApplicationsDelete)

  const [params, setParams] = useState({ q: '', page: 1, page_size: 10 })
  const [searchText, setSearchText] = useState('')
  const [createOpen, setCreateOpen] = useState(false)

  const { data, isFetching, refetch } = useQuery({
    queryKey: ['applications', params],
    queryFn: () => listApplications(params),
    placeholderData: keepPreviousData,
  })

  const deleteMutation = useMutation({
    mutationFn: deleteApplication,
    onSuccess: async () => {
      message.success('应用已删除')
      await queryClient.invalidateQueries({ queryKey: ['applications'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const columns: ColumnsType<Application> = [
    {
      title: '应用名称',
      dataIndex: 'name',
      width: 180,
      render: (_, record) => (
        <Tooltip title={record.id}>
          <Link to={`/applications/${record.id}`} style={{ fontWeight: 500 }}>
            {record.name} {record.takeover ? <Tag color="cyan">接管应用</Tag> : null}
          </Link>
        </Tooltip>
      ),
    },
    {
      title: 'Git 仓库',
      dataIndex: 'git_repo',
      ellipsis: true,
      render: (repo: string) => (
        repo ? <TypographyLink text={repo} /> : <span style={{ color: "#888" }}>未配置源码仓库</span>
      ),
    },
    {
      title: 'Dockerfile',
      dataIndex: 'dockerfile_path',
      render: (v: string, record: Application) => record.takeover ? '未配置' : v,
      width: 140,
      responsive: ['md'],
    },
    {
      title: '默认副本',
      dataIndex: 'default_replicas',
      render: (v: number, record: Application) => record.takeover ? 'GitOps 管理' : v,
      width: 90,
      align: 'center',
      responsive: ['lg'],
    },
    {
      title: '资源限制',
      width: 160,
      responsive: ['lg'],
      render: (_, record) => (
        <Tag color="blue">
          {record.takeover ? "GitOps 管理" : `${record.cpu_limit} / ${record.memory_limit}`}
        </Tag>
      ),
    },
    {
      title: '创建人',
      dataIndex: 'created_by',
      width: 110,
      responsive: ['md'],
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 160,
      render: (t: string) => dayjs(t).format('YYYY-MM-DD HH:mm'),
    },
    ...(canDelete
      ? [
          {
            title: '操作',
            key: 'action',
            width: 150,
            render: (_: unknown, record: Application) => (
              <Space>
                <Link to={`/applications/${record.id}`}>
                  <Button size="small" icon={<RightOutlined />}>
                    详情
                  </Button>
                </Link>
                <Popconfirm
                  title="确认删除该应用？"
                  description="软删除，历史部署数据将保留用于审计"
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
          } as ColumnsType<Application>[number],
        ]
      : []),
  ]

  const pagination: TablePaginationConfig = {
    current: params.page,
    pageSize: params.page_size,
    total: data?.total ?? 0,
    showSizeChanger: true,
    showTotal: (total) => `共 ${total} 个应用`,
    onChange: (page, pageSize) => setParams((p) => ({ ...p, page, page_size: pageSize })),
  }

  return (
    <div>
      <Card
        title="应用管理"
        extra={
          <Space>
            <Input.Search
              placeholder="搜索应用名称 / 仓库"
              allowClear
              style={{ width: 240 }}
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
              onSearch={(q) => setParams((p) => ({ ...p, q, page: 1 }))}
            />
            <Button icon={<ReloadOutlined />} onClick={() => refetch()} />
            <Button type="primary" icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
              新建应用
            </Button>
          </Space>
        }
      >
        <Table<Application>
          rowKey="id"
          columns={columns}
          dataSource={data?.items ?? []}
          loading={isFetching}
          pagination={pagination}
          scroll={{ x: 900 }}
        />
      </Card>
      <CreateApplicationModal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        onSuccess={async () => {
          setCreateOpen(false)
          await queryClient.invalidateQueries({ queryKey: ['applications'] })
        }}
      />
    </div>
  )
}

function TypographyLink({ text }: { text: string }) {
  return (
    <a href={text} target="_blank" rel="noreferrer" style={{ wordBreak: 'break-all' }}>
      {text}
    </a>
  )
}
