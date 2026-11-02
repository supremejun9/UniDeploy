import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { Alert, Button, Space, Table, Tag } from 'antd'
import { listTakeoverTasks } from '../../api/takeover'
import { extractErrorMessage } from '../../api/client'
import type { TakeoverTask } from '../../types/takeover'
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
    queryFn: () => listTakeoverTasks({ limit: 20, offset: (page - 1) * 20 }),
    // 仅存在进行中的任务时按需轮询（pending/running/同步中），其余静止不轮询
    refetchInterval: (query) => {
      const tasks = query.state.data?.tasks ?? []
      const hasRunning = tasks.some(
        (t) => t.status === 'pending' || t.status === 'running' || t.sync_status === 'syncing',
      )
      return hasRunning ? 15000 : false
    },
  })
  const labels: Record<string, string> = {
    success: '成功',
    failed: '失败',
    pending: '等待中',
    running: '进行中',
    rolled_back: '已回滚',
  }
  return (
    <Space direction="vertical" style={{ width: '100%' }}>
      <Space>
        全部环境的接管任务{' '}
        <Button loading={query.isFetching} onClick={() => void query.refetch()}>
          刷新任务
        </Button>
      </Space>
      {query.isError ? (
        <Alert type="error" message="任务加载失败" description={extractErrorMessage(query.error)} />
      ) : null}
      <Table<TakeoverTask>
        rowKey="id"
        loading={query.isFetching}
        dataSource={query.data?.tasks ?? []}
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
            render: (s: string, task) => (
              <Tag color={s === 'success' ? task.sync_status === 'pending' ? 'warning' : task.sync_status === 'syncing' ? 'processing' : 'success' : s === 'failed' ? 'error' : 'processing'}>
                {s === 'success' && task.sync_status === 'pending' ? '已接管，未同步'
                  : s === 'success' && task.sync_status === 'syncing' ? '已接管，同步中'
                  : s === 'success' && task.sync_status === 'synced' ? '已接管，已同步'
                  : labels[s] ?? s}
              </Tag>
            ),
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
