import { Fragment, useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { BugOutlined, CalendarOutlined, RedoOutlined, ReloadOutlined, RiseOutlined, RollbackOutlined } from '@ant-design/icons'
import { Alert, Button, DatePicker, Input, Pagination, Segmented, Select, Skeleton, Space, Table, Tag, Tooltip, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { extractErrorMessage } from '../api/client'
import { listApplicationOptions } from '../api/applications'
import { listDeployments } from '../api/deployments'
import { listEnvironments } from '../api/environments'
import { queryKeys } from '../api/queryKeys'
import { isSSEHealthy } from '../api/sse'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import EmptyState from '../components/EmptyState'
import StatusTag from '../components/StatusTag'
import DeploymentOriginTags from '../components/deployment/DeploymentOriginTags'
import { PostWatchStatusTag } from '../components/deployment/DeploymentDiagnosisAlert'
import DeploymentRecordCard from '../components/deployment/DeploymentRecordCard'
import { useDeploymentActions } from '../components/deployment/useDeploymentActions'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import StatusPill from '../components/ui/StatusPill'
import { useIsMobile } from '../theme/hooks'
import { formatDuration, groupByDay } from '../utils/format'
import type { RecordView } from '../utils/recordView'
import { readRecordView, saveRecordView } from '../utils/recordView'
import { pageParam, readRecordFilters, updateRecordFilters } from '../utils/params'
import type { DeploymentRecord } from '../types/deployment'
import { queuePositionText } from '../types/deployment'

const statusOptions = [
  { label: '部署成功', value: 'success' },
  { label: '部署失败', value: 'failed' },
  { label: '等待审批', value: 'pending_approval' },
  { label: '已批准', value: 'approved' },
  { label: '部署中', value: 'running' },
  { label: '等待中', value: 'pending' },
  { label: '已回滚', value: 'rollback' },
  { label: '已拒绝', value: 'rejected' },
]

const activeStatuses = new Set(['pending', 'running', 'pending_approval', 'approved'])
const isDeploymentPollingActive = (r: DeploymentRecord) =>
  activeStatuses.has(r.status) || r.post_watch_status === 'watching'
const defaultPageSize = 20

export default function DeploymentHistoryPage({ embedded = false }: { embedded?: boolean } = {}) {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const filters = readRecordFilters(searchParams, 'deploys', embedded)
  const get = (key: string) => filters.get(key) || undefined
  const applicationId = get('application_id')
  const environmentId = get('environment_id')
  const status = get('status')
  const search = get('search')
  const startTime = get('start_time')
  const endTime = get('end_time')
  const page = pageParam(filters, 'page', 1)
  const pageSize = pageParam(filters, 'page_size', defaultPageSize)
  const [searchInput, setSearchInput] = useState(search ?? '')
  // 卡片/表格视图与构建记录共用同一偏好键（与 PipelineConsole 一致的交互）
  const [view, setView] = useState<RecordView>(readRecordView)
  const compact = useIsMobile(1199)
  const cards = compact || view === 'cards'
  const hasTime = !!(startTime || endTime)
  const [timeOpen, setTimeOpen] = useState(hasTime)
  useEffect(() => setSearchInput(search ?? ''), [search])
  useEffect(() => {
    if (hasTime) setTimeOpen(true)
  }, [hasTime])

  const update = (patch: Parameters<typeof updateRecordFilters>[2]) => {
    const next = updateRecordFilters(searchParams, 'deploys', patch, embedded)
    if (next.toString() !== searchParams.toString()) setSearchParams(next)
  }
  const clearFilters = () => {
    setSearchInput('')
    setTimeOpen(false)
    update({
      status: undefined,
      environment_id: undefined,
      application_id: undefined,
      search: undefined,
      start_time: undefined,
      end_time: undefined,
      page: undefined,
    })
  }
  const hasFilters = !!(status || environmentId || applicationId || search || startTime || endTime)
  const invalidRange = !!(startTime && endTime && dayjs(startTime).isAfter(dayjs(endTime)))
  const queryParams = {
    application_id: applicationId,
    environment_id: environmentId,
    status,
    search,
    start_time: startTime,
    end_time: endTime,
    page,
    page_size: pageSize,
  }
  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['deployments', queryParams],
    queryFn: () => listDeployments(queryParams),
    enabled: !invalidRange,
    refetchInterval: ({ state }) =>
      state.data?.items.some(isDeploymentPollingActive)
        ? isSSEHealthy()
          ? 15000
          : 3000
        : false,
  })
  const { data: apps } = useQuery({
    queryKey: ['applications-for-history'],
    queryFn: listApplicationOptions,
  })
  const { data: environments } = useQuery({
    queryKey: queryKeys.environments.forHistory,
    queryFn: () => listEnvironments(),
  })
  const appNameById = useMemo(() => new Map(apps?.map((a) => [a.id, a.name])), [apps])
  const appOptions = (apps ?? []).map((a) => ({ label: a.name, value: a.id }))
  const envOptions = (environments ?? []).map((e) => ({
    label: e.is_active ? e.name : `${e.name}（已停用）`,
    value: e.id,
  }))
  if (applicationId && !appNameById.has(applicationId)) {
    appOptions.push({ label: `已删除应用 · ${applicationId.slice(0, 8)}`, value: applicationId })
  }
  if (environmentId && !envOptions.some((e) => e.value === environmentId)) {
    envOptions.push({ label: `未知环境 · ${environmentId.slice(0, 8)}`, value: environmentId })
  }

  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canCreate = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const canRollback = hasPerm(user, permissions, PERM.DeploymentsRollback)
  const { handleRetry, openRollback, openPromote, openDiagnosis, retryingId, highlightId, modals } = useDeploymentActions()
  const items = useMemo(() => data?.items ?? [], [data?.items])
  const retry = () => void refetch()

  const statsSummary = useMemo(() => {
    const successCnt = items.filter((r) => r.status === 'success').length
    const failedCnt = items.filter((r) => r.status === 'failed').length
    const activeCnt = items.filter((r) => activeStatuses.has(r.status)).length
    const durations = items
      .map((r) => r.duration_seconds)
      .filter((v): v is number => typeof v === 'number' && v > 0)
    const avgSec = durations.length
      ? Math.round(durations.reduce((a, b) => a + b, 0) / durations.length)
      : null
    return { successCnt, failedCnt, activeCnt, avgSec }
  }, [items])

  // 表格视图列定义：与卡片视图同一套字段口径（补齐失败原因摘要、诊断入口与已删除应用保护）
  const columns: ColumnsType<DeploymentRecord> = [
    {
      title: '应用 / 版本',
      dataIndex: 'application_id',
      ellipsis: true,
      render: (_, r) => (
        <div>
          <Space size={4} wrap>
            <strong
              title={r.application?.name ? undefined : r.application_id}
              style={{ cursor: r.application?.name ? undefined : 'help' }}
            >
              {r.application?.name || appNameById.get(r.application_id) || `已删除应用 ${r.application_id.slice(0, 8)}`}
            </strong>
            <span className="ud-mono">{r.image_tag}</span>
            <DeploymentOriginTags record={r} compact />
            <Typography.Text type="secondary" className="ud-mono" style={{ fontSize: 12 }} title={r.id}>
              #{r.id.slice(0, 6)}
            </Typography.Text>
          </Space>
          {r.status === 'failed' && r.error_message && (
            <Tooltip title={r.error_message}>
              <div className="ud-record-table-reason">{r.error_message}</div>
            </Tooltip>
          )}
        </div>
      ),
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 176,
      render: (_, r) => (
        <Space size={4} wrap>
          <StatusTag status={r.status} text={queuePositionText(r)} />
          <PostWatchStatusTag
            status={r.post_watch_status}
            until={r.post_watch_until}
            message={r.post_watch_message}
            compact
          />
          {r.canary_enabled && (
            <Tag color="gold" style={{ marginInlineEnd: 0, fontSize: 12, lineHeight: '18px', paddingInline: 5 }}>
              金丝雀
            </Tag>
          )}
        </Space>
      ),
    },
    {
      title: '环境 / 命名空间',
      key: 'env',
      ellipsis: true,
      render: (_, r) => {
        const environment = r.environment?.name ?? (r.environment_id ? '环境已删除' : '未知环境')
        const namespace = r.namespace || r.application?.name || appNameById.get(r.application_id)
        return (
          <span>
            {environment}
            {namespace && (
              <>
                {' '}
                / <span className="ud-mono">{namespace}</span>
              </>
            )}
          </span>
        )
      },
    },
    {
      title: '操作人',
      dataIndex: 'operator',
      width: 110,
      ellipsis: true,
      render: (v: string) => v || '—',
    },
    {
      title: '时间 · 耗时',
      dataIndex: 'created_at',
      width: 168,
      render: (v: string, r) => (
        <span className="ud-mono" title={dayjs(v).format('YYYY-MM-DD HH:mm:ss')}>
          {dayjs(v).format('MM-DD HH:mm')}
          {r.duration_seconds != null && <span> · {formatDuration(r.duration_seconds)}</span>}
        </span>
      ),
    },
    {
      title: '操作',
      key: 'actions',
      width: 212,
      align: 'right',
      fixed: 'right',
      render: (_, r) => {
        const appDeleted = !r.application && !appNameById.has(r.application_id)
        return (
          <Space size={4}>
            {r.status === 'failed' && (
              <Button
                size="small"
                danger
                icon={<BugOutlined />}
                onClick={() => openDiagnosis(r)}
              >
                诊断
              </Button>
            )}
            {r.status === 'failed' && canCreate && !appDeleted && (
              <Button size="small" icon={<RedoOutlined />} loading={retryingId === r.id} onClick={() => handleRetry(r)}>
                重试
              </Button>
            )}
            {r.status === 'success' && canCreate && !appDeleted && (
              <Button size="small" icon={<RiseOutlined />} onClick={() => openPromote(r)}>
                晋升
              </Button>
            )}
            {r.status === 'success' && canRollback && !appDeleted && (
              <Button size="small" icon={<RollbackOutlined />} onClick={() => openRollback(r)}>
                回滚
              </Button>
            )}
            <Button type="link" size="small" onClick={() => navigate(`/deployments/${r.id}`)}>
              详情
            </Button>
          </Space>
        )
      },
    },
  ]

  return (
    <div className="ud-record-panel">
      {!embedded && <PageHeader title="部署历史" subtitle="检索发布、查看失败详情或回滚。" />}
      {data && !invalidRange && (
        <div className="ud-statline" style={{ marginBottom: 12 }}>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">部署记录总数</span>
            <span className="ud-statline-val">{data.total}</span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">本页成功 / 失败</span>
            <span className="ud-statline-val">
              {statsSummary.successCnt} / {statsSummary.failedCnt}
            </span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">进行中</span>
            <span className="ud-statline-val">{statsSummary.activeCnt}</span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">本页平均耗时</span>
            <span className="ud-statline-val">
              {statsSummary.avgSec != null ? formatDuration(statsSummary.avgSec) : '—'}
            </span>
          </div>
        </div>
      )}
      <GlassCard className="ud-record-surface" aria-label="部署记录">
        <div className="ud-record-toolbar" role="group" aria-label="部署筛选">
          <Input.Search
            aria-label="搜索部署记录"
            allowClear
            enterButton={<Button aria-label="提交搜索">搜索</Button>}
            placeholder="镜像 Tag、Git 版本或操作人"
            value={searchInput}
            onChange={(e) => setSearchInput(e.target.value)}
            onSearch={(value) => {
              setSearchInput(value.trim())
              update({ search: value.trim() || undefined, page: undefined })
            }}
            className="ud-record-search"
          />
          <Select
            aria-label="应用"
            showSearch
            optionFilterProp="label"
            allowClear
            placeholder="全部应用"
            value={applicationId}
            options={appOptions}
            onChange={(value) => update({ application_id: value, page: undefined })}
          />
          <Select
            aria-label="环境"
            showSearch
            optionFilterProp="label"
            allowClear
            placeholder="全部环境"
            value={environmentId}
            options={envOptions}
            onChange={(value) => update({ environment_id: value, page: undefined })}
          />
          <Select
            aria-label="部署状态"
            allowClear
            placeholder="全部状态"
            value={status}
            options={statusOptions}
            onChange={(value) => update({ status: value, page: undefined })}
          />
          {!compact && (
            <Segmented
              aria-label="记录视图"
              value={view}
              onChange={(v) => {
                setView(v as RecordView)
                saveRecordView(v as RecordView)
              }}
              options={[
                { label: '卡片', value: 'cards' },
                { label: '表格', value: 'table' },
              ]}
            />
          )}
          <Button
            icon={<CalendarOutlined />}
            type={hasTime || timeOpen ? 'primary' : 'default'}
            ghost={hasTime || timeOpen}
            aria-expanded={timeOpen}
            aria-controls="deployment-time-fields"
            onClick={() => setTimeOpen(!timeOpen)}
          >
            时间范围
          </Button>
        </div>
        {timeOpen && (
          <div id="deployment-time-fields" className="ud-record-date-bar">
            <label htmlFor="deploy-start-time" style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
              开始时间
              <DatePicker
                id="deploy-start-time"
                aria-label="开始时间"
                showTime
                placeholder="选择开始时间"
                value={startTime && dayjs(startTime).isValid() ? dayjs(startTime) : null}
                onChange={(d) => update({ start_time: d ? d.toISOString() : undefined, page: undefined })}
              />
            </label>
            <span style={{ color: 'var(--ud-text-tertiary)', fontSize: 12 }}>→</span>
            <label htmlFor="deploy-end-time" style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
              结束时间
              <DatePicker
                id="deploy-end-time"
                aria-label="结束时间"
                showTime
                placeholder="选择结束时间"
                value={endTime && dayjs(endTime).isValid() ? dayjs(endTime) : null}
                onChange={(d) => update({ end_time: d ? d.toISOString() : undefined, page: undefined })}
              />
            </label>
            <Button
              size="small"
              onClick={() =>
                update({
                  start_time: dayjs().subtract(24, 'hour').toISOString(),
                  end_time: undefined,
                  page: undefined,
                })
              }
            >
              近 24 小时
            </Button>
            <Button
              size="small"
              onClick={() =>
                update({
                  start_time: dayjs().subtract(7, 'day').toISOString(),
                  end_time: undefined,
                  page: undefined,
                })
              }
            >
              近 7 天
            </Button>
            {hasTime && (
              <Button
                size="small"
                type="link"
                onClick={() => update({ start_time: undefined, end_time: undefined, page: undefined })}
              >
                清除时间
              </Button>
            )}
          </div>
        )}
        <div className="ud-record-results">
          <span role="status">{data ? `${data.total} 条部署` : '部署结果'}</span>
          {items.some(isDeploymentPollingActive) && (
            <StatusPill tone="running" pulsing>
              自动刷新
            </StatusPill>
          )}
          <div className="ud-record-result-actions">
            {hasFilters && (
              <Button type="link" onClick={clearFilters}>
                清除筛选
              </Button>
            )}
            <Button
              type="text"
              icon={<ReloadOutlined />}
              onClick={retry}
              loading={isFetching && !!data}
              disabled={invalidRange}
            >
              刷新
            </Button>
          </div>
        </div>
        {invalidRange ? (
          <Alert type="warning" showIcon message="结束时间不能早于开始时间" />
        ) : isError && !data ? (
          <Alert
            type="error"
            showIcon
            message="部署记录加载失败"
            description={extractErrorMessage(error)}
            action={
              <Button size="small" onClick={retry}>
                重试
              </Button>
            }
          />
        ) : isFetching && !data ? (
          <Skeleton active title={false} paragraph={{ rows: 4 }} />
        ) : !items.length ? (
          <EmptyState
            description={hasFilters ? '未找到符合条件的部署记录' : '还没有部署记录'}
            action={
              !hasFilters && canCreate
                ? { label: '前往部署控制台', onClick: () => navigate('/deployments') }
                : undefined
            }
          />
        ) : cards ? (
          <div className="ud-deploy-list" role="list" aria-label="部署结果">
            {groupByDay(items, (r) => r.created_at).map((group) => (
              <Fragment key={group.label}>
                <div className="ud-record-day" role="listitem">
                  {group.label}
                </div>
                {group.rows.map((r) => (
                  <DeploymentRecordCard
                    key={r.id}
                    variant="card"
                    record={r}
                    applicationName={appNameById.get(r.application_id)}
                    highlighted={r.id === highlightId}
                    retrying={retryingId === r.id}
                    canCreate={canCreate}
                    canRollback={canRollback}
                    onRetry={handleRetry}
                    onRollback={openRollback}
                    onPromote={openPromote}
                    onDiagnose={openDiagnosis}
                  />
                ))}
              </Fragment>
            ))}
          </div>
        ) : (
          <Table<DeploymentRecord>
            className="ud-build-table"
            rowKey="id"
            size="small"
            columns={columns}
            dataSource={items}
            pagination={false}
            scroll={items.length ? { x: 860 } : undefined}
            locale={{ emptyText: <EmptyState description={hasFilters ? '未找到符合条件的部署记录' : '还没有部署记录'} /> }}
            rowClassName={(r) => (r.id === highlightId ? 'deployment-row-highlight' : '')}
          />
        )}
        {!!data?.total && !invalidRange && (
          <Pagination
            className="ud-record-pagination"
            size="small"
            current={page}
            pageSize={pageSize}
            total={data.total}
            showSizeChanger
            onChange={(p, ps) =>
              update({
                page: p === 1 ? undefined : String(p),
                page_size: ps === defaultPageSize ? undefined : String(ps),
              })
            }
          />
        )}
      </GlassCard>
      {modals}
    </div>
  )
}
