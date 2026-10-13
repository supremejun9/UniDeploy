import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ReloadOutlined, WarningOutlined } from '@ant-design/icons'
import { Alert, Button, Card, Select, Space, Spin, Table, Tabs, Tag, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  getDeploymentEvents,
  getDeploymentPodLog,
  getDeploymentResources,
  type PodEvent,
} from '../../api/deployments'
import LogViewer from '../LogViewer'
import StatusTag, { k8sStatusToTag } from '../StatusTag'
import { colors } from '../../theme/tokens'

interface FailedDeploymentPanelProps {
  deploymentId: string
}

interface PodRow {
  key: string
  deployment: string
  name: string
  status: string
  restarts: number
  state: string
  stateReason?: string
  ready: boolean
}

/**
 * 部署失败下钻面板：失败信息原位展示，免去跳转部署历史页翻行展开。
 * - Warning 事件优先展示（失败根因通常在 Warning 事件里）
 * - Pod 状态汇总（哪个 Pod 不 ready / CrashLoop）
 * - 日志入口（选中 Pod 拉取尾部日志）
 * 复用既有资源树 / 事件 / Pod 日志 API。
 */
export default function FailedDeploymentPanel({ deploymentId }: FailedDeploymentPanelProps) {
  const [selectedPod, setSelectedPod] = useState<string | null>(null)

  const resourcesQuery = useQuery({
    queryKey: ['deployment-resources', deploymentId],
    queryFn: () => getDeploymentResources(deploymentId),
    // 对齐平台「SSE 主驱动 + 60s 兜底轮询」约定：部署状态更新由 SSE 失效机制驱动刷新
    refetchInterval: 60000,
  })

  // 事件按 Pod 维度全部拉取（不过滤），Warning 排前便于直击根因
  const eventsQuery = useQuery({
    queryKey: ['deployment-events', deploymentId],
    queryFn: () => getDeploymentEvents(deploymentId),
    refetchInterval: 60000,
  })

  const events: PodEvent[] = useMemo(() => {
    const list = [...(eventsQuery.data ?? [])]
    list.sort((a, b) => {
      if (a.type !== b.type) return a.type === 'Warning' ? -1 : 1
      return dayjs(b.last_seen).valueOf() - dayjs(a.last_seen).valueOf()
    })
    return list
  }, [eventsQuery.data])

  const warningCount = events.filter((e) => e.type === 'Warning').length

  const pods: PodRow[] = useMemo(
    () =>
      (resourcesQuery.data ?? []).flatMap((d) =>
        d.pods.map((p) => ({
          key: `${d.name}/${p.name}`,
          deployment: d.name,
          name: p.name,
          status: p.status,
          restarts: p.restarts,
          state: p.containers[0]?.state ?? 'Unknown',
          stateReason: p.containers[0]?.state_reason,
          ready: p.containers.some((c) => c.ready),
        })),
      ),
    [resourcesQuery.data],
  )

  const eventColumns: ColumnsType<PodEvent> = [
    {
      title: '时间',
      dataIndex: 'last_seen',
      width: 140,
      render: (v: string) => dayjs(v).format('MM-DD HH:mm:ss'),
    },
    {
      title: '类型',
      dataIndex: 'type',
      width: 100,
      render: (v: string) =>
        v === 'Warning' ? <StatusTag status="failed" text="Warning" /> : <StatusTag status="success" text="Normal" />,
    },
    { title: '原因', dataIndex: 'reason', width: 150 },
    { title: '对象', dataIndex: 'object_name', width: 200, ellipsis: true },
    { title: '消息', dataIndex: 'message', ellipsis: true },
  ]

  const podColumns: ColumnsType<PodRow> = [
    { title: 'Deployment', dataIndex: 'deployment', width: 200, ellipsis: true },
    { title: 'Pod', dataIndex: 'name', ellipsis: true },
    {
      title: '状态',
      dataIndex: 'status',
      width: 110,
      render: (v: string) => {
        const tag = k8sStatusToTag(v)
        return <StatusTag status={tag.status} text={tag.text} />
      },
    },
    {
      title: '容器',
      dataIndex: 'state',
      width: 160,
      render: (v: string, row) => (
        <Space size={4}>
          <span>{row.stateReason || v}</span>
          {!row.ready && <Tag color="error">not ready</Tag>}
        </Space>
      ),
    },
    {
      title: '重启',
      dataIndex: 'restarts',
      width: 80,
      render: (v: number) => (v > 0 ? <Tag color="warning">↻{v}</Tag> : <span>0</span>),
    },
  ]

  const logQuery = useQuery({
    queryKey: ['deployment-failed-pod-log', deploymentId, selectedPod],
    queryFn: () => getDeploymentPodLog(deploymentId, selectedPod!),
    enabled: !!selectedPod,
  })
  const logLines = useMemo(
    () => (logQuery.data?.log ? logQuery.data.log.replace(/\n$/, '').split('\n') : []),
    [logQuery.data],
  )

  return (
    <Card
      size="small"
      title={
        <Space>
          <WarningOutlined style={{ color: colors.warning }} />
          <span>失败下钻</span>
          {warningCount > 0 && <Tag color="error">{warningCount} 条 Warning</Tag>}
        </Space>
      }
      style={{ marginTop: 16 }}
    >
      <Alert
        type="error"
        showIcon
        style={{ marginBottom: 12 }}
        message="部署失败，可在此排查 Pod 状态、最近事件（Warning 优先）与容器日志"
      />
      <Tabs
        size="small"
        items={[
          {
            key: 'events',
            label: `最近事件${warningCount > 0 ? `（${warningCount} Warning）` : ''}`,
            children: eventsQuery.isFetching && events.length === 0 ? (
              <Spin style={{ display: 'block', margin: '24px auto' }} />
            ) : (
              <Table<PodEvent>
                rowKey={(e) => `${e.object_name}-${e.reason}-${e.last_seen}`}
                size="small"
                loading={eventsQuery.isFetching}
                dataSource={events}
                columns={eventColumns}
                pagination={{ pageSize: 5, hideOnSinglePage: true }}
                locale={{ emptyText: '暂无事件（Pod 可能尚未创建，可稍后刷新或查看 ArgoCD 应用状态）' }}
              />
            ),
          },
          {
            key: 'pods',
            label: 'Pod 状态',
            children: resourcesQuery.isLoading ? (
              <Spin style={{ display: 'block', margin: '24px auto' }} />
            ) : pods.length === 0 ? (
              <Alert type="info" showIcon message="命名空间下暂无 Pod（部署可能尚未执行，或已被清理）" />
            ) : (
              <Table<PodRow>
                rowKey="key"
                size="small"
                loading={resourcesQuery.isFetching}
                dataSource={pods}
                columns={podColumns}
                pagination={false}
                locale={{ emptyText: '暂无 Pod' }}
              />
            ),
          },
          {
            key: 'logs',
            label: '日志',
            children: (
              <div>
                <Space wrap style={{ marginBottom: 8 }}>
                  <Select
                    style={{ width: 260 }}
                    placeholder="选择 Pod 查看日志"
                    value={selectedPod ?? undefined}
                    onChange={setSelectedPod}
                    options={pods.map((p) => ({ label: p.name, value: p.name }))}
                    notFoundContent="暂无 Pod"
                  />
                  {selectedPod && (
                    <Button
                      size="small"
                      icon={<ReloadOutlined />}
                      loading={logQuery.isFetching}
                      onClick={() => logQuery.refetch()}
                    >
                      刷新
                    </Button>
                  )}
                </Space>
                {!selectedPod ? (
                  <Alert type="info" showIcon message="选择 Pod 后拉取其容器尾部日志（tail 500 行）" />
                ) : logQuery.isLoading ? (
                  <Spin style={{ display: 'block', margin: '24px auto' }} />
                ) : (
                  <LogViewer
                    lines={logLines}
                    height={260}
                    emptyText="暂无日志输出（容器可能尚未打印日志或已清理）"
                  />
                )}
                {pods.length === 0 && (
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    无运行中的 Pod 时无法拉取日志
                  </Typography.Text>
                )}
              </div>
            ),
          },
        ]}
      />
    </Card>
  )
}
