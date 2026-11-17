import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { FileTextOutlined, PartitionOutlined, RocketOutlined } from '@ant-design/icons'
import { Button, Select, Space, Table, Tag, Tooltip, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { listApplicationOptions } from '../api/applications'
import { listPipelineRuns, getApplicationPipeline } from '../api/pipelines'
import { isSSEHealthy } from '../api/sse'
import PipelinePanel, { BuildLogDrawer } from '../components/pipeline/PipelinePanel'
import StatusTag, { BUILD_STATUS_TEXT } from '../components/StatusTag'
import EmptyState from '../components/EmptyState'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import RelativeTime from '../components/ui/RelativeTime'
import StatusPill from '../components/ui/StatusPill'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm } from '../auth/permissions'
import { formatDuration } from '../utils/format'
import { pageParam } from '../utils/params'
import type { PipelineRun } from '../types/pipeline'

export default function PipelineConsolePage({
  embedded = false,
}: {
  embedded?: boolean
} = {}) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const [searchParams, setSearchParams] = useSearchParams()
  // 支持从仪表盘带筛选参数跳转（status/created_after/end_time）
  const statusParam = searchParams.get('status') ?? undefined
  const createdAfterParam = searchParams.get('created_after') ?? undefined
  const endTimeParam = searchParams.get('end_time') ?? undefined
  // 应用选择与历史分页写入 URL，刷新/分享可还原
  const applicationId = searchParams.get('application_id') ?? undefined
  const page = pageParam(searchParams, 'page', 1)
  const pageSize = 20
  const [logsRun, setLogsRun] = useState<PipelineRun | null>(null)

  const updateParams = (patch: Record<string, string | undefined>) => {
    const next = new URLSearchParams(searchParams)
    for (const [key, value] of Object.entries(patch)) {
      if (value) next.set(key, value)
      else next.delete(key)
    }
    setSearchParams(next, { replace: true })
  }

  const { data: apps } = useQuery({
    queryKey: ['applications-for-pipeline'],
    queryFn: listApplicationOptions,
  })

  // 选中应用时解析其流水线 id（queryKey 与 PipelinePanel 共享缓存），供历史表按应用过滤
  const pipelineForFilter = useQuery({
    queryKey: ['pipeline', applicationId],
    queryFn: () => getApplicationPipeline(applicationId!),
    enabled: !!applicationId,
    retry: false,
  })

  const { data: allRuns } = useQuery({
    queryKey: [
      'pipeline-runs-all',
      { statusParam, createdAfterParam, endTimeParam, pipelineId: pipelineForFilter.data?.id, page },
    ],
    queryFn: () =>
      listPipelineRuns({
        status: statusParam,
        created_after: createdAfterParam,
        pipeline_id: pipelineForFilter.data?.id, // undefined 即全量（未解析完成或无流水线应用）
        page,
        page_size: pageSize,
      }),
    // 切换应用/翻页时保留上一页数据，避免表格闪空
    placeholderData: keepPreviousData,
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some((r) => r.status === 'pending' || r.status === 'running')
      return hasActive ? (isSSEHealthy() ? 15000 : 3000) : false
    },
  })

  // 构建成功 → 部署控制台并预填应用：打通 CI→CD 链路（镜像 Tag 仍需人工选择）
  const deployThis = (run: PipelineRun) => {
    const appId = run.pipeline?.application_id
    if (!appId) return
    navigate(`/deployments?application=${appId}`)
  }

  const appOptions = useMemo(
    () => (apps ?? []).map((a) => ({ label: a.name, value: a.id })),
    [apps],
  )
  const appNameById = useMemo(() => {
    const map = new Map<string, string>()
    for (const app of apps ?? []) map.set(app.id, app.name)
    return map
  }, [apps])

  const columns: ColumnsType<PipelineRun> = [
    {
      title: '触发时间',
      dataIndex: 'created_at',
      width: 165,
      // 仅客户端排序当前页（服务端分页语义不变）
      sorter: (a, b) => dayjs(a.created_at).valueOf() - dayjs(b.created_at).valueOf(),
      defaultSortOrder: 'descend',
      render: (v) => <RelativeTime value={v} />,
    },
    {
      title: '应用',
      key: 'application',
      width: 150,
      render: (_, r) => {
        const name = appNameById.get(r.pipeline?.application_id ?? '') ?? r.pipeline?.application?.name
        return name ?? '-'
      },
    },
    {
      title: '构建号',
      dataIndex: 'jenkins_build_id',
      width: 100,
      align: 'center',
      render: (id: number, record) => (
        <Button type="link" className="ud-mono" onClick={() => setLogsRun(record)}>
          {record.provider === 'native'
            ? 'Job 日志'
            : record.provider === 'dag'
              ? 'DAG 日志'
              : id > 0
                ? `#${id}`
                : '未创建构建'}
        </Button>
      ),
    },
    {
      title: '来源',
      dataIndex: 'provider',
      width: 90,
      align: 'center',
      render: (p: PipelineRun['provider']) =>
        p === 'native' ? (
          <Tag color="green">Native</Tag>
        ) : p === 'dag' ? (
          <Tag color="purple">DAG</Tag>
        ) : (
          <Tag color="blue">Jenkins</Tag>
        ),
    },
    { title: '触发人', dataIndex: 'triggered_by', width: 110 },
    {
      title: '状态',
      dataIndex: 'status',
      width: 100,
      render: (s: string) => <StatusTag status={s} text={BUILD_STATUS_TEXT[s]} />,
    },
    {
      title: '耗时',
      dataIndex: 'duration_seconds',
      width: 90,
      sorter: (a, b) => (a.duration_seconds ?? 0) - (b.duration_seconds ?? 0),
      render: (v: number | null) => <span className="ud-mono">{formatDuration(v)}</span>,
    },
    {
      title: '操作',
      key: 'actions',
      width: 330,
      fixed: 'right',
      render: (_, record) => (
        <Space size={4}>
          <Button size="small" icon={<FileTextOutlined />} onClick={() => setLogsRun(record)}>
            阶段 / 日志
          </Button>
          {record.provider === 'dag' && (
            <Button
              size="small"
              icon={<PartitionOutlined />}
              onClick={() => navigate(`/pipelines/dag-runs/${record.id}`)}
            >
              查看 DAG
            </Button>
          )}
          {canDeploy && record.status === 'success' && (
            <Tooltip title="已构建产物可交付：前往部署控制台并预填该应用">
              <Button
                size="small"
                type="primary"
                ghost
                icon={<RocketOutlined />}
                onClick={() => deployThis(record)}
              >
                部署
              </Button>
            </Tooltip>
          )}
        </Space>
      ),
    },
  ]

  return (
    <div>
      {!embedded && <PageHeader title="构建记录" subtitle="流水线触发、日志下钻与交付跳转" />}
      <GlassCard>
        <Space direction="vertical" size="middle" style={{ width: '100%' }}>
          <Space wrap>
            <Select
              style={{ width: 150 }}
              allowClear
              placeholder="按状态筛选"
              value={statusParam}
              onChange={(v) => updateParams({ status: v, page: undefined })}
              options={[
                { label: '成功', value: 'success' },
                { label: '失败', value: 'failed' },
                { label: '构建中', value: 'running' },
                { label: '排队中', value: 'pending' },
                { label: '已中止', value: 'aborted' },
              ]}
            />
            <span>按应用操作：</span>
            <Select
              style={{ width: 260 }}
              showSearch
              optionFilterProp="label"
              placeholder="选择应用以配置 / 触发流水线"
              value={applicationId}
              // 变更应用回到第 1 页，且历史表同步按该应用过滤
              onChange={(v) => updateParams({ application_id: v, page: undefined })}
              allowClear
              onClear={() => updateParams({ application_id: undefined, page: undefined })}
              options={appOptions}
            />
          </Space>
          {applicationId ? (
            <PipelinePanel applicationId={applicationId} />
          ) : (
            <Typography.Text type="secondary">
              选择应用后可配置流水线并触发构建；构建成功的版本可点击「部署」前往部署控制台
            </Typography.Text>
          )}
        </Space>
      </GlassCard>

      <GlassCard
        title={
          // 应用名未入库（列表未加载）时标题先行「构建历史」；应用无流水线（404）时
          // 历史表实为全量，标题回落「全部应用」避免归因误导
          applicationId && !pipelineForFilter.isError ? (
            appNameById.get(applicationId) ? (
              `构建历史 · ${appNameById.get(applicationId)}`
            ) : (
              '构建历史'
            )
          ) : (
            '构建历史（全部应用）'
          )
        }
        style={{ marginTop: 16 }}
        extra={
          <Space>
            {createdAfterParam && <StatusPill tone="running">仅看 {createdAfterParam.slice(0, 10)} 之后的构建</StatusPill>}
            {statusParam && <StatusTag status={statusParam} />}
            {(allRuns?.items ?? []).some((r) => r.status === 'pending' || r.status === 'running') && (
              <StatusPill tone="running" pulsing>
                有构建进行中，自动刷新中…
              </StatusPill>
            )}
          </Space>
        }
      >
        <Table<PipelineRun>
          rowKey="id"
          size="middle"
          columns={columns}
          dataSource={allRuns?.items ?? []}
          // 列总宽超过卡片内容区时在卡内横向滚动，避免溢出裁切（操作列固定右侧）
          scroll={{ x: 'max-content' }}
          pagination={{
            current: page,
            pageSize,
            total: allRuns?.total ?? 0,
            showTotal: (t) => `共 ${t} 次构建`,
            onChange: (p) => updateParams({ page: p === 1 ? undefined : String(p) }),
          }}
          locale={{
            emptyText: (
              <EmptyState description="暂无构建记录，选择上方应用触发第一次构建" />
            ),
          }}
        />
      </GlassCard>

      {logsRun && (
        <BuildLogDrawer key={logsRun.id} run={logsRun} onClose={() => setLogsRun(null)} onRunUpdate={() => undefined} />
      )}
    </div>
  )
}
