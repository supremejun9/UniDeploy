import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import {
  AuditOutlined,
  CheckCircleOutlined,
  ClockCircleOutlined,
  RocketOutlined,
} from '@ant-design/icons'
import { Button, Col, Empty, Row, Skeleton, Space, Tag, Typography } from 'antd'
import { listApplications } from '../../api/applications'
import { listDeployments } from '../../api/deployments'
import { PERM, hasPerm } from '../../auth/permissions'
import GlassCard from '../../components/ui/GlassCard'
import RelativeTime from '../../components/ui/RelativeTime'
import StatusPill from '../../components/ui/StatusPill'
import { useAuthStore } from '../../stores/authStore'
import { ui } from '../../theme/tokens'
import type { DashboardActivity } from '../../types/dashboard'
import type { Application } from '../../types/application'

interface DeveloperWorkspaceProps {
  activityItems?: DashboardActivity[]
  activityLoading?: boolean
  pendingApprovalsCount: number
  canViewApprovals: boolean
}

const ACTIVITY_STATUS_LABEL: Record<string, string> = {
  success: '成功',
  failed: '失败',
  running: '运行中',
  pending: '等待中',
  aborted: '已中止',
  cancelled: '已取消',
  rolled_back: '已回滚',
  pending_approval: '待审批',
  rejected: '已拒绝',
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
  pendingApprovalsCount,
  canViewApprovals,
}: DeveloperWorkspaceProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const appsQuery = useQuery({
    queryKey: ['workspace-my-apps'],
    queryFn: () => listApplications({ page: 1, page_size: 20, with_runtime: true }),
    refetchInterval: 60000,
  })

  const runningDeploysQuery = useQuery({
    queryKey: ['workspace-running-deploys'],
    queryFn: () => listDeployments({ status: 'running', page: 1, page_size: 5 }),
    refetchInterval: 30000,
  })

  const displayedApps = useMemo(() => (appsQuery.data?.items ?? []).slice(0, 6), [appsQuery.data?.items])

  const runningItems = runningDeploysQuery.data?.items ?? []
  const recentItems = activityItems.slice(0, 8)

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <GlassCard
        title={
          <Space size={8}>
            <RocketOutlined style={{ color: ui.primaryText }} />
            <span>常用应用快捷发布</span>
          </Space>
        }
        extra={
          <a className="ud-panel-extra" onClick={() => navigate('/applications')}>
            全部应用 →
          </a>
        }
      >
        {appsQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 3 }} />
        ) : displayedApps.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description="暂无可见应用，可前往应用管理新建或联系管理员加入应用成员"
          >
            <Button type="primary" onClick={() => navigate('/applications')}>
              前往应用管理
            </Button>
          </Empty>
        ) : (
          <Row gutter={[12, 12]}>
            {displayedApps.map((app) => {
              const health = appHealthSummary(app)
              const envNames = [
                ...new Set((app.deployment_locations ?? []).map((l) => l.environment_name).filter(Boolean)),
              ]
              return (
                <Col key={app.id} xs={24} sm={12} lg={8}>
                  <div
                    style={{
                      border: '1px solid var(--ud-border)',
                      borderRadius: 12,
                      padding: '14px 16px',
                      background: 'var(--ud-surface)',
                      display: 'flex',
                      flexDirection: 'column',
                      gap: 10,
                      height: '100%',
                    }}
                  >
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8 }}>
                      <Typography.Link
                        strong
                        ellipsis
                        onClick={() => navigate(`/applications/${app.id}`)}
                        style={{ fontSize: 15, minWidth: 0 }}
                      >
                        {app.name}
                      </Typography.Link>
                      <StatusPill tone={health.tone}>{health.text}</StatusPill>
                    </div>
                    <div style={{ minHeight: 22 }}>
                      {envNames.length > 0 ? (
                        <Space size={[4, 4]} wrap>
                          {envNames.slice(0, 4).map((envName) => (
                            <Tag key={envName} style={{ margin: 0, fontSize: 12 }}>
                              {envName}
                            </Tag>
                          ))}
                        </Space>
                      ) : (
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          尚未接入环境
                        </Typography.Text>
                      )}
                    </div>
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginTop: 'auto' }}>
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
                </Col>
              )
            })}
          </Row>
        )}
      </GlassCard>

      <Row gutter={[16, 16]}>
        <Col xs={24} lg={10}>
          <GlassCard
            title={
              <Space size={8}>
                <ClockCircleOutlined style={{ color: ui.primaryText }} />
                <span>进行中与待处理</span>
              </Space>
            }
          >
            <Space direction="vertical" size={12} style={{ width: '100%' }}>
              {canViewApprovals && (
                <div
                  style={{
                    display: 'flex',
                    justifyContent: 'space-between',
                    alignItems: 'center',
                    padding: '10px 12px',
                    borderRadius: 10,
                    background: 'var(--ud-bg-subtle, rgba(148,163,184,0.08))',
                  }}
                >
                  <Space size={8}>
                    <AuditOutlined style={{ color: pendingApprovalsCount > 0 ? '#fa8c16' : ui.textTertiary }} />
                    <span>待审批发布单</span>
                  </Space>
                  <Space size={8}>
                    <Tag color={pendingApprovalsCount > 0 ? 'orange' : 'default'}>
                      {pendingApprovalsCount} 条
                    </Tag>
                    <Button size="small" type="link" onClick={() => navigate('/deployments/pending-approvals')}>
                      去处理 →
                    </Button>
                  </Space>
                </div>
              )}

              <div>
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginBottom: 8 }}>
                  进行中的发布（{runningItems.length}）
                </Typography.Text>
                {runningItems.length === 0 ? (
                  <Space style={{ color: ui.textTertiary, fontSize: 13 }}>
                    <CheckCircleOutlined style={{ color: '#52c41a' }} />
                    <span>当前没有正在执行中的发布任务</span>
                  </Space>
                ) : (
                  <Space direction="vertical" size={8} style={{ width: '100%' }}>
                    {runningItems.map((rec) => (
                      <div
                        key={rec.id}
                        style={{
                          display: 'flex',
                          justifyContent: 'space-between',
                          alignItems: 'center',
                          padding: '8px 10px',
                          borderRadius: 8,
                          border: '1px solid var(--ud-border)',
                        }}
                      >
                        <Space direction="vertical" size={0}>
                          <Typography.Link onClick={() => navigate(`/deployments/${rec.id}`)}>
                            {rec.application?.name || rec.application_id} · {rec.image_tag}
                          </Typography.Link>
                          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                            {rec.environment?.name || rec.environment_id} · {rec.operator}
                          </Typography.Text>
                        </Space>
                        <StatusPill tone="running">发布中</StatusPill>
                      </div>
                    ))}
                  </Space>
                )}
              </div>
            </Space>
          </GlassCard>
        </Col>

        <Col xs={24} lg={14}>
          <GlassCard
            title="最近发布动态"
            extra={
              <a className="ud-panel-extra" onClick={() => navigate('/records?tab=deploys')}>
                全部记录 →
              </a>
            }
          >
            {activityLoading ? (
              <Skeleton active paragraph={{ rows: 4 }} />
            ) : recentItems.length === 0 ? (
              <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无最近发布记录" />
            ) : (
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                {recentItems.map((item) => {
                  const tone =
                    item.status === 'success'
                      ? 'success'
                      : item.status === 'failed'
                        ? 'error'
                        : item.status === 'running' || item.status === 'pending'
                          ? 'running'
                          : 'neutral'
                  return (
                    <div
                      key={`${item.type}-${item.id}`}
                      style={{
                        display: 'flex',
                        justifyContent: 'space-between',
                        alignItems: 'center',
                        gap: 12,
                        padding: '8px 10px',
                        borderRadius: 8,
                        border: '1px solid var(--ud-border)',
                      }}
                    >
                      <Space size={8} wrap style={{ minWidth: 0 }}>
                        <Tag color={item.type === 'build' ? 'blue' : 'geekblue'} style={{ margin: 0 }}>
                          {item.type === 'build' ? '构建' : '发布'}
                        </Tag>
                        <Typography.Link
                          onClick={() => navigate(item.detail_url || '/records?tab=deploys')}
                        >
                          {item.application_name}
                        </Typography.Link>
                        {item.environment && <Tag style={{ margin: 0 }}>{item.environment}</Tag>}
                        {Boolean(item.image_tag || (item.build_number && item.build_number > 0)) && (
                          <Typography.Text code style={{ fontSize: 12 }}>
                            {item.image_tag || `#${item.build_number}`}
                          </Typography.Text>
                        )}
                      </Space>
                      <Space size={8}>
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          <RelativeTime value={item.created_at} />
                        </Typography.Text>
                        <StatusPill tone={tone}>{ACTIVITY_STATUS_LABEL[item.status] ?? item.status}</StatusPill>
                      </Space>
                    </div>
                  )
                })}
              </Space>
            )}
          </GlassCard>
        </Col>
      </Row>
    </Space>
  )
}
