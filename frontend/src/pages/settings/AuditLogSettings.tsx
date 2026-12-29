import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  Button,
  DatePicker,
  Descriptions,
  Input,
  Modal,
  Select,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { AuditOutlined, DownloadOutlined, EyeOutlined, ReloadOutlined } from '@ant-design/icons'
import dayjs, { type Dayjs } from 'dayjs'
import { exportAuditLogsCsv, listAuditLogs, type AuditLogItem } from '../../api/audit'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import QueryState from '../../components/ui/QueryState'
import { fontMono } from '../../theme/tokens'
import SettingsSection from './SettingsSection'

const RESOURCE_TYPE_OPTIONS = [
  { value: 'application', label: '应用 (application)' },
  { value: 'deployment', label: '部署 (deployment)' },
  { value: 'approval', label: '部署审批 (approval)' },
  { value: 'pipeline', label: '流水线 (pipeline)' },
  { value: 'pipeline_approval', label: '流水线审批 (pipeline_approval)' },
  { value: 'takeover_task', label: '存量接管 (takeover_task)' },
  { value: 'environment', label: '环境 (environment)' },
  { value: 'user', label: '用户 (user)' },
  { value: 'role', label: '角色 (role)' },
  { value: 'setting', label: '系统设置 (setting)' },
  { value: 'auth', label: '认证登录 (auth)' },
  { value: 'audit', label: '审计导出 (audit)' },
]

const RESOURCE_LABELS: Record<string, string> = {
  application: '应用',
  deployment: '部署',
  approval: '部署审批',
  pipeline: '流水线',
  pipeline_approval: '流水线审批',
  takeover_task: '存量接管',
  environment: '环境',
  user: '用户',
  role: '角色',
  setting: '系统设置',
  auth: '认证',
  audit: '审计',
}

function statusCodeTag(code?: number | null) {
  if (code == null) return <Typography.Text type="secondary">-</Typography.Text>
  if (code >= 500) return <Tag color="error">{code}</Tag>
  if (code >= 400) return <Tag color="warning">{code}</Tag>
  return <Tag color="success">{code}</Tag>
}

export default function AuditLogSettingsPage() {
  const [actor, setActor] = useState('')
  const [action, setAction] = useState('')
  const [debouncedActor, setDebouncedActor] = useState('')
  const [debouncedAction, setDebouncedAction] = useState('')
  const [resourceType, setResourceType] = useState<string | undefined>(undefined)
  const [range, setRange] = useState<[Dayjs | null, Dayjs | null] | null>(null)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [exporting, setExporting] = useState(false)
  const [selected, setSelected] = useState<AuditLogItem | null>(null)

  useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedActor(actor.trim())
      setDebouncedAction(action.trim())
    }, 300)
    return () => window.clearTimeout(timer)
  }, [actor, action])

  const startTime = range?.[0]?.toISOString()
  const endTime = range?.[1]?.toISOString()

  const query = useQuery({
    queryKey: ['audit-logs', debouncedActor, debouncedAction, resourceType ?? '', startTime ?? '', endTime ?? '', page, pageSize],
    queryFn: () =>
      listAuditLogs({
        actor: debouncedActor || undefined,
        action: debouncedAction || undefined,
        resource_type: resourceType || undefined,
        start_time: startTime,
        end_time: endTime,
        page,
        page_size: pageSize,
      }),
  })

  const handleExport = async () => {
    setExporting(true)
    try {
      await exportAuditLogsCsv({
        actor: actor.trim() || undefined,
        action: action.trim() || undefined,
        resource_type: resourceType || undefined,
        start_time: startTime,
        end_time: endTime,
      })
      message.success('审计日志 CSV 已开始下载')
    } catch (err) {
      message.error(extractErrorMessage(err))
    } finally {
      setExporting(false)
    }
  }

  // 1440px 视口扣除侧栏与设置导航后表格容器约 795px：来源 IP 收至 xxl（详情抽屉常驻可见），
  // 其余 6 列总宽 734px < 795px，彻底消除 1440px 横向微滚动与右侧固定列遮挡
  const columns: ColumnsType<AuditLogItem> = [
    {
      title: '时间',
      dataIndex: 'created_at',
      width: 146,
      render: (v: string) => (
        <span style={{ fontFamily: fontMono, fontSize: 12, whiteSpace: 'nowrap' }}>
          {dayjs(v).format('YYYY-MM-DD HH:mm:ss')}
        </span>
      ),
    },
    {
      title: '操作人',
      dataIndex: 'actor_username',
      width: 120,
      ellipsis: true,
      render: (name: string, row) => {
        const displayName = name || 'anonymous'
        return (
          <Space size={4}>
            <span>{displayName}</span>
            {row.actor_role && row.actor_role !== displayName && (
              <Tag style={{ marginInlineEnd: 0, fontSize: 12 }}>{row.actor_role}</Tag>
            )}
          </Space>
        )
      },
    },
    {
      title: '动作',
      dataIndex: 'action',
      width: 156,
      ellipsis: true,
      render: (val: string) => (
        <Tooltip title={val}>
          <Typography.Text code style={{ fontSize: 12 }}>
            {val}
          </Typography.Text>
        </Tooltip>
      ),
    },
    {
      title: '资源',
      dataIndex: 'resource_type',
      width: 136,
      ellipsis: true,
      render: (type: string, row) => (
        <Tooltip title={row.resource_id ? `${type} · ${row.resource_id}` : type}>
          <span>
            <Tag color="blue" style={{ marginInlineEnd: 6 }}>
              {RESOURCE_LABELS[type] ?? type}
            </Tag>
            {' '}
            {row.resource_id ? (
              <span style={{ fontFamily: fontMono, fontSize: 12, color: 'var(--ud-text-tertiary)' }}>
                {row.resource_id.slice(0, 8)}
              </span>
            ) : null}
          </span>
        </Tooltip>
      ),
    },
    {
      title: '状态',
      dataIndex: 'status_code',
      width: 62,
      render: (code?: number | null) => statusCodeTag(code),
    },
    {
      title: '来源 IP',
      dataIndex: 'ip',
      width: 108,
      responsive: ['xxl'],
      ellipsis: true,
      render: (ip: string) => (
        <span style={{ fontFamily: fontMono, fontSize: 12 }}>{ip || '-'}</span>
      ),
    },
    {
      title: '详情',
      key: 'detail',
      width: 68,
      render: (_, row) => (
        <Button type="link" size="small" icon={<EyeOutlined />} onClick={() => setSelected(row)}>
          查看
        </Button>
      ),
    },
  ]

  return (
    <SettingsSection
      icon={<AuditOutlined />}
      title="审计日志"
      description="记录平台所有写操作（应用/部署/审批/流水线/接管/权限/配置与登录），密码、Token 与 kubeconfig 等敏感字段已自动脱敏。"
      extra={
        <Space>
          <Button
            icon={<ReloadOutlined />}
            aria-label="刷新审计日志"
            loading={query.isFetching}
            onClick={() => void query.refetch()}
          />
          <Button icon={<DownloadOutlined />} loading={exporting} onClick={() => void handleExport()}>
            导出 CSV
          </Button>
        </Space>
      }
    >
      <Space wrap data-settings-filter="true">
        <Input
          allowClear
          placeholder="操作人用户名"
          aria-label="按操作人筛选"
          style={{ width: 144 }}
          value={actor}
          onChange={(e) => {
            setActor(e.target.value)
            setPage(1)
          }}
        />
        <Input
          allowClear
          placeholder="搜索动作（如 deployment.create）"
          aria-label="按动作筛选"
          style={{ width: 224 }}
          value={action}
          onChange={(e) => {
            setAction(e.target.value)
            setPage(1)
          }}
        />
        <Select
          allowClear
          placeholder="全部资源类型"
          aria-label="按资源类型筛选"
          data-settings-filter="true"
          style={{ width: 184 }}
          options={RESOURCE_TYPE_OPTIONS}
          value={resourceType}
          onChange={(val) => {
            setResourceType(val)
            setPage(1)
          }}
        />
        <DatePicker.RangePicker
          showTime
          value={range}
          onChange={(vals) => {
            setRange(vals)
            setPage(1)
          }}
        />
        <Button
          onClick={() => {
            setActor('')
            setAction('')
            setDebouncedActor('')
            setDebouncedAction('')
            setResourceType(undefined)
            setRange(null)
            setPage(1)
          }}
        >
          重置
        </Button>
      </Space>

      <QueryState
        isError={query.isError && !query.data}
        error={query.error}
        errorTitle="审计日志加载失败"
        onRetry={() => void query.refetch()}
        retrying={query.isFetching}
      >
        <Table<AuditLogItem>
          rowKey="id"
          size="middle"
          scroll={{ x: 'max-content' }}
          columns={columns}
          dataSource={query.data?.items ?? []}
          loading={query.isLoading}
          locale={{ emptyText: <EmptyState description="暂无符合条件的审计日志" /> }}
          pagination={{
            current: page,
            pageSize,
            total: query.data?.total ?? 0,
            showSizeChanger: true,
            pageSizeOptions: [20, 50, 100],
            showTotal: (total) => `共 ${total} 条记录`,
            onChange: (nextPage, nextSize) => {
              setPage(nextPage)
              setPageSize(nextSize)
            },
          }}
        />
      </QueryState>

      <Modal
        title="审计日志详情"
        open={!!selected}
        centered
        onCancel={() => setSelected(null)}
        footer={[
          <Button key="close" onClick={() => setSelected(null)}>
            关闭
          </Button>,
        ]}
        width={720}
      >
        {selected && (
          <>
            <Descriptions
              bordered
              size="small"
              column={2}
              labelStyle={{ width: 96, whiteSpace: 'nowrap' }}
              style={{ marginBottom: 12 }}
            >
              <Descriptions.Item label="时间">
                <span style={{ fontFamily: fontMono, fontSize: 12, whiteSpace: 'nowrap' }}>
                  {dayjs(selected.created_at).format('YYYY-MM-DD HH:mm:ss')}
                </span>
              </Descriptions.Item>
              <Descriptions.Item label="HTTP 状态">
                {statusCodeTag(selected.status_code)}
              </Descriptions.Item>
              <Descriptions.Item label="操作人">
                {selected.actor_username} {selected.actor_role ? `(${selected.actor_role})` : ''}
              </Descriptions.Item>
              <Descriptions.Item label="来源 IP">
                <span style={{ fontFamily: fontMono, fontSize: 12 }}>{selected.ip || '-'}</span>
              </Descriptions.Item>
              <Descriptions.Item label="动作" span={2}>
                <Typography.Text code style={{ wordBreak: 'break-all' }}>{selected.action}</Typography.Text>
              </Descriptions.Item>
              <Descriptions.Item label="资源" span={2}>
                <span style={{ wordBreak: 'break-all' }}>
                  {selected.resource_type}
                  {selected.resource_id ? ` / ${selected.resource_id}` : ''}
                </span>
              </Descriptions.Item>
              <Descriptions.Item label="Request ID" span={2}>
                <span style={{ fontFamily: fontMono, fontSize: 12, wordBreak: 'break-all' }}>
                  {selected.request_id || '-'}
                </span>
              </Descriptions.Item>
            </Descriptions>
            <Typography.Text strong style={{ display: 'block', marginBottom: 6 }}>
              请求摘要（敏感字段已脱敏）
            </Typography.Text>
            <pre
              style={{
                margin: 0,
                padding: 12,
                borderRadius: 8,
                background: 'var(--ud-bg-faint)',
                border: '1px solid var(--ud-border)',
                fontFamily: fontMono,
                fontSize: 12,
                maxHeight: 320,
                overflow: 'auto',
                whiteSpace: 'pre-wrap',
                wordBreak: 'break-all',
              }}
            >
              {selected.detail ? JSON.stringify(selected.detail, null, 2) : '{}'}
            </pre>
          </>
        )}
      </Modal>
    </SettingsSection>
  )
}
