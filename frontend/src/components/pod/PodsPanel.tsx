import { lazy, Suspense, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CodeOutlined, FileTextOutlined, GlobalOutlined, ReloadOutlined, SyncOutlined } from '@ant-design/icons'
import {
  Button,
  Form,
  Modal,
  Popconfirm,
  Progress,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { deleteApplicationPod, listApplicationPods } from '../../api/pods'
import { extractErrorMessage } from '../../api/client'
import { listEnvironments } from '../../api/environments'
import { hasPerm, PERM } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import DisabledWithReason from '../DisabledWithReason'
import EmptyState from '../EmptyState'
import StatusTag, { k8sStatusToTag } from '../StatusTag'
import PodLogsModal from './PodLogsModal'
import NetworkTestModal from './NetworkTestModal'
import { colors } from '../../theme/tokens'
import type { ApplicationEnvPermissions } from '../../types/application'
import type { Environment } from '../../types/environment'
import type { PodSummary } from '../../types/pod'
import { resolveEnvActionPermission } from '../../utils/envPermissions'
import './pods-panel.css'

interface PodsPanelProps {
  applicationId: string
  environmentId?: string
  environments?: Environment[]
  envPermissions?: ApplicationEnvPermissions
  /** 嵌入概览卡片时传入标题：将标题与状态筛选/刷新合并为单行顶栏，节省垂直空间 */
  headerTitle?: string
}

function formatCpuMilli(milli?: number): string {
  if (milli == null || Number.isNaN(milli)) return '-'
  return `${Math.round(milli)}m`
}

function formatMemoryBytes(bytes?: number): string {
  if (bytes == null || Number.isNaN(bytes)) return '-'
  const gi = 1024 ** 3
  const mi = 1024 ** 2
  const ki = 1024
  if (bytes >= gi) {
    const val = bytes / gi
    return `${Number.isInteger(val) ? val : val.toFixed(1).replace(/\.0$/, '')}Gi`
  }
  if (bytes >= mi) {
    return `${Math.round(bytes / mi)}Mi`
  }
  return `${Math.max(1, Math.round(bytes / ki))}Ki`
}

function calcUsagePercent(explicitPercent?: number, usage?: number, limit?: number, request?: number): number | null {
  if (typeof explicitPercent === 'number' && !Number.isNaN(explicitPercent)) {
    return Math.max(0, Math.round(explicitPercent))
  }
  if (usage == null) return null
  const denom = limit && limit > 0 ? limit : request && request > 0 ? request : 0
  if (denom <= 0) return null
  return Math.max(0, Math.round((usage / denom) * 100))
}

function usageStrokeColor(percent: number | null): string {
  if (percent == null) return colors.primary
  if (percent >= 95) return colors.error
  if (percent >= 80) return colors.warning
  return colors.primary
}

type ModalTarget = { kind: 'logs' | 'shell' | 'nettest'; pod: PodSummary }

// xterm 体积较大且只有打开 Shell 时才需要；按交互懒加载，避免应用详情页首屏拉取终端依赖
const PodTerminalModal = lazy(() => import('./PodTerminalModal'))

// imageTag 从镜像引用提取短版本号：registry 可能带端口（host:8443/repo:tag），
// 取最后一个 '/' 之后的最后一段 ':' 之后内容；无 tag 时原样返回
function imageTag(image: string): string {
  const lastSegment = image.split('/').pop() ?? image
  const idx = lastSegment.lastIndexOf(':')
  return idx >= 0 ? lastSegment.slice(idx + 1) : lastSegment
}

export default function PodsPanel({ applicationId, environmentId, environments: environmentsProp, envPermissions, headerTitle }: PodsPanelProps) {
  const queryClient = useQueryClient()
  const [environment, setEnvironment] = useState<string>('all')
  const [status, setStatus] = useState<string | undefined>()
  const [target, setTarget] = useState<ModalTarget | null>(null)
  const [recreatingPodKey, setRecreatingPodKey] = useState<string | null>(null)

  const envQuery = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: !environmentsProp,
    staleTime: 60_000,
  })
  const envList = environmentsProp ?? envQuery.data

  // 详情页环境选项卡传入 environmentId 时锁定该环境（等环境列表解析出名称），
  // 只显示本环境 Pod；无环境上下文（独立使用）时保留「全部环境」筛选
  const envName = useMemo(
    () => (environmentId ? envList?.find((e) => e.id === environmentId)?.name : undefined),
    [envList, environmentId],
  )
  const scopedEnvironment = environmentId ? (envName ?? '') : environment

  const podsQuery = useQuery({
    queryKey: ['application-pods', applicationId, scopedEnvironment, status],
    queryFn: () => listApplicationPods(applicationId, { environment: scopedEnvironment, status }),
    enabled: !!applicationId && scopedEnvironment !== '',
    refetchInterval: 60000, // 60s 兜底：部署事件经 SSE 触发失效刷新（useSSEInvalidation）
  })

  const pods = podsQuery.data ?? []
  const hasLiveMetrics = pods.some(
    (p) => p.cpu_usage_milli != null || p.memory_usage_bytes != null,
  )

  // 后端语义：应用维度日志/Shell/网络测试均对非生产环境放行应用成员，
  // 生产环境分别校验 pods:logs（日志）与 pods:exec（Shell/网络测试）。
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canLogs = hasPerm(user, permissions, PERM.PodsLogs)
  const canExec = hasPerm(user, permissions, PERM.PodsExec)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const prodEnvs = useMemo(
    () => new Set((envList ?? []).filter((e) => e.is_production).map((e) => e.name)),
    [envList],
  )

  const recreatePodMutation = useMutation({
    mutationFn: async (pod: PodSummary) => {
      const key = `${pod.environment}/${pod.namespace}/${pod.name}`
      setRecreatingPodKey(key)
      await deleteApplicationPod(applicationId, pod.namespace, pod.name, pod.environment)
    },
    onSuccess: async () => {
      message.success('已安全驱逐该实例，Deployment 正在自动拉起新 Pod')
      await Promise.all([
        podsQuery.refetch(),
        queryClient.invalidateQueries({ queryKey: ['application-pods', applicationId] }),
        queryClient.invalidateQueries({ queryKey: ['application-runtime-config', applicationId] }),
      ])
    },
    onError: (err) => message.error(extractErrorMessage(err)),
    onSettled: () => setRecreatingPodKey(null),
  })

  const statusOptions = useMemo(
    () =>
      [
        'Running',
        'Pending',
        'ContainerCreating',
        'PodInitializing',
        'CrashLoopBackOff',
        'ImagePullBackOff',
        'ErrImagePull',
        'Terminating',
        'Succeeded',
        'Failed',
        'Unknown',
      ].map((s) => ({
        value: s.toLowerCase(),
        label: s,
      })),
    [],
  )

  const columns: ColumnsType<PodSummary> = [
    {
      title: 'Pod 名称',
      dataIndex: 'name',
      width: 200,
      ellipsis: true,
      render: (name: string, record) => (
        <div style={{ minWidth: 0 }}>
          <Tooltip title={name}>
            <Typography.Text className="pods-panel__name">{name}</Typography.Text>
          </Tooltip>
          {record.reason && record.reason !== record.status && (
            <Tooltip title={record.reason}>
              <Tag color="orange" className="pods-panel__reason">{record.reason}</Tag>
            </Tooltip>
          )}
        </div>
      ),
    },
    ...(!environmentId
      ? [
          {
            title: '环境',
            dataIndex: 'environment',
            width: 72,
            ellipsis: true,
            render: (env: string) => <Tag color="geekblue">{env}</Tag>,
          },
        ]
      : []),
    {
      title: '命名空间',
      dataIndex: 'namespace',
      width: 78,
      ellipsis: true,
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 90,
      render: (s: string) => <StatusTag {...k8sStatusToTag(s)} />,
    },
    {
      title: 'Pod IP',
      dataIndex: 'ip',
      width: 146,
      render: (ip?: string) =>
        ip ? (
          <Typography.Text copyable={{ text: ip, tooltips: ['复制 IP', '已复制'] }} className="pods-panel__ip">
            {ip}
          </Typography.Text>
        ) : (
          <Typography.Text type="secondary">-</Typography.Text>
        ),
    },
    {
      title: '镜像版本',
      key: 'image-version',
      width: 146,
      render: (_, record) => {
        const containers = record.containers ?? []
        if (containers.length === 0) return '-'
        return (
          <Space direction="vertical" size={2} style={{ maxWidth: '100%' }}>
            {containers.map((c) => (
              <Tooltip key={c.name} title={`${c.name} · ${c.image}`}>
                <Tag color="cyan" className="pods-panel__image-version">
                  {imageTag(c.image)}
                </Tag>
              </Tooltip>
            ))}
          </Space>
        )
      },
    },
    ...(hasLiveMetrics
      ? [
          {
            title: '实时资源水位',
            key: 'live-metrics',
            width: 168,
            render: (_: unknown, record: PodSummary) => {
              const hasCpu = record.cpu_usage_milli != null
              const hasMem = record.memory_usage_bytes != null
              if (!hasCpu && !hasMem) {
                return <Typography.Text type="secondary">-</Typography.Text>
              }
              const cpuPct = calcUsagePercent(
                record.cpu_usage_percent,
                record.cpu_usage_milli,
                record.cpu_limit_milli,
                record.cpu_request_milli,
              )
              const memPct = calcUsagePercent(
                record.memory_usage_percent,
                record.memory_usage_bytes,
                record.memory_limit_bytes,
                record.memory_request_bytes,
              )
              const cpuDenom = record.cpu_limit_milli ?? record.cpu_request_milli
              const memDenom = record.memory_limit_bytes ?? record.memory_request_bytes
              const cpuText = `${formatCpuMilli(record.cpu_usage_milli)}${cpuDenom ? ` / ${formatCpuMilli(cpuDenom)}` : ''}`
              const memText = `${formatMemoryBytes(record.memory_usage_bytes)}${memDenom ? ` / ${formatMemoryBytes(memDenom)}` : ''}`
              return (
                <div data-testid="pod-live-metrics" style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
                  {hasCpu && (
                    <div>
                      <div style={{ display: 'flex', justifyContent: 'space-between', fontSize: 12, lineHeight: '16px', fontVariantNumeric: 'tabular-nums' }}>
                        <Typography.Text type="secondary">CPU</Typography.Text>
                        <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
                          {cpuText}
                        </Typography.Text>
                      </div>
                      {cpuPct != null && (
                        <Progress
                          percent={Math.min(100, cpuPct)}
                          size="small"
                          showInfo={false}
                          strokeColor={usageStrokeColor(cpuPct)}
                          style={{ marginBottom: 0, lineHeight: 1 }}
                        />
                      )}
                    </div>
                  )}
                  {hasMem && (
                    <div>
                      <div style={{ display: 'flex', justifyContent: 'space-between', fontSize: 12, lineHeight: '16px', fontVariantNumeric: 'tabular-nums' }}>
                        <Typography.Text type="secondary">内存</Typography.Text>
                        <Typography.Text className="ud-mono" style={{ fontSize: 12 }}>
                          {memText}
                        </Typography.Text>
                      </div>
                      {memPct != null && (
                        <Progress
                          percent={Math.min(100, memPct)}
                          size="small"
                          showInfo={false}
                          strokeColor={usageStrokeColor(memPct)}
                          style={{ marginBottom: 0, lineHeight: 1 }}
                        />
                      )}
                    </div>
                  )}
                </div>
              )
            },
          },
        ]
      : []),
    {
      title: '节点',
      dataIndex: 'node',
      width: 110,
      responsive: ['xxl'],
      ellipsis: true,
      render: (n: string) => <Typography.Text type="secondary">{n || '-'}</Typography.Text>,
    },
    {
      title: '重启',
      dataIndex: 'restarts',
      width: 54,
      align: 'right',
      render: (n: number) =>
        n > 0 ? (
          <Typography.Text type="warning" style={{ fontVariantNumeric: 'tabular-nums' }}>
            {n}
          </Typography.Text>
        ) : (
          <span style={{ fontVariantNumeric: 'tabular-nums' }}>{n}</span>
        ),
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 156,
      responsive: ['xxl'],
      render: (v: string) => <span className="pods-panel__timestamp">{dayjs(v).format('YYYY-MM-DD HH:mm:ss')}</span>,
    },
    {
      title: '操作',
      key: 'actions',
      width: 266,
      align: 'right',
      render: (_, record) => {
        const isProd = prodEnvs.has(record.environment)
        const logsPerm = resolveEnvActionPermission(
          envPermissions,
          'pod_logs',
          !isProd || canLogs,
          '生产环境 Pod 日志需要 pods:logs 权限,请联系管理员',
        )
        const execPerm = resolveEnvActionPermission(
          envPermissions,
          'pod_exec',
          !isProd || canExec,
          '生产环境 Pod Shell 需要 pods:exec 权限,请联系管理员',
        )
        const nettestPerm = resolveEnvActionPermission(
          envPermissions,
          'pod_exec',
          !isProd || canExec,
          '生产环境 Pod 网络测试需要 pods:exec 权限,请联系管理员',
        )
        const recreatePerm = resolveEnvActionPermission(
          envPermissions,
          'recreate_pod',
          !isProd || canExec || canDeploy,
          '生产环境重建 Pod 需要 deployments:create 或 pods:exec 权限',
        )
        const logsBlocked = !logsPerm.allowed
        const shellBlocked = !execPerm.allowed
        const nettestBlocked = !nettestPerm.allowed
        const recreateBlocked = !recreatePerm.allowed
        const podKey = `${record.environment}/${record.namespace}/${record.name}`
        const small = { size: 'small' as const, className: 'pods-panel__action-btn' }
        return (
          <Space size={4} wrap={false}>
            {logsBlocked ? (
              <DisabledWithReason reason={logsPerm.reason}>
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
              <DisabledWithReason reason={execPerm.reason}>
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
              <DisabledWithReason reason={nettestPerm.reason}>
                <Button {...small} icon={<GlobalOutlined />} disabled>
                  网络测试
                </Button>
              </DisabledWithReason>
            ) : (
              <Button {...small} icon={<GlobalOutlined />} onClick={() => setTarget({ kind: 'nettest', pod: record })}>
                网络测试
              </Button>
            )}
            {recreateBlocked ? (
              <DisabledWithReason reason={recreatePerm.reason}>
                <Button {...small} danger icon={<SyncOutlined />} disabled>
                  重建 Pod
                </Button>
              </DisabledWithReason>
            ) : (
              <Popconfirm
                title={`确认重建 Pod「${record.name}」？`}
                description="将安全驱逐该异常实例，由 Deployment 自动拉起新 Pod"
                okText="确认重建"
                okButtonProps={{ danger: true }}
                cancelText="取消"
                onConfirm={() => recreatePodMutation.mutateAsync(record)}
              >
                <Button
                  {...small}
                  danger
                  icon={<SyncOutlined />}
                  loading={recreatingPodKey === podKey}
                >
                  重建 Pod
                </Button>
              </Popconfirm>
            )}
          </Space>
        )
      },
    },
  ]

  // 空态时去掉列固定宽与 fixed 粘性列：8 列固定宽总和约 1255px，仅取消 scroll.x
  // 仍会把空表撑破 1440px 容器（1094px）并在底部出现多余横向滚动条
  const hasPods = pods.length > 0
  const tableColumns: ColumnsType<PodSummary> = hasPods
    ? columns
    : columns.map((col) => {
        const next = { ...col }
        delete next.width
        delete next.fixed
        return next
      })

  return (
    <div className="pods-panel">
      {headerTitle ? (
        <div className="pods-panel__header">
          <Space size={8} align="center" wrap>
            <Typography.Text strong style={{ fontSize: 15 }}>
              {headerTitle}
            </Typography.Text>
            {environmentId ? (
              <Tag style={{ marginInlineEnd: 0 }}>
                {envQuery.isLoading ? '加载环境…' : envName || (envQuery.isError ? '环境加载失败' : '环境已停用')}
              </Tag>
            ) : null}
            {envQuery.isError ? (
              <Button size="small" icon={<ReloadOutlined />} onClick={() => void envQuery.refetch()}>
                重试
              </Button>
            ) : null}
          </Space>
          <Space size={8} wrap>
            <Select
              allowClear
              size="small"
              style={{ width: 136 }}
              value={status}
              onChange={setStatus}
              options={statusOptions}
              placeholder="全部状态"
            />
            <Button
              size="small"
              icon={<ReloadOutlined />}
              onClick={() => podsQuery.refetch()}
              loading={podsQuery.isFetching}
            >
              刷新
            </Button>
          </Space>
        </div>
      ) : (
        <Form layout="inline" component="div" className="pods-panel__filters">
          <Form.Item label="环境" style={{ marginBottom: 8 }}>
            {environmentId ? (
              <Space size={4}>
                {/* 详情页已有页级环境切换器，这里锁环境只读展示即可，不再渲染冗余的禁用下拉 */}
                <Typography.Text strong>
                  {envQuery.isLoading ? '加载环境…' : envName || (envQuery.isError ? '环境信息加载失败' : '环境不存在或已停用')}
                </Typography.Text>
                {/* 环境名解析失败时 Pod 查询按环境名过滤，无法发起；给出原因并提供重试入口 */}
                {envQuery.isError ? (
                  <Button size="small" icon={<ReloadOutlined />} onClick={() => void envQuery.refetch()}>
                    重试
                  </Button>
                ) : null}
              </Space>
            ) : (
              <Select
                style={{ width: 160 }}
                value={environment}
                onChange={setEnvironment}
                options={[
                  { value: 'all', label: '全部环境' },
                  ...(envList ?? []).map((env) => ({ value: env.name, label: env.name })),
                ]}
                placeholder="选择环境"
              />
            )}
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
      )}

      <Table<PodSummary>
        rowKey={(record) => `${record.environment}/${record.namespace}/${record.name}`}
        size="middle"
        columns={tableColumns}
        dataSource={pods}
        loading={podsQuery.isLoading}
        tableLayout="fixed"
        scroll={hasPods ? { x: 'max-content' } : undefined}
        pagination={{ pageSize: 20, hideOnSinglePage: true, showTotal: (t) => `共 ${t} 个 Pod` }}
        locale={{
          emptyText: (
            <EmptyState
              description={
                podsQuery.isError
                  ? 'Pod 列表加载失败，请检查环境 K8s 连接'
                  : '当前筛选条件下没有 Pod'
              }
        kind="detail"
            />
          ),
        }}
      />

      <PodLogsModal
        applicationId={applicationId}
        pod={target?.kind === 'logs' ? target.pod : null}
        onClose={() => setTarget(null)}
      />
      {target?.kind === 'shell' && (
        <Suspense
          fallback={
            <Modal
              open
              title="正在加载终端组件…"
              footer={null}
              onCancel={() => setTarget(null)}
              width="min(860px, 94vw)"
            >
              <Skeleton active paragraph={{ rows: 6 }} />
            </Modal>
          }
        >
          <PodTerminalModal
            applicationId={applicationId}
            pod={target.pod}
            onClose={() => setTarget(null)}
          />
        </Suspense>
      )}
      <NetworkTestModal
        applicationId={applicationId}
        pod={target?.kind === 'nettest' ? target.pod : null}
        onClose={() => setTarget(null)}
      />
    </div>
  )
}
