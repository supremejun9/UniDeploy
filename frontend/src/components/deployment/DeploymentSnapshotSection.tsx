import { useMemo, useState } from 'react'
import {
  CameraOutlined,
  CloudServerOutlined,
  FileTextOutlined,
  LockOutlined,
  ProfileOutlined,
} from '@ant-design/icons'
import { Alert, Button, Select, Space, Table, Tabs, Tag, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import type {
  DeploymentSnapshotEvent,
  DeploymentSnapshotPod,
  DeploymentSnapshotPodLog,
  DeploymentSnapshotResource,
  DeploymentTerminalSnapshot,
} from '../../types/deployment'
import EmptyState from '../EmptyState'
import LogViewer from '../LogViewer'
import StatusTag from '../StatusTag'
import StatusPill from '../ui/StatusPill'
import { argoTone } from '../ui/statusMeta'
import { fontMono, ui } from '../../theme/tokens'

interface DeploymentSnapshotSectionProps {
  snapshot: DeploymentTerminalSnapshot
}

function logKey(item: DeploymentSnapshotPodLog, idx: number): string {
  return `${item.pod}/${item.container ?? ''}/${item.previous ? 'prev' : 'curr'}/${idx}`
}

export default function DeploymentSnapshotSection({ snapshot }: DeploymentSnapshotSectionProps) {
  const pods = useMemo(() => snapshot.pods ?? [], [snapshot.pods])
  const events = useMemo(() => snapshot.events ?? [], [snapshot.events])
  const podLogs = useMemo(() => snapshot.pod_logs ?? [], [snapshot.pod_logs])
  const resources = useMemo(() => snapshot.resources ?? [], [snapshot.resources])

  const defaultTab =
    snapshot.final_status === 'failed' && podLogs.length > 0
      ? 'logs'
      : pods.length > 0
        ? 'pods'
        : podLogs.length > 0
          ? 'logs'
          : events.length > 0
            ? 'events'
            : 'resources'

  const [activeTab, setActiveTab] = useState<string>(defaultTab)
  const [selectedLogKey, setSelectedLogKey] = useState<string | null>(null)

  const resolvedLogKey =
    selectedLogKey && podLogs.some((item, i) => logKey(item, i) === selectedLogKey)
      ? selectedLogKey
      : podLogs.length > 0
        ? logKey(podLogs[0], 0)
        : null

  const activeLog = useMemo(
    () => podLogs.find((item, i) => logKey(item, i) === resolvedLogKey) ?? null,
    [podLogs, resolvedLogKey],
  )

  const warningCount = useMemo(
    () => events.filter((e) => e.type === 'Warning').length,
    [events],
  )

  const jumpToPodLog = (podName: string) => {
    const idx = podLogs.findIndex((item) => item.pod === podName)
    if (idx >= 0) {
      setSelectedLogKey(logKey(podLogs[idx], idx))
    }
    setActiveTab('logs')
  }

  const podColumns: ColumnsType<DeploymentSnapshotPod> = [
    {
      title: 'Pod 名称',
      dataIndex: 'name',
      width: 240,
      render: (name: string) => (
        <Typography.Text copyable={{ text: name }} style={{ fontFamily: fontMono, fontSize: 12 }}>
          {name}
        </Typography.Text>
      ),
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 108,
      render: (st: string) => (
        <Tag color={st === 'Running' || st === 'Succeeded' ? 'success' : st === 'Failed' ? 'error' : 'warning'}>
          {st}
        </Tag>
      ),
    },
    {
      title: '容器与镜像',
      key: 'containers',
      minWidth: 260,
      render: (_, pod) => {
        const list = pod.containers ?? []
        if (list.length === 0) return '-'
        return (
          <Space direction="vertical" size={4} style={{ width: '100%' }}>
            {list.map((c) => (
              <div key={c.name} style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 6, fontSize: 12 }}>
                <Tag color={c.ready ? 'green' : 'orange'} style={{ margin: 0 }}>
                  {c.name} · {c.state || (c.ready ? 'Ready' : 'NotReady')}
                  {c.state_reason ? ` (${c.state_reason})` : ''}
                </Tag>
                {c.image && (
                  <Typography.Text
                    type="secondary"
                    style={{ fontFamily: fontMono, fontSize: 12, wordBreak: 'break-all' }}
                  >
                    {c.image}
                  </Typography.Text>
                )}
              </div>
            ))}
          </Space>
        )
      },
    },
    {
      title: '重启',
      dataIndex: 'restarts',
      width: 72,
      render: (n: number) =>
        n > 0 ? <Tag color="error">{n}</Tag> : <Typography.Text type="secondary">0</Typography.Text>,
    },
    {
      title: '启动时间',
      dataIndex: 'start_time',
      width: 148,
      render: (t?: string | null) =>
        t ? (
          <span style={{ fontFamily: fontMono, fontSize: 12 }}>
            {dayjs(t).format('MM-DD HH:mm:ss')}
          </span>
        ) : (
          '-'
        ),
    },
    {
      title: '快照日志',
      key: 'log',
      width: 104,
      fixed: 'right',
      align: 'right',
      render: (_, pod) => {
        const hasLog = podLogs.some((item) => item.pod === pod.name)
        return hasLog ? (
          <Button size="small" type="link" onClick={() => jumpToPodLog(pod.name)}>
            查看日志
          </Button>
        ) : (
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            —
          </Typography.Text>
        )
      },
    },
  ]

  const eventColumns: ColumnsType<DeploymentSnapshotEvent> = [
    {
      title: '时间',
      dataIndex: 'last_seen',
      width: 142,
      render: (v: string) => (
        <span style={{ fontFamily: fontMono, fontSize: 12 }}>
          {v ? dayjs(v).format('MM-DD HH:mm:ss') : '-'}
        </span>
      ),
    },
    {
      title: '类型',
      dataIndex: 'type',
      width: 96,
      render: (v: string) =>
        v === 'Warning' ? (
          <StatusTag status="failed" text="Warning" />
        ) : (
          <StatusTag status="success" text="Normal" />
        ),
    },
    { title: '原因', dataIndex: 'reason', width: 144 },
    {
      title: '对象',
      dataIndex: 'object_name',
      width: 196,
      ellipsis: true,
      render: (v: string) => <span style={{ fontFamily: fontMono, fontSize: 12 }}>{v}</span>,
    },
    { title: '次数', dataIndex: 'count', width: 64 },
    { title: '消息', dataIndex: 'message' },
  ]

  const resourceColumns: ColumnsType<DeploymentSnapshotResource> = [
    { title: '类型', dataIndex: 'kind', width: 112 },
    { title: '名称', dataIndex: 'name', ellipsis: true },
    { title: '命名空间', dataIndex: 'namespace', width: 120, ellipsis: true },
    {
      title: '当时健康态',
      dataIndex: 'health',
      width: 126,
      render: (h?: string) => (h ? <StatusPill tone={argoTone('health', h)}>{h}</StatusPill> : '-'),
    },
  ]

  return (
    <div data-testid="deployment-snapshot-section" style={{ marginTop: 14 }}>
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 10,
          padding: '10px 14px',
          marginBottom: 12,
          borderRadius: 10,
          background: ui.faintBg,
          border: ui.border,
          fontSize: 12.5,
        }}
      >
        <Space wrap size={10}>
          <Tag icon={<CameraOutlined />} color="blue" style={{ margin: 0 }}>
            发布终态不可变快照
          </Tag>
          <span style={{ color: ui.textSecondary }}>
            采集于 <b style={{ fontFamily: fontMono }}>{dayjs(snapshot.captured_at).format('YYYY-MM-DD HH:mm:ss')}</b>
          </span>
          {snapshot.desired_replicas != null && (
            <span style={{ color: ui.textSecondary }}>
              副本就绪：<b style={{ fontFamily: fontMono }}>{snapshot.ready_replicas ?? 0}/{snapshot.desired_replicas}</b>
            </span>
          )}
          {snapshot.sync_revision && (
            <span style={{ color: ui.textSecondary }}>
              Revision：<Typography.Text code style={{ fontSize: 12 }}>{snapshot.sync_revision.slice(0, 8)}</Typography.Text>
            </span>
          )}
        </Space>
        <Space wrap size={6}>
          {snapshot.argocd_health && (
            <StatusPill tone={argoTone('health', snapshot.argocd_health)}>
              Health: {snapshot.argocd_health}
            </StatusPill>
          )}
          {snapshot.argocd_sync && (
            <StatusPill tone={argoTone('sync', snapshot.argocd_sync)}>
              Sync: {snapshot.argocd_sync}
            </StatusPill>
          )}
        </Space>
      </div>

      {snapshot.capture_errors && snapshot.capture_errors.length > 0 && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 12 }}
          message={`快照部分项采集降级：${snapshot.capture_errors.join('；')}`}
        />
      )}

      <Tabs
        activeKey={activeTab}
        onChange={setActiveTab}
        items={[
          {
            key: 'pods',
            label: (
              <Space size={6}>
                <CloudServerOutlined />
                <span>当时 Pod 状态 ({pods.length})</span>
              </Space>
            ),
            children: (
              <Table<DeploymentSnapshotPod>
                rowKey="name"
                size="small"
                scroll={{ x: 'max-content' }}
                columns={podColumns}
                dataSource={pods}
                pagination={false}
                locale={{ emptyText: <EmptyState description="发布终态快照未记录到 Pod 实例" kind="detail" /> }}
              />
            ),
          },
          {
            key: 'logs',
            label: (
              <Space size={6}>
                <FileTextOutlined />
                <span>当时容器日志 ({podLogs.length})</span>
              </Space>
            ),
            children: snapshot.logs_restricted ? (
              <Alert
                type="warning"
                showIcon
                icon={<LockOutlined />}
                message="生产环境 Pod 日志已按权限脱敏"
                description="查看生产环境容器日志需要开启 POD_PROD_OPERATIONS_ENABLED 并具备 pods:logs 权限；Pod 与 ArgoCD 资源状态仍可正常查看。"
              />
            ) : podLogs.length === 0 ? (
              <EmptyState description="发布终态快照未采集到容器日志（可能 Pod 尚未启动或镜像拉取失败）" kind="detail" />
            ) : (
              <div>
                <Space wrap style={{ marginBottom: 10 }}>
                  <Select
                    aria-label="选择快照 Pod 日志"
                    style={{ minWidth: 280 }}
                    value={resolvedLogKey ?? undefined}
                    onChange={setSelectedLogKey}
                    options={podLogs.map((item, idx) => ({
                      value: logKey(item, idx),
                      label: `${item.pod}${item.container ? ` (${item.container})` : ''}${item.previous ? ' · 崩溃前 (--previous)' : ''}`,
                    }))}
                  />
                  {activeLog?.previous && <Tag color="error">崩溃前日志 (--previous)</Tag>}
                  {activeLog?.truncated && <Tag color="warning">已保留末尾 16 KB</Tag>}
                  {activeLog?.tail_lines && (
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      采集末尾 {activeLog.tail_lines} 行 · 只读快照
                    </Typography.Text>
                  )}
                </Space>
                <LogViewer
                  lines={activeLog?.log ? activeLog.log.split('\n') : []}
                  height={420}
                  emptyText="该容器在发布终态未输出日志"
                  downloadName={`deploy-snapshot-${activeLog?.pod ?? 'pod'}.log`}
                />
              </div>
            ),
          },
          {
            key: 'events',
            label: (
              <Space size={6}>
                <ProfileOutlined />
                <span>当时 K8s Events ({events.length})</span>
                {warningCount > 0 && <Tag color="error" style={{ margin: 0 }}>{warningCount} Warning</Tag>}
              </Space>
            ),
            children: snapshot.logs_restricted ? (
              <Alert
                type="warning"
                showIcon
                icon={<LockOutlined />}
                message="生产环境 K8s Events 已按权限脱敏"
                description="查看生产环境诊断事件需要 pods:logs 权限。"
              />
            ) : (
              <Table<DeploymentSnapshotEvent>
                rowKey={(e, idx) => `${e.object_name}-${e.reason}-${e.last_seen}-${idx}`}
                size="small"
                scroll={{ x: 'max-content' }}
                columns={eventColumns}
                dataSource={events}
                pagination={false}
                locale={{ emptyText: <EmptyState description="发布当时未产生相关 K8s Events" kind="detail" /> }}
              />
            ),
          },
          {
            key: 'resources',
            label: `当时 ArgoCD 资源树 (${resources.length})`,
            children: (
              <Table<DeploymentSnapshotResource>
                rowKey={(n) => `${n.kind}/${n.namespace ?? ''}/${n.name}`}
                size="small"
                scroll={{ x: 'max-content' }}
                columns={resourceColumns}
                dataSource={resources}
                pagination={false}
                locale={{ emptyText: <EmptyState description="快照未记录到 ArgoCD 资源树" kind="detail" /> }}
              />
            ),
          },
        ]}
      />
    </div>
  )
}
