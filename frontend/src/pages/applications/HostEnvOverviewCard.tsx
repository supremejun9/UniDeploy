import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  ContainerOutlined,
  DeploymentUnitOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import { Alert, Button, Descriptions, Space, Table, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  getApplicationBuildConfig,
  listHostDockerContainers,
} from '../../api/applications'
import { listDeployHostOptions } from '../../api/settings'
import {
  getApplicationPipeline,
  listPipelineNodes,
  listPipelineRuns,
} from '../../api/pipelines'
import GlassCard from '../../components/ui/GlassCard'
import StatusPill from '../../components/ui/StatusPill'
import type { Application } from '../../types/application'
import type { Environment } from '../../types/environment'
import type { PipelineRun } from '../../types/pipeline'
import type { DeployHostOption } from '../../types/setting'

interface HostEnvOverviewCardProps {
  app: Application
  env: Environment
  onOpenPipeline: () => void
  onOpenBuildConfig?: () => void
  onOpenDeployConfig?: () => void
  onOpenDeployments?: () => void
  onOpenDocker?: () => void
}

function strOf(cfg: Record<string, unknown> | undefined, key: string): string {
  const v = cfg?.[key]
  return typeof v === 'string' ? v.trim() : ''
}

function extractHostIDs(cfg?: Record<string, unknown>): string[] {
  if (!cfg) return []
  const raw = cfg.host_ids
  if (Array.isArray(raw)) return raw.filter((v): v is string => typeof v === 'string' && v.trim() !== '')
  if (typeof raw === 'string' && raw.trim()) {
    return raw.split(',').map((s) => s.trim()).filter(Boolean)
  }
  return []
}

function formatDuration(run: PipelineRun): string {
  if (run.duration_seconds && run.duration_seconds > 0) {
    return run.duration_seconds >= 60
      ? `${Math.floor(run.duration_seconds / 60)}m ${run.duration_seconds % 60}s`
      : `${run.duration_seconds}s`
  }
  if (run.started_at && run.finished_at) {
    const sec = Math.max(0, dayjs(run.finished_at).diff(dayjs(run.started_at), 'second'))
    return sec >= 60 ? `${Math.floor(sec / 60)}m ${sec % 60}s` : `${sec}s`
  }
  return '-'
}

interface CompareRow {
  key: string
  item: string
  expected: string
  actual: string
  tone: 'success' | 'warning' | 'error' | 'neutral'
  statusText: string
}

export default function HostEnvOverviewCard({
  app,
  env,
  onOpenDeployments,
}: HostEnvOverviewCardProps) {
  const hostsQuery = useQuery({
    queryKey: ['deploy-host-options', env.id],
    queryFn: () => listDeployHostOptions(env.id),
    staleTime: 30_000,
  })

  const containersQuery = useQuery({
    queryKey: ['host-docker-containers', app.id, env.id],
    queryFn: () => listHostDockerContainers(app.id, env.id),
    refetchInterval: 30_000,
    retry: false,
  })

  const buildCfgQuery = useQuery({
    queryKey: ['application-build-config-overview', app.id, env.id],
    queryFn: () => getApplicationBuildConfig(app.id, env.id),
    staleTime: 30_000,
    retry: false,
  })

  const pipelineQuery = useQuery({
    queryKey: ['pipeline', app.id, env.id],
    queryFn: () => getApplicationPipeline(app.id, env.id),
    retry: false,
  })

  const nodesQuery = useQuery({
    queryKey: ['pipeline-nodes', pipelineQuery.data?.id ?? ''],
    queryFn: () => listPipelineNodes(pipelineQuery.data!.id),
    enabled: !!pipelineQuery.data?.id,
    retry: false,
  })

  const runsQuery = useQuery({
    queryKey: ['host-env-runs', app.id, env.id, pipelineQuery.data?.id ?? ''],
    queryFn: () =>
      listPipelineRuns({
        pipeline_id: pipelineQuery.data?.id,
        application_id: app.id,
        environment_id: env.id,
        page: 1,
        page_size: 1,
      }),
    enabled: !!pipelineQuery.data?.id,
  })

  const allHosts = useMemo(() => hostsQuery.data ?? [], [hostsQuery.data])
  const nodes = useMemo(() => nodesQuery.data ?? [], [nodesQuery.data])
  const sshNode = useMemo(() => nodes.find((n) => n.node_type === 'ssh_deploy'), [nodes])
  const buildkitNode = useMemo(() => nodes.find((n) => n.node_type === 'buildkit'), [nodes])

  const targetHosts = useMemo(() => {
    const pinned = extractHostIDs(sshNode?.config)
    if (pinned.length === 0) return allHosts
    const map = new Map(allHosts.map((h) => [h.id, h]))
    const matched = pinned.map((id) => map.get(id)).filter((h): h is DeployHostOption => !!h)
    return matched.length > 0 ? matched : allHosts
  }, [allHosts, sshNode])

  const containers = useMemo(() => containersQuery.data?.containers ?? [], [containersQuery.data?.containers])
  const hostErrors = containersQuery.data?.host_errors ?? []
  const runningContainers = useMemo(() => containers.filter((c) => c.state === 'running'), [containers])

  const uniqueRunningImages = useMemo(
    () => [...new Set(runningContainers.map((c) => c.image).filter(Boolean))],
    [runningContainers],
  )
  const imageDrift = uniqueRunningImages.length > 1
  const latestRun = (runsQuery.data?.items ?? [])[0]

  const expectedImage = strOf(sshNode?.config, 'image') || '${IMAGE_REF}'
  const expectedPorts = strOf(sshNode?.config, 'ports')
  const deployMode = strOf(sshNode?.config, 'deploy_mode') === 'docker_compose' ? 'Docker Compose' : '单容器 (docker run)'
  const transport = strOf(sshNode?.config, 'transport') === 'job' ? '集群 Job 跳板' : '后端 SSH 直连'
  const restartPolicy = strOf(sshNode?.config, 'restart_policy') || 'unless-stopped'
  const buildBaseImage = strOf(buildkitNode?.config, 'base_image')
  const runtimeBaseImage = strOf(buildkitNode?.config, 'runtime_base_image')

  const compareRows: CompareRow[] = useMemo(() => {
    const desiredCount = targetHosts.length
    const actualCount = runningContainers.length
    const countOk = desiredCount > 0 && actualCount >= desiredCount
    const actualImageText =
      uniqueRunningImages.length === 0
        ? '未检测到运行中容器'
        : imageDrift
          ? `${uniqueRunningImages.length} 个版本混跑（${uniqueRunningImages.join(' / ')}）`
          : uniqueRunningImages[0]
    const imageMatched =
      uniqueRunningImages.length === 1 &&
      (expectedImage.includes('${') || uniqueRunningImages[0] === expectedImage)

    const actualPorts = [
      ...new Set(runningContainers.map((c) => c.ports).filter(Boolean)),
    ].join('；')

    return [
      {
        key: 'replicas',
        item: '运行实例',
        expected: desiredCount > 0 ? `${desiredCount} 台目标主机` : '未绑定主机',
        actual: containersQuery.isLoading ? '查询中...' : `${actualCount}/${containers.length} 运行中`,
        tone: desiredCount === 0 ? 'neutral' : countOk ? 'success' : actualCount > 0 ? 'warning' : 'error',
        statusText: desiredCount === 0 ? '待配置' : countOk ? '正常' : actualCount > 0 ? '部分异常' : '未运行',
      },
      {
        key: 'image',
        item: '运行镜像',
        expected: expectedImage === '${IMAGE_REF}' ? '构建产物 (${IMAGE_REF})' : expectedImage,
        actual: containersQuery.isLoading ? '查询中...' : actualImageText,
        tone: uniqueRunningImages.length === 0 ? 'neutral' : imageDrift ? 'warning' : imageMatched ? 'success' : 'warning',
        statusText: uniqueRunningImages.length === 0 ? '未部署' : imageDrift ? '版本不一致' : imageMatched ? '一致' : '有差异',
      },
      {
        key: 'ports',
        item: '端口映射',
        expected: expectedPorts || '未配置',
        actual: containersQuery.isLoading ? '查询中...' : actualPorts || '—',
        tone: !expectedPorts ? 'neutral' : actualPorts ? 'success' : 'warning',
        statusText: !expectedPorts ? '无要求' : actualPorts ? '已监听' : '未检测到',
      },
      {
        key: 'mode',
        item: '部署方式',
        expected: `${deployMode} · ${transport}`,
        actual: `重启：${restartPolicy}`,
        tone: 'success',
        statusText: '已就绪',
      },
    ]
  }, [
    targetHosts.length,
    runningContainers,
    containers.length,
    containersQuery.isLoading,
    uniqueRunningImages,
    imageDrift,
    expectedImage,
    expectedPorts,
    deployMode,
    transport,
    restartPolicy,
  ])

  const compareColumns: ColumnsType<CompareRow> = [
    {
      title: '对比项',
      dataIndex: 'item',
      width: 118,
      render: (v: string) => <Typography.Text strong style={{ fontSize: 13 }}>{v}</Typography.Text>,
    },
    {
      title: '期望配置',
      dataIndex: 'expected',
      render: (v: string) => (
        <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
          {v}
        </Typography.Text>
      ),
    },
    {
      title: '主机实际运行',
      dataIndex: 'actual',
      render: (v: string) => (
        <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
          {v}
        </Typography.Text>
      ),
    },
    {
      title: '状态',
      key: 'status',
      width: 96,
      render: (_, r) => <StatusPill tone={r.tone}>{r.statusText}</StatusPill>,
    },
  ]

  const buildCfg = buildCfgQuery.data
  const registryAddress = (() => {
    const url = (buildCfg?.registry_url || app.registry_url || '').replace(/\/+$/, '')
    const project = buildCfg?.registry_project || app.registry_project || ''
    if (!url) return project || '未配置'
    if (!project || url.endsWith(`/${project}`)) return url
    return `${url}/${project}`
  })()
  const dockerfileSummary = (() => {
    const src = buildCfg?.dockerfile_source || app.dockerfile_source || 'repo'
    if (src === 'template') return `平台构建模板${buildCfg?.build_template_version ? ` (v${buildCfg.build_template_version})` : ''}`
    if (src === 'inline') return '自定义 Dockerfile（平台托管）'
    return `仓库内文件 (${buildCfg?.dockerfile_path || app.dockerfile_path || '/Dockerfile'})`
  })()

  return (
    <Space direction="vertical" size={14} style={{ width: '100%' }}>
      {hostErrors.length > 0 && (
        <Alert
          type="warning"
          showIcon
          message={`有 ${hostErrors.length} 台主机实时容器状态采集失败`}
          description={hostErrors.map((e) => `${e.host_name}: ${e.error}`).join('；')}
        />
      )}

      {/* 精简双栏概览（与 K8s 概览同构）：左栏配置对照，右栏构建与最近发布摘要；下方直连 Docker 容器实例表 */}
      <div className="ud-overview-grid">
        <div className="ud-overview-col">
          <GlassCard
            title={
              <Space>
                <ContainerOutlined />
                <span>期望部署 vs 主机实际运行</span>
              </Space>
            }
            extra={
              <Button
                size="small"
                icon={<ReloadOutlined />}
                loading={containersQuery.isFetching}
                onClick={() => void containersQuery.refetch()}
              >
                刷新
              </Button>
            }
          >
            <Table
              rowKey="key"
              size="small"
              pagination={false}
              columns={compareColumns}
              dataSource={compareRows}
            />
          </GlassCard>
        </div>

        <div className="ud-overview-col">
          <GlassCard
            title={
              <Space>
                <DeploymentUnitOutlined />
                <span>构建与发布摘要</span>
              </Space>
            }
            extra={
              onOpenDeployments ? (
                <Button size="small" type="link" style={{ padding: 0 }} onClick={onOpenDeployments}>
                  全部发布记录 →
                </Button>
              ) : undefined
            }
          >
            <Descriptions size="small" column={1} bordered>
              <Descriptions.Item label="最近发布">
                {latestRun ? (
                  <Space size={8} wrap>
                    <StatusPill
                      tone={
                        latestRun.status === 'success'
                          ? 'success'
                          : latestRun.status === 'failed'
                            ? 'error'
                            : latestRun.status === 'running'
                              ? 'running'
                              : 'neutral'
                      }
                    >
                      {latestRun.status === 'success'
                        ? '成功'
                        : latestRun.status === 'failed'
                          ? '失败'
                          : latestRun.status === 'running'
                            ? '发布中'
                            : latestRun.status}
                    </StatusPill>
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      {latestRun.triggered_by || '—'} · {dayjs(latestRun.created_at).format('MM-DD HH:mm')} · {formatDuration(latestRun)}
                    </Typography.Text>
                  </Space>
                ) : (
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    暂无记录
                  </Typography.Text>
                )}
              </Descriptions.Item>
              <Descriptions.Item label="源码仓库">
                <Typography.Text className="ud-mono" style={{ fontSize: 12 }} copyable={!!app.git_repo}>
                  {app.git_repo || '—'}
                </Typography.Text>
              </Descriptions.Item>
              <Descriptions.Item label="镜像仓库">
                <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
                  {registryAddress}
                </Typography.Text>
              </Descriptions.Item>
              <Descriptions.Item label="Dockerfile">
                <span style={{ fontSize: 12 }}>{dockerfileSummary}</span>
              </Descriptions.Item>
              {buildBaseImage ? (
                <Descriptions.Item label="编译镜像">
                  <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
                    {buildBaseImage}
                  </Typography.Text>
                </Descriptions.Item>
              ) : null}
              {runtimeBaseImage ? (
                <Descriptions.Item label="运行镜像">
                  <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
                    {runtimeBaseImage}
                  </Typography.Text>
                </Descriptions.Item>
              ) : null}
            </Descriptions>
          </GlassCard>
        </div>
      </div>
    </Space>
  )
}
