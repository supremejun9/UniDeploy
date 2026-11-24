import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ReloadOutlined } from '@ant-design/icons'
import { Alert, Button, Modal, Select, Space, Spin, Table, Tabs, Tag } from 'antd'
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
  onClose,
}: DeploymentDiagnosticsModalProps) {
  const [selectedPod, setSelectedPod] = useState<string | null>(null)

  const resourcesQuery = useQuery({
    queryKey: ['deployment-resources', deploymentId],
    queryFn: () => getDeploymentResources(deploymentId),
    enabled: open,
    refetchInterval: 60000,
  })

  const eventsQuery = useQuery({
    queryKey: ['deployment-events', deploymentId],
    queryFn: () => getDeploymentEvents(deploymentId),
    enabled: open,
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

  const logQuery = useQuery({
    queryKey: ['deployment-diagnosis-pod-log', deploymentId, selectedPod],
    queryFn: () => getDeploymentPodLog(deploymentId, selectedPod!),
    enabled: open && !!selectedPod,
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
      title="部署诊断"
      destroyOnHidden
    >
      <Tabs
        size="small"
        defaultActiveKey={mode}
        items={[
          {
            key: 'events',
            label: `Events${warningCount > 0 ? `（${warningCount} Warning）` : ''}`,
            children: eventsQuery.isFetching && events.length === 0 ? (
              <Spin style={{ display: 'block', margin: '24px auto' }} />
            ) : (
              <Table<PodEvent>
                rowKey={(e) => `${e.object_name}-${e.reason}-${e.last_seen}`}
                size="small"
                loading={eventsQuery.isFetching}
                dataSource={events}
                columns={eventColumns}
                pagination={{ pageSize: 8, hideOnSinglePage: true }}
                locale={{ emptyText: '暂无事件（Pod 可能尚未创建，可稍后刷新）' }}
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
                  {pods.some((p) => p.restarts > 0) && (
                    <Tag color="warning">存在重启 Pod，日志可能不完整</Tag>
                  )}
                </Space>
                {!selectedPod ? (
                  <Alert type="info" showIcon message="选择 Pod 后拉取其容器尾部日志（tail 1000 行）" />
                ) : logQuery.isLoading ? (
                  <Spin style={{ display: 'block', margin: '24px auto' }} />
                ) : (
                  <LogViewer
                    lines={logLines}
                    height={280}
                    emptyText="暂无日志输出（容器可能尚未打印日志或已清理）"
                  />
                )}
              </div>
            ),
          },
        ]}
      />
    </Modal>
  )
}
