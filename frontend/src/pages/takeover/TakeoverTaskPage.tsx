import './takeover.css'
import { useMemo } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowLeftOutlined,
  RollbackOutlined,
  SyncOutlined,
  CheckCircleFilled,
  InfoCircleFilled,
  AppstoreOutlined,
  ExportOutlined,
} from '@ant-design/icons'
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
import {
  getTakeoverTask,
  retryTakeoverTask,
  rollbackTakeoverTask,
  registerTakeoverApplication,
  syncTakeoverItem,
} from '../../api/takeover'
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
      const syncing = query.state.data?.items?.some((item) => item.sync_status === 'syncing')
      return syncing || !status || !TERMINAL_TASK_STATUS.includes(status) ? 3000 : false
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

  const syncMutation = useMutation({
    mutationFn: syncTakeoverItem,
    onSuccess: () => {
      message.success('已开始同步，正在等待 ArgoCD 结果')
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
  const successfulItems = items.filter((item) => item.status === 'success')
  const waitingForSync = successfulItems.filter((item) => item.sync_status === 'pending' || item.sync_status === 'failed').length
  const syncingCount = successfulItems.filter((item) => item.sync_status === 'syncing').length

  const env = (environments ?? []).find((e) => e.id === task?.env_id)
  const argocdBase = env?.argocd_url?.replace(/\/+$/, '') ?? ''

  const columns: ColumnsType<TakeoverTaskItem> = [
    {
      title: '应用名称',
      dataIndex: 'app_name',
      width: '18%',
      render: (name: string) => (
        <Space>
          <AppstoreOutlined style={{ color: '#1677ff' }} />
          <Typography.Text strong>{name}</Typography.Text>
        </Space>
      ),
    },
    {
      title: '应用管理',
      key: 'registration',
      render: (_, record) => (
        <Space className="task-row-actions" size={8} wrap>
          {record.application_id ? (
            <Button type="link" onClick={() => navigate(`/applications/${record.application_id}`)}>
              查看应用
            </Button>
          ) : null}
          {!record.application_id && record.status === 'success' && user?.role === 'admin' ? (
            <Button
              type="link"
              size="small"
              loading={registerMutation.isPending}
              onClick={() => registerMutation.mutate(record.id)}
            >
              登记到应用管理
            </Button>
          ) : null}
          {record.registration_error ? (
            <Typography.Text type="danger">{record.registration_error}</Typography.Text>
          ) : null}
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
      render: (v: TakeoverStatus, record) => v === 'success' ? (
        record.sync_status === 'pending' ? <Tag color="warning">已接管，未同步</Tag> :
        record.sync_status === 'syncing' ? <Tag color="processing">已接管，同步中</Tag> :
        record.sync_status === 'failed' ? <Tag color="error">已接管，同步失败</Tag> :
        <Tag color="success">已接管，已同步</Tag>
      ) : <ItemStatusTag status={v} />,
    },
    {
      title: '错误 / 原因',
      dataIndex: 'error',
      render: (v: string, record) => {
        if (record.status === 'success') return record.sync_error ? <Typography.Text type="danger">{record.sync_error}</Typography.Text> : '-'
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
            {v} <ExportOutlined aria-hidden="true" />
          </Typography.Link>
        ) : (
          '-'
        ),
    },
    {
      title: '同步操作',
      key: 'sync-action',
      width: 120,
      render: (_, record) => record.status === 'success' && (record.sync_status === 'pending' || record.sync_status === 'failed') && canTakeover ? (
        <Button type="link" loading={syncMutation.isPending} onClick={() => Modal.confirm({
          title: `确认同步 ${record.app_name}？`,
          content: '将执行 ArgoCD Sync，把 GitOps 清单应用到集群。此操作可能修改现有 Deployment、Service、Ingress 等资源，请先检查 ArgoCD 差异。',
          okText: '确认同步',
          cancelText: '取消',
          onOk: () => syncMutation.mutateAsync(record.id).then(() => undefined),
        })}>{record.sync_status === 'failed' ? '重试同步' : '同步'}</Button>
      ) : null,
    },
  ]

  if (!id) {
    return <Result status="404" title="缺少任务 ID" />
  }

  const taskLabel = task
    ? ({
        success: '接管成功',
        failed: '接管失败',
        rolled_back: '已回滚',
        pending: '等待中',
        running: '接管进行中',
        skipped: '已跳过',
      }[task.status] ?? task.status)
    : ''
  const displayTaskLabel = task?.status === 'success' && waitingForSync > 0
    ? '已接管，未同步'
    : task?.status === 'success' && syncingCount > 0
      ? '已接管，同步中'
      : task?.status === 'success' && successfulItems.length > 0
        ? '已接管，已同步'
        : taskLabel
  const duration = task?.finished_at
    ? Math.max(0, Math.round((Date.parse(task.finished_at) - Date.parse(task.created_at)) / 1000))
    : null
  const allSucceeded = task?.status === 'success' && task.total > 0 && counts.success === task.total

  return (
    <Space
      className="takeover-page takeover-task-detail"
      direction="vertical"
      size={12}
      style={{ width: '100%' }}
    >
      <div className="task-breadcrumb">
        <Typography.Link onClick={() => navigate('/takeover')}>接管存量应用</Typography.Link>
        <span>/</span>
        <span>任务详情</span>
      </div>
      <div className="task-heading">
        <Space size={12} wrap>
          <Button
            type="text"
            aria-label="返回接管页"
            icon={<ArrowLeftOutlined />}
            onClick={() => navigate('/takeover')}
          />
          <Typography.Title level={3} style={{ margin: 0 }}>
            接管任务详情
          </Typography.Title>
          {task ? (
            <Tag
              color={
                task.status === 'success'
                  ? waitingForSync > 0 ? 'warning' : syncingCount > 0 ? 'processing' : 'success'
                  : task.status === 'failed'
                    ? 'error'
                    : 'default'
              }
            >
              {displayTaskLabel}
            </Tag>
          ) : null}
        </Space>
        <Space wrap>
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
                      content:
                        '将重新执行完整流水线（反推 → 渲染验证 → 写入 → 创建 ArgoCD Application）。',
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
      </div>

      {error ? (
        <Alert
          type="error"
          showIcon
          message="任务查询失败"
          description={extractErrorMessage(error)}
        />
      ) : null}

      {isLoading ? (
        <Card loading />
      ) : task ? (
        <>
          <Card>
            <div className="task-outcome">
              {task.status === 'success' ? (
                <CheckCircleFilled className="task-outcome-icon success" />
              ) : (
                <InfoCircleFilled
                  className={`task-outcome-icon ${task.status === 'failed' ? 'failure' : ''}`}
                />
              )}
              <div>
                <Typography.Title level={4} style={{ margin: '0 0 6px' }}>
                  {allSucceeded
                    ? (waitingForSync > 0 ? '应用已接管，等待手动同步' : syncingCount > 0 ? '应用已接管，正在同步' : '全部应用接管完成')
                    : task.status === 'success'
                      ? '接管任务已完成'
                      : taskLabel}
                </Typography.Title>
                <Typography.Text type="secondary">
                  本次共处理 {task.total} 个应用
                  {duration !== null && Number.isFinite(duration) ? `，耗时 ${duration} 秒` : ''}。
                </Typography.Text>
              </div>
            </div>
            <Space direction="vertical" size={12} style={{ width: '100%' }}>
              <Descriptions
                size="small"
                column={{ xs: 1, md: 2 }}
                items={[
                  {
                    key: 'id',
                    label: '任务 ID',
                    children: (
                      <Typography.Text className="takeover-task-id" copyable>
                        {task.id}
                      </Typography.Text>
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
            </Space>
          </Card>

          <Card className="task-metrics-card">
            <div className="task-metrics">
              <Statistic title="应用总数" value={task.total} />
              <Statistic
                title="已接管"
                value={counts.success}
                valueStyle={{ color: counts.success ? '#16a34a' : '#8590a2' }}
              />
              <Statistic
                title="失败"
                value={counts.failed}
                valueStyle={{ color: counts.failed ? '#ef4444' : '#8590a2' }}
              />
              <Statistic
                title="已跳过"
                value={counts.skipped}
                valueStyle={{ color: counts.skipped ? '#d99016' : '#8590a2' }}
              />
              <Statistic
                title="等待 / 进行中"
                value={counts.pending + counts.running}
                valueStyle={{ color: counts.pending + counts.running ? '#1677ff' : '#8590a2' }}
              />
            </div>
          </Card>

          <Card
            title={`应用明细（${items.length}）`}
            extra={<Typography.Text type="secondary">共 {items.length} 个应用</Typography.Text>}
          >
            {items.length === 0 ? (
              <EmptyState description="任务暂无明细记录" />
            ) : (
              <Table<TakeoverTaskItem>
                rowKey="id"
                size="middle"
                columns={[
                  columns[0],
                  columns[2],
                  columns[3],
                  columns[4],
                  columns[1],
                  columns[6],
                  columns[7],
                  columns[5],
                ]}
                scroll={{ x: 1100 }}
                dataSource={items}
                pagination={{ pageSize: 10, showSizeChanger: false, hideOnSinglePage: true }}
              />
            )}
          </Card>
        </>
      ) : null}
    </Space>
  )
}
