import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { CopyOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Card,
  Select,
  Space,
  Spin,
  Table,
  Tabs,
  Tag,
  Tooltip,
  Tree,
  Typography,
  message,
} from 'antd'
import type { DataNode } from 'antd/es/tree'
import dayjs from 'dayjs'
import {
  getDeploymentEvents,
  getDeploymentPodLog,
  getDeploymentResources,
  type WorkloadDeployment,
} from '../../api/deployments'
import type { DeploymentRecord } from '../../types/deployment'
import { queuePositionText } from '../../types/deployment'
import LogViewer from '../LogViewer'
import StatusTag, { k8sStatusToTag } from '../StatusTag'

/** 部署活动期状态：日志/事件查询按此提高轮询频率 */
const deploymentActive = (status: string) =>
  ['pending', 'running', 'pending_approval', 'approved'].includes(status)

/**
 * 部署运行时详情：资源树（AntD Tree）+ Pod 事件 + 实时日志（活动期 3s 轮询 + SSE 推送）。
 * 用于部署历史行展开区域。
 */
export default function DeploymentDetail({ record }: { record: DeploymentRecord }) {
  const navigate = useNavigate()
  const [selectedPod, setSelectedPod] = useState<string | null>(null)
  const [selectedContainer, setSelectedContainer] = useState<string | null>(null)
  const [previousLog, setPreviousLog] = useState(false)

  const resourcesQuery = useQuery({
    queryKey: ['deployment-resources', record.id],
    queryFn: () => getDeploymentResources(record.id),
    refetchInterval: 60000, // 60s 兜底：常态由 SSE 推送驱动（useSSEInvalidation）
  })

  const tree: WorkloadDeployment[] = useMemo(() => resourcesQuery.data ?? [], [resourcesQuery.data])

  // 默认选中第一个 Pod
  const defaultPod = tree[0]?.pods[0]?.name ?? null
  const activePod = selectedPod ?? defaultPod

  // Pod/容器切换后崩溃前日志视图失效（新实例的 previous 是另一份内容）
  useEffect(() => {
    setPreviousLog(false)
  }, [activePod, selectedContainer])

  // 当前 Pod 是否发生过重启（有崩溃前日志可看）
  const hasRestarts = !!tree
    .flatMap((d) => d.pods)
    .some((p) => p.name === activePod && p.restarts > 0)

  const eventsQuery = useQuery({
    queryKey: ['deployment-events', record.id, activePod],
    queryFn: () => getDeploymentEvents(record.id, activePod ?? undefined),
    refetchInterval: 60000, // 60s 兜底：常态由 SSE 推送驱动（useSSEInvalidation）
    enabled: !!activePod,
  })

  // 部署活动期（pending/running/pending_approval/approved）Pod 日志 3s 轮询保证准实时，
  // 其余（终态/审批等）维持 60s 兜底；SSE 部署事件仍即时失效驱动。
  // 崩溃前日志是静态快照，不轮询
  const logPollingMs: number | false = previousLog
    ? false
    : deploymentActive(record.status)
      ? 3000
      : 60000
  const logQuery = useQuery({
    queryKey: ['deployment-pod-log', record.id, activePod, selectedContainer, previousLog],
    queryFn: () =>
      getDeploymentPodLog(record.id, activePod!, selectedContainer ?? undefined, 1000, previousLog),
    refetchInterval: logPollingMs, // 活动期 3s；终态/崩溃视图 60s 兜底，常态由 SSE 推送驱动（useSSEInvalidation）
    enabled: !!activePod,
  })

  const logLines = useMemo(
    () => (logQuery.data?.log ? logQuery.data.log.replace(/\n$/, '').split('\n') : []),
    [logQuery.data],
  )

  const treeData: DataNode[] = useMemo(() => {
    const appNode: DataNode = {
      title: (
        <Space>
          <Typography.Text strong>Application</Typography.Text>
          <Typography.Text code>{record.application?.name ?? record.application_id}</Typography.Text>
          <StatusTag status={record.status} text={queuePositionText(record)} />
          {record.pipeline_run_id && (
            <Typography.Link
              onClick={() => navigate(`/pipelines/dag-runs/${record.pipeline_run_id}`)}
            >
              来源流水线运行
            </Typography.Link>
          )}
        </Space>
      ),
      key: 'app',
      children: tree.map((deploy) => ({
        title: (
          <Space>
            <Typography.Text strong>Deployment</Typography.Text>
            <Typography.Text code>{deploy.name}</Typography.Text>
            <Tag>
              {deploy.ready}/{deploy.replicas} ready
            </Tag>
          </Space>
        ),
        key: `deploy-${deploy.name}`,
        children: deploy.pods.map((pod) => {
          const tag = k8sStatusToTag(pod.status)
          return {
            title: (
              <Space
                onClick={(e) => {
                  e.stopPropagation()
                  setSelectedPod(pod.name)
                  setSelectedContainer(null)
                }}
                style={{ cursor: 'pointer' }}
              >
                <Typography.Text>Pod</Typography.Text>
                <Typography.Text code>{pod.name}</Typography.Text>
                <StatusTag status={tag.status} text={tag.text} />
                <Tooltip title="重启次数">
                  <Typography.Text type="secondary">↻{pod.restarts}</Typography.Text>
                </Tooltip>
              </Space>
            ),
            key: `pod-${pod.name}`,
            children: pod.containers.map((c) => {
              const cTag = k8sStatusToTag(c.state === 'Running' ? 'Running' : (c.state_reason || c.state))
              return {
                title: (
                  <Space onClick={(e) => e.stopPropagation()}>
                    <Typography.Text>Container</Typography.Text>
                    <Typography.Text code>{c.name}</Typography.Text>
                    <StatusTag status={cTag.status} text={`${cTag.text}${c.ready ? ' · ready' : ''}`} />
                    <Tooltip title={c.image}>
                      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                        {c.image.split('/').pop()}
                      </Typography.Text>
                    </Tooltip>
                  </Space>
                ),
                key: `pod-${pod.name}-container-${c.name}`,
                selectable: false,
              }
            }),
          }
        }),
      })),
    }
    return [appNode]
  }, [tree, record, navigate])

  const eventColumns = [
    {
      title: '时间',
      dataIndex: 'last_seen',
      width: 160,
      render: (v: string) => dayjs(v).format('MM-DD HH:mm:ss'),
    },
    {
      title: '类型',
      dataIndex: 'type',
      width: 90,
      render: (v: string) =>
        v === 'Warning' ? <StatusTag status="failed" text="Warning" /> : <StatusTag status="success" text="Normal" />,
    },
    { title: '原因', dataIndex: 'reason', width: 140 },
    { title: '对象', dataIndex: 'object_name', width: 200, ellipsis: true },
    { title: '消息', dataIndex: 'message', ellipsis: true },
  ]

  return (
    <Tabs
      size="small"
      items={[
        {
          key: 'tree',
          label: '资源树',
          children: resourcesQuery.isLoading ? (
            <Spin style={{ display: 'block', margin: '32px auto' }} />
          ) : tree.length === 0 ? (
            <Alert type="info" showIcon message="该命名空间下暂无工作负载（部署可能尚未执行或已被清理）" />
          ) : (
            <div style={{ maxHeight: 320, overflow: 'auto' }}>
              {/* 默认全链展开到 Container 叶子（对齐原型：Application→Deployment→Pod→Container 一屏可见） */}
              <Tree
                treeData={treeData}
                defaultExpandedKeys={[
                  'app',
                  ...tree.flatMap((d) => [`deploy-${d.name}`, ...d.pods.map((p) => `pod-${p.name}`)]),
                ]}
                blockNode
                selectable={false}
              />
            </div>
          ),
        },
        {
          key: 'events',
          label: 'Pod 事件',
          children: (
            <Table
              rowKey={(e) => `${e.object_name}-${e.reason}-${e.last_seen}`}
              size="small"
              loading={eventsQuery.isFetching}
              dataSource={eventsQuery.data ?? []}
              columns={eventColumns}
              pagination={{ pageSize: 5, hideOnSinglePage: true }}
              locale={{ emptyText: '暂无事件' }}
            />
          ),
        },
        {
          key: 'logs',
          label: (
            <Space size={4}>
              实时日志
              {activePod ? <Typography.Text type="secondary" style={{ fontSize: 12 }}>{activePod}</Typography.Text> : null}
            </Space>
          ),
          children: !activePod ? (
            <Alert type="info" showIcon message="暂无运行中的 Pod，无法查看日志" />
          ) : (
            <Card size="small" styles={{ body: { padding: 12 } }}>
              <Space wrap style={{ marginBottom: 8 }}>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  {previousLog
                    ? '正在查看崩溃前的上一次容器日志（静态快照）'
                    : deploymentActive(record.status)
                      ? '部署事件即时刷新 · 3s 轮询'
                      : '60s 兜底刷新'}
                  （tail 1000 行）
                  {logQuery.isFetching ? ' · 拉取中…' : ''}
                </Typography.Text>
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
                {logQuery.isError && <StatusTag status="failed" text="集群不可达" />}
                {(() => {
                  const pod = tree.flatMap((d) => d.pods).find((p) => p.name === activePod)
                  if (!pod || pod.containers.length === 0) return null
                  return (
                    <Select
                      size="small"
                      style={{ width: 180 }}
                      placeholder="选择容器"
                      value={selectedContainer ?? pod.containers[0].name}
                      onChange={setSelectedContainer}
                      options={pod.containers.map((c) => ({
                        label: `${c.name}${c.ready ? ' ✓' : ''}`,
                        value: c.name,
                      }))}
                    />
                  )
                })()}
              </Space>
              {logQuery.isLoading ? (
                <Spin style={{ display: 'block', margin: '24px auto' }} />
              ) : (
                <LogViewer
                  lines={logLines}
                  height={280}
                  showLineNumbers
                  emptyText="暂无日志输出（容器可能尚未打印日志）"
                  extra={
                    <Button
                      size="small"
                      icon={<CopyOutlined />}
                      disabled={logLines.length === 0}
                      onClick={async () => {
                        try {
                          await navigator.clipboard.writeText(logLines.join('\n'))
                          message.success('日志已复制')
                        } catch {
                          message.error('复制失败')
                        }
                      }}
                    >
                      复制
                    </Button>
                  }
                />
              )}
            </Card>
          ),
        },
      ]}
    />
  )
}
