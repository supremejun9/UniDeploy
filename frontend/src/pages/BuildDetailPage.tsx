import { useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Alert, Button, Space, Typography, message } from 'antd'
import { ArrowLeftOutlined, CloseCircleFilled, PartitionOutlined, ReloadOutlined, RocketOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import {
  getPipelineRunLogs,
  getPipelineRunStatus,
  retryPipelineRun,
} from '../api/pipelines'
import { extractErrorMessage } from '../api/client'
import LogViewer from '../components/LogViewer'
import PipelineStages from '../components/pipeline/PipelineStages'
import StatusTag from '../components/StatusTag'
import {
  BUILD_STATUS_TEXT,
  formatPipelineProvider,
  translateFailureCategory,
} from '../components/ui/statusMeta'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import { fontMono, ui } from '../theme/tokens'
import { formatDuration } from '../utils/format'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm } from '../auth/permissions'

/** 构建详情独立页：/builds/:id，替代日志弹窗，日志与阶段在页面内展开 */
export default function BuildDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canTrigger = hasPerm(user, permissions, PERM.PipelinesTrigger)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const runQuery = useQuery({
    queryKey: ['pipeline-run-detail', id],
    queryFn: () => getPipelineRunStatus(id!),
    enabled: !!id,
    refetchInterval: (query) => {
      const status = query.state.data?.status
      return status === 'pending' || status === 'running' ? 3000 : false
    },
    retry: false,
  })
  const run = runQuery.data
  const active = run?.status === 'pending' || run?.status === 'running'

  const logsQuery = useQuery({
    queryKey: ['build-detail-logs', id],
    queryFn: () => getPipelineRunLogs(id!, 0),
    enabled: !!id,
    refetchInterval: active ? 3000 : false,
    retry: false,
  })

  const retryMutation = useMutation({
    mutationFn: retryPipelineRun,
    onSuccess: async (next) => {
      message.success('已重新触发构建')
      await queryClient.invalidateQueries({ queryKey: ['pipeline-runs-all'] })
      navigate(next.provider === 'dag' ? `/pipelines/dag-runs/${next.id}` : `/builds/${next.id}`)
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  if (!id) return null
  const status = run?.status ?? 'pending'
  const lines = logsQuery.data?.lines ?? []
  const diagnostics = logsQuery.data?.diagnostics ?? []
  const detail = run?.failure_detail
  const copyText = [...diagnostics, ...lines].join('\n')
  const appId = run?.pipeline?.application_id
  const envId = run?.pipeline?.environment_id ?? ''
  const appName = run?.pipeline?.application?.name || run?.application_name || '构建详情'
  const builtTag = (run?.parameters?.TAG || run?.parameters?.IMAGE_TAG || '').trim()
  const subtitle = run
    ? [
        run.jenkins_build_id > 0 ? `#${run.jenkins_build_id}` : `#${run.id.slice(0, 8)}`,
        formatPipelineProvider(run.provider),
        `触发人 ${run.triggered_by}`,
        dayjs(run.created_at).format('YYYY-MM-DD HH:mm'),
        run.duration_seconds != null ? `耗时 ${formatDuration(run.duration_seconds)}` : '',
      ]
        .filter(Boolean)
        .join(' · ')
    : runQuery.isError
      ? '构建记录加载失败'
      : '加载构建记录…'

  return (
    <div>
      <PageHeader
        title={`${appName} · 构建详情`}
        subtitle={subtitle}
        extra={
          <Space wrap>
            <Button icon={<ArrowLeftOutlined />} onClick={() => navigate('/records?tab=builds')}>
              返回构建记录
            </Button>
            {run?.provider === 'dag' && (
              <Button
                type="primary"
                icon={<PartitionOutlined />}
                onClick={() => navigate(`/pipelines/dag-runs/${run.id}`)}
              >
                查看 DAG 画布
              </Button>
            )}
            {run?.status === 'success' && canDeploy && appId && (
              <Button
                type={run.provider === 'dag' ? 'default' : 'primary'}
                icon={<RocketOutlined />}
                onClick={() => {
                  const sp = new URLSearchParams({ application: appId })
                  if (builtTag) sp.set('image', builtTag)
                  if (envId) sp.set('env', envId)
                  navigate(`/deployments?${sp.toString()}`)
                }}
              >
                部署此构建
              </Button>
            )}
            {run?.status === 'failed' && run.provider === 'dag' && !!run.pipeline && canTrigger && (
              <Button
                icon={<ReloadOutlined />}
                loading={retryMutation.isPending}
                onClick={() => retryMutation.mutate(id)}
              >
                重新构建
              </Button>
            )}
          </Space>
        }
      />

      {runQuery.isError && (
        <Alert
          type="error"
          showIcon
          style={{ marginBottom: 12 }}
          message={`构建详情加载失败：${extractErrorMessage(runQuery.error)}`}
        />
      )}

      {detail && (
        <div className="ud-build-failure" role="alert">
          <CloseCircleFilled />
          <div className="ud-build-failure-body">
            <div className="ud-build-failure-summary" title={detail.summary || '构建失败'}>
              {detail.summary || '构建失败'}
            </div>
            <div className="ud-build-failure-meta">
              {detail.stage && <span>失败阶段：{detail.stage}</span>}
              {detail.category && <span>错误归因：{translateFailureCategory(detail.category)}</span>}
              <span>
                来源：{detail.source === 'jenkins' ? 'Jenkins 原文' : '平台推断'}
                {detail.upstream_status ? `（HTTP ${detail.upstream_status}）` : ''}
                {detail.method && detail.path ? ` · ${detail.method} ${detail.path}` : ''}
              </span>
            </div>
            {detail.suggestion && (
              <div className="ud-build-failure-tip" title={detail.suggestion}>
                建议：{detail.suggestion}
              </div>
            )}
          </div>
        </div>
      )}

      <div className="ud-build-detail">
        <div>
          {run?.provider !== 'dag' && (
            <GlassCard title="阶段与节点">
              {run ? (
                <PipelineStages
                  runId={run.id}
                  active={!!active}
                  hasBuild={run.jenkins_build_id > 0}
                  provider={run.provider}
                />
              ) : (
                <span style={{ color: ui.textTertiary }}>
                  {runQuery.isError ? '构建记录加载失败' : '加载中…'}
                </span>
              )}
            </GlassCard>
          )}
          <GlassCard
            title={
              <span>
                节点日志
                {diagnostics.length > 0 && (
                  <span className="ud-build-log-count">{diagnostics.length} 条诊断</span>
                )}
              </span>
            }
            style={run?.provider !== 'dag' ? { marginTop: 12 } : undefined}
          >
            {logsQuery.isError && (
              <Alert
                type="warning"
                showIcon
                style={{ marginBottom: 12 }}
                message={`拉取构建日志失败：${extractErrorMessage(logsQuery.error)}`}
              />
            )}
            <LogViewer
              lines={lines}
              height={540}
              copyText={copyText}
              showLineNumbers
              showTimestamp
              highlightKeywords={['SUCCESS', '构建完成']}
              errorKeywords={['error', 'failed', '失败', '异常', 'exception', 'traceback', 'fatal']}
              downloadName={`build-${id}.log`}
              emptyText={active ? '构建进行中，日志即将输出…' : '本次构建没有日志输出'}
            />
          </GlassCard>
        </div>

        <div>
          <GlassCard title="构建信息">
            <dl className="ud-build-meta">
              <dt>状态</dt>
              <dd>
                <StatusTag status={status} text={BUILD_STATUS_TEXT[status]} />
              </dd>
              <dt>应用</dt>
              <dd>
                {appId ? (
                  <Button
                    type="link"
                    size="small"
                    style={{ padding: 0, height: 'auto' }}
                    onClick={() => {
                      const sp = new URLSearchParams({ tab: 'pipeline' })
                      if (envId) sp.set('env', envId)
                      navigate(`/applications/${appId}?${sp.toString()}`)
                    }}
                  >
                    {appName}
                  </Button>
                ) : (
                  appName
                )}
              </dd>
              <dt>来源</dt>
              <dd>{formatPipelineProvider(run?.provider)}</dd>
              <dt>触发人</dt>
              <dd>{run?.triggered_by ?? '—'}</dd>
              <dt>开始时间</dt>
              <dd className="mono">
                {run?.created_at ? dayjs(run.created_at).format('YYYY-MM-DD HH:mm:ss') : '—'}
              </dd>
              <dt>结束时间</dt>
              <dd className="mono">
                {run?.finished_at ? dayjs(run.finished_at).format('YYYY-MM-DD HH:mm:ss') : '—'}
              </dd>
              <dt>耗时</dt>
              <dd>{run?.duration_seconds != null ? formatDuration(run.duration_seconds) : '—'}</dd>
              <dt>追踪编号</dt>
              <dd className="mono" style={{ fontFamily: fontMono, wordBreak: 'normal' }}>
                <Typography.Text
                  copyable={{ text: id ?? '', tooltips: ['复制追踪编号', '已复制'] }}
                  ellipsis={{ tooltip: id }}
                  style={{ fontFamily: fontMono, fontSize: 12, maxWidth: '100%' }}
                >
                  {id}
                </Typography.Text>
              </dd>
            </dl>
          </GlassCard>
          <GlassCard title="关联部署" style={{ marginTop: 12 }}>
            {run?.environment_ids?.length ? (
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                <div style={{ fontSize: 12, color: ui.textSecondary }}>
                  本次构建关联 {run.environment_ids.length} 个环境，可在部署记录中追踪发布进度。
                </div>
                <Button
                  size="small"
                  onClick={() =>
                    navigate(
                      appId
                        ? `/records?tab=deploys&application_id=${encodeURIComponent(appId)}`
                        : '/records?tab=deploys',
                    )
                  }
                >
                  查看部署记录
                </Button>
              </Space>
            ) : run?.status === 'success' ? (
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                <div style={{ fontSize: 12, color: ui.textSecondary }}>
                  本次构建已成功完成，但流水线未自动触发部署，可携带本次镜像手动发起部署。
                </div>
                {canDeploy && appId ? (
                  <Button
                    size="small"
                    type="primary"
                    icon={<RocketOutlined />}
                    onClick={() => {
                      const sp = new URLSearchParams({ application: appId })
                      if (builtTag) sp.set('image', builtTag)
                      if (envId) sp.set('env', envId)
                      navigate(`/deployments?${sp.toString()}`)
                    }}
                  >
                    前往部署
                  </Button>
                ) : (
                  <div style={{ fontSize: 12, color: ui.textTertiary }}>
                    如需发布本次构建产物，请联系具备部署权限的成员操作。
                  </div>
                )}
              </Space>
            ) : active ? (
              <div style={{ fontSize: 12, color: ui.textTertiary }}>
                构建进行中，完成后将在此展示关联部署或发起部署入口。
              </div>
            ) : (
              <div style={{ fontSize: 12, color: ui.textTertiary }}>
                本次构建未完成，尚未产生部署记录；修复问题后重新构建即可进入部署流程。
              </div>
            )}
          </GlassCard>
        </div>
      </div>
    </div>
  )
}
