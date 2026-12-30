import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { ReloadOutlined } from '@ant-design/icons'
import { Alert, Button, Modal, Select, Space, Spin, Table, Tabs, Tag, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  getDeploymentEvents,
  getDeploymentPodLog,
  getDeploymentResources,
  type PodEvent,
} from '../../api/deployments'
import LogViewer from '../LogViewer'
import StatusTag from '../StatusTag'

export type DiagnosticsMode = 'logs' | 'events'

interface DeploymentDiagnosticsModalProps {
  deploymentId: string
  open: boolean
  /** 打开时默认聚焦的诊断页签（查看日志 / 查看 Events 入口各自直达） */
  mode: DiagnosticsMode
  /** 部署处于活动期（pending/running/pending_approval/approved）时日志 3s 轮询 */
  active?: boolean
  /** DAG 来源流水线运行 ID，有值时标题区展示跳转链接 */
  pipelineRunId?: string
  onClose: () => void
}

interface PodOption {
  key: string
  name: string
  status: string
  restarts: number
}

/**
 * 部署诊断弹层：资源表「查看日志 / 查看 Events」快捷入口的承载面板。
 * 复用既有事件 / Pod 日志 / 资源 API，Warning 事件排前直击根因。
 */
export default function DeploymentDiagnosticsModal({
  deploymentId,
  open,
  mode,
  active = false,
  pipelineRunId,
  onClose,
}: DeploymentDiagnosticsModalProps) {
  const navigate = useNavigate()
  const [selectedPod, setSelectedPod] = useState<string | null>(null)
  const [previousLog, setPreviousLog] = useState(false)

  useEffect(() => {
    setSelectedPod(null)
    setPreviousLog(false)
  }, [deploymentId, open])

  const resourcesQuery = useQuery({
    queryKey: ['deployment-resources', deploymentId],
    queryFn: () => getDeploymentResources(deploymentId),
    enabled: open,
    refetchInterval: active ? 15000 : false,
  })

  const eventsQuery = useQuery({
    queryKey: ['deployment-events', deploymentId],
    queryFn: () => getDeploymentEvents(deploymentId),
    enabled: open,
    refetchInterval: active ? 15000 : false,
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

  const pods: PodOption[] = useMemo(
    () =>
      (resourcesQuery.data ?? []).flatMap((d) =>
        d.pods.map((p) => ({
          key: `${d.name}/${p.name}`,
          name: p.name,
          status: p.status,
          restarts: p.restarts,
        })),
      ),
    [resourcesQuery.data],
  )

  // 默认选中第一个 Pod，打开即见日志
  const activePod = selectedPod ?? pods[0]?.name ?? null

  // Pod 切换后崩溃前日志视图失效（新实例的 previous 是另一份内容）
  useEffect(() => {
    setPreviousLog(false)
  }, [activePod])

  const hasRestarts = pods.some((p) => p.name === activePod && p.restarts > 0)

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

  // 活动期 3s 轮询保证准实时，终态 60s 兜底（常态由 SSE 推送驱动）；崩溃前日志是静态快照不轮询
  const logQuery = useQuery({
    queryKey: ['deployment-diagnosis-pod-log', deploymentId, activePod, previousLog],
    queryFn: () => getDeploymentPodLog(deploymentId, activePod!, undefined, 1000, previousLog),
    enabled: open && !!activePod,
    refetchInterval: previousLog ? false : active ? 3000 : false,
  })
  const logLines = useMemo(
    () => (logQuery.data?.log ? logQuery.data.log.replace(/\n$/, '').split('\n') : []),
    [logQuery.data],
  )

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      width={880}
      title={
        <Space>
          部署诊断
          {pipelineRunId && (
            <Typography.Link
              style={{ fontSize: 13, fontWeight: 400 }}
              onClick={() => navigate(`/pipelines/dag-runs/${pipelineRunId}`)}
            >
              来源流水线运行
            </Typography.Link>
          )}
        </Space>
      }
      destroyOnHidden
    >
      <Tabs
        size="small"
        defaultActiveKey={mode}
        items={[
          {
            key: 'logs',
            label: '日志',
            children: (
              <div>
                <Space wrap style={{ marginBottom: 8 }}>
                  <Select
                    style={{ width: 260 }}
                    placeholder="选择 Pod 查看日志"
                    value={activePod ?? undefined}
                    onChange={setSelectedPod}
                    options={pods.map((p) => ({ label: p.name, value: p.name }))}
                    notFoundContent="暂无 Pod"
                  />
                  {activePod && (
                    <Button
                      size="small"
                      icon={<ReloadOutlined />}
                      loading={logQuery.isFetching}
                      onClick={() => logQuery.refetch()}
                    >
                      刷新
                    </Button>
                  )}
                  {hasRestarts && (
                    <Button
                      size="small"
                      danger={previousLog}
                      type={previousLog ? 'primary' : 'default'}
                      onClick={() => setPreviousLog((v) => !v)}
                    >
                      {previousLog ? '返回当前日志' : '查看上次崩溃日志'}
                    </Button>
                  )}
                  {!hasRestarts && pods.some((p) => p.restarts > 0) && (
                    <Tag color="warning">存在重启 Pod，日志可能不完整</Tag>
                  )}
                  {activePod && (
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      {previousLog
                        ? '正在查看崩溃前的上一次容器日志（静态快照）'
                        : active
                          ? '3s 轮询'
                          : '60s 兜底刷新'}
                      （tail 1000 行）
                    </Typography.Text>
                  )}
                </Space>
                {!activePod ? (
                  <Alert type="info" showIcon message="选择 Pod 后拉取其容器尾部日志（tail 1000 行）" />
                ) : logQuery.isLoading ? (
                  <Spin style={{ display: 'block', margin: '24px auto' }} />
                ) : (
                  <LogViewer
                    lines={logLines}
                    height={280}
                    showLineNumbers
                    emptyText="暂无日志输出（容器可能尚未打印日志或已清理）"
                  />
                )}
              </div>
            ),
          },
          {
            key: 'events',
            label: `Events${warningCount > 0 ? `（${warningCount} Warning）` : ''}`,
            children: eventsQuery.isFetching && events.length === 0 ? (
              <Spin style={{ display: 'block', margin: '24px auto' }} />
            ) : (
              <Table<PodEvent>
                rowKey={(e, idx) => `${e.object_name}-${e.reason}-${e.last_seen}-${idx}`}
                size="small"
                loading={eventsQuery.isFetching}
                dataSource={events}
                columns={eventColumns}
                pagination={{ pageSize: 8, hideOnSinglePage: true }}
                locale={{ emptyText: '暂无事件（Pod 可能尚未创建，可稍后刷新）' }}
              />
            ),
          },
        ]}
      />
    </Modal>
  )
}
