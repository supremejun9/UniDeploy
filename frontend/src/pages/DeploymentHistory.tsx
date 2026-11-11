import { useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { SearchOutlined } from '@ant-design/icons'
import { Button, DatePicker, Input, Pagination, Select, Spin } from 'antd'
import dayjs, { type Dayjs } from 'dayjs'
import { listApplicationOptions } from '../api/applications'
import { listDeployments } from '../api/deployments'
import { listEnvironments } from '../api/environments'
import { isSSEHealthy } from '../api/sse'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import EmptyState from '../components/EmptyState'
import DeploymentRecordCard from '../components/deployment/DeploymentRecordCard'
import { useDeploymentActions } from '../components/deployment/useDeploymentActions'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import StatusPill from '../components/ui/StatusPill'
import { fontMono, ui } from '../theme/tokens'
import { pageParam } from '../utils/params'

const statusOptions = [
  { label: '全部状态', value: '' },
  { label: '部署成功', value: 'success' },
  { label: '部署失败', value: 'failed' },
  { label: '等待审批', value: 'pending_approval' },
  { label: '部署中', value: 'running' },
  { label: '等待中', value: 'pending' },
  { label: '已回滚', value: 'rollback' },
  { label: '已拒绝', value: 'rejected' },
]

const SEARCH_DEBOUNCE_MS = 400

export default function DeploymentHistoryPage({
  embedded = false,
}: {
  embedded?: boolean
} = {}) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()
  // 支持从仪表盘等页面带筛选参数跳转（status/start_time/end_time/search）
  const [status, setStatus] = useState<string>(searchParams.get('status') ?? '')
  const [search, setSearch] = useState<string>(searchParams.get('search') ?? '')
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
  const searchTimerRef = useRef<number | null>(null)
  const {
    handleRetry,
    openRollback,
    retryingId,
    highlightId,
    modals: actionModals,
  } = useDeploymentActions()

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
      { applicationId, environmentId, status, search, startTime, endTime, page, pageSize },
    ],
    queryFn: () =>
      listDeployments({
        application_id: applicationId,
        environment_id: environmentId,
        status: status || undefined,
        search: search || undefined,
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

  // 写操作按钮级权限：回滚消费 deployments:rollback，重试消费 deployments:create
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canRollback = hasPerm(user, permissions, PERM.DeploymentsRollback)
  const canCreate = hasPerm(user, permissions, PERM.DeploymentsCreate)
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

  const handleSearchChange = (value: string) => {
    setSearch(value)
    if (searchTimerRef.current) window.clearTimeout(searchTimerRef.current)
    searchTimerRef.current = window.setTimeout(() => {
      updateFilters({ search: value || undefined, page: undefined })
    }, SEARCH_DEBOUNCE_MS)
  }

  const items = data?.items ?? []

  // 页头交互在嵌入模式（发布记录聚合页）下移入筛选行，避免双标题
  const headerExtra = hasActive ? (
    <StatusPill tone="running" pulsing>
      有部署进行中，列表自动刷新中…
    </StatusPill>
  ) : (
    <Button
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
        {/* 工具栏：左标题+计数，右多维筛选（状态/环境/应用/时间/搜索） */}
        <div
          style={{
            display: 'flex',
            flexWrap: 'wrap',
            justifyContent: 'space-between',
            alignItems: 'center',
            gap: 12,
            borderBottom: '1px solid #F1F5F9',
            paddingBottom: 16,
            marginBottom: 16,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
            <span style={{ fontWeight: 700, fontSize: 14, color: ui.textPrimary }}>部署记录</span>
            <span
              style={{
                padding: '1px 10px',
                background: '#F1F5F9',
                color: ui.textSecondary,
                borderRadius: 999,
                fontSize: 12,
                fontFamily: fontMono,
              }}
            >
              共 {data?.total ?? 0} 次
            </span>
            {embedded && headerExtra}
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
            <Input
              allowClear
              prefix={<SearchOutlined style={{ color: ui.textTertiary }} />}
              placeholder="搜索 Commit / 操作人..."
              value={search}
              onChange={(e) => handleSearchChange(e.target.value)}
              style={{ width: 200, background: '#F8FAFC', borderRadius: 12 }}
            />
            <Select
              style={{ width: 140 }}
              placeholder="全部状态"
              allowClear={false}
              value={status}
              onChange={(v) => {
                setStatus(v)
                updateFilters({ status: v || undefined, page: undefined })
              }}
              options={statusOptions}
            />
            <Select
              style={{ width: 160 }}
              showSearch
              optionFilterProp="label"
              allowClear
              placeholder="全部环境"
              value={environmentId}
              onChange={(v) => updateFilters({ environment_id: v, page: undefined })}
              options={envOptions}
            />
            <Select
              style={{ width: 160 }}
              showSearch
              optionFilterProp="label"
              allowClear
              placeholder="按应用筛选"
              value={applicationId}
              onChange={(v) => updateFilters({ application_id: v, page: undefined })}
              options={appOptions}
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
          </div>
        </div>

        <Spin spinning={isFetching && !data}>
          {items.length === 0 && !isFetching ? (
            <EmptyState
              description="还没有部署记录，去【部署控制台】试试？"
              action={{
                label: '前往部署控制台',
                onClick: () => navigate('/deployments'),
              }}
            />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
              {items.map((r) => (
                <DeploymentRecordCard
                  key={r.id}
                  record={r}
                  highlighted={r.id === highlightId}
                  retrying={retryingId === r.id}
                  canCreate={canCreate}
                  canRollback={canRollback}
                  onRetry={handleRetry}
                  onRollback={openRollback}
                />
              ))}
            </div>
          )}
        </Spin>

        <div style={{ display: 'flex', justifyContent: 'flex-end', marginTop: 16 }}>
          <Pagination
            size="small"
            current={page}
            pageSize={pageSize}
            total={data?.total ?? 0}
            showSizeChanger
            showTotal={(t) => `共 ${t} 条`}
            onChange={(p, ps) => {
              updateFilters({
                page: p === 1 ? undefined : String(p),
                page_size: ps === 10 ? undefined : String(ps),
              })
            }}
          />
        </div>

        {actionModals}
      </GlassCard>
    </div>
  )
}
