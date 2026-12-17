import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { echarts, ensureUdChartTheme } from '../theme/echartsTheme'
import type { ChartThemeMode } from '../theme/echartsTheme'
import {
  ArrowRightOutlined,
  CheckCircleOutlined,
  InfoCircleOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import { Alert, Button, Descriptions, Drawer, Modal, Segmented, Skeleton, Space, Table, Tag, Timeline, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  commitDriftBackfill,
  getDashboardActivity,
  getDashboardDora,
  getDashboardDrift,
  getDashboardEnvironments,
  getDashboardFailureReasons,
  getDashboardHealth,
  getDashboardHeatmap,
  getDashboardOverview,
  getDashboardTrends,
  getDriftAttribution,
  previewDriftBackfill,
} from '../api/dashboard'
import { listDeployments } from '../api/deployments'
import { extractErrorMessage } from '../api/client'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'
import { PERM, hasPerm } from '../auth/permissions'
import { formatDuration } from '../utils/format'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import EmptyState from '../components/EmptyState'
import RelativeTime from '../components/ui/RelativeTime'
import Reveal from '../components/ui/Reveal'
import StatusPill from '../components/ui/StatusPill'
import DiffView from '../components/takeover/DiffView'
import type { TakeoverDiffDetail } from '../types/takeover'
import type { PillTone } from '../components/ui/StatusPill'
import { ACTIVITY_STATUS_META } from '../components/ui/statusMeta'
import { chartTheme } from '../theme/tokens'
import type {
  DashboardActivity,
  DashboardHealth,
  DashboardOverview,
  DashboardTrends,
  DoraSummary,
  DriftAttributionEntry,
  DriftAttributionResult,
  DriftBackfillPreview,
  DriftItem,
  EnvironmentHealth,
  FailureReasonsResult,
  HeatCell,
  HeatmapResult,
  HealthDimension,
  TrendPoint,
} from '../types/dashboard'
import type { DeploymentRecord } from '../types/deployment'

ensureUdChartTheme()
const POLL_FALLBACK_MS = 60000
const FAILURE_RATE_ALERT = 0.15
const CFR_MIN_SAMPLE = 10
const LEAD_MIN_SAMPLE = 5
const APPROVAL_SLA_MS = 4 * 3600_000
const TREND_DAYS = 14

// ============================================================
// 主组件 —— 合并方案信息架构：
// statline → 交付健康度 / 交付趋势 / 需要你处理 / 环境状态 /
// 失败原因分布 / 发布时段 / 交付效能 / 最近部署
// ============================================================
export default function DashboardPage() {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  // 自动刷新常开（60s 兜底轮询）；页头动作区按原型仅保留 刷新 + 新建部署
  const poll: { refetchInterval: number | false } = { refetchInterval: POLL_FALLBACK_MS }

  const overviewQuery = useQuery({ queryKey: ['dashboard-overview'], queryFn: getDashboardOverview, ...poll })
  const trendsQuery = useQuery({
    queryKey: ['dashboard-trends-14d'],
    queryFn: () => getDashboardTrends(TREND_DAYS),
    ...poll,
  })
  const healthQuery = useQuery({ queryKey: ['dashboard-health'], queryFn: getDashboardHealth, ...poll })
  const environmentsQuery = useQuery({
    queryKey: ['dashboard-environments'],
    queryFn: getDashboardEnvironments,
    ...poll,
  })
  const activityQuery = useQuery({ queryKey: ['dashboard-activity'], queryFn: getDashboardActivity, ...poll })
  const doraQuery = useQuery({ queryKey: ['dashboard-dora'], queryFn: () => getDashboardDora(30) })
  const failureQuery = useQuery({
    queryKey: ['dashboard-failure-reasons'],
    queryFn: getDashboardFailureReasons,
    ...poll,
  })
  const heatmapQuery = useQuery({
    queryKey: ['dashboard-heatmap-14d'],
    queryFn: () => getDashboardHeatmap(TREND_DAYS),
    ...poll,
  })
  const driftEnabled = hasPerm(user, permissions, PERM.EnvironmentsView)
  const driftQuery = useQuery({
    queryKey: ['dashboard-drift'],
    queryFn: getDashboardDrift,
    enabled: driftEnabled,
    ...poll,
  })
  const runningCountQuery = useQuery({
    queryKey: ['deployments', { scope: 'hero-running-count' }],
    queryFn: async () => (await listDeployments({ status: 'running', page: 1, page_size: 1 })).total,
    ...poll,
  })
  const canViewApprovals = hasPerm(user, permissions, PERM.ApprovalsView)
  const pendingListQuery = useQuery({
    queryKey: ['pending-approvals-list'],
    queryFn: () => listDeployments({ status: 'pending_approval', page: 1, page_size: 20 }),
    enabled: canViewApprovals,
    ...poll,
  })

  const [manualRefreshing, setManualRefreshing] = useState(false)

  // ---- 漂移治理（一键回填 Git）----
  const [driftDrawerOpen, setDriftDrawerOpen] = useState(false)
  const [backfillPreview, setBackfillPreview] = useState<DriftBackfillPreview | null>(null)
  const [backfillLoading, setBackfillLoading] = useState(false)
  const [backfillCommitting, setBackfillCommitting] = useState(false)
  const canBackfill =
    driftEnabled && hasPerm(user, permissions, PERM.ApplicationsEdit) && hasPerm(user, permissions, PERM.DeploymentsCreate)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const openBackfillPreview = async (item: DriftItem) => {
    setBackfillLoading(true)
    setBackfillPreview(null)
    try {
      const data = await previewDriftBackfill({ environment: item.environment, application: item.application })
      setBackfillPreview(data)
    } catch (err) {
      message.error(extractErrorMessage(err))
    } finally {
      setBackfillLoading(false)
    }
  }

  const commitBackfill = async () => {
    if (!backfillPreview || backfillPreview.status !== 'ready' || !backfillPreview.target_content) return
    setBackfillCommitting(true)
    try {
      const res = await commitDriftBackfill({
        environment: backfillPreview.environment,
        application: backfillPreview.application,
        target_content: backfillPreview.target_content,
      })
      message.success(`已提交回填 commit ${res.commit_id}，ArgoCD 将自动收敛`)
      setBackfillPreview(null)
      setDriftDrawerOpen(false)
      driftQuery.refetch()
    } catch (err) {
      // 含集群再变化护栏（409）：集群或仓库在预览后再次变化，需重新预览
      message.error(extractErrorMessage(err))
    } finally {
      setBackfillCommitting(false)
    }
  }

  // ---- 漂移归因（谁改的）----
  const [attribution, setAttribution] = useState<DriftAttributionResult | null>(null)
  const [attributionLoading, setAttributionLoading] = useState(false)

  const openDriftAttribution = async (item: DriftItem) => {
    setAttributionLoading(true)
    setAttribution(null)
    try {
      const data = await getDriftAttribution({ environment: item.environment, application: item.application })
      setAttribution(data)
    } catch (err) {
      message.error(extractErrorMessage(err))
    } finally {
      setAttributionLoading(false)
    }
  }
  const refreshAll = async () => {
    setManualRefreshing(true)
    try {
      await Promise.all([
        overviewQuery.refetch(),
        trendsQuery.refetch(),
        healthQuery.refetch(),
        environmentsQuery.refetch(),
        activityQuery.refetch(),
        doraQuery.refetch(),
        failureQuery.refetch(),
        heatmapQuery.refetch(),
        driftQuery.refetch(),
        runningCountQuery.refetch(),
        pendingListQuery.refetch(),
      ])
    } finally {
      setManualRefreshing(false)
    }
  }

  const envs = environmentsQuery.data ?? []
  const hasQueryError = overviewQuery.isError || environmentsQuery.isError

  // 空平台判定：概览与环境均已加载、且尚无任何应用时进入引导态；
  // 若已存在环境（有集群无应用），引导与常规面板并存，不丢弃环境健康信息。
  const overviewLoaded = !!overviewQuery.data && !overviewQuery.isLoading
  const hasApp = (overviewQuery.data?.total_applications ?? 0) > 0
  const hasEnv = envs.length > 0
  const showOnboard = overviewLoaded && !environmentsQuery.isLoading && !hasApp
  const fullyFresh = showOnboard && !hasEnv

  return (
    <div className="ud-dashboard">
      <PageHeader
        eyebrow="DELIVERY OVERVIEW"
        title="运营仪表盘"
        subtitle="交付健康、待办与今日节奏"
        extra={
          <div className="ud-dashboard-refresh">
            <Button
              aria-label="刷新仪表盘"
              icon={<ReloadOutlined />}
              loading={manualRefreshing}
              disabled={manualRefreshing}
              onClick={refreshAll}
            >
              刷新
            </Button>
            {canDeploy && (
              <Button type="primary" onClick={() => navigate('/deployments')}>
                + 新建部署
              </Button>
            )}
          </div>
        }
      />

      {hasQueryError && (
        <div className="ud-dash-error" role="alert">
          <span className="ud-dash-error-text">部分数据加载失败，请检查后端连接后重试。</span>
          <Button size="small" loading={manualRefreshing} onClick={refreshAll}>
            重试
          </Button>
        </div>
      )}

      {showOnboard && <OnboardingGuide hasEnv={hasEnv} onNavigate={navigate} />}

      {!fullyFresh && (
        <>
          <StatLine
            overview={overviewQuery.data}
            runningCount={runningCountQuery.data}
          />

          <div className="ud-dash-grid">
            <Reveal delay={80} className="ud-dash-span4">
              <GlassCard title={<PanelTitle>交付健康度</PanelTitle>} extra={<HealthExtra health={healthQuery.data} />}>
                <HealthPanel query={healthQuery} loading={healthQuery.isLoading} />
              </GlassCard>
            </Reveal>
            <Reveal delay={120} className="ud-dash-span8">
              <GlassCard
                title={<PanelTitle>交付趋势</PanelTitle>}
                extra={<TrendLegend />}
              >
                <TrendCard trendsQuery={trendsQuery} dora={doraQuery.data} />
              </GlassCard>
            </Reveal>
            <Reveal delay={160} className="ud-dash-span4">
              <GlassCard
                title={<PanelTitle>需要你处理</PanelTitle>}
                extra={<QueueExtra queue={buildQueue(envs, failureQuery.data, driftQuery.data, pendingListQuery.data, canViewApprovals)} />}
              >
                <QueueCard
                  queue={buildQueue(envs, failureQuery.data, driftQuery.data, pendingListQuery.data, canViewApprovals)}
                  onNavigate={(to) => {
                    if (to === 'drift-governance') {
                      setDriftDrawerOpen(true)
                      return
                    }
                    navigate(to)
                  }}
                />
              </GlassCard>
            </Reveal>
            <Reveal delay={200} className="ud-dash-span4">
              <GlassCard
                title={<PanelTitle>环境状态</PanelTitle>}
                extra={
                  driftEnabled ? (
                    <a className="ud-panel-extra" onClick={() => navigate('/environments')}>
                      环境管理 →
                    </a>
                  ) : undefined
                }
              >
                <EnvMatrix
                  query={environmentsQuery}
                  drift={driftQuery.data}
                  driftUnavailable={driftQuery.isError}
                  syncVisible={driftEnabled}
                />
              </GlassCard>
            </Reveal>
            <Reveal delay={240} className="ud-dash-span4">
              <GlassCard title={<PanelTitle>失败原因分布</PanelTitle>} extra={<span className="ud-panel-note">近 24h</span>}>
                <FailurePanel query={failureQuery} />
              </GlassCard>
            </Reveal>
            <Reveal delay={280} className="ud-dash-span8">
              <GlassCard title={<PanelTitle>发布时段</PanelTitle>} extra={<HeatExtra heat={heatmapQuery.data} />}>
                <HeatPanel query={heatmapQuery} />
              </GlassCard>
            </Reveal>
            <Reveal delay={320} className="ud-dash-span4">
              <GlassCard
                title={
                  <PanelTitle>
                    交付效能
                    {doraQuery.data?.methodology && (
                      <DoraInfo text={doraQuery.data.methodology} />
                    )}
                  </PanelTitle>
                }
                extra={<span className="ud-panel-note">近 30 天</span>}
              >
                <DoraCard dora={doraQuery.data} overview={overviewQuery.data} />
              </GlassCard>
            </Reveal>
            <Reveal delay={360} className="ud-dash-span12">
              <GlassCard
                title={<PanelTitle>最近部署</PanelTitle>}
                extra={
                  <a className="ud-panel-extra" onClick={() => navigate('/records')}>
                    查看全部 →
                  </a>
                }
              >
                <RecentTable items={activityQuery.data} loading={activityQuery.isLoading} onNavigate={navigate} />
              </GlassCard>
            </Reveal>
          </div>
        </>
      )}

      <DriftDrawer
        open={driftDrawerOpen}
        items={driftQuery.data?.items ?? []}
        unavailableEnvs={driftQuery.data?.unavailable_envs ?? []}
        canBackfill={canBackfill}
        onClose={() => setDriftDrawerOpen(false)}
        onBackfill={openBackfillPreview}
        onAttribution={openDriftAttribution}
      />

      <DriftBackfillDrawer
        preview={backfillPreview}
        loading={backfillLoading}
        committing={backfillCommitting}
        canCommit={canBackfill}
        onClose={() => setBackfillPreview(null)}
        onCommit={commitBackfill}
      />

      <DriftAttributionModal
        result={attribution}
        loading={attributionLoading}
        onClose={() => setAttribution(null)}
      />
    </div>
  )
}

// ============================================================
// 漂移治理 —— 漂移列表抽屉 + 一键回填预览抽屉
// 回填方向恒为「以集群为准回填 Git」，绝不反向 sync（防版本回滚/缩副本/删负载）
// ============================================================
const DRIFT_BACKFILL_ALERT: Record<DriftBackfillPreview['status'], { type: 'success' | 'info' | 'warning' | 'error'; title: string }> = {
  ready: { type: 'success', title: '可以回填：把集群 live 状态反推回 Git values，ArgoCD 将自动收敛' },
  unmanaged: { type: 'warning', title: '非管辖应用' },
  no_change: { type: 'info', title: 'values 已与集群一致' },
  blocked: { type: 'error', title: '已阻断提交' },
  missing_live: { type: 'warning', title: '集群工作负载不存在' },
}

interface DriftDrawerProps {
  open: boolean
  items: DriftItem[]
  unavailableEnvs: string[]
  canBackfill: boolean
  onClose: () => void
  onBackfill: (item: DriftItem) => void
  onAttribution: (item: DriftItem) => void
}

function DriftDrawer({ open, items, unavailableEnvs, canBackfill, onClose, onBackfill, onAttribution }: DriftDrawerProps) {
  const columns: ColumnsType<DriftItem> = [
    { title: '应用', dataIndex: 'application', width: '34%' },
    { title: '环境', dataIndex: 'environment', width: 80 },
    {
      title: '状态',
      dataIndex: 'sync_status',
      width: 100,
      render: (v: string) => <Tag color="orange">{v === 'OutOfSync' ? 'OutOfSync' : v}</Tag>,
    },
    {
      title: '检测时间',
      dataIndex: 'checked_at',
      width: 120,
      render: (v: string) => <RelativeTime value={v} />,
    },
    {
      title: '操作',
      width: 170,
      render: (_, record) =>
        canBackfill ? (
          <Space size={4}>
            <Button size="small" onClick={() => onAttribution(record)}>
              归因
            </Button>
            <Button size="small" type="primary" ghost onClick={() => onBackfill(record)}>
              回填预览
            </Button>
          </Space>
        ) : (
          <Button size="small" onClick={() => onAttribution(record)}>
            归因
          </Button>
        ),
    },
  ]
  return (
    <Drawer open={open} onClose={onClose} width={760} title="GitOps 漂移">
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        {unavailableEnvs.length > 0 && (
          <Alert
            type="warning"
            showIcon
            message={`以下环境检测不可用：${unavailableEnvs.join('、')}`}
            description="这些环境的同步状态未知，未计入统计。"
          />
        )}
        {items.length === 0 ? (
          <EmptyState description="当前没有漂移应用" />
        ) : (
          <Table<DriftItem>
            rowKey={(r) => `${r.environment}|${r.application}`}
            size="small"
            pagination={false}
            columns={columns}
            dataSource={items}
          />
        )}
        <span className="ud-panel-note">
          回填方向恒为「以集群为准回填 Git」：只把 live 状态写回 values，绝不反向 sync，避免版本回滚、缩副本或删除负载。
        </span>
      </Space>
    </Drawer>
  )
}

// ---- 漂移归因弹窗：managedFields 写入者时间线 ----
const DRIFT_MANAGER_META: Record<string, { label: string; color: string }> = {
  argocd: { label: 'ArgoCD 调谐器', color: 'processing' },
  kubectl: { label: 'kubectl', color: 'error' },
  rancher: { label: 'Rancher', color: 'error' },
  system: { label: '系统控制器', color: 'default' },
  other: { label: '其他客户端', color: 'error' },
}

function DriftAttributionModal({
  result,
  loading,
  onClose,
}: {
  result: DriftAttributionResult | null
  loading: boolean
  onClose: () => void
}) {
  return (
    <Modal
      open={!!result || loading}
      onCancel={onClose}
      footer={<Button onClick={onClose}>关闭</Button>}
      width={720}
      title={result ? `漂移归因 · ${result.application}` : '漂移归因'}
    >
      {loading ? (
        <Skeleton active />
      ) : result ? (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          {result.status === 'bypass_suspected' && (
            <Alert
              type="warning"
              showIcon
              message="检测到旁路写入"
              description={
                <>
                  {result.message}
                  {result.suspect && (
                    <div className="ud-panel-note" style={{ marginTop: 4 }}>
                      最近旁路写入：{result.suspect.manager}
                      {result.suspect.time ? ` · ${dayjs(result.suspect.time).format('YYYY-MM-DD HH:mm')}` : ''}
                      {result.suspect.fields?.length ? ` · 改动字段 ${result.suspect.fields.join('、')}` : ''}
                    </div>
                  )}
                </>
              }
            />
          )}
          {result.status === 'argocd_only' && (
            <Alert type="success" showIcon message="未发现旁路写入" description={result.message} />
          )}
          {result.status === 'unknown' && (
            <Alert type="info" showIcon message="无法归因" description={result.message} />
          )}
          <Descriptions
            size="small"
            column={2}
            items={[
              { key: 'ns', label: '命名空间', children: result.namespace || '—' },
              { key: 'app', label: '平台应用', children: result.platform_app || '未登记接管' },
              {
                key: 'owners',
                label: '负责人',
                children: result.owners?.length ? result.owners.join('、') : '—',
              },
            ]}
          />
          <span className="ud-panel-note">写入者时间线（managedFields，最近优先）</span>
          {result.entries.length === 0 ? (
            <span className="ud-panel-note">集群未返回 managedFields，无法展示写入来源</span>
          ) : (
            <Timeline
              items={result.entries.map((e: DriftAttributionEntry) => {
                const meta = DRIFT_MANAGER_META[e.classification] ?? DRIFT_MANAGER_META.other
                return {
                  color: e.classification === 'argocd' ? 'green' : e.classification === 'system' ? 'gray' : 'red',
                  children: (
                    <div>
                      <Space size={6} wrap>
                        <Tag color={meta.color}>{meta.label}</Tag>
                        <code>{e.manager}</code>
                        <span className="ud-panel-note">
                          {e.operation === 'Apply' ? '服务端 Apply' : '更新'}
                          {e.time ? ` · ${dayjs(e.time).format('YYYY-MM-DD HH:mm')}` : ''}
                        </span>
                      </Space>
                      {e.fields?.length ? (
                        <div className="ud-panel-note">{e.fields.slice(0, 8).join('、')}{e.fields.length > 8 ? ` 等 ${e.fields.length} 个字段` : ''}</div>
                      ) : null}
                    </div>
                  ),
                }
              })}
            />
          )}
        </Space>
      ) : null}
    </Modal>
  )
}

interface DriftBackfillDrawerProps {
  preview: DriftBackfillPreview | null
  loading: boolean
  committing: boolean
  canCommit: boolean
  onClose: () => void
  onCommit: () => void
}

function DriftBackfillDrawer({ preview, loading, committing, canCommit, onClose, onCommit }: DriftBackfillDrawerProps) {
  const navigate = useNavigate()
  const alert = preview ? DRIFT_BACKFILL_ALERT[preview.status] : null
  const renderDetails: TakeoverDiffDetail[] = (preview?.render_details ?? []).map((d) => ({
    path: d.path,
    existing: d.existing,
    rendered: d.rendered,
  }))
  return (
    <Drawer
      open={!!preview || loading}
      onClose={onClose}
      width={880}
      title={preview ? `回填预览 · ${preview.application}` : '回填预览'}
      footer={
        <Space style={{ justifyContent: 'flex-end', width: '100%' }}>
          <Button onClick={onClose}>关闭</Button>
          <Button
            type="primary"
            loading={committing}
            disabled={!preview || preview.status !== 'ready' || !canCommit}
            onClick={onCommit}
          >
            提交回填
          </Button>
        </Space>
      }
    >
      {loading && <Skeleton active />}
      {!loading && preview && alert && (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          <Alert type={alert.type} showIcon message={alert.title} description={preview.message} />
          {preview.status === 'no_change' && preview.platform_app_id && (
            <Button
              type="primary"
              ghost
              onClick={() => {
                onClose()
                navigate(`/applications/${preview.platform_app_id}`)
              }}
            >
              前往配置免管字段
            </Button>
          )}
          {preview.render_severity === 'minor' && preview.status === 'ready' && (
            <Alert
              type="warning"
              showIcon
              message="渲染校验存在轻微差异（仅标签/注解类字段），确认后仍可提交"
            />
          )}
          <Descriptions
            size="small"
            column={2}
            items={[
              { key: 'app', label: '平台应用', children: preview.platform_app ?? '—' },
              { key: 'ns', label: '命名空间', children: preview.namespace ?? '—' },
              { key: 'repo', label: '配置仓库', children: preview.repo_url ?? '—', span: 2 },
              { key: 'branch', label: '分支', children: preview.branch ?? '—' },
              { key: 'path', label: 'values 路径', children: preview.values_path ?? '—' },
            ]}
          />
          {preview.status === 'ready' && preview.diff && (
            <>
              <span className="ud-panel-note">values 变更（Git 当前 → 集群反推目标）</span>
              <DiffView diff={preview.diff} details={[]} />
            </>
          )}
          {renderDetails.length > 0 && (
            <>
              <span className="ud-panel-note">
                {preview.status === 'blocked' ? '渲染一致性差异（阻断原因）' : '渲染校验差异明细'}
              </span>
              <DiffView diff="" details={renderDetails} />
            </>
          )}
        </Space>
      )}
    </Drawer>
  )
}

// ============================================================
// 空平台引导 —— 三步上手清单（无应用时的仪表盘骨架）
// ============================================================
const ONBOARD_STEPS = [
  {
    key: 'env',
    title: '连接第一个集群环境',
    desc: '配置 K8s 集群访问，为后续部署提供目标环境',
    cta: '环境管理',
    to: '/environments',
  },
  {
    key: 'app',
    title: '注册第一个应用',
    desc: '接入 Git 仓库与构建配置，纳管应用全生命周期',
    cta: '创建应用',
    to: '/applications',
  },
  {
    key: 'deploy',
    title: '发起第一次部署',
    desc: '选择镜像与目标环境，跑通从代码到集群的发布闭环',
    cta: '部署控制台',
    to: '/deployments',
  },
] as const

function OnboardingGuide({
  hasEnv,
  onNavigate,
}: {
  hasEnv: boolean
  onNavigate: (to: string) => void
}) {
  const doneMap: Record<string, boolean> = { env: hasEnv, app: false, deploy: false }
  const doneCount = Object.values(doneMap).filter(Boolean).length
  return (
    <div className="ud-onboard">
      <div className="ud-onboard-head">
        <div>
          <h2>开始使用 UniDeploy</h2>
          <p>按以下三步打通交付链路，完成后这里会呈现完整的发布大盘。</p>
        </div>
        <span className="ud-onboard-progress">{doneCount}/3 已完成</span>
      </div>
      <div className="ud-onboard-steps">
        {ONBOARD_STEPS.map((s, i) => {
          const done = doneMap[s.key]
          return (
            <button
              key={s.key}
              type="button"
              className={`ud-onboard-step${done ? ' is-done' : ''}`}
              onClick={() => onNavigate(s.to)}
            >
              <span className="ud-onboard-index" aria-hidden="true">
                {done ? <CheckCircleOutlined /> : i + 1}
              </span>
              <span className="ud-onboard-copy">
                <strong>{s.title}</strong>
                <small>{s.desc}</small>
              </span>
              <span className="ud-onboard-cta">
                {s.cta}
                <ArrowRightOutlined />
              </span>
            </button>
          )
        })}
      </div>
    </div>
  )
}

// ============================================================
// 顶部 statline：今日节奏 4 格（构建/部署/平均构建/进行中）
// ============================================================
function StatLine({
  overview,
  runningCount,
}: {
  overview?: DashboardOverview
  runningCount?: number
}) {
  const buildDelta = overview ? overview.total_builds_today - overview.builds_yesterday : null
  const deployDelta = overview
    ? overview.total_deployments_today - overview.deployments_yesterday
    : null
  const deltaText = (d: number | null) => {
    if (d === null || !overview) return '较昨日 —'
    if (overview.builds_yesterday === 0 && overview.deployments_yesterday === 0 && d === 0)
      return '较昨日 —'
    return d >= 0 ? `较昨日 +${d}` : `较昨日 ${d}`
  }
  return (
    <div className="ud-statline">
      <div>
        <b>{overview ? overview.total_builds_today : '--'}</b>今日构建
        <em>{deltaText(buildDelta)}</em>
      </div>
      <div>
        <b>{overview ? overview.total_deployments_today : '--'}</b>今日部署
        <em>{deltaText(deployDelta)}</em>
      </div>
      <div>
        <b>{overview?.avg_build_duration != null ? formatDuration(overview.avg_build_duration) : '--'}</b>平均构建
        <em>近 30 天</em>
      </div>
      <div>
        <b className="is-ok">{runningCount != null ? runningCount : '--'}</b>进行中
        <em>部署实时</em>
      </div>
    </div>
  )
}

function PanelTitle({ children }: { children: React.ReactNode }) {
  return <span className="ud-panel-title">{children}</span>
}

function DoraInfo({ text }: { text: string }) {
  return (
    <span className="ud-dora-info" title={text}>
      <InfoCircleOutlined />
    </span>
  )
}

// ============================================================
// 交付健康度：四维加权分（30d 窗口）+ 上一周期对比
// ============================================================
function gradeTone(grade: string): PillTone | undefined {
  switch (grade) {
    case '优秀':
      return 'success'
    case '良好':
      return 'running'
    case '中等':
      return 'warning'
    case '需关注':
      return 'error'
    default:
      return undefined
  }
}

function dimTone(v: number): 'ok' | 'warn' | 'bad' {
  if (v >= 90) return 'ok'
  if (v >= 70) return 'warn'
  return 'bad'
}

function HealthExtra({ health }: { health?: DashboardHealth }) {
  void health
  return <span className="ud-panel-note">近 30 天 · 综合 4 个维度</span>
}

function HealthPanel({ query, loading }: { query: { data?: DashboardHealth; isError: boolean }; loading: boolean }) {
  const health = query.data
  if (loading && !health) return <Skeleton active paragraph={{ rows: 5 }} />
  if (query.isError || !health) {
    return <EmptyState description="健康度数据加载失败，稍后自动重试" />
  }

  const dims = health.dimensions
  const weakest = dims
    .filter((d): d is HealthDimension & { value: number } => d.value != null)
    .sort((a, b) => a.value - b.value)[0]
  const allClean = !weakest || weakest.value >= 90
  const note = allClean
    ? '各维度均衡，无待处理风险，可安排下一次发布窗口'
    : `${weakest.label}偏低${weakest.detail ? `（${weakest.detail}）` : ''}，建议先处理该项再安排发布`
  const noteTone = allClean ? 'clean' : 'warn'

  // 环形仪表： circumference = 2πr，r=40；描边固定绿→蓝渐变（原型拍板，不随评级变色）
  const C = 2 * Math.PI * 40
  const ratio = health.score == null ? 0 : Math.min(100, Math.max(0, health.score)) / 100
  let delta: { text: string; tone: 'ok' | 'bad' } | null = null
  if (health.score != null && health.prev_score != null) {
    const d = Math.round((health.score - health.prev_score) * 10) / 10
    delta = { text: d >= 0 ? `+${d}` : `${d}`, tone: d >= 0 ? 'ok' : 'bad' }
  }

  return (
    <div className="ud-health">
      <div className="ud-health-body">
        <div className="ud-health-scorecol">
          <div className="ud-health-gauge" role="img" aria-label={`交付健康分 ${health.score ?? '无样本'}，评级 ${health.grade || '无'}`}>
            <svg viewBox="0 0 100 100">
              <defs>
                <linearGradient id="ud-health-grad" x1="0" y1="0" x2="1" y2="1">
                  <stop offset="0%" stopColor="var(--ud-success)" />
                  <stop offset="100%" stopColor="var(--ud-primary)" />
                </linearGradient>
              </defs>
              <circle className="ud-health-track" cx="50" cy="50" r="40" />
              <circle
                className="ud-health-arc"
                cx="50"
                cy="50"
                r="40"
                stroke={health.score == null ? 'var(--ud-border-strong)' : 'url(#ud-health-grad)'}
                strokeDasharray={`${C * ratio} ${C}`}
              />
            </svg>
            <div className="ud-health-gauge-inner">
              <span className="ud-health-score">
                {health.score != null ? Math.round(health.score) : '—'}
              </span>
              <span className="ud-health-total">/ 100</span>
            </div>
          </div>
          {health.grade ? (
            <span className={`ud-grade-pill ud-grade-${gradeTone(health.grade)}`}>{health.grade}</span>
          ) : (
            <span className="ud-grade-pill ud-grade-none">无样本</span>
          )}
          {delta && (
            <small className={`ud-health-delta is-${delta.tone}`}>较上一周期 <b>{delta.text}</b></small>
          )}
        </div>
        <ul className="ud-health-dims">
          {dims.map((d) => (
            <li key={d.key} className="ud-health-dim">
              <div className="ud-health-dim-l">
                <span className="ud-health-dim-lb" title={d.detail}>
                  {d.label}
                  {d.detail ? <em className="ud-health-dim-detail">{d.detail}</em> : null}
                  {d.value != null && d.sample != null && d.sample > 0 && d.sample < 5 ? (
                    <em className="ud-health-dim-detail">样本不足，不计入总分</em>
                  ) : null}
                </span>
                <b className="ud-health-dim-val">
                  {d.value != null ? `${Math.round(d.value)}%` : '—'}
                </b>
              </div>
              <span className="ud-health-dim-track">
                <i
                  className={`ud-health-dim-bar is-${d.value == null ? 'none' : dimTone(d.value)}`}
                  style={{ width: `${d.value == null ? 0 : Math.min(100, Math.max(4, d.value))}%` }}
                />
              </span>
            </li>
          ))}
        </ul>
      </div>
      <div className={`ud-health-note is-${noteTone}`}>
        {allClean ? <CheckCircleOutlined /> : <InfoCircleOutlined />}
        <span>{note}</span>
      </div>
    </div>
  )
}

// ============================================================
// 交付趋势：14 天细柱（部署/构建）+ 失败散点（DORA daily），支持 每日/每周
// ============================================================
function TrendLegend() {
  // 原型拍板：图例在卡头右侧，构建=蓝 / 部署=绿 / 失败=红点
  return (
    <span className="ud-trend-legend">
      <span><i className="is-build" />构建</span>
      <span><i className="is-deploy" />部署</span>
      <span><i className="is-fail" />失败</span>
    </span>
  )
}

function aggregateWeekly(points: TrendPoint[]): TrendPoint[] {
  const weeks = new Map<string, number>()
  for (const p of points) {
    const d = dayjs(p.date)
    // ISO 周：以周一为一周起点
    const weekStart = d.subtract((d.day() + 6) % 7, 'day').format('YYYY-MM-DD')
    weeks.set(weekStart, (weeks.get(weekStart) ?? 0) + p.count)
  }
  return [...weeks.entries()]
    .sort(([a], [b]) => (a < b ? -1 : 1))
    .map(([date, count]) => ({ date, count }))
}

function TrendCard({
  trendsQuery,
  dora,
}: {
  trendsQuery: { data?: DashboardTrends; isError: boolean }
  dora?: DoraSummary
}) {
  const mode = useThemeStore((s) => s.resolvedMode)
  const theme: ChartThemeMode = mode === 'dark' ? 'dark' : 'light'
  const palette = chartTheme[theme]
  const [grain, setGrain] = useState<'daily' | 'weekly'>('daily')
  const chartRef = useRef<HTMLDivElement | null>(null)
  const chartIns = useRef<ReturnType<typeof echarts.init> | null>(null)

  const data = trendsQuery.data
  // 失败红点与柱状图共用同一套日期轴：周视图下失败也按周聚合，
  // 否则按日键查询周起始日恒为空，红点全部丢失
  const failuresByDate = useMemo(() => {
    const daily = (dora?.daily ?? []).map((d) => ({ date: d.date, count: d.failures }))
    const points = grain === 'weekly' ? aggregateWeekly(daily) : daily
    return new Map(points.map((p) => [p.date, p.count]))
  }, [dora, grain])

  useEffect(() => {
    const el = chartRef.current
    if (!el) return
    chartIns.current = echarts.init(el, theme)
    let raf = 0
    const onResize = () => {
      cancelAnimationFrame(raf)
      raf = requestAnimationFrame(() => chartIns.current?.resize())
    }
    window.addEventListener('resize', onResize)
    // S8：同时监听容器宽度变化（侧栏折叠、1440↔1280 切换），防止 canvas 滞留旧宽度撑破卡片
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(onResize) : null
    ro?.observe(el)
    return () => {
      cancelAnimationFrame(raf)
      window.removeEventListener('resize', onResize)
      ro?.disconnect()
      chartIns.current?.dispose()
      chartIns.current = null
    }
  }, [theme])

  useEffect(() => {
    if (!chartIns.current) return
    const deployments = data?.deployments ?? []
    const builds = data?.builds ?? []
    const depSeries = grain === 'weekly' ? aggregateWeekly(deployments) : deployments
    const bldSeries = grain === 'weekly' ? aggregateWeekly(builds) : builds
    // x 轴取部署/构建日期的并集：失败可能发生在只有构建、没有部署的日期，
    // 只按部署日期建轴会丢失败红点
    const dateSet = new Set<string>([...depSeries.map((p) => p.date), ...bldSeries.map((p) => p.date)])
    const dates = [...dateSet].sort((a, b) => (a < b ? -1 : 1))
    const depByDate = new Map(depSeries.map((p) => [p.date, p.count]))
    const bldByDate = new Map(bldSeries.map((p) => [p.date, p.count]))
    const labels = dates.map((d) => dayjs(d).format('MM-DD'))
    const depCounts = dates.map((d) => depByDate.get(d) ?? 0)
    const bldCounts = dates.map((d) => bldByDate.get(d) ?? 0)
    const maxBar = Math.max(1, ...depCounts, ...bldCounts)
    const failPoints = dates
      .map((d, i) => {
        const f = failuresByDate.get(d) ?? 0
        const top = Math.max(depCounts[i], bldCounts[i])
        return f > 0 ? [i, top + maxBar * 0.12 + 0.3] as [number, number] : null
      })
      .filter((v): v is [number, number] => v != null)

    chartIns.current.setOption({
      animation: false,
      grid: { left: 36, right: 12, top: 16, bottom: 24 },
      tooltip: { trigger: 'axis' },
      xAxis: {
        type: 'category',
        data: labels,
        axisLine: { lineStyle: { color: palette.splitLine } },
        axisTick: { show: false },
        axisLabel: { color: palette.axisLabel, fontSize: 10.5 },
      },
      yAxis: {
        type: 'value',
        minInterval: 1,
        axisLabel: { color: palette.axisLabel, fontSize: 10.5 },
        splitLine: { lineStyle: { color: palette.splitLine } },
      },
      series: [
        {
          name: '构建',
          type: 'bar',
          data: bldCounts,
          barWidth: grain === 'weekly' ? 18 : 13,
          itemStyle: { color: palette.series[0], borderRadius: [3, 3, 0, 0] },
        },
        {
          name: '部署',
          type: 'bar',
          data: depCounts,
          barWidth: grain === 'weekly' ? 18 : 13,
          itemStyle: { color: palette.series[1], borderRadius: [3, 3, 0, 0] },
        },
        {
          name: '失败',
          type: 'scatter',
          data: failPoints,
          symbolSize: 7,
          itemStyle: { color: palette.series[3] },
          tooltip: { show: true },
        },
      ],
    })
  }, [data, grain, theme, palette, failuresByDate])

  const empty = !data || (data.deployments.length === 0 && data.builds.length === 0)
  const sumB = (data?.builds ?? []).reduce((a, p) => a + p.count, 0)
  const sumD = (data?.deployments ?? []).reduce((a, p) => a + p.count, 0)
  const sumF = (dora?.daily ?? []).reduce((a, d) => a + d.failures, 0)
  return (
    <div className="ud-trend-chart">
      <div className="ud-trend-toolbar">
        <Segmented
          size="small"
          value={grain}
          onChange={(v) => setGrain(v as 'daily' | 'weekly')}
          options={[
            { label: '每日', value: 'daily' },
            { label: '每周', value: 'weekly' },
          ]}
        />
        <span className="ud-panel-note">构建 {sumB} · 部署 {sumD} · 失败 {sumF}</span>
      </div>
      <div ref={chartRef} style={{ width: '100%', flex: 1, minHeight: 220 }} />
      {empty && (
        <div className="ud-trend-empty">
          <span className="ud-trend-empty-ic">📊</span>
          <span className="ud-trend-empty-t">暂无趋势数据</span>
          <span className="ud-trend-empty-s">发起一次构建或部署后自动生成</span>
        </div>
      )}
      {trendsQuery.isError && (
        <div className="ud-trend-empty">
          <span className="ud-trend-empty-t">趋势数据加载失败</span>
        </div>
      )}
    </div>
  )
}

// ============================================================
// 需要你处理：跨域待办队列（审批/环境异常/漂移/失败），按优先级排序
// ============================================================
interface QueueItem {
  key: string
  title: string
  sub: string
  count: number
  hot?: boolean
  to: string
}

function buildQueue(
  envs: EnvironmentHealth[],
  failure?: FailureReasonsResult,
  drift?: { total_apps: number; drift_apps: number; items: { environment: string }[] },
  pendingList?: { total: number; items: DeploymentRecord[] },
  canViewApprovals?: boolean,
): QueueItem[] {
  const items: QueueItem[] = []

  if (canViewApprovals && pendingList && pendingList.total > 0) {
    const earliest = [...pendingList.items].sort(
      (a, b) => new Date(a.created_at).getTime() - new Date(b.created_at).getTime(),
    )[0]
    let sub = '等待人工裁决'
    if (earliest) {
      const remainingMs = new Date(earliest.created_at).getTime() + APPROVAL_SLA_MS - Date.now()
      if (remainingMs <= 0) {
        sub = `${earliest.application?.name ?? ''} · 已超 SLA`
      } else {
        const mins = Math.floor(remainingMs / 60000)
        sub = `${earliest.application?.name ?? ''} · 最早剩余 ${mins >= 60 ? `${Math.floor(mins / 60)}h` : ''}${mins % 60}m`
      }
    }
    items.push({
      key: 'approvals',
      title: '待审批部署',
      sub,
      count: pendingList.total,
      hot: !!earliest && new Date(earliest.created_at).getTime() + APPROVAL_SLA_MS - Date.now() < 3600_000,
      to: '/deployments/pending-approvals',
    })
  }

  const badEnvs = envs.filter((e) => e.cluster_status === 'unhealthy')
  if (badEnvs.length > 0) {
    items.push({
      key: 'envs',
      title: '环境异常',
      sub: badEnvs.map((e) => e.environment).join('、'),
      count: badEnvs.length,
      hot: true,
      to: '/environments',
    })
  }

  if (drift && drift.drift_apps > 0) {
    const envNames = [...new Set(drift.items.map((i) => i.environment))].join('、')
    items.push({
      key: 'drift',
      title: 'GitOps 漂移',
      sub: `${envNames} · 与期望配置不一致`,
      count: drift.drift_apps,
      to: 'drift-governance',
    })
  }

  if (failure && failure.total > 0) {
    items.push({
      key: 'failures',
      title: '构建 / 部署失败',
      sub: failure.items[0] ? failure.items[0].reason : '近 24h 多次失败',
      count: failure.total,
      to: '/records',
    })
  }
  return items
}

function QueueExtra({ queue }: { queue: QueueItem[] }) {
  const hot = queue.filter((q) => q.hot).reduce((a, q) => a + q.count, 0)
  if (queue.length === 0) return <span className="ud-panel-note">全部清空</span>
  return (
    <span className="ud-queue-extra">
      <span className="ud-panel-note">{queue.reduce((a, q) => a + q.count, 0)} 项</span>
      {hot > 0 && (
        <span className="ud-queue-hotpill"><i className="ud-queue-hotdot" />{hot} 项紧急</span>
      )}
    </span>
  )
}

function QueueCard({ queue, onNavigate }: { queue: QueueItem[]; onNavigate: (to: string) => void }) {
  if (queue.length === 0) {
    return (
      <div className="ud-queue">
        <EmptyState description="没有待审批、异常环境、配置漂移或近 24h 失败"
        />
      </div>
    )
  }
  return (
    <ul className="ud-queue">
      {queue.map((q) => (
        <li key={q.key}>
          <button
            type="button"
            className={`ud-queue-item${q.hot ? ' is-hot' : ''}`}
            onClick={() => onNavigate(q.to)}
          >
            <i className="ud-queue-bar" aria-hidden="true" />
            <span className="ud-queue-copy">
              <span className="ud-queue-title">
                {q.title}
                {q.hot && <em className="ud-queue-hot">紧急</em>}
              </span>
              <span className="ud-queue-sub">{q.sub}</span>
            </span>
            <span className="ud-queue-count">{q.count}</span>
            <span className="ud-queue-go" aria-hidden="true">›</span>
          </button>
        </li>
      ))}
      <li className="ud-queue-foot">
        按优先级排序，处理后自动消失
        <span className="ud-queue-foot-sp" />
        <a className="ud-panel-extra" onClick={() => onNavigate('/deployments/pending-approvals')}>
          全部处理 →
        </a>
      </li>
    </ul>
  )
}

// ============================================================
// 环境状态：行式矩阵（pods / 近 24h 成功率 / GitOps 同步态）
// ============================================================
function EnvMatrix({
  query,
  drift,
  driftUnavailable,
  syncVisible,
}: {
  query: { data?: EnvironmentHealth[]; isLoading: boolean; isError: boolean }
  drift?: { total_apps: number; drift_apps: number; unavailable_envs?: string[]; items: { environment: string }[] }
  /** drift 查询本身失败：所有环境同步态均为未知，不得默认「已同步」 */
  driftUnavailable?: boolean
  syncVisible: boolean
}) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  const envs = query.data ?? []
  if (query.isError || envs.length === 0) {
    return <EmptyState description="连接集群环境后此处展示各环境运行态" />
  }
  const driftEnvs = new Set((drift?.items ?? []).map((i) => i.environment))
  const unavailableEnvs = new Set(drift?.unavailable_envs ?? [])
  const syncStateOf = (env: string): 'sync' | 'drift' | 'unknown' => {
    if (driftUnavailable || unavailableEnvs.has(env)) return 'unknown'
    return driftEnvs.has(env) ? 'drift' : 'sync'
  }
  const syncText = { sync: '已同步', drift: '待同步', unknown: '未知' } as const
  return (
    <div className="ud-envmat">
      <div className="ud-envmat-head" aria-hidden="true">
        <span>环境</span>
        <span>Pods</span>
        <span>成功率</span>
        {syncVisible && <span>同步</span>}
      </div>
      {envs.map((e) => {
        const ok = e.cluster_status === 'healthy'
        const sync = syncStateOf(e.environment)
        return (
          <div key={e.environment} className="ud-envmat-row">
            <span className="ud-envmat-name">
              <span className={`ud-envmat-pill is-${ok ? 'ok' : 'bad'}`}>
                <i aria-hidden="true" />{ok ? '健康' : '异常'}
              </span>
              <span className="ud-envmat-envname">{e.environment}</span>
            </span>
            <span className="ud-envmat-num">
              {e.total_pods} <small>Pods</small>
            </span>
            <span className="ud-envmat-rate">
              <span className="ud-envmat-track">
                <i
                  className="ud-envmat-bar"
                  style={{
                    width: `${e.deployment_success_rate == null ? 0 : Math.min(100, e.deployment_success_rate)}%`,
                  }}
                />
              </span>
              <em>
                {e.deployment_success_rate != null ? `${Math.round(e.deployment_success_rate)}%` : '—'}
              </em>
            </span>
            {syncVisible && (
              <span className={`ud-sync-pill is-${sync}`} title={sync === 'unknown' ? 'GitOps 漂移检测不可用' : undefined}>
                {syncText[sync]}
              </span>
            )}
          </div>
        )
      })}
      <div className="ud-envmat-foot">成功率口径：近 24 小时终态部署（成功 /(成功+失败+回滚+中止)），无样本显示 —</div>
    </div>
  )
}

// ============================================================
// 失败原因分布：归一化合并后的 top 原因
// ============================================================
function FailurePanel({ query }: { query: { data?: FailureReasonsResult; isLoading: boolean; isError: boolean } }) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  const result = query.data
  if (query.isError || !result || result.total === 0) {
    return (
      <div className="ud-faildist">
        <EmptyState description="构建与部署运行平稳" />
      </div>
    )
  }
  const max = Math.max(...result.items.map((i) => i.count), 1)
  return (
    <div className="ud-faildist">
      <div className="ud-faildist-total">
        近 {result.window_hours}h 共 <b>{result.total}</b> 次失败
      </div>
      <ul>
        {result.items.map((it) => (
          <li key={it.reason} className="ud-faildist-item">
            <span className="ud-faildist-l">
              <span className="ud-faildist-reason" title={it.reason}>
                {it.reason}
              </span>
              <span className="ud-faildist-track">
                <i style={{ width: `${Math.max(6, (it.count / max) * 100)}%` }} />
              </span>
            </span>
            <span className="ud-faildist-count">
              {it.count} <small>次</small>
            </span>
          </li>
        ))}
      </ul>
    </div>
  )
}

// ============================================================
// 发布时段热力图：4h × 星期分桶（UTC 口径与趋势图一致）
// ============================================================
const DOW_LABELS = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'] // 列序：周一为首
// 后端分桶为 UTC（bucket 0-5 = UTC 00-04/04-08/…）；展示一律换算本地时区（拍板：本地表述）
const hh = (h: number) => String(((h % 24) + 24) % 24).padStart(2, '0')
function localBucketLabels(): string[] {
  const off = -new Date().getTimezoneOffset() / 60
  return [0, 1, 2, 3, 4, 5].map((b) => {
    const start = (b * 4 + off) % 24
    return `${hh(start)}–${hh(start + 4)}`
  })
}

function HeatExtra({ heat }: { heat?: HeatmapResult }) {
  if (!heat || heat.cells.length === 0) return <span className="ud-panel-note">近 14 天</span>
  const top = heat.cells.reduce((a, b) => (b.count > a.count ? b : a))
  const col = (top.dow + 6) % 7
  const bucketLabels = localBucketLabels()
  return (
    <span className="ud-panel-note">
      近 14 天 · 最集中 {DOW_LABELS[col]} {bucketLabels[top.bucket]}
    </span>
  )
}

function HeatPanel({ query }: { query: { data?: HeatmapResult; isLoading: boolean; isError: boolean } }) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  const heat = query.data
  if (query.isError || !heat) {
    return <EmptyState description="发布时段数据加载失败，稍后自动重试" />
  }
  const grid = new Map<string, number>()
  let total = 0
  for (const c of heat.cells as HeatCell[]) {
    grid.set(`${c.bucket}-${(c.dow + 6) % 7}`, c.count)
    total += c.count
  }
  const max = Math.max(...grid.values(), 0)
  const bucketLabels = localBucketLabels()
  const level = (v: number) => {
    if (v <= 0) return 0
    const r = v / Math.max(max, 1)
    if (r > 0.75) return 4
    if (r > 0.5) return 3
    if (r > 0.25) return 2
    return 1
  }
  return (
    <div className="ud-heat" role="img" aria-label="近 14 天发布时段热力图">
      <div className="ud-heat-grid">
        <div className="ud-heat-corner" />
        {DOW_LABELS.map((d) => (
          <span key={d} className="ud-heat-col-lb">
            {d}
          </span>
        ))}
        {bucketLabels.map((label, bucket) => (
          <Fragment key={label}>
            <span className="ud-heat-row-lb">{label}</span>
            {DOW_LABELS.map((d, col) => {
              const v = grid.get(`${bucket}-${col}`) ?? 0
              return (
                <span
                  key={d}
                  className={`ud-heat-cell is-l${level(v)}`}
                  title={`${DOW_LABELS[col]} ${label} · ${v} 次`}
                />
              )
            })}
          </Fragment>
        ))}
      </div>
      <div className="ud-heat-foot">
        <span>
          {total > 0
            ? `近 ${heat.days} 天 ${total} 次部署 · 单桶最高 ${max} 次`
            : `近 ${heat.days} 天暂无部署`}
        </span>
        <span className="ud-heat-scale" aria-hidden="true">
          少
          <i className="is-l0" />
          <i className="is-l1" />
          <i className="is-l2" />
          <i className="is-l3" />
          <i className="is-l4" />
          多
        </span>
      </div>
    </div>
  )
}

// ============================================================
// 交付效能：DORA 4 盒（部署频率/前置时间/变更失败率/平均部署耗时）
// ============================================================
function doraGrade(
  kind: 'freq' | 'lead' | 'cfr' | 'mttr',
  value: number,
  sample?: number,
): { label: string; cls: string } | null {
  if (kind === 'cfr' && (sample ?? 0) < CFR_MIN_SAMPLE) return null
  if (kind === 'lead' && (sample ?? 0) < LEAD_MIN_SAMPLE) return null
  switch (kind) {
    case 'freq':
      // 精英 ≥1 次/天；良好 ≥1 次/周；其余按月级
      if (value >= 1) return { label: '精英', cls: 'elite' }
      if (value >= 1 / 7) return { label: '高效', cls: 'high' }
      if (value >= 1 / 30) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    case 'lead': {
      const h = value / 3600
      if (h < 1) return { label: '精英', cls: 'elite' }
      if (h < 24) return { label: '高效', cls: 'high' }
      if (h < 168) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    }
    case 'cfr':
      if (value <= 0.05) return { label: '精英', cls: 'elite' }
      if (value <= 0.1) return { label: '高效', cls: 'high' }
      if (value <= 0.2) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    case 'mttr': {
      const h = value / 3600
      if (h < 1) return { label: '精英', cls: 'elite' }
      if (h < 24) return { label: '高效', cls: 'high' }
      if (h < 168) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    }
  }
}

// 平均部署耗时无 DORA 标准档位，按平台口径划分展示档
function durationGrade(seconds: number): { label: string; cls: string } {
  if (seconds < 180) return { label: '精英', cls: 'elite' }
  if (seconds < 600) return { label: '高效', cls: 'high' }
  if (seconds < 1800) return { label: '中等', cls: 'medium' }
  return { label: '待改进', cls: 'low' }
}

function DoraCard({ dora, overview }: { dora?: DoraSummary; overview?: DashboardOverview }) {
  if (!dora) return <Skeleton active paragraph={{ rows: 4 }} />
  const freq = doraGrade('freq', dora.deployment_frequency)
  const lead =
    dora.lead_time_seconds != null
      ? doraGrade('lead', dora.lead_time_seconds, (dora.daily ?? []).reduce((a, d) => a + d.deployments + d.failures, 0))
      : null
  const cfr = dora.change_failure_rate != null ? doraGrade('cfr', dora.change_failure_rate) : null
  // 样本量 = 变更总数（部署+失败），失败率按总变更计——只累加 failures 会把
  // 「失败极少」误判成样本不足（显示 — 却挂评级徽章）
  const cfrSample = (dora.daily ?? []).reduce((a, d) => a + d.deployments + d.failures, 0)
  const cfrGraded = cfrSample >= CFR_MIN_SAMPLE ? cfr : null
  const avgDur = overview?.avg_deployment_duration ?? null

  const cells = [
    {
      label: '部署频率',
      // 展示口径与目标行一致（次/周）；评级仍按 次/天 阈值计算
      value: dora.deployment_frequency != null ? (dora.deployment_frequency * 7).toFixed(1) : '—',
      unit: '次/周',
      grade: freq,
      target: '目标 ≥ 2 次/周',
    },
    {
      label: '变更前置时间',
      value: dora.lead_time_seconds != null ? formatDuration(dora.lead_time_seconds) : '—',
      unit: '',
      grade: lead,
      target: '目标 < 1 天',
    },
    {
      label: '变更失败率',
      value: dora.change_failure_rate != null && cfrSample >= CFR_MIN_SAMPLE
        ? `${(dora.change_failure_rate * 100).toFixed(1)}`
        : '—',
      unit: '%',
      grade: cfrGraded,
      target: '目标 ≤ 15%',
      alert: cfrSample >= CFR_MIN_SAMPLE && dora.change_failure_rate != null && dora.change_failure_rate > FAILURE_RATE_ALERT,
    },
    {
      label: '平均部署耗时',
      value: avgDur != null ? formatDuration(avgDur) : '—',
      unit: '',
      grade: avgDur != null ? durationGrade(avgDur) : null,
      target: '目标 < 10 分钟',
    },
  ]
  const onTarget =
    dora.deployment_frequency != null && dora.deployment_frequency >= 2 / 7
  return (
    <div className="ud-doragrid">
      {cells.map((c) => (
        <div key={c.label} className={`ud-doragrid-cell${c.alert ? ' is-alert' : ''}`}>
          <span className="ud-doragrid-top">
            <span className="ud-doragrid-lb">{c.label}</span>
            {c.grade && <span className={`ud-dora-grade ud-dora-grade-${c.grade.cls}`}>{c.grade.label}</span>}
          </span>
          <span className="ud-doragrid-valrow">
            <b className="ud-doragrid-val">{c.value}</b>
            {c.unit && c.value !== '—' && <em className="ud-doragrid-unit">{c.unit}</em>}
          </span>
          <span className="ud-doragrid-target">{c.target}</span>
        </div>
      ))}
      <div className="ud-doragrid-foot">
        {onTarget ? <CheckCircleOutlined /> : <InfoCircleOutlined />}
        <span>部署频率目标 ≥ 2 次/周 · {onTarget ? '已达标' : '未达标'}</span>
      </div>
    </div>
  )
}

// ============================================================
// 最近部署：活动流筛选出部署行（最新 8 条）
// ============================================================
function RecentTable({
  items,
  loading,
  onNavigate,
}: {
  items?: DashboardActivity[]
  loading: boolean
  onNavigate: (to: string) => void
}) {
  if (loading && !items) return <Skeleton active paragraph={{ rows: 4 }} />
  const deployments = (items ?? [])
    .filter((a) => a.type === 'deployment')
    .slice(0, 8)
  if (deployments.length === 0) {
    return <EmptyState description="发起一次部署后此处展示最近发布" />
  }
  return (
    <div className="ud-recent" style={{ overflowX: 'auto' }}>
      <table className="ud-recent-table">
        <thead>
          <tr>
            <th>应用</th>
            <th>环境</th>
            <th>流水线</th>
            <th>状态</th>
            <th>镜像</th>
            <th>耗时</th>
            <th>操作人</th>
            <th className="ud-recent-time-h">时间</th>
          </tr>
        </thead>
        <tbody>
          {deployments.map((a) => {
            const meta = ACTIVITY_STATUS_META[a.status as keyof typeof ACTIVITY_STATUS_META]
            return (
              <tr
                key={a.id}
                className="ud-recent-row"
                onClick={() => a.detail_url && onNavigate(a.detail_url)}
              >
                <td>
                  <span className="ud-recent-app">
                    <i className="ud-recent-avatar" aria-hidden="true">
                      {a.application_name.slice(0, 2)}
                    </i>
                    {a.application_name}
                  </span>
                </td>
                <td>{a.environment ?? '—'}</td>
                <td className="ud-recent-mono">{a.pipeline_name ?? '—'}</td>
                <td>
                  <StatusPill tone={meta?.tone}>{meta?.text ?? a.status}</StatusPill>
                </td>
                <td>
                  <code className="ud-recent-mono">{a.image_tag ?? '—'}</code>
                </td>
                <td className="ud-recent-num">
                  {a.duration_seconds != null ? formatDuration(a.duration_seconds) : '—'}
                </td>
                <td>{a.operator ?? '—'}</td>
                <td className="ud-recent-num ud-recent-time">
                  <RelativeTime value={a.created_at} />
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

