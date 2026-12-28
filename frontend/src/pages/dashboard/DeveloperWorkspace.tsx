import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import {
  CheckCircleOutlined,
  RightOutlined,
  RocketOutlined,
} from '@ant-design/icons'
import { Button, Typography } from 'antd'
import { listApplications } from '../../api/applications'
import { listDeployments } from '../../api/deployments'
import { PERM, hasPerm } from '../../auth/permissions'
import GlassCard from '../../components/ui/GlassCard'
import QueryState from '../../components/ui/QueryState'
import RelativeTime from '../../components/ui/RelativeTime'
import StatusPill from '../../components/ui/StatusPill'
import { useAuthStore } from '../../stores/authStore'
import type { DashboardActivity } from '../../types/dashboard'
import type { Application } from '../../types/application'
import { PanelTitle } from './HealthTrend'
import { RecentTable } from './HeatDoraRecent'
import type { ActivityFilter } from './HeatDoraRecent'
import { avatarBucket } from './utils'

interface DeveloperWorkspaceProps {
  activityItems?: DashboardActivity[]
  activityLoading?: boolean
  activityError?: boolean
  onRetryActivity?: () => void
  pendingApprovalsCount: number
  canViewApprovals: boolean
}

function appHealthSummary(app: Application): { tone: 'success' | 'error' | 'neutral'; text: string } {
  const status = app.runtime_status?.status
  if (status === 'healthy') return { tone: 'success', text: '健康' }
  if (status === 'unhealthy') return { tone: 'error', text: '异常' }
  return { tone: 'neutral', text: '未部署' }
}

export default function DeveloperWorkspace({
  activityItems = [],
  activityLoading = false,
  activityError = false,
  onRetryActivity,
  pendingApprovalsCount,
  canViewApprovals,
}: DeveloperWorkspaceProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const [activityFilter, setActivityFilter] = useState<ActivityFilter>('all')

  const appsQuery = useQuery({
    queryKey: ['workspace-my-apps'],
    queryFn: () => listApplications({ page: 1, page_size: 20, with_runtime: true }),
    refetchInterval: 60000,
    refetchIntervalInBackground: false,
  })

  const runningDeploysQuery = useQuery({
    queryKey: ['workspace-running-deploys'],
    queryFn: () => listDeployments({ status: 'running', page: 1, page_size: 5 }),
    refetchInterval: 30000,
    refetchIntervalInBackground: false,
  })

  const allApps = useMemo(() => appsQuery.data?.items ?? [], [appsQuery.data?.items])
  const displayedApps = useMemo(() => allApps.slice(0, 6), [allApps])
  const healthyAppsCount = useMemo(
    () => allApps.filter((a) => a.runtime_status?.status === 'healthy').length,
    [allApps],
  )

  const runningItems = runningDeploysQuery.data?.items ?? []
  const runningTotal = runningDeploysQuery.data?.total ?? runningItems.length
  const recentSlice = useMemo(() => activityItems.slice(0, 8), [activityItems])
  const failedRecentCount = useMemo(
    () => recentSlice.filter((a) => a.status === 'failed' || a.status === 'error').length,
    [recentSlice],
  )

  const filterOpts: { key: ActivityFilter; label: string; isFail?: boolean }[] = [
    { key: 'all', label: '全部' },
    { key: 'deployment', label: '部署' },
    { key: 'build', label: '构建' },
    {
      key: 'failed',
      label: failedRecentCount > 0 ? `仅失败 (${failedRecentCount})` : '仅失败',
      isFail: true,
    },
  ]

  return (
    <div className="ud-ws-root">
      {/* 顶部个人交付节奏 4 格，与运营大盘 StatLine 共享同一视觉语言 */}
      <div className="ud-statline">
        <div className="ud-stat-item">
          <span className="ud-stat-label">可见应用</span>
          <div className="ud-stat-row">
            <b>{appsQuery.data ? appsQuery.data.total : '--'}</b>
            <span className="ud-stat-sub">
              {appsQuery.data ? `${healthyAppsCount} 个运行健康` : '读取中'}
            </span>
          </div>
        </div>
        <div className="ud-stat-item">
          <span className="ud-stat-label">进行中发布</span>
          <div className="ud-stat-row">
            <b className="is-ok">{runningDeploysQuery.data ? runningTotal : '--'}</b>
            <span className={`ud-stat-live${runningTotal > 0 ? ' is-active' : ''}`}>
              <i aria-hidden="true" />
              实时跟踪
            </span>
          </div>
        </div>
        <div className="ud-stat-item">
          <span className="ud-stat-label">待处理审批</span>
          <div className="ud-stat-row">
            <b>{canViewApprovals ? pendingApprovalsCount : '—'}</b>
            {canViewApprovals && pendingApprovalsCount > 0 ? (
              <span className="ud-stat-chip is-down">待确认</span>
            ) : (
              <span className="ud-stat-sub">{canViewApprovals ? '无积压' : '无需审批'}</span>
            )}
          </div>
        </div>
        <div className="ud-stat-item">
          <span className="ud-stat-label">近期动态</span>
          <div className="ud-stat-row">
            <b>{activityLoading && activityItems.length === 0 ? '--' : recentSlice.length}</b>
            {failedRecentCount > 0 ? (
              <span className="ud-stat-chip is-down">失败 {failedRecentCount}</span>
            ) : (
              <span className="ud-stat-sub">近 8 条无异常</span>
            )}
          </div>
        </div>
      </div>

      <GlassCard
        title={<PanelTitle>常用应用快捷发布</PanelTitle>}
        extra={
          <a className="ud-panel-extra" onClick={() => navigate('/applications')}>
            全部应用 →
          </a>
        }
      >
        <QueryState
          loading={appsQuery.isLoading}
          isError={appsQuery.isError}
          error={appsQuery.error}
          onRetry={() => void appsQuery.refetch()}
          isEmpty={displayedApps.length === 0}
          emptyDescription="暂无可见应用，可前往应用管理新建或联系管理员加入应用成员"
          emptyAction={{ label: '前往应用管理', onClick: () => navigate('/applications') }}
          skeletonRows={3}
        >
          <div className="ud-ws-appgrid">
            {displayedApps.map((app) => {
              const health = appHealthSummary(app)
              const envNames = [
                ...new Set(
                  (app.deployment_locations ?? []).map((l) => l.environment_name).filter(Boolean),
                ),
              ]
              return (
                <div key={app.id} className="ud-ws-appcard">
                  <div className="ud-ws-appcard-top">
                    <button
                      type="button"
                      className="ud-ws-apptitle"
                      onClick={() => navigate(`/applications/${app.id}`)}
                    >
                      <i
                        className={`ud-recent-avatar is-av-${avatarBucket(app.name)}`}
                        aria-hidden="true"
                      >
                        {(app.name.trim()[0] ?? 'A').toUpperCase()}
                      </i>
                      <span className="ud-ws-appname">{app.name}</span>
                    </button>
                    <StatusPill tone={health.tone}>{health.text}</StatusPill>
                  </div>

                  <div className="ud-ws-appenvs">
                    {envNames.length > 0 ? (
                      envNames.slice(0, 4).map((envName) => (
                        <span
                          key={envName}
                          className={`ud-ws-envpill is-${health.tone}`}
                        >
                          <i aria-hidden="true" />
                          {envName}
                        </span>
                      ))
                    ) : (
                      <span className="ud-panel-note">尚未接入部署环境</span>
                    )}
                  </div>

                  <div className="ud-ws-appfoot">
                    <Button
                      size="small"
                      type="link"
                      style={{ padding: 0 }}
                      onClick={() => navigate(`/applications/${app.id}`)}
                    >
                      详情与日志
                    </Button>
                    {canDeploy && (
                      <Button
                        size="small"
                        type="primary"
                        icon={<RocketOutlined />}
                        onClick={() => navigate(`/applications/${app.id}?deploy=1`)}
                      >
                        去发布
                      </Button>
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        </QueryState>
      </GlassCard>

      <div className="ud-ws-lower">
        <GlassCard
          title={<PanelTitle>进行中与待处理</PanelTitle>}
          extra={<span className="ud-panel-note">实时同步</span>}
        >
          <div className="ud-ws-todocol">
            {canViewApprovals && (
              <button
                type="button"
                className={`ud-queue-item${pendingApprovalsCount > 0 ? ' is-hot' : ''}`}
                onClick={() => navigate('/deployments/pending-approvals')}
              >
                <span className="ud-queue-bar" aria-hidden="true" />
                <span className="ud-queue-copy">
                  <span className="ud-queue-title">
                    待审批发布单
                    {pendingApprovalsCount > 0 && <em className="ud-queue-badge">待你确认</em>}
                  </span>
                  <span className="ud-queue-sub">
                    {pendingApprovalsCount > 0
                      ? '包含部署单或流水线审批门禁，点击前往处理'
                      : '当前没有阻塞中的审批门禁'}
                  </span>
                </span>
                <span className="ud-queue-count">{pendingApprovalsCount}</span>
                <RightOutlined className="ud-queue-go" />
              </button>
            )}

            <div className="ud-ws-runsec">
              <div className="ud-ws-runhead">
                <span>进行中的发布</span>
                <b>{runningItems.length}</b>
              </div>
              <QueryState
                loading={runningDeploysQuery.isLoading}
                isError={runningDeploysQuery.isError}
                onRetry={() => void runningDeploysQuery.refetch()}
                skeletonRows={2}
                compact
              >
                {runningItems.length === 0 ? (
                  <div className="ud-health-note is-clean" style={{ marginTop: 0 }}>
                    <CheckCircleOutlined />
                    <span>当前没有正在执行中的发布任务</span>
                  </div>
                ) : (
                  <div className="ud-ws-runlist">
                    {runningItems.map((rec) => (
                      <button
                        key={rec.id}
                        type="button"
                        className="ud-ws-runitem"
                        onClick={() => navigate(`/deployments/${rec.id}`)}
                      >
                        <div className="ud-ws-runmain">
                          <div className="ud-ws-runtitle">
                            <Typography.Text strong ellipsis>
                              {rec.application?.name || rec.application_id}
                            </Typography.Text>
                            {rec.image_tag && (
                              <code className="ud-recent-ref">{rec.image_tag}</code>
                            )}
                          </div>
                          <span className="ud-panel-note">
                            {rec.environment?.name || rec.environment_id} · {rec.operator} ·{' '}
                            <RelativeTime value={rec.created_at} />
                          </span>
                        </div>
                        <StatusPill tone="running">部署中</StatusPill>
                      </button>
                    ))}
                  </div>
                )}
              </QueryState>
            </div>
          </div>
        </GlassCard>

        <GlassCard
          title={
            <span className="ud-recent-head-title">
              <PanelTitle>最近发布动态</PanelTitle>
              {recentSlice.length > 0 && (
                <span className="ud-recent-filters" role="group" aria-label="工作台最近动态筛选">
                  {filterOpts.map((o) => (
                    <button
                      key={o.key}
                      type="button"
                      className={`ud-recent-fbtn${activityFilter === o.key ? ' is-active' : ''}${o.isFail ? ' is-fail' : ''}`}
                      onClick={() => setActivityFilter(o.key)}
                    >
                      {o.label}
                    </button>
                  ))}
                </span>
              )}
            </span>
          }
          extra={
            <a className="ud-panel-extra" onClick={() => navigate('/records?tab=deploys')}>
              全部记录 →
            </a>
          }
        >
          <QueryState
            isError={activityError && activityItems.length === 0}
            onRetry={onRetryActivity}
            compact
          >
            <RecentTable
              items={activityItems}
              loading={activityLoading}
              filter={activityFilter}
              onNavigate={navigate}
            />
          </QueryState>
        </GlassCard>
      </div>
    </div>
  )
}
