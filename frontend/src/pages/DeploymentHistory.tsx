import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { RollbackOutlined } from '@ant-design/icons'
import {
  Button,
  DatePicker,
  Form,
  Input,
  Modal,
  Select,
  Space,
  Table,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs, { type Dayjs } from 'dayjs'
import { listApplicationOptions } from '../api/applications'
import { listDeployments, rollbackDeployment } from '../api/deployments'
import { listEnvironments } from '../api/environments'
import { extractErrorMessage } from '../api/client'
import { isSSEHealthy } from '../api/sse'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import DisabledWithReason from '../components/DisabledWithReason'
import DeploymentDetail from '../components/deployment/DeploymentDetail'
import EmptyState from '../components/EmptyState'
import StatusTag from '../components/StatusTag'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import RelativeTime from '../components/ui/RelativeTime'
import StatusPill from '../components/ui/StatusPill'
import { formatDuration } from '../utils/format'
import { pageParam } from '../utils/params'
import type { DeploymentRecord, DeploymentStatus } from '../types/deployment'
import { queuePositionText } from '../types/deployment'

const statusOptions = [
  { label: '等待中', value: 'pending' },
  { label: '部署中', value: 'running' },
  { label: '成功', value: 'success' },
  { label: '失败', value: 'failed' },
  { label: '已回滚', value: 'rollback' },
  { label: '等待审批', value: 'pending_approval' },
  { label: '已批准', value: 'approved' },
  { label: '已拒绝', value: 'rejected' },
]

const HIGHLIGHT_MS = 30000

interface RollbackTarget {
  record: DeploymentRecord
}

export default function DeploymentHistoryPage({
  embedded = false,
}: {
  embedded?: boolean
} = {}) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()
  // 支持从仪表盘等页面带筛选参数跳转（status/start_time/end_time）
  const [status, setStatus] = useState<string | undefined>(searchParams.get('status') ?? undefined)
  const [startTime, setStartTime] = useState<string | undefined>(
    searchParams.get('start_time') ?? undefined,
  )
  const [endTime, setEndTime] = useState<string | undefined>(
    searchParams.get('end_time') ?? undefined,
  )
  // 应用/环境/分页同样写入 URL，与 status 等共用一套 updateFilters 行为
  const applicationId = searchParams.get('application_id') ?? undefined
  const environmentId = searchParams.get('environment_id') ?? undefined
  const page = pageParam(searchParams, 'page', 1)
  const pageSize = pageParam(searchParams, 'page_size', 10)
  const [rollbackTarget, setRollbackTarget] = useState<RollbackTarget | null>(null)
  const [rollbackSubmitting, setRollbackSubmitting] = useState(false)
  const [highlightId, setHighlightId] = useState<string | null>(null)
  const [form] = Form.useForm<{ reason: string }>()

  const updateFilters = (patch: Record<string, string | undefined>) => {
    const next = new URLSearchParams(searchParams)
    for (const [key, value] of Object.entries(patch)) {
      if (value) next.set(key, value)
      else next.delete(key)
    }
    setSearchParams(next, { replace: true })
  }

  const { data: apps } = useQuery({
    queryKey: ['applications-for-history'],
    queryFn: listApplicationOptions,
  })

  const { data: environments } = useQuery({
    queryKey: ['environments-for-history'],
    queryFn: () => listEnvironments(),
  })

  const { data, isFetching } = useQuery({
    queryKey: [
      'deployments',
      { applicationId, environmentId, status, startTime, endTime, page, pageSize },
    ],
    queryFn: () =>
      listDeployments({
        application_id: applicationId,
        environment_id: environmentId,
        status,
        start_time: startTime,
        end_time: endTime,
        page,
        page_size: pageSize,
      }),
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some(
        (r) =>
          r.status === 'pending' ||
          r.status === 'running' ||
          r.status === 'pending_approval' ||
          r.status === 'approved',
      )
      return hasActive ? (isSSEHealthy() ? 15000 : 3000) : false
    },
  })

  const appOptions = useMemo(
    () => (apps ?? []).map((a) => ({ label: a.name, value: a.id })),
    [apps],
  )

  // 写操作按钮级权限：无 deployments:rollback 权限时回滚按钮禁用并悬浮提示
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canRollback = hasPerm(user, permissions, PERM.DeploymentsRollback)
  const envOptions = useMemo(
    () =>
      (environments ?? []).map((e) => ({
        label: e.is_active ? e.name : `${e.name}（已停用）`,
        value: e.id,
      })),
    [environments],
  )

  const hasActive = (data?.items ?? []).some(
    (r) => r.status === 'pending' || r.status === 'running',
  )

  const openRollbackModal = (record: DeploymentRecord) => {
    setRollbackTarget({ record })
    form.resetFields()
  }

  const closeRollbackModal = () => {
    setRollbackTarget(null)
    form.resetFields()
  }

  const handleRollback = async () => {
    if (!rollbackTarget) return
    try {
      const values = await form.validateFields()
      setRollbackSubmitting(true)
      const newRecord = await rollbackDeployment(rollbackTarget.record.id, values.reason.trim())
      message.success('回滚已发起，正在跟踪新部署状态')
      closeRollbackModal()
      setHighlightId(newRecord.id)
      window.setTimeout(() => setHighlightId(null), HIGHLIGHT_MS)
      await queryClient.invalidateQueries({ queryKey: ['deployments'] })
    } catch (error) {
      if (error && typeof error === 'object' && 'errorFields' in error) return
      message.error(extractErrorMessage(error))
    } finally {
      setRollbackSubmitting(false)
    }
  }

  const columns: ColumnsType<DeploymentRecord> = [
    {
      title: '部署时间',
      dataIndex: 'created_at',
      width: 170,
      // 仅客户端排序当前页（服务端分页语义不变）
      sorter: (a, b) => dayjs(a.created_at).valueOf() - dayjs(b.created_at).valueOf(),
      defaultSortOrder: 'descend',
      render: (v) => <RelativeTime value={v} />,
    },
    {
      title: '应用',
      dataIndex: ['application', 'name'],
      render: (_, r) => r.application?.name ?? r.application_id,
    },
    {
      title: '环境',
      dataIndex: ['environment', 'name'],
      width: 110,
      // 环境软删后 Preload 拿不到 environment，降级文案替代裸 UUID
      render: (_, r) =>
        r.environment?.name ?? (r.environment_id ? <Tooltip title={r.environment_id}>环境已删除</Tooltip> : '-'),
    },
    {
      title: '命名空间',
      dataIndex: 'namespace',
      width: 130,
      responsive: ['md'],
      // 旧记录 namespace 为空串，回退应用名（对齐后端 deploymentNamespace 读取语义）
      render: (_, r) => r.namespace || r.application?.name || '-',
    },
    {
      title: '镜像 Tag',
      dataIndex: 'image_tag',
      width: 130,
      render: (tag: string) => (
        <Typography.Text code className="ud-mono">
          {tag}
        </Typography.Text>
      ),
    },
    {
      title: '操作人',
      dataIndex: 'operator',
      width: 120,
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 100,
      render: (s: DeploymentStatus, record) => (
        <StatusTag status={s} text={queuePositionText(record)} />
      ),
    },
    {
      title: '耗时',
      dataIndex: 'duration_seconds',
      width: 90,
      sorter: (a, b) => (a.duration_seconds ?? 0) - (b.duration_seconds ?? 0),
      render: (v: number | null) => formatDuration(v),
    },
    {
      title: '说明',
      dataIndex: 'description',
      ellipsis: true,
      render: (v: string, r) => (
        <Tooltip title={r.rollback_from ? `回滚自记录 ${r.rollback_from}：${v}` : v}>
          {v || '-'}
        </Tooltip>
      ),
    },
    {
      title: '操作',
      key: 'actions',
      width: 240,
      fixed: 'right',
      render: (_, r) => {
        // 详情始终可点；回滚仅 success 状态且有权限时可用（接管应用走 GitOps 改写 values 回滚）
        const rollback = (() => {
          if (r.status !== 'success') return null
          if (!canRollback) {
            return (
              <DisabledWithReason reason="当前账号无回滚权限（deployments:rollback），请联系管理员">
                <Button size="small" icon={<RollbackOutlined />} disabled>
                  回滚到此版本
                </Button>
              </DisabledWithReason>
            )
          }
          return (
            <Button size="small" icon={<RollbackOutlined />} onClick={() => openRollbackModal(r)}>
              回滚到此版本
            </Button>
          )
        })()
        return (
          <Space size={4}>
            <Button
              type="link"
              size="small"
              onClick={() => navigate(`/deployments?deployment=${r.id}`)}
            >
              详情
            </Button>
            {rollback}
          </Space>
        )
      },
    },
  ]

  // 页头交互在嵌入模式（发布记录聚合页）下移入筛选行，避免双标题
  const headerExtra = hasActive ? (
    <StatusPill tone="running" pulsing>
      有部署进行中，列表自动刷新中…
    </StatusPill>
  ) : (
    <Button
      icon={<RollbackOutlined />}
      onClick={() => queryClient.invalidateQueries({ queryKey: ['deployments'] })}
      loading={isFetching}
    >
      刷新
    </Button>
  )

  return (
    <div>
      {!embedded && (
        <PageHeader title="部署历史" subtitle="全量部署记录检索、失败下钻与一键回滚" extra={headerExtra} />
      )}
      <GlassCard>
      <Space wrap style={{ marginBottom: 16 }}>
        {embedded && headerExtra}
        <Select
          style={{ width: 220 }}
          showSearch
          optionFilterProp="label"
          allowClear
          placeholder="按应用筛选"
          value={applicationId}
          onChange={(v) => updateFilters({ application_id: v, page: undefined })}
          options={appOptions}
        />
        <Select
          style={{ width: 180 }}
          allowClear
          placeholder="按环境筛选"
          value={environmentId}
          onChange={(v) => updateFilters({ environment_id: v, page: undefined })}
          options={envOptions}
        />
        <Select
          style={{ width: 160 }}
          allowClear
          placeholder="按状态筛选"
          value={status}
          onChange={(v) => {
            setStatus(v)
            updateFilters({ status: v, page: undefined })
          }}
          options={statusOptions}
        />
        <DatePicker.RangePicker
          showTime
          value={
            startTime && endTime ? ([dayjs(startTime), dayjs(endTime)] as [Dayjs, Dayjs]) : null
          }
          onChange={(range) => {
            const start = range?.[0]?.toISOString()
            const end = range?.[1]?.toISOString()
            setStartTime(start)
            setEndTime(end)
            updateFilters({ start_time: start, end_time: end, page: undefined })
          }}
        />
      </Space>

      <Table<DeploymentRecord>
        rowKey="id"
        size="middle"
        columns={columns}
        dataSource={data?.items ?? []}
        loading={isFetching && !data}
        rowClassName={(r) => (r.id === highlightId ? 'deployment-row-highlight' : '')}
        expandable={{
          expandedRowRender: (r) => <DeploymentDetail record={r} />,
          rowExpandable: () => true,
          expandRowByClick: false,
        }}
        // 列总宽超过卡片内容区时在卡内横向滚动，避免溢出裁切（操作列固定右侧）
        scroll={{ x: 1300 }}
        locale={{
          emptyText: (
            <EmptyState
              description="还没有部署记录，去【部署控制台】试试？"
              action={{
                label: '前往部署控制台',
                onClick: () => navigate('/deployments'),
              }}
            />
          ),
        }}
        pagination={{
          current: page,
          pageSize,
          total: data?.total ?? 0,
          showSizeChanger: true,
          showTotal: (t) => `共 ${t} 条`,
          onChange: (p, ps) => {
            updateFilters({
              page: p === 1 ? undefined : String(p),
              page_size: ps === 10 ? undefined : String(ps),
            })
          },
        }}
      />

      <Modal
        title="回滚确认"
        open={!!rollbackTarget}
        onOk={handleRollback}
        onCancel={closeRollbackModal}
        confirmLoading={rollbackSubmitting}
        okText="确认回滚"
        okButtonProps={{ danger: true }}
        cancelText="取消"
        destroyOnClose
      >
        {rollbackTarget && (
          <>
            <p>
              将应用{' '}
              <Typography.Text strong>
                {rollbackTarget.record.application?.name ?? rollbackTarget.record.application_id}
              </Typography.Text>{' '}
              回滚到镜像版本{' '}
              <Typography.Text code>{rollbackTarget.record.image_tag}</Typography.Text>
              （部署于 {dayjs(rollbackTarget.record.created_at).format('YYYY-MM-DD HH:mm:ss')}）。
            </p>
            <p>ArgoCD 将回滚该环境的工作负载，此后版本记录会被标记为「已回滚」。</p>
            <Form form={form} layout="vertical">
              <Form.Item
                name="reason"
                label="回滚原因"
                rules={[{ required: true, message: '回滚原因不能为空' }]}
              >
                <Input.TextArea
                  rows={3}
                  maxLength={200}
                  showCount
                  placeholder="如：v1.2.3 存在内存泄漏，回退到上一稳定版本"
                />
              </Form.Item>
            </Form>
          </>
        )}
      </Modal>
      </GlassCard>
    </div>
  )
}
