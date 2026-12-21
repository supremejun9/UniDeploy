import { useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  ContainerOutlined,
  CopyOutlined,
  FileTextOutlined,
  ReloadOutlined,
  SyncOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Modal,
  Popconfirm,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import {
  getHostDockerContainerLogs,
  listHostDockerContainers,
  restartHostDockerContainer,
  type HostDockerContainer,
} from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import StatusPill from '../../components/ui/StatusPill'

interface HostDockerPanelProps {
  applicationId: string
  environmentId?: string
  environmentName?: string
}

export default function HostDockerPanel({
  applicationId,
  environmentId,
  environmentName,
}: HostDockerPanelProps) {
  const [logTarget, setLogTarget] = useState<HostDockerContainer | null>(null)
  const [tail, setTail] = useState<number>(200)

  const containersQuery = useQuery({
    queryKey: ['host-docker-containers', applicationId, environmentId ?? ''],
    queryFn: () => listHostDockerContainers(applicationId, environmentId!),
    enabled: !!environmentId,
    refetchInterval: 30_000,
    retry: false,
  })

  const logsQuery = useQuery({
    queryKey: ['host-docker-logs', applicationId, environmentId ?? '', logTarget?.host_id ?? '', logTarget?.name ?? '', tail],
    queryFn: () =>
      getHostDockerContainerLogs(applicationId, {
        environment_id: environmentId!,
        host_id: logTarget!.host_id,
        container: logTarget!.name,
        tail,
      }),
    enabled: !!environmentId && !!logTarget,
    retry: false,
  })

  const restartMutation = useMutation({
    mutationFn: (record: HostDockerContainer) =>
      restartHostDockerContainer(applicationId, {
        environment_id: environmentId!,
        host_id: record.host_id,
        container: record.name,
      }),
    onSuccess: (_, record) => {
      message.success(`已重启容器 ${record.name}（${record.host_name}）`)
      void containersQuery.refetch()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const columns: ColumnsType<HostDockerContainer> = [
    {
      title: '容器名称',
      dataIndex: 'name',
      width: 200,
      render: (name: string, r) => (
        <div>
          <Typography.Text strong>{name}</Typography.Text>
          <div className="ud-mono" style={{ fontSize: 11, color: 'var(--ud-text-secondary)' }}>
            {r.container_id.slice(0, 12)}
          </div>
        </div>
      ),
    },
    {
      title: '所在主机',
      key: 'host',
      width: 190,
      render: (_, r) => (
        <div>
          <Tag color="geekblue" style={{ margin: 0 }}>{r.host_name}</Tag>
          <div className="ud-mono" style={{ fontSize: 11, color: 'var(--ud-text-secondary)', marginTop: 2 }}>
            {r.host_addr}
          </div>
        </div>
      ),
    },
    {
      title: '镜像',
      dataIndex: 'image',
      ellipsis: true,
      render: (v: string) => <Typography.Text code style={{ fontSize: 12 }}>{v}</Typography.Text>,
    },
    {
      title: '运行状态',
      key: 'state',
      width: 170,
      render: (_, r) => {
        const tone =
          r.state === 'running'
            ? 'success'
            : r.state === 'restarting'
              ? 'running'
              : r.state === 'exited' || r.state === 'dead'
                ? 'error'
                : 'neutral'
        return (
          <div>
            <StatusPill tone={tone} pulsing={r.state === 'restarting'}>
              {r.state === 'running' ? '运行中' : r.state}
            </StatusPill>
            <div style={{ fontSize: 11, color: 'var(--ud-text-secondary)', marginTop: 2 }}>{r.status}</div>
          </div>
        )
      },
    },
    {
      title: '资源占用',
      key: 'resources',
      width: 190,
      render: (_, r) =>
        r.cpu_percent || r.mem_usage ? (
          <div style={{ fontSize: 12 }}>
            <div>
              CPU <Typography.Text className="ud-mono">{r.cpu_percent || '-'}</Typography.Text>
            </div>
            <div style={{ color: 'var(--ud-text-secondary)' }}>
              内存 <span className="ud-mono">{r.mem_usage || '-'}</span>
              {r.mem_percent ? ` (${r.mem_percent})` : ''}
            </div>
          </div>
        ) : (
          <Typography.Text type="secondary">-</Typography.Text>
        ),
    },
    {
      title: '端口映射',
      dataIndex: 'ports',
      width: 170,
      ellipsis: true,
      render: (v: string) => (v ? <span className="ud-mono" style={{ fontSize: 12 }}>{v}</span> : '-'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 180,
      fixed: 'right',
      render: (_, record) => (
        <Space>
          <Button size="small" icon={<FileTextOutlined />} onClick={() => setLogTarget(record)}>
            日志
          </Button>
          <Popconfirm
            title={`确认重启容器「${record.name}」？`}
            description={`将在主机 ${record.host_name} 上执行 docker restart`}
            okText="确认重启"
            cancelText="取消"
            onConfirm={() => restartMutation.mutate(record)}
          >
            <Button
              size="small"
              icon={<SyncOutlined />}
              loading={restartMutation.isPending && restartMutation.variables?.container_id === record.container_id}
            >
              重启
            </Button>
          </Popconfirm>
        </Space>
      ),
    },
  ]

  const containers = containersQuery.data?.containers ?? []
  const hostErrors = containersQuery.data?.host_errors ?? []

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 14, flexWrap: 'wrap', gap: 8 }}>
        <Space>
          <ContainerOutlined />
          <Typography.Text type="secondary">
            环境「{environmentName ?? '-'}」目标主机上的 Docker 容器实时状态
            {containersQuery.data?.filter_prefix ? `（匹配名称：${containersQuery.data.filter_prefix}）` : ''}
          </Typography.Text>
        </Space>
        <Button icon={<ReloadOutlined />} onClick={() => void containersQuery.refetch()} loading={containersQuery.isFetching}>
          刷新状态
        </Button>
      </div>

      {hostErrors.length > 0 && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message={`有 ${hostErrors.length} 台主机查询失败`}
          description={hostErrors.map((e) => `${e.host_name} (${e.host_addr}): ${e.error}`).join('；')}
        />
      )}

      {containersQuery.isLoading ? (
        <Skeleton active paragraph={{ rows: 4 }} />
      ) : containersQuery.isError ? (
        <Alert type="error" showIcon message={extractErrorMessage(containersQuery.error)} />
      ) : containers.length === 0 ? (
        <Alert
          type="info"
          showIcon
          message="目标主机上暂未检测到该应用的 Docker 容器"
          description="首次发布完成后容器会在此自动展示；如容器名称与应用名不同，请在「部署配置」中确认容器名称。"
        />
      ) : (
        <Table
          rowKey={(r) => `${r.host_id}:${r.container_id}`}
          columns={columns}
          dataSource={containers}
          pagination={false}
          scroll={{ x: 940 }}
        />
      )}

      <Modal
        title={logTarget ? `Docker 容器日志：${logTarget.name}（${logTarget.host_name}）` : '容器日志'}
        open={!!logTarget}
        onCancel={() => setLogTarget(null)}
        footer={<Button onClick={() => setLogTarget(null)}>关闭</Button>}
        width={880}
        destroyOnHidden
      >
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 10 }}>
          <Space>
            <span>显示最近</span>
            <Select
              size="small"
              style={{ width: 100 }}
              value={tail}
              onChange={(v) => setTail(v)}
              options={[
                { value: 100, label: '100 行' },
                { value: 200, label: '200 行' },
                { value: 500, label: '500 行' },
                { value: 1000, label: '1000 行' },
              ]}
            />
          </Space>
          <Space>
            <Button
              size="small"
              icon={<CopyOutlined />}
              disabled={!logsQuery.data?.logs}
              onClick={async () => {
                try {
                  await navigator.clipboard.writeText(logsQuery.data?.logs ?? '')
                  message.success('日志已复制')
                } catch {
                  message.error('复制失败')
                }
              }}
            >
              复制
            </Button>
            <Button size="small" icon={<ReloadOutlined />} loading={logsQuery.isFetching} onClick={() => void logsQuery.refetch()}>
              刷新
            </Button>
          </Space>
        </div>
        {logsQuery.isLoading ? (
          <Skeleton active paragraph={{ rows: 8 }} />
        ) : logsQuery.isError ? (
          <Alert type="error" showIcon message={extractErrorMessage(logsQuery.error)} />
        ) : (
          <pre
            style={{
              background: '#0f172a',
              color: '#e2e8f0',
              padding: 14,
              borderRadius: 8,
              maxHeight: 480,
              overflow: 'auto',
              fontSize: 12,
              lineHeight: 1.55,
              margin: 0,
              whiteSpace: 'pre-wrap',
              wordBreak: 'break-all',
            }}
          >
            {logsQuery.data?.logs?.trim() || '（暂无日志输出）'}
          </pre>
        )}
      </Modal>
    </div>
  )
}
