import { useMemo } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeftOutlined, RollbackOutlined, SyncOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Card,
  Descriptions,
  Modal,
  Progress,
  Result,
  Space,
  Statistic,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { getTakeoverTask, retryTakeoverTask, rollbackTakeoverTask, registerTakeoverApplication } from '../../api/takeover'
import { listEnvironments } from '../../api/environments'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { TakeoverStatus, TakeoverTaskItem } from '../../types/takeover'

/** 任务级终态：停止轮询 */
const TERMINAL_TASK_STATUS: string[] = ['success', 'failed', 'rolled_back']

const itemStatusMeta: Record<TakeoverStatus, { color: string; label: string }> = {
  pending: { color: 'default', label: '等待中' },
  running: { color: 'processing', label: '进行中' },
  success: { color: 'success', label: '已接管' },
  failed: { color: 'error', label: '失败' },
  skipped: { color: 'warning', label: '已跳过' },
  rolled_back: { color: 'default', label: '已回滚' },
}

function ItemStatusTag({ status }: { status: TakeoverStatus }) {
  const meta = itemStatusMeta[status] ?? { color: 'default', label: status }
  return <Tag color={meta.color}>{meta.label}</Tag>
}

export default function TakeoverTaskPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canTakeover = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const { data, isLoading, error } = useQuery({
    queryKey: ['takeover-task', id],
    queryFn: () => getTakeoverTask(id!),
    enabled: !!id,
    // 进行中 3 秒轮询；终态后停止
    refetchInterval: (query) => {
      const status = query.state.data?.task?.status
      return status && TERMINAL_TASK_STATUS.includes(status) ? false : 3000
    },
  })

  const { data: environments } = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
  })

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: ['takeover-task', id] })
  }

  const registerMutation = useMutation({
    mutationFn: registerTakeoverApplication,
    onSuccess: (app) => {
      message.success('已登记到应用管理')
      invalidate()
      void queryClient.invalidateQueries({ queryKey: ['applications'] })
      navigate(`/applications/${app.id}`)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const retryMutation = useMutation({
    mutationFn: () => retryTakeoverTask(id!),
    onSuccess: () => {
      message.success('已开始重试失败应用')
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const rollbackMutation = useMutation({
    mutationFn: () => rollbackTakeoverTask(id!),
    onSuccess: () => {
      message.success('回滚已执行：ArgoCD Application 与模板仓文件已删除')
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const task = data?.task
  const items = useMemo(() => data?.items ?? [], [data])
  const counts = useMemo(() => {
    const c = { success: 0, failed: 0, skipped: 0, pending: 0, running: 0, rolled_back: 0 }
    for (const it of items) c[it.status] = (c[it.status] ?? 0) + 1
    return c
  }, [items])
  const doneCount = items.length - counts.pending - counts.running

  const env = (environments ?? []).find((e) => e.id === task?.env_id)
  const argocdBase = env?.argocd_url?.replace(/\/+$/, '') ?? ''

  const columns: ColumnsType<TakeoverTaskItem> = [
    { title: '应用名', dataIndex: 'app_name', width: '18%' },
    {
      title: '应用管理',
      key: 'registration',
      render: (_, record) => (
        <Space direction="vertical" size={0}>
          {record.application_id ? <Button type="link" onClick={() => navigate(`/applications/${record.application_id}`)}>查看应用</Button> : null}
          {record.status === 'success' && user?.role === 'admin' ? <Button size="small" loading={registerMutation.isPending} onClick={() => registerMutation.mutate(record.id)}>{record.application_id ? '核对登记' : '登记到应用管理'}</Button> : null}
          {record.registration_error ? <Typography.Text type="danger">{record.registration_error}</Typography.Text> : null}
        </Space>
      ),
    },
    { title: '命名空间', dataIndex: 'namespace', width: '14%' },
    {
      title: '模板',
      dataIndex: 'template',
      width: '14%',
      render: (v: string) => (v ? <Tag color="blue">{v}</Tag> : '-'),
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: '12%',
      render: (v: TakeoverStatus) => <ItemStatusTag status={v} />,
    },
    {
      title: '错误 / 原因',
      dataIndex: 'error',
      render: (v: string, record) => {
        if (record.status === 'success') return '-'
        if (!v) return '-'
        return (
          <Typography.Text
            type={record.status === 'failed' ? 'danger' : 'warning'}
            style={{ fontSize: 12, whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}
          >
            {v}
          </Typography.Text>
        )
      },
    },
    {
      title: 'ArgoCD',
      dataIndex: 'argocd_app_name',
      width: '16%',
      render: (v: string, record) =>
        record.status === 'success' && v ? (
          <Typography.Link
            href={argocdBase ? `${argocdBase}/applications/${v}` : undefined}
            target="_blank"
            rel="noreferrer"
            style={{ fontSize: 13 }}
          >
            {v}
          </Typography.Link>
        ) : (
          '-'
        ),
    },
  ]

  if (!id) {
    return <Result status="404" title="缺少任务 ID" />
  }

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Space>
        <Button icon={<ArrowLeftOutlined />} onClick={() => navigate('/takeover')}>
          返回接管页
        </Button>
        {task && TERMINAL_TASK_STATUS.includes(task.status) && canTakeover ? (
          <>
            <Tooltip title={counts.failed === 0 ? '没有失败应用' : '重新执行失败的应用'}>
              <Button
                icon={<SyncOutlined />}
                loading={retryMutation.isPending}
                disabled={counts.failed === 0}
                onClick={() =>
                  Modal.confirm({
                    title: `重试 ${counts.failed} 个失败应用？`,
                    content: '将重新执行完整流水线（反推 → 渲染验证 → 写入 → 创建 ArgoCD Application）。',
                    okText: '重试',
                    cancelText: '取消',
                    onOk: () => retryMutation.mutateAsync(),
                  })
                }
              >
                重试失败应用
              </Button>
            </Tooltip>
            <Tooltip
              title={
                counts.success === 0
                  ? '没有已接管应用'
                  : '删除已接管应用的 ArgoCD Application 与模板仓三件套'
              }
            >
              <Button
                danger
                icon={<RollbackOutlined />}
                loading={rollbackMutation.isPending}
                disabled={counts.success === 0}
                onClick={() =>
                  Modal.confirm({
                    title: '确认回滚本次接管？',
                    content:
                      '将删除已接管应用的 ArgoCD Application 与模板仓三件套；集群中的存量 Deployment 保持不变。',
                    okText: '回滚',
                    okButtonProps: { danger: true },
                    cancelText: '取消',
                    onOk: () => rollbackMutation.mutateAsync(),
                  })
                }
              >
                回滚
              </Button>
            </Tooltip>
          </>
        ) : null}
      </Space>

      {error ? (
        <Alert type="error" showIcon message="任务查询失败" description={extractErrorMessage(error)} />
      ) : null}

      {isLoading ? (
        <Card loading />
      ) : task ? (
        <>
          <Card>
            <Space direction="vertical" size={12} style={{ width: '100%' }}>
              <Descriptions
                size="small"
                column={{ xs: 1, sm: 2, md: 4 }}
                items={[
                  { key: 'id', label: '任务 ID', children: <Typography.Text code>{task.id}</Typography.Text> },
                  {
                    key: 'status',
                    label: '任务状态',
                    children: (
                      <Tag
                        color={
                          task.status === 'success'
                            ? 'success'
                            : task.status === 'failed'
                              ? 'error'
                              : TERMINAL_TASK_STATUS.includes(task.status)
                                ? 'default'
                                : 'processing'
                        }
                      >
                        {task.status}
                      </Tag>
                    ),
                  },
                  { key: 'env', label: '环境', children: env?.name ?? task.env_id },
                  { key: 'by', label: '发起人', children: task.created_by },
                  {
                    key: 'time',
                    label: '创建时间',
                    children: new Date(task.created_at).toLocaleString(),
                  },
                  {
                    key: 'finished',
                    label: '结束时间',
                    children: task.finished_at ? new Date(task.finished_at).toLocaleString() : '-',
                  },
                ]}
              />
              {!TERMINAL_TASK_STATUS.includes(task.status) ? (
                <Progress
                  percent={Math.round((doneCount / Math.max(items.length, 1)) * 100)}
                  status={task.status === 'pending' ? 'normal' : 'active'}
                  size="small"
                />
              ) : null}
              <Space size={32} wrap>
                <Statistic title="总数" value={task.total} />
                <Statistic title="已接管" value={counts.success} valueStyle={{ color: '#52c41a' }} />
                <Statistic title="失败" value={counts.failed} valueStyle={{ color: '#ff4d4f' }} />
                <Statistic title="已跳过" value={counts.skipped} valueStyle={{ color: '#faad14' }} />
                <Statistic title="等待/进行" value={counts.pending + counts.running} />
              </Space>
            </Space>
          </Card>

          <Card title={`应用明细（${items.length}）`}>
            {items.length === 0 ? (
              <EmptyState description="任务暂无明细记录" />
            ) : (
              <Table<TakeoverTaskItem>
                rowKey="id"
                size="middle"
                columns={columns}
                dataSource={items}
                pagination={{ pageSize: 10, showSizeChanger: false }}
              />
            )}
          </Card>
        </>
      ) : null}
    </Space>
  )
}
