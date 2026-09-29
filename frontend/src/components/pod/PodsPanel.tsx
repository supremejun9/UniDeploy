import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { CodeOutlined, FileTextOutlined, GlobalOutlined, ReloadOutlined } from '@ant-design/icons'
import {
  Button,
  Form,
  Select,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { listApplicationPods } from '../../api/pods'
import { listEnvironments } from '../../api/environments'
import { hasPerm, PERM } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import DisabledWithReason from '../DisabledWithReason'
import EmptyState from '../EmptyState'
import StatusTag from '../StatusTag'
import PodLogsDrawer from './PodLogsDrawer'
import PodTerminalModal from './PodTerminalModal'
import NetworkTestModal from './NetworkTestModal'
import type { PodSummary } from '../../types/pod'

interface PodsPanelProps {
  applicationId: string
}

type ModalTarget = { kind: 'logs' | 'shell' | 'nettest'; pod: PodSummary }

// imageTag 从镜像引用提取短版本号：registry 可能带端口（host:8443/repo:tag），
// 取最后一个 '/' 之后的最后一段 ':' 之后内容；无 tag 时原样返回
function imageTag(image: string): string {
  const lastSegment = image.split('/').pop() ?? image
  const idx = lastSegment.lastIndexOf(':')
  return idx >= 0 ? lastSegment.slice(idx + 1) : lastSegment
}

export default function PodsPanel({ applicationId }: PodsPanelProps) {
  const [environment, setEnvironment] = useState<string>('all')
  const [status, setStatus] = useState<string | undefined>()
  const [target, setTarget] = useState<ModalTarget | null>(null)

  const envQuery = useQuery({
    queryKey: ['environments-options'],
    queryFn: () => listEnvironments({ is_active: true }),
    staleTime: 60_000,
  })

  const podsQuery = useQuery({
    queryKey: ['application-pods', applicationId, environment, status],
    queryFn: () => listApplicationPods(applicationId, { environment, status }),
    enabled: !!applicationId,
    refetchInterval: 60000, // 60s 兜底：部署事件经 SSE 触发失效刷新（useSSEInvalidation）
  })

  const pods = podsQuery.data ?? []

  // 后端语义：日志/Shell 仅生产环境校验权限（dev 登录即可），网络测试全局要求 pods:exec。
  // 前端只做禁用提示，误判放行时后端仍以 403 兜底。
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canLogs = hasPerm(user, permissions, PERM.PodsLogs)
  const canExec = hasPerm(user, permissions, PERM.PodsExec)
  const prodEnvs = useMemo(
    () => new Set((envQuery.data ?? []).filter((e) => e.is_production).map((e) => e.name)),
    [envQuery.data],
  )

  const statusOptions = useMemo(
    () =>
      ['Running', 'Pending', 'Failed', 'Succeeded', 'Unknown'].map((s) => ({
        value: s.toLowerCase(),
        label: s,
      })),
    [],
  )

  const columns: ColumnsType<PodSummary> = [
    {
      title: 'Pod 名称',
      dataIndex: 'name',
      render: (name: string, record) => (
        <Space size={6}>
          <Typography.Text code>{name}</Typography.Text>
          {record.reason && <Tooltip title={record.reason}><Tag color="orange">{record.reason}</Tag></Tooltip>}
        </Space>
      ),
    },
    {
      title: '环境',
      dataIndex: 'environment',
      width: 100,
      render: (env: string) => <Tag color="geekblue">{env}</Tag>,
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 110,
      render: (s: string) => <StatusTag status={s} />,
    },
    {
      title: '镜像版本',
      key: 'image-version',
      width: 130,
      render: (_, record) => {
        const containers = record.containers ?? []
        if (containers.length === 0) return '-'
        return (
          <Space direction="vertical" size={2}>
            {containers.map((c) => (
              <Tooltip key={c.name} title={`${c.name} · ${c.image}`}>
                <Tag color="cyan" style={{ marginInlineEnd: 0 }}>
                  {imageTag(c.image)}
                </Tag>
              </Tooltip>
            ))}
          </Space>
        )
      },
    },
    {
      title: '节点',
      dataIndex: 'node',
      width: 160,
      render: (n: string) => <Typography.Text type="secondary">{n || '-'}</Typography.Text>,
    },
    {
      title: '重启次数',
      dataIndex: 'restarts',
      width: 90,
      render: (n: number) =>
        n > 0 ? <Typography.Text type="warning">{n}</Typography.Text> : n,
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 165,
      render: (v: string) => dayjs(v).format('YYYY-MM-DD HH:mm:ss'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 230,
      render: (_, record) => {
        const isProd = prodEnvs.has(record.environment)
        const logsBlocked = isProd && !canLogs
        const shellBlocked = isProd && !canExec
        const nettestBlocked = !canExec
        const small = { size: 'small' as const }
        return (
          <Space size={4}>
            {logsBlocked ? (
              <DisabledWithReason reason="生产环境 Pod 日志需要 pods:logs 权限,请联系管理员">
                <Button {...small} icon={<FileTextOutlined />} disabled>
                  日志
                </Button>
              </DisabledWithReason>
            ) : (
              <Button {...small} icon={<FileTextOutlined />} onClick={() => setTarget({ kind: 'logs', pod: record })}>
                日志
              </Button>
            )}
            {shellBlocked ? (
              <DisabledWithReason reason="生产环境 Pod Shell 需要 pods:exec 权限,请联系管理员">
                <Button {...small} icon={<CodeOutlined />} disabled>
                  Shell
                </Button>
              </DisabledWithReason>
            ) : (
              <Button {...small} icon={<CodeOutlined />} onClick={() => setTarget({ kind: 'shell', pod: record })}>
                Shell
              </Button>
            )}
            {nettestBlocked ? (
              <DisabledWithReason reason="网络测试需要 pods:exec 权限,请联系管理员">
                <Button {...small} icon={<GlobalOutlined />} disabled>
                  网络测试
                </Button>
              </DisabledWithReason>
            ) : (
              <Button {...small} icon={<GlobalOutlined />} onClick={() => setTarget({ kind: 'nettest', pod: record })}>
                网络测试
              </Button>
            )}
          </Space>
        )
      },
    },
  ]

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <Form layout="inline" component="div">
        <Form.Item label="环境" style={{ marginBottom: 8 }}>
          <Select
            style={{ width: 160 }}
            value={environment}
            onChange={setEnvironment}
            options={[
              { value: 'all', label: '全部环境' },
              ...(envQuery.data ?? []).map((env) => ({ value: env.name, label: env.name })),
            ]}
            placeholder="选择环境"
          />
        </Form.Item>
        <Form.Item label="状态" style={{ marginBottom: 8 }}>
          <Select
            allowClear
            style={{ width: 140 }}
            value={status}
            onChange={setStatus}
            options={statusOptions}
            placeholder="全部状态"
          />
        </Form.Item>
        <Form.Item style={{ marginBottom: 8 }}>
          <Button icon={<ReloadOutlined />} onClick={() => podsQuery.refetch()} loading={podsQuery.isFetching}>
            刷新
          </Button>
        </Form.Item>
      </Form>

      <Table<PodSummary>
        rowKey={(record) => `${record.environment}/${record.namespace}/${record.name}`}
        size="middle"
        columns={columns}
        dataSource={pods}
        loading={podsQuery.isLoading}
        pagination={{ pageSize: 20, hideOnSinglePage: true, showTotal: (t) => `共 ${t} 个 Pod` }}
        locale={{
          emptyText: (
            <EmptyState
              description={
                podsQuery.isError
                  ? 'Pod 列表加载失败，请检查环境 K8s 连接'
                  : '当前筛选条件下没有 Pod'
              }
            />
          ),
        }}
      />

      <PodLogsDrawer
        applicationId={applicationId}
        pod={target?.kind === 'logs' ? target.pod : null}
        onClose={() => setTarget(null)}
      />
      <PodTerminalModal
        applicationId={applicationId}
        pod={target?.kind === 'shell' ? target.pod : null}
        onClose={() => setTarget(null)}
      />
      <NetworkTestModal
        pod={target?.kind === 'nettest' ? target.pod : null}
        onClose={() => setTarget(null)}
      />
    </Space>
  )
}
