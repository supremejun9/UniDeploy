import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { ReloadOutlined } from '@ant-design/icons'
import { Alert, Button, Space, Table, Tag, Typography } from 'antd'
import { listTakeoverTasks } from '../../api/takeover'
import { extractErrorMessage } from '../../api/client'
import type { TakeoverStatus, TakeoverTask } from '../../types/takeover'
import { syncStatusMeta } from './workbench'

export default function TakeoverHistory({
  userID,
  environments,
}: {
  userID: string
  environments: { id: string; name: string }[]
}) {
  const [page, setPage] = useState(1)
  const navigate = useNavigate()
  const query = useQuery({
    queryKey: ['takeover-history', userID, page],
    queryFn: () => listTakeoverTasks({ page, pageSize: 20 }),
    // 仅存在进行中的任务时按需轮询（pending/running/同步中），其余静止不轮询
    refetchInterval: (query) => {
      const tasks = query.state.data?.items ?? []
      const hasRunning = tasks.some(
        (t) => t.status === 'pending' || t.status === 'running' || t.sync_status === 'syncing',
      )
      if (hasRunning) return 15000
      return tasks.some((task) => task.sync_status === 'unknown') ? 30000 : false
    },
  })
  const states: Record<TakeoverStatus, { color: string; label: string }> = {
    success: { color: 'success', label: '已接管' },
    failed: { color: 'error', label: '失败' },
    pending: { color: 'default', label: '等待中' },
    running: { color: 'processing', label: '进行中' },
    skipped: { color: 'warning', label: '已跳过' },
    rolled_back: { color: 'default', label: '已回滚' },
  }
  return (
    <Space direction="vertical" size={12} style={{ width: '100%' }}>
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 8,
        }}
      >
        <Typography.Text strong>全部环境的接管任务</Typography.Text>
        <Button icon={<ReloadOutlined />} loading={query.isFetching} onClick={() => void query.refetch()}>
          刷新任务
        </Button>
      </div>
      {query.isError ? (
        <Alert type="error" message="任务加载失败" description={extractErrorMessage(query.error)} />
      ) : null}
      <Table<TakeoverTask>
        rowKey="id"
        scroll={{ x: 'max-content' }}
        loading={query.isFetching}
        dataSource={query.data?.items ?? []}
        pagination={{
          current: page,
          pageSize: 20,
          total: query.data?.total ?? 0,
          onChange: setPage,
          showSizeChanger: false,
        }}
        columns={[
          {
            title: '创建时间',
            dataIndex: 'created_at',
            render: (s: string) => new Date(s).toLocaleString(),
          },
          {
            title: '环境',
            dataIndex: 'env_id',
            render: (id: string) => environments.find((e) => e.id === id)?.name ?? id,
          },
          {
            title: '状态',
            dataIndex: 'status',
            render: (status: TakeoverStatus, task) => {
              const sync = status === 'success' && task.sync_status ? syncStatusMeta[task.sync_status] : undefined
              const meta = sync ?? states[status]
              return (
                <Space size={4} wrap>
                  <Tag color={meta.color}>{meta.label}</Tag>
                  {status === 'failed' && (task.sync_status === 'unknown' || task.sync_status === 'syncing') ? (
                    <Tag color={syncStatusMeta[task.sync_status].color}>{syncStatusMeta[task.sync_status].label}</Tag>
                  ) : null}
                </Space>
              )
            },
          },
          { title: '总数', dataIndex: 'total' },
          { title: '成功', dataIndex: 'completed' },
          { title: '失败', dataIndex: 'failed' },
          { title: '发起人', dataIndex: 'created_by' },
          {
            title: '操作',
            render: (_, t) => (
              <Button type="link" onClick={() => navigate(`/takeover/tasks/${t.id}`)}>
                查看任务
              </Button>
            ),
          },
        ]}
      />
    </Space>
  )
}
