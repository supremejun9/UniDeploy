import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  CloudServerOutlined,
  ContainerOutlined,
  DeploymentUnitOutlined,
  FileTextOutlined,
  ReloadOutlined,
  RollbackOutlined,
  SettingOutlined,
  ToolOutlined,
} from '@ant-design/icons'
import { Alert, Button, Descriptions, Popconfirm, Skeleton, Space, Table, Tag, Tooltip, Typography, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  getApplicationBuildConfig,
  listHostDockerContainers,
  type HostDockerContainer,
} from '../../api/applications'
import { listDeployHostOptions } from '../../api/settings'
import {
  getApplicationPipeline,
  listPipelineNodes,
  listPipelineRuns,
  triggerPipelineBuild,
} from '../../api/pipelines'
import { extractErrorMessage } from '../../api/client'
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
  onOpenPipeline,
  onOpenBuildConfig,
  onOpenDeployConfig,
  onOpenDeployments,
  onOpenDocker,
}: HostEnvOverviewCardProps) {
  const navigate = useNavigate()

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
        page_size: 5,
      }),
    enabled: !!pipelineQuery.data?.id,
  })

  const rollbackMutation = useMutation({
    mutationFn: (params: Record<string, string>) =>
      triggerPipelineBuild(pipelineQuery.data!.id, params),
    onSuccess: (run) => {
      message.success('已发起重新发布/回滚流水线')
      navigate(`/pipelines/dag-runs/${run.id}`)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const allHosts = hostsQuery.data ?? []
  const nodes = nodesQuery.data ?? []
  const sshNode = useMemo(() => nodes.find((n) => n.node_type === 'ssh_deploy'), [nodes])
  const buildkitNode = useMemo(() => nodes.find((n) => n.node_type === 'buildkit'), [nodes])

  const targetHosts = useMemo(() => {
    const pinned = extractHostIDs(sshNode?.config)
    if (pinned.length === 0) return allHosts
    const map = new Map(allHosts.map((h) => [h.id, h]))
    const matched = pinned.map((id) => map.get(id)).filter((h): h is DeployHostOption => !!h)
    return matched.length > 0 ? matched : allHosts
  }, [allHosts, sshNode])

  const containers = containersQuery.data?.containers ?? []
  const hostErrors = containersQuery.data?.host_errors ?? []
  const runningContainers = containers.filter((c) => c.state === 'running')
  const containerByHostId = useMemo(() => {
    const map = new Map<string, HostDockerContainer>()
    for (const c of containers) {
      if (!map.has(c.host_id) || c.state === 'running') {
        map.set(c.host_id, c)
      }
    }
    return map
  }, [containers])

  const uniqueRunningImages = useMemo(
    () => [...new Set(runningContainers.map((c) => c.image).filter(Boolean))],
    [runningContainers],
  )
  const imageDrift = uniqueRunningImages.length > 1
  const primaryContainer = runningContainers[0] ?? containers[0]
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
        item: '运行容器数',
        expected: desiredCount > 0 ? `${desiredCount} 台目标主机` : '未绑定主机',
        actual: containersQuery.isLoading ? '查询中...' : `${actualCount} 个运行中（共 ${containers.length} 个容器）`,
        tone: desiredCount === 0 ? 'neutral' : countOk ? 'success' : actualCount > 0 ? 'warning' : 'error',
        statusText: desiredCount === 0 ? '待配置' : countOk ? '正常' : actualCount > 0 ? '部分异常' : '未运行',
      },
      {
        key: 'image',
        item: '运行镜像',
        expected: expectedImage === '${IMAGE_REF}' ? '流水线构建产物 (${IMAGE_REF})' : expectedImage,
        actual: containersQuery.isLoading ? '查询中...' : actualImageText,
        tone: uniqueRunningImages.length === 0 ? 'neutral' : imageDrift ? 'warning' : imageMatched ? 'success' : 'warning',
        statusText: uniqueRunningImages.length === 0 ? '未部署' : imageDrift ? '版本不一致' : imageMatched ? '一致' : '有差异',
      },
      {
        key: 'ports',
        item: '端口映射',
        expected: expectedPorts || '未显式映射',
        actual: containersQuery.isLoading ? '查询中...' : actualPorts || '—',
        tone: !expectedPorts ? 'neutral' : actualPorts ? 'success' : 'warning',
        statusText: !expectedPorts ? '无要求' : actualPorts ? '已监听' : '未检测到',
      },
      {
        key: 'mode',
        item: '部署方式与策略',
        expected: `${deployMode} · ${transport}`,
        actual: `重启策略：${restartPolicy}`,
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

  const hostColumns: ColumnsType<DeployHostOption> = [
    {
      title: '主机 / 地址',
      key: 'host',
      render: (_, r) => (
        <div>
          <Space size={6} wrap>
            <Typography.Text strong style={{ fontSize: 13 }}>{r.name}</Typography.Text>
            {r.last_connection_status === 'healthy' ? (
              <Tag color="success" style={{ marginInlineEnd: 0 }}>SSH 正常</Tag>
            ) : r.last_connection_status === 'unhealthy' ? (
              <Tag color="error" style={{ marginInlineEnd: 0 }}>SSH 异常</Tag>
            ) : null}
          </Space>
          <div className="ud-mono" style={{ fontSize: 11, color: 'var(--ud-text-secondary)', marginTop: 2 }}>
            {`${r.username}@${r.host}:${r.port}`}
          </div>
        </div>
      ),
    },
    {
      title: '容器状态',
      key: 'container',
      width: 120,
      render: (_, r) => {
        const c = containerByHostId.get(r.id)
        if (!c) return <StatusPill tone="neutral">未部署</StatusPill>
        return (
          <div>
            <StatusPill tone={c.state === 'running' ? 'success' : 'error'}>
              {c.state === 'running' ? '运行中' : c.state}
            </StatusPill>
            <div style={{ fontSize: 11, color: 'var(--ud-text-secondary)', marginTop: 2 }}>
              {c.status}
            </div>
          </div>
        )
      },
    },
    {
      title: '实时 CPU / 内存',
      key: 'stats',
      width: 170,
      render: (_, r) => {
        const c = containerByHostId.get(r.id)
        if (!c || (!c.cpu_percent && !c.mem_usage)) {
          return <Typography.Text type="secondary" style={{ fontSize: 12 }}>-</Typography.Text>
        }
        return (
          <div style={{ fontSize: 12 }}>
            <div>
              CPU <Typography.Text className="ud-mono">{c.cpu_percent || '-'}</Typography.Text>
            </div>
            <div style={{ color: 'var(--ud-text-secondary)' }}>
              <span className="ud-mono">{c.mem_usage || '-'}</span>
              {c.mem_percent ? ` (${c.mem_percent})` : ''}
            </div>
          </div>
        )
      },
    },
    {
      title: '操作',
      key: 'ops',
      width: 72,
      render: () =>
        onOpenDocker ? (
          <Button size="small" type="link" icon={<FileTextOutlined />} onClick={onOpenDocker} style={{ padding: 0 }}>
            日志
          </Button>
        ) : null,
    },
  ]

  const runColumns: ColumnsType<PipelineRun> = [
    {
      title: '状态',
      dataIndex: 'status',
      width: 90,
      render: (status: PipelineRun['status']) => {
        const map: Record<string, { tone: 'success' | 'error' | 'running' | 'warning' | 'neutral'; text: string }> = {
          success: { tone: 'success', text: '成功' },
          failed: { tone: 'error', text: '失败' },
          running: { tone: 'running', text: '运行中' },
          pending: { tone: 'neutral', text: '排队中' },
          waiting_approval: { tone: 'warning', text: '待审批' },
          cancelled: { tone: 'neutral', text: '已取消' },
        }
        const meta = map[status] ?? { tone: 'neutral', text: status }
        return <StatusPill tone={meta.tone}>{meta.text}</StatusPill>
      },
    },
    {
      title: '触发参数 / 版本',
      dataIndex: 'parameters',
      render: (params: Record<string, string> | undefined) => {
        const entries = Object.entries(params ?? {}).filter(([, v]) => Boolean(v))
        if (!entries.length) return <Typography.Text type="secondary">默认参数</Typography.Text>
        return (
          <Space size={4} wrap>
            {entries.slice(0, 3).map(([k, v]) => (
              <Tag key={k} className="ud-mono" style={{ fontSize: 11 }}>{`${k}=${v}`}</Tag>
            ))}
          </Space>
        )
      },
    },
    {
      title: '耗时 / 触发人',
      key: 'meta',
      width: 140,
      render: (_, r) => (
        <span style={{ fontSize: 12 }}>
          {r.triggered_by || '-'} · <span className="ud-mono">{formatDuration(r)}</span>
        </span>
      ),
    },
    {
      title: '时间',
      dataIndex: 'created_at',
      width: 125,
      render: (v: string) => (v ? dayjs(v).format('MM-DD HH:mm:ss') : '-'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 145,
      render: (_, r) => (
        <Space size={4}>
          <Button type="link" size="small" style={{ padding: 0 }} onClick={() => navigate(`/pipelines/dag-runs/${r.id}`)}>
            日志
          </Button>
          {r.status === 'success' && pipelineQuery.data?.id && (
            <Popconfirm
              title="确认以此次参数重新发布（回滚）？"
              onConfirm={() => rollbackMutation.mutate(r.parameters ?? {})}
            >
              <Button size="small" type="link" icon={<RollbackOutlined />} loading={rollbackMutation.isPending}>
                重跑
              </Button>
            </Popconfirm>
          )}
        </Space>
      ),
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

  const kpiCardStyle: React.CSSProperties = {
    background: 'var(--ud-surface, #ffffff)',
    border: '1px solid var(--ud-border, #e5e7eb)',
    borderRadius: 12,
    padding: '14px 16px',
    minWidth: 0,
  }

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      {/* 1. 顶部 4 格实时运行 KPI 条 */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))',
          gap: 12,
        }}
      >
        <div style={kpiCardStyle}>
          <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginBottom: 6 }}>
            容器运行态 / 目标主机
          </div>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
            <span style={{ fontSize: 20, fontWeight: 700 }} className="ud-mono">
              {runningContainers.length} / {targetHosts.length}
            </span>
            <StatusPill
              tone={
                targetHosts.length === 0
                  ? 'neutral'
                  : runningContainers.length >= targetHosts.length
                    ? 'success'
                    : runningContainers.length > 0
                      ? 'warning'
                      : 'error'
              }
            >
              {targetHosts.length === 0
                ? '待绑定主机'
                : runningContainers.length >= targetHosts.length
                  ? '全部运行中'
                  : runningContainers.length > 0
                    ? '部分在线'
                    : '未运行'}
            </StatusPill>
          </div>
          <div style={{ fontSize: 11, color: 'var(--ud-text-secondary)', marginTop: 4 }}>
            {primaryContainer?.cpu_percent || primaryContainer?.mem_usage
              ? `CPU ${primaryContainer.cpu_percent || '-'} · 内存 ${primaryContainer.mem_usage || '-'}`
              : `环境主机池共 ${allHosts.length} 台`}
          </div>
        </div>

        <div style={kpiCardStyle}>
          <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginBottom: 6 }}>
            当前运行镜像
          </div>
          <Tooltip title={uniqueRunningImages.join(' / ') || '暂无运行中容器'}>
            <div
              className="ud-mono"
              style={{
                fontSize: 14,
                fontWeight: 600,
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {uniqueRunningImages[0] || '未部署'}
            </div>
          </Tooltip>
          <div style={{ marginTop: 6 }}>
            {imageDrift ? (
              <StatusPill tone="warning">多机版本不一致</StatusPill>
            ) : uniqueRunningImages.length === 1 ? (
              <Typography.Text type="secondary" style={{ fontSize: 11 }}>
                全主机镜像版本一致
              </Typography.Text>
            ) : (
              <Typography.Text type="secondary" style={{ fontSize: 11 }}>
                首次发布后自动采集
              </Typography.Text>
            )}
          </div>
        </div>

        <div style={kpiCardStyle}>
          <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginBottom: 6 }}>
            暴露端口 & 运行时长
          </div>
          <div
            className="ud-mono"
            style={{
              fontSize: 14,
              fontWeight: 600,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {primaryContainer?.ports || expectedPorts || '—'}
          </div>
          <div style={{ fontSize: 11, color: 'var(--ud-text-secondary)', marginTop: 6 }}>
            {primaryContainer?.status || '等待容器启动'}
          </div>
        </div>

        <div style={kpiCardStyle}>
          <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginBottom: 6 }}>
            最近一次发布
          </div>
          {latestRun ? (
            <>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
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
                <span style={{ fontSize: 12 }} className="ud-mono">
                  {formatDuration(latestRun)}
                </span>
              </div>
              <div style={{ fontSize: 11, color: 'var(--ud-text-secondary)', marginTop: 6 }}>
                {latestRun.triggered_by || '-'} · {dayjs(latestRun.created_at).format('MM-DD HH:mm')}
              </div>
            </>
          ) : (
            <>
              <div style={{ fontSize: 14, fontWeight: 600 }}>暂无记录</div>
              <div style={{ fontSize: 11, color: 'var(--ud-text-secondary)', marginTop: 6 }}>
                点击顶部「发起部署」执行首次发布
              </div>
            </>
          )}
        </div>
      </div>

      {hostErrors.length > 0 && (
        <Alert
          type="warning"
          showIcon
          message={`有 ${hostErrors.length} 台主机实时容器状态采集失败`}
          description={hostErrors.map((e) => `${e.host_name}: ${e.error}`).join('；')}
        />
      )}

      {/* 2. 双栏主体：左栏（期望 vs 实际 + 最近发布），右栏（构建发布摘要 + 目标主机与资源） */}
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
              <Space size={6}>
                <Button
                  size="small"
                  icon={<ReloadOutlined />}
                  loading={containersQuery.isFetching}
                  onClick={() => void containersQuery.refetch()}
                >
                  刷新
                </Button>
                {onOpenDocker && (
                  <Button size="small" onClick={onOpenDocker}>
                    管理容器
                  </Button>
                )}
              </Space>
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

          <GlassCard
            title="最近发布记录"
            extra={
              <Space size={6}>
                {onOpenDeployments && (
                  <Button size="small" type="link" onClick={onOpenDeployments}>
                    查看全部
                  </Button>
                )}
                <Button size="small" onClick={onOpenPipeline}>
                  高级编排
                </Button>
              </Space>
            }
          >
            {pipelineQuery.isLoading || runsQuery.isLoading ? (
              <Skeleton active paragraph={{ rows: 3 }} />
            ) : (runsQuery.data?.items ?? []).length === 0 ? (
              <Alert
                type="info"
                showIcon
                message="尚无主机发布记录"
                description="点击页头「发起部署」即可一键触发编译、推镜像并部署至目标 Docker 主机。"
              />
            ) : (
              <Table
                rowKey="id"
                size="small"
                columns={runColumns}
                dataSource={runsQuery.data?.items ?? []}
                pagination={false}
              />
            )}
          </GlassCard>
        </div>

        <div className="ud-overview-col">
          <GlassCard
            title={
              <Space>
                <DeploymentUnitOutlined />
                <span>构建与发布配置摘要</span>
              </Space>
            }
            extra={
              <Space size={4}>
                {onOpenBuildConfig && (
                  <Button size="small" type="link" icon={<ToolOutlined />} onClick={onOpenBuildConfig}>
                    构建配置
                  </Button>
                )}
                {onOpenDeployConfig && (
                  <Button size="small" type="link" icon={<SettingOutlined />} onClick={onOpenDeployConfig}>
                    部署配置
                  </Button>
                )}
              </Space>
            }
          >
            <Descriptions size="small" column={1} bordered>
              <Descriptions.Item label="源码仓库">
                <Typography.Text className="ud-mono" style={{ fontSize: 12 }} copyable={!!app.git_repo}>
                  {app.git_repo || '-'}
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
              <Descriptions.Item label="流水线链路">
                <Typography.Text code style={{ fontSize: 12 }}>
                  {nodes.length > 0
                    ? nodes.map((n) => n.node_name).join(' → ')
                    : '未编排（发起部署时自动初始化）'}
                </Typography.Text>
              </Descriptions.Item>
            </Descriptions>
          </GlassCard>

          <GlassCard
            title={
              <Space>
                <CloudServerOutlined />
                <span>目标主机与实时资源（{env.name}）</span>
              </Space>
            }
          >
            {hostsQuery.isLoading ? (
              <Skeleton active paragraph={{ rows: 3 }} />
            ) : targetHosts.length === 0 ? (
              <Alert
                type="warning"
                showIcon
                message="当前环境暂无匹配的部署主机"
                description="请到「系统设置 → 部署资源 → 部署主机」添加主机并打上该环境允许的标签。"
              />
            ) : (
              <Table
                rowKey="id"
                size="small"
                columns={hostColumns}
                dataSource={targetHosts}
                pagination={false}
              />
            )}
          </GlassCard>
        </div>
      </div>
    </Space>
  )
}
