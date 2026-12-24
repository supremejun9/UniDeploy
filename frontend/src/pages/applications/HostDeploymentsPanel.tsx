import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { PlayCircleOutlined, ReloadOutlined, RollbackOutlined } from '@ant-design/icons'
import { Alert, Button, Popconfirm, Skeleton, Space, Table, Typography, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { getApplicationPipeline, listPipelineRuns, triggerPipelineBuild } from '../../api/pipelines'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm } from '../../auth/permissions'
import DisabledWithReason from '../../components/DisabledWithReason'
import StatusPill from '../../components/ui/StatusPill'
import { useAuthStore } from '../../stores/authStore'
import { formatDuration } from '../../utils/format'
import type { PipelineRun } from '../../types/pipeline'

interface HostDeploymentsPanelProps {
  applicationId: string
  environmentId?: string
  onOpenPipeline: () => void
}

export default function HostDeploymentsPanel({
  applicationId,
  environmentId,
  onOpenPipeline,
}: HostDeploymentsPanelProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDeploy =
    hasPerm(user, permissions, PERM.DeploymentsCreate) ||
    hasPerm(user, permissions, PERM.PipelinesTrigger)
  const [page, setPage] = useState(1)
  const pageSize = 10

  const pipelineQuery = useQuery({
    queryKey: ['pipeline', applicationId, environmentId ?? ''],
    queryFn: () => getApplicationPipeline(applicationId, environmentId),
    enabled: !!environmentId,
    retry: false,
  })

  const runsQuery = useQuery({
    queryKey: ['host-deployments-history', applicationId, environmentId ?? '', pipelineQuery.data?.id ?? '', page],
    queryFn: () =>
      listPipelineRuns({
        pipeline_id: pipelineQuery.data?.id,
        application_id: applicationId,
        environment_id: environmentId,
        page,
        page_size: pageSize,
      }),
    enabled: !!pipelineQuery.data?.id,
  })

  const rollbackMutation = useMutation({
    mutationFn: (params: Record<string, string>) => triggerPipelineBuild(pipelineQuery.data!.id, params),
    onSuccess: (run) => {
      message.success('已发起重新发布 / 回滚流水线')
      navigate(`/pipelines/dag-runs/${run.id}`)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const columns: ColumnsType<PipelineRun> = [
    {
      title: '状态',
      dataIndex: 'status',
      width: 100,
      render: (s: PipelineRun['status']) => {
        if (s === 'success') return <StatusPill tone="success">成功</StatusPill>
        if (s === 'failed') return <StatusPill tone="error">失败</StatusPill>
        if (s === 'running' || s === 'pending') return <StatusPill tone="running" pulsing>运行中</StatusPill>
        return <StatusPill tone="neutral">{s}</StatusPill>
      },
    },
    {
      title: '版本 / 触发参数',
      dataIndex: 'parameters',
      render: (params: Record<string, string>) => {
        const entries = Object.entries(params ?? {}).filter(([, v]) => !!v)
        if (entries.length === 0) return <Typography.Text type="secondary">默认参数</Typography.Text>
        return (
          <Space size={4} wrap>
            {entries.map(([k, v]) => (
              <Typography.Text key={k} code style={{ fontSize: 12 }}>
                {k}={v}
              </Typography.Text>
            ))}
          </Space>
        )
      },
    },
    { title: '触发人', dataIndex: 'triggered_by', width: 120 },
    {
      title: '耗时',
      dataIndex: 'duration_seconds',
      width: 90,
      render: (sec: number | null) => formatDuration(sec),
    },
    {
      title: '触发时间',
      dataIndex: 'created_at',
      width: 170,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 190,
      fixed: 'right',
      render: (_, r) => (
        <Space>
          <Button size="small" type="link" onClick={() => navigate(`/pipelines/dag-runs/${r.id}`)}>
            查看详情
          </Button>
          {canDeploy && r.status === 'success' && pipelineQuery.data?.id ? (
            <Popconfirm
              title="按本次触发参数重新发布 / 回滚？"
              description="将沿用该次运行的触发参数重新执行本环境主机部署流水线"
              onConfirm={() => rollbackMutation.mutate(r.parameters ?? {})}
            >
              <Button size="small" icon={<RollbackOutlined />} loading={rollbackMutation.isPending}>
                重跑/回滚
              </Button>
            </Popconfirm>
          ) : null}
        </Space>
      ),
    },
  ]

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 14 }}>
        <Typography.Text type="secondary">
          Docker 主机环境每次发布均由 DAG 流水线驱动，此处汇总该环境全部历史发布与回滚记录。
        </Typography.Text>
        <Space>
          <Button icon={<ReloadOutlined />} onClick={() => void runsQuery.refetch()} loading={runsQuery.isFetching}>
            刷新
          </Button>
          {canDeploy ? (
            <Button type="primary" icon={<PlayCircleOutlined />} onClick={onOpenPipeline}>
              发起发布
            </Button>
          ) : (
            <DisabledWithReason reason="需要 deployments:create 或 pipelines:trigger 权限">
              <Button type="primary" icon={<PlayCircleOutlined />} disabled>
                发起发布
              </Button>
            </DisabledWithReason>
          )}
        </Space>
      </div>

      {runsQuery.isLoading || pipelineQuery.isLoading ? (
        <Skeleton active paragraph={{ rows: 4 }} />
      ) : runsQuery.isError ? (
        <Alert type="error" showIcon message={extractErrorMessage(runsQuery.error)} />
      ) : (runsQuery.data?.items ?? []).length === 0 ? (
        <Alert
          type="info"
          showIcon
          message="暂无主机部署记录"
          description="请先在「部署配置」或「流水线」完成目标主机与容器参数配置，然后触发一次发布。"
        />
      ) : (
        <Table
          rowKey="id"
          scroll={{ x: 'max-content' }}
          columns={columns}
          dataSource={runsQuery.data?.items ?? []}
          pagination={{
            current: page,
            pageSize,
            total: runsQuery.data?.total ?? 0,
            onChange: (next) => setPage(next),
            showSizeChanger: false,
          }}
        />
      )}
    </div>
  )
}
