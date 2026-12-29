import { Fragment, useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import axios from 'axios'
import {
  ArrowRightOutlined,
  CalendarOutlined,
  EllipsisOutlined,
  FileTextOutlined,
  PartitionOutlined,
  ReloadOutlined,
  RocketOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  DatePicker,
  Dropdown,
  Input,
  Modal,
  Pagination,
  Segmented,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { listApplicationOptions } from '../api/applications'
import { extractErrorMessage } from '../api/client'
import { listEnvironments } from '../api/environments'
import { getApplicationPipeline, listPipelineRuns } from '../api/pipelines'
import { isSSEHealthy } from '../api/sse'
import { PERM, hasPerm } from '../auth/permissions'
import EmptyState from '../components/EmptyState'
import StatusTag from '../components/StatusTag'
import { BUILD_STATUS_TEXT, formatPipelineProvider } from '../components/ui/statusMeta'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import StatusPill from '../components/ui/StatusPill'
import { useAuthStore } from '../stores/authStore'
import { useIsMobile } from '../theme/hooks'
import type { PipelineRun } from '../types/pipeline'
import { formatDuration, groupByDay } from '../utils/format'
import type { RecordView } from '../utils/recordView'
import { readRecordView, saveRecordView } from '../utils/recordView'
import { pageParam, readRecordFilters, updateRecordFilters } from '../utils/params'

const defaultPageSize = 20
const statusOptions = Object.entries(BUILD_STATUS_TEXT).map(([value, label]) => ({ label, value }))
const isActive = (r: PipelineRun) => r.status === 'pending' || r.status === 'running'

/** 失败摘要中的长 UUID 折叠为前 8 位，避免首屏被内部标识占满（设计项 3） */
function shortenFailureSummary(text: string): string {
  return text.replace(
    /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi,
    (id) => `${id.slice(0, 8)}…`,
  )
}

function BuildReference({ run }: { run: PipelineRun }) {
  const provider = formatPipelineProvider(run.provider)
  return (
    <span className="ud-build-reference">
      <Tag>{provider}</Tag>
      <span className="ud-mono">
        {run.jenkins_build_id > 0 ? `#${run.jenkins_build_id}` : run.id.slice(0, 8)}
      </span>
    </span>
  )
}

export default function PipelineConsolePage({ embedded = false }: { embedded?: boolean } = {}) {
  const navigate = useNavigate()
  const compact = useIsMobile(1199)
  const [view, setView] = useState<RecordView>(readRecordView)
  const cards = compact || view === 'cards'
  const changeView = (next: RecordView) => {
    setView(next)
    saveRecordView(next)
  }
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const canConfigurePipeline = hasPerm(user, permissions, PERM.PipelinesConfigure)
  const [params, setParams] = useSearchParams()
  const filters = readRecordFilters(params, 'builds', embedded)
  const status = filters.get('status') || undefined
  const search = filters.get('search') || undefined
  const createdAfter = filters.get('created_after') || undefined
  const createdBefore = filters.get('created_before') || undefined
  const applicationId = filters.get('application_id') || undefined
  const environmentId = filters.get('environment_id') || undefined
  const page = pageParam(filters, 'page', 1)
  const pageSize = pageParam(filters, 'page_size', defaultPageSize)
  const [searchInput, setSearchInput] = useState(search ?? '')
  const hasTime = Boolean(createdAfter || createdBefore)
  const [timeOpen, setTimeOpen] = useState(hasTime)
  useEffect(() => setSearchInput(search ?? ''), [search])
  useEffect(() => {
    if (hasTime) setTimeOpen(true)
  }, [hasTime])
  const [reasonDetail, setReasonDetail] = useState<string | null>(null)
  // 失败原因可能很长：点击打开全文弹层，移动端也可读，并支持一键复制
  const copyReason = async () => {
    if (!reasonDetail) return
    try {
      await navigator.clipboard.writeText(reasonDetail)
      message.success('已复制失败原因')
    } catch {
      message.error('复制失败，请手动选择文本')
    }
  }
  const update = (patch: Parameters<typeof updateRecordFilters>[2]) => {
    const next = updateRecordFilters(params, 'builds', patch, embedded)
    if (next.toString() !== params.toString()) setParams(next)
  }
  const clearFilters = () => {
    setSearchInput('')
    setTimeOpen(false)
    update({
      status: undefined,
      search: undefined,
      created_after: undefined,
      created_before: undefined,
      application_id: undefined,
      environment_id: undefined,
      page: undefined,
    })
  }
  const hasFilters = !!(status || search || createdAfter || createdBefore || applicationId || environmentId)
  const invalidRange = !!(
    createdAfter &&
    createdBefore &&
    dayjs(createdAfter).isValid() &&
    dayjs(createdBefore).isValid() &&
    dayjs(createdAfter).isAfter(dayjs(createdBefore))
  )
  const hasClientFilter = Boolean(search?.trim() || createdBefore)
  const { data: apps } = useQuery({
    queryKey: ['applications-for-pipeline'],
    queryFn: listApplicationOptions,
  })
  const { data: environments } = useQuery({
    queryKey: ['environments'],
    queryFn: () => listEnvironments(),
    staleTime: 5 * 60_000,
  })
  const envNameById = useMemo(
    () => new Map((environments ?? []).map((e) => [e.id, e.name])),
    [environments],
  )
  const envOptions = (environments ?? []).map((e) => ({ label: e.name, value: e.id }))
  if (environmentId && !envNameById.has(environmentId)) {
    envOptions.push({ label: `未知环境 · ${environmentId.slice(0, 8)}`, value: environmentId })
  }
  const appNameById = useMemo(() => new Map(apps?.map((app) => [app.id, app.name])), [apps])
  const appOptions = (apps ?? []).map((app) => ({ label: app.name, value: app.id }))
  if (applicationId && !appNameById.has(applicationId)) {
    appOptions.push({ label: `未知应用 · ${applicationId.slice(0, 8)}`, value: applicationId })
  }
  const pipeline = useQuery({
    queryKey: ['pipeline', applicationId, environmentId ?? ''],
    queryFn: () => getApplicationPipeline(applicationId!, environmentId),
    enabled: !!applicationId,
    retry: false,
  })
  const noPipeline = axios.isAxiosError(pipeline.error) && pipeline.error.response?.status === 404
  const queryParams = {
    status,
    ...(search?.trim() ? { search: search.trim() } : {}),
    created_after: createdAfter,
    ...(createdBefore ? { created_before: createdBefore } : {}),
    application_id: applicationId,
    environment_id: environmentId,
    page,
    page_size: pageSize,
  }
  const runs = useQuery({
    queryKey: ['pipeline-runs-all', applicationId, queryParams],
    queryFn: () => listPipelineRuns(queryParams),
    enabled: !invalidRange,
    refetchInterval: ({ state }) =>
      state.data?.items.some(isActive) ? (isSSEHealthy() ? 15000 : 3000) : false,
  })
  const rawItems = useMemo(() => runs.data?.items ?? [], [runs.data?.items])
  const getAppName = (run: PipelineRun) => {
    const id = run.pipeline?.application_id
    // 优先实时名称；应用已删除时回退到触发时的快照（后端 application_name）
    const name = run.pipeline?.application?.name || run.application_name || (id && appNameById.get(id))
    if (name) return name
    // 有 ID 但名称缺失：应用已被删除，给出可定位的短 ID，而不是笼统的「未知应用」
    return id ? `已删除应用 · ${id.slice(0, 8)}` : '未知应用'
  }
  const items = useMemo(() => {
    const q = search?.trim().toLowerCase()
    const beforeMs = createdBefore && dayjs(createdBefore).isValid() ? dayjs(createdBefore).valueOf() : null
    if (!q && beforeMs == null) return rawItems
    return rawItems.filter((run) => {
      if (beforeMs != null && dayjs(run.created_at).valueOf() > beforeMs) return false
      if (!q) return true
      const buildRef = run.jenkins_build_id > 0 ? `#${run.jenkins_build_id}` : run.id
      const appLabel =
        run.pipeline?.application?.name ||
        run.application_name ||
        (run.pipeline?.application_id && appNameById.get(run.pipeline.application_id)) ||
        ''
      const haystack = [
        appLabel,
        buildRef,
        run.triggered_by,
        run.parameters?.TAG,
        run.parameters?.IMAGE_TAG,
        run.failure_detail?.summary,
      ]
        .filter(Boolean)
        .join(' ')
        .toLowerCase()
      return haystack.includes(q)
    })
  }, [rawItems, search, createdBefore, appNameById])

  const statsSummary = useMemo(() => {
    const successCnt = items.filter((r) => r.status === 'success').length
    const failedCnt = items.filter((r) => r.status === 'failed').length
    const activeCnt = items.filter(isActive).length
    const durations = items
      .map((r) => r.duration_seconds)
      .filter((v): v is number => typeof v === 'number' && v > 0)
    const avgSec = durations.length
      ? Math.round(durations.reduce((a, b) => a + b, 0) / durations.length)
      : null
    return { successCnt, failedCnt, activeCnt, avgSec }
  }, [items])
  const getEnvNames = (run: PipelineRun): string[] => {
    const ids: string[] = []
    if (run.pipeline?.environment_id) ids.push(run.pipeline.environment_id)
    for (const id of run.environment_ids ?? []) {
      if (id && !ids.includes(id)) ids.push(id)
    }
    return ids.map((id) => envNameById.get(id) ?? id.slice(0, 8))
  }
  const navigateToDeploy = (run: PipelineRun) => {
    const appId = run.pipeline?.application_id
    if (!appId) return
    const targetEnvId = run.pipeline?.environment_id || environmentId
    const sp = new URLSearchParams({ application: appId })
    const tag = (run.parameters?.TAG || run.parameters?.IMAGE_TAG || '').trim()
    if (tag) sp.set('image', tag)
    if (targetEnvId) sp.set('env', targetEnvId)
    navigate(`/deployments?${sp.toString()}`)
  }

  const renderActions = (run: PipelineRun, slimTable = false) => {
    const appId = run.pipeline?.application_id
    const showDeploy = Boolean(canDeploy && run.status === 'success' && appId)
    if (slimTable) {
      return (
        <Space size={4}>
          {run.provider === 'dag' ? (
            <>
              <Button
                size="small"
                danger={run.status === 'failed'}
                icon={<PartitionOutlined />}
                onClick={() => navigate(`/pipelines/dag-runs/${run.id}`)}
              >
                DAG
              </Button>
              <Button
                size="small"
                icon={<FileTextOutlined />}
                onClick={() => navigate(`/builds/${run.id}`)}
              >
                日志
              </Button>
            </>
          ) : (
            <Button
              size="small"
              danger={run.status === 'failed'}
              icon={<FileTextOutlined />}
              onClick={() => navigate(`/builds/${run.id}`)}
            >
              {run.status === 'failed' ? '失败日志' : '日志'}
            </Button>
          )}
          {showDeploy && (
            <Dropdown
              trigger={['click']}
              menu={{
                items: [
                  {
                    key: 'deploy',
                    icon: <RocketOutlined />,
                    label: '部署此构建',
                    onClick: () => navigateToDeploy(run),
                  },
                ],
              }}
            >
              <Button size="small" icon={<EllipsisOutlined />} aria-label="更多构建操作" />
            </Dropdown>
          )}
        </Space>
      )
    }
    return (
      <div className="ud-build-actions">
        {run.provider === 'dag' ? (
          <>
            <Button
              size={compact ? 'middle' : 'small'}
              danger={run.status === 'failed'}
              icon={<PartitionOutlined />}
              onClick={() => navigate(`/pipelines/dag-runs/${run.id}`)}
            >
              查看 DAG 运行
            </Button>
            <Button
              size={compact ? 'middle' : 'small'}
              icon={<FileTextOutlined />}
              onClick={() => navigate(`/builds/${run.id}`)}
            >
              聚合日志
            </Button>
          </>
        ) : (
          <Button
            size={compact ? 'middle' : 'small'}
            danger={run.status === 'failed'}
            icon={<FileTextOutlined />}
            onClick={() => navigate(`/builds/${run.id}`)}
          >
            {run.status === 'failed' ? '失败日志' : '阶段 / 日志'}
          </Button>
        )}
        {showDeploy && (
          <Button
            size={compact ? 'middle' : 'small'}
            icon={<RocketOutlined />}
            onClick={() => navigateToDeploy(run)}
          >
            部署此构建
          </Button>
        )}
      </div>
    )
  }
  const renderStatus = (s: PipelineRun['status']) => (
    <StatusTag status={s} text={BUILD_STATUS_TEXT[s]} />
  )
  const renderTime = (date: string) => (
    <time dateTime={date} className="ud-mono">
      {dayjs(date).format('YYYY-MM-DD HH:mm')}
    </time>
  )
  const columns: ColumnsType<PipelineRun> = [
    {
      title: '应用',
      key: 'application',
      width: 180,
      render: (_, run) => (
        <div className="ud-build-app" style={{ minWidth: 140 }}>
          <strong style={{ whiteSpace: 'nowrap' }}>{getAppName(run)}</strong>
          {run.status === 'failed' && run.failure_detail?.summary && (
            <button
              type="button"
              className="ud-reason-btn"
              title={`${run.failure_detail.summary}（点击查看全文）`}
              onClick={() => setReasonDetail(run.failure_detail!.summary!)}
            >
              {shortenFailureSummary(run.failure_detail.summary)}
            </button>
          )}
        </div>
      ),
    },
    {
      title: '环境',
      key: 'environment',
      width: 110,
      render: (_, run) => {
        const names = getEnvNames(run)
        if (names.length === 0) return <Typography.Text type="secondary">-</Typography.Text>
        return (
          <Space size={4} wrap>
            {names.map((name) => (
              <Tag key={name} color="blue" style={{ marginInlineEnd: 0 }}>
                {name}
              </Tag>
            ))}
          </Space>
        )
      },
    },
    { title: '构建号', key: 'build', width: 145, render: (_, run) => <BuildReference run={run} /> },
    { title: '状态', dataIndex: 'status', width: 92, render: renderStatus },
    {
      title: '触发时间',
      dataIndex: 'created_at',
      width: 174,
      render: (date, run) => (
        <span className="ud-build-time">
          {renderTime(date)}
          <span>{run.triggered_by}</span>
        </span>
      ),
      sorter: (a, b) => dayjs(a.created_at).valueOf() - dayjs(b.created_at).valueOf(),
    },
    {
      title: '耗时',
      dataIndex: 'duration_seconds',
      width: 85,
      render: (v) => <span className="ud-mono">{formatDuration(v)}</span>,
      sorter: (a, b) => (a.duration_seconds ?? 0) - (b.duration_seconds ?? 0),
    },
    // 操作列瘦身至 168px 粘性右固定，次要操作收纳进更多菜单，彻底消除 1123-1280px 视口遮挡
    {
      title: '操作',
      key: 'actions',
      width: 168,
      align: 'right',
      fixed: 'right',
      render: (_, run) => renderActions(run, true),
    },
  ]
  const retry = () => void runs.refetch()
  const loading = runs.isFetching && !runs.data
  const canRefresh = !invalidRange
  const empty = (
    <EmptyState
      description={
        noPipeline
          ? '该应用尚无流水线构建记录'
          : hasFilters
            ? '未找到符合条件的构建记录'
            : '还没有构建记录，前往应用详情「流水线」配置并触发构建'
      }
        kind="dag"
    />
  )

  return (
    <div className="ud-record-panel">
      {!embedded && <PageHeader title="构建记录" subtitle="追踪流水线构建、查看日志与交付产物。" />}
      {runs.data && !invalidRange && (
        <div className="ud-statline" style={{ marginBottom: 12 }}>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">构建记录总数</span>
            <span className="ud-statline-val">{runs.data.total}</span>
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
      <GlassCard className="ud-record-surface" aria-label="构建记录">
        <div
          className="ud-record-toolbar"
          role="group"
          aria-label="构建筛选"
        >
          <Input.Search
            aria-label="搜索构建记录"
            allowClear
            enterButton={<Button aria-label="提交构建搜索">搜索</Button>}
            placeholder="构建号、应用名、Tag 或触发人"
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
            aria-label="构建状态"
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
              onChange={(v) => changeView(v as RecordView)}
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
            onClick={() => setTimeOpen(!timeOpen)}
          >
            时间范围
          </Button>
        </div>
        {timeOpen && (
          <div className="ud-record-date-bar">
            <DatePicker
              showTime
              aria-label="构建开始时间"
              placeholder="开始时间"
              value={createdAfter && dayjs(createdAfter).isValid() ? dayjs(createdAfter) : null}
              onChange={(d) =>
                update({ created_after: d ? d.toISOString() : undefined, page: undefined })
              }
            />
            <span style={{ color: 'var(--ud-text-tertiary)', fontSize: 12 }}>→</span>
            <DatePicker
              showTime
              aria-label="构建结束时间"
              placeholder="结束时间"
              value={createdBefore && dayjs(createdBefore).isValid() ? dayjs(createdBefore) : null}
              onChange={(d) =>
                update({ created_before: d ? d.toISOString() : undefined, page: undefined })
              }
            />
            <Button
              size="small"
              onClick={() =>
                update({
                  created_after: dayjs().subtract(24, 'hour').toISOString(),
                  created_before: undefined,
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
                  created_after: dayjs().subtract(7, 'day').toISOString(),
                  created_before: undefined,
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
                aria-label="清除构建开始时间筛选"
                onClick={() =>
                  update({ created_after: undefined, created_before: undefined, page: undefined })
                }
              >
                清除时间
              </Button>
            )}
          </div>
        )}
        {applicationId && (
          <div
            className="ud-build-pipeline"
            data-testid="records-app-context"
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: 10,
              padding: '10px 14px',
              marginBottom: 12,
              borderRadius: 8,
              background: 'var(--ud-bg-subtle)',
              border: '1px solid var(--ud-border-soft)',
            }}
          >
            <Space size={8} wrap>
              <Typography.Text strong>
                {appNameById.get(applicationId) ?? `应用 ${applicationId.slice(0, 8)}`}
              </Typography.Text>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                发布记录仅展示构建历史；触发构建与编排请前往应用详情「流水线」
              </Typography.Text>
            </Space>
            <Space size={8} wrap>
              {pipeline.data?.provider === 'dag' && canConfigurePipeline && (
                <Button
                  size="small"
                  icon={<PartitionOutlined />}
                  onClick={() => {
                    const sp = new URLSearchParams()
                    const name = appNameById.get(applicationId)
                    const resolvedEnvId = pipeline.data?.environment_id || environmentId
                    sp.set('app_id', applicationId)
                    if (name) sp.set('app_name', name)
                    if (resolvedEnvId) sp.set('env_id', resolvedEnvId)
                    const qs = sp.toString()
                    navigate(`/pipelines/dag/${pipeline.data!.id}/edit${qs ? `?${qs}` : ''}`)
                  }}
                >
                  编排画布
                </Button>
              )}
              <Button
                size="small"
                type="primary"
                ghost
                icon={<ArrowRightOutlined />}
                onClick={() => {
                  const sp = new URLSearchParams({ tab: 'pipeline' })
                  const resolvedEnvId = environmentId || pipeline.data?.environment_id
                  if (resolvedEnvId) sp.set('env', resolvedEnvId)
                  navigate(`/applications/${applicationId}?${sp.toString()}`)
                }}
              >
                前往应用流水线
              </Button>
            </Space>
          </div>
        )}
        <div className="ud-record-results">
          <span role="status">
            {runs.data
              ? hasClientFilter
                ? `当前页筛选 ${items.length} 条（共 ${runs.data.total} 条构建）`
                : `${runs.data.total} 条构建`
              : '构建结果'}
          </span>
          {items.some(isActive) && (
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
              loading={runs.isFetching && !!runs.data}
              disabled={!canRefresh}
            >
              刷新
            </Button>
          </div>
        </div>
        {invalidRange ? (
          <Alert type="warning" showIcon message="结束时间不能早于开始时间" />
        ) : runs.isError && !runs.data ? (
          <Alert
            type="error"
            showIcon
            message="构建记录加载失败"
            description={extractErrorMessage(runs.error)}
            action={
              <Button size="small" onClick={retry}>
                重试
              </Button>
            }
          />
        ) : loading ? (
          <Skeleton active title={false} paragraph={{ rows: 4 }} />
        ) : cards ? (
          items.length === 0 ? (
            empty
          ) : (
            <div className="ud-deploy-list" role="list" aria-label="构建结果">
              {groupByDay(items, (run) => run.created_at).map((group) => (
                <Fragment key={group.label}>
                  <div className="ud-record-day" role="listitem">
                    {group.label}
                  </div>
                  {group.rows.map((run) => (
                    <div
                      key={run.id}
                      role="listitem"
                      className={`ud-build-card${run.status === 'failed' ? ' ud-build-card-failed' : ''}`}
                    >
                      <div className="ud-build-card-main">
                        <div className="ud-build-card-left">
                          <div className="ud-deploy-title">
                            <strong>{getAppName(run)}</strong>
                            {getEnvNames(run).map((name) => (
                              <Tag key={name} color="blue" style={{ marginInlineEnd: 0 }}>
                                {name}
                              </Tag>
                            ))}
                            {renderStatus(run.status)}
                          </div>
                          <BuildReference run={run} />
                        </div>
                        <div className="ud-build-card-meta">
                          {renderTime(run.created_at)}
                          <span aria-hidden="true">·</span>
                          <span>{run.triggered_by}</span>
                          {run.duration_seconds != null && (
                            <>
                              <span aria-hidden="true">·</span>
                              <span>耗时 {formatDuration(run.duration_seconds)}</span>
                            </>
                          )}
                        </div>
                        <div className="ud-build-card-right">
                          {renderActions(run)}
                        </div>
                      </div>
                      {run.status === 'failed' && run.failure_detail?.summary && (
                        <div className="ud-deploy-reason">
                          <button
                            type="button"
                            className="ud-reason-btn"
                            title={`${run.failure_detail.summary}（点击查看全文）`}
                            onClick={() => setReasonDetail(run.failure_detail!.summary!)}
                          >
                            {run.failure_detail.summary}
                          </button>
                        </div>
                      )}
                    </div>
                  ))}
                </Fragment>
              ))}
            </div>
          )
        ) : (
          <Table<PipelineRun>
            className="ud-build-table"
            rowKey="id"
            columns={columns}
            dataSource={items}
            size="small"
            pagination={false}
            scroll={items.length ? { x: 900 } : undefined}
            locale={{ emptyText: empty }}
          />
        )}
        {!!runs.data?.total && (
          <Pagination
            className="ud-record-pagination"
            size="small"
            current={page}
            pageSize={pageSize}
            total={runs.data.total}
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
      <Modal
        open={!!reasonDetail}
        title="失败原因"
        width={560}
        onCancel={() => setReasonDetail(null)}
        footer={[
          <Button key="copy" onClick={copyReason}>
            复制
          </Button>,
          <Button key="close" type="primary" onClick={() => setReasonDetail(null)}>
            关闭
          </Button>,
        ]}
      >
        <p className="ud-reason-full">{reasonDetail}</p>
      </Modal>
    </div>
  )
}
