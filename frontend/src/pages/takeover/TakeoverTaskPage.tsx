import './takeover.css'
import { useMemo, useState } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AppstoreOutlined,
  ArrowLeftOutlined,
  CheckCircleFilled,
  ClockCircleFilled,
  ExportOutlined,
  InfoCircleFilled,
  SyncOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Checkbox,
  Descriptions,
  Input,
  Modal,
  Popconfirm,
  Progress,
  Result,
  Skeleton,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import {
  confirmTakeoverCleanup,
  getTakeoverTask,
  registerTakeoverApplication,
  registerTaskFailedRegistrations,
  retryTakeoverTask,
  syncTakeoverItem,
  syncTakeoverTaskItems,
} from '../../api/takeover'
import { listEnvironments } from '../../api/environments'
import { queryKeys } from '../../api/queryKeys'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import GlassCard from '../../components/ui/GlassCard'
import { ui } from '../../theme/tokens'
import { PERM, hasPerm, isAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { TakeoverStatus, TakeoverTaskItem } from '../../types/takeover'
import { syncStatusMeta } from './workbench'

/** 任务级终态：停止轮询 */
const TERMINAL_TASK_STATUS: string[] = ['success', 'failed', 'rolled_back']

const itemStatusMeta: Record<TakeoverStatus, { color: string; label: string }> = {
  pending: { color: 'default', label: '等待中' },
  running: { color: 'processing', label: '进行中' },
  success: { color: 'success', label: '已接管' },
  failed: { color: 'error', label: '失败' },
  skipped: { color: 'warning', label: '已跳过' },
  rolled_back: { color: 'default', label: '已回滚' },
}

function hasPendingCleanup(item: TakeoverTaskItem) {
  return item.cleanup_argo_status === 'sent' || item.cleanup_argo_status === 'acknowledged'
}

function canVerifyItemCleanup(item: TakeoverTaskItem) {
  return (
    hasPendingCleanup(item) &&
    !item.graduated_at &&
    !item.registration_review_required &&
    (item.status === 'success' || item.status === 'failed' || item.status === 'rolled_back') &&
    item.sync_status !== 'syncing' &&
    item.sync_status !== 'unknown'
  )
}

function isItemSyncable(item: TakeoverTaskItem) {
  return (
    !item.graduated_at &&
    !item.registration_review_required &&
    !item.cleanup_argo_status &&
    !!item.application_id &&
    !!item.argocd_app_name &&
    item.status === 'success' &&
    (item.sync_status === 'pending' || item.sync_status === 'failed')
  )
}

function ItemStatusTag({ status }: { status: TakeoverStatus }) {
  const meta = itemStatusMeta[status] ?? { color: 'default', label: status }
  return <Tag color={meta.color}>{meta.label}</Tag>
}

export default function TakeoverTaskPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canTakeover = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const canVerifyCleanup = canTakeover && isAdminUser(user)
  const [cleanupEvidence, setCleanupEvidence] = useState<{ item: TakeoverTaskItem; reason: string } | null>(null)

  const { data, isLoading, isFetching, error } = useQuery({
    queryKey: ['takeover-task', id],
    queryFn: () => getTakeoverTask(id!),
    enabled: !!id,
    refetchInterval: (query) => {
      const current = query.state.data
      if (!current || !TERMINAL_TASK_STATUS.includes(current.task.status)) return 3000
      if (current.items.some((item) => !item.graduated_at && item.sync_status === 'syncing')) return 3000
      return current.task.sync_status === 'unknown' ? 30000 : false
    },
  })

  const { data: environments } = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
  })

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: ['takeover-task', id] })
  }

  const registerMutation = useMutation({
    mutationFn: (item: TakeoverTaskItem) => registerTakeoverApplication(item.id),
    onSuccess: (app, item) => {
      message.success(item.application_id ? '已核验历史接管登记' : '已登记到应用管理')
      invalidate()
      void queryClient.invalidateQueries({ queryKey: ['applications'] })
      void queryClient.invalidateQueries({ queryKey: ['application', app.id] })
      if (!item.application_id) navigate(`/applications/${app.id}`)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const retryMutation = useMutation({
    mutationFn: (vars: { includeOverwriteSkipped: boolean }) =>
      retryTakeoverTask(id!, { include_overwrite_skipped: vars.includeOverwriteSkipped }),
    onSuccess: () => {
      message.success('已开始重试失败应用')
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const cleanupMutation = useMutation({
    mutationFn: ({ item, reason }: { item: TakeoverTaskItem; reason: string }) =>
      confirmTakeoverCleanup(item.id, reason),
    onSuccess: (_, { item }) => {
      setCleanupEvidence(null)
      message.success('已核验原目标不存在，接管清理记录已收尾')
      void queryClient.invalidateQueries({ queryKey: ['takeover-history'] })
      void queryClient.invalidateQueries({ queryKey: ['applications'] })
      if (item.application_id) {
        void queryClient.invalidateQueries({ queryKey: ['application', item.application_id] })
        void queryClient.invalidateQueries({ queryKey: ['managed-argo-apps', item.application_id] })
      }
    },
    onError: (err) => {
      setCleanupEvidence((evidence) => evidence && { ...evidence, reason: '' })
      message.error(extractErrorMessage(err))
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: ['takeover-task', id] }),
  })

  const registerFailedMutation = useMutation({
    mutationFn: () => registerTaskFailedRegistrations(id!),
    onSuccess: (result) => {
      message.success(`已补登记 ${result.registered} 个应用到应用管理`)
      if (result.failures.length > 0) {
        const shown = result.failures.slice(0, 3)
        const summary = shown.map((f) => `${f.app_name}：${f.reason}`).join('\n')
        const suffix = result.failures.length > 3 ? `\n等 ${result.failures.length} 项失败` : ''
        message.warning(`${summary}${suffix}`)
      }
      invalidate()
      void queryClient.invalidateQueries({ queryKey: ['applications'] })
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const syncMutation = useMutation({
    mutationFn: syncTakeoverItem,
    onSuccess: () => {
      message.success('已开始同步，正在等待 ArgoCD 结果')
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const [selectedSyncIds, setSelectedSyncIds] = useState<string[]>([])
  const [batchSyncTargets, setBatchSyncTargets] = useState<TakeoverTaskItem[] | null>(null)
  const [tablePage, setTablePage] = useState(1)
  const [tablePageSize, setTablePageSize] = useState(20)

  const batchSyncMutation = useMutation({
    mutationFn: (itemIDs: string[]) => syncTakeoverTaskItems(id!, itemIDs),
    onSuccess: (result) => {
      setBatchSyncTargets(null)
      setSelectedSyncIds([])
      if (result.started > 0) {
        message.success(`已发起批量同步 ${result.started} 个应用，后台将按受控并发依次执行`)
      }
      if (result.failures.length > 0) {
        const shown = result.failures.slice(0, 3)
        const summary = shown.map((f) => `${f.app_name || f.item_id}：${f.reason}`).join('\n')
        const suffix = result.failures.length > 3 ? `\n等 ${result.failures.length} 项未能发起同步` : ''
        message.warning(`${summary}${suffix}`)
      }
      invalidate()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const task = data?.task
  const items = useMemo(() => data?.items ?? [], [data])
  const counts = useMemo(() => {
    const c = { success: 0, failed: 0, skipped: 0, pending: 0, running: 0, rolled_back: 0 }
    for (const it of items) c[it.status] = (c[it.status] ?? 0) + 1
    return c
  }, [items])
  const doneCount = items.length - counts.pending - counts.running
  const retryableItems = items.filter(
    (item) => !item.application_id && !item.graduated_at && !item.cleanup_argo_status,
  )
  const retryableFailed = retryableItems.filter((item) => item.status === 'failed').length
  const conflictSkipped = retryableItems.filter(
    (item) =>
      item.status === 'skipped' &&
      (item.error.startsWith('模板文件已存在且内容不同') ||
        item.error.startsWith('配置文件已存在且内容不同')),
  ).length
  const retryableCount = retryableFailed + conflictSkipped
  const unregisteredCount = items.filter(
    (item) =>
      item.status === 'success' &&
      !item.application_id &&
      !item.graduated_at &&
      !item.cleanup_argo_status,
  ).length
  const syncStatus = task?.sync_status
  const batchSyncStatus = syncStatus ? syncStatusMeta[syncStatus] : undefined
  const hasUnconfirmedSync = syncStatus === 'unknown'
  const hasPendingCleanupItems = items.some((item) => !item.graduated_at && hasPendingCleanup(item))
  const cleanupItem = items.find((item) => item.id === cleanupEvidence?.item.id)
  const canReadCleanup =
    (task?.status === 'success' || task?.status === 'failed') && !error && !isFetching
  const cleanupMatches = !!(
    cleanupItem &&
    canVerifyItemCleanup(cleanupItem) &&
    cleanupItem.updated_at === cleanupEvidence?.item.updated_at
  )
  const cleanupReason = cleanupEvidence?.reason.trim() ?? ''
  const validCleanupReason =
    cleanupReason.length > 0 && new TextEncoder().encode(cleanupReason).length <= 1000
  const canSubmitCleanup = canVerifyCleanup && canReadCleanup && cleanupMatches && validCleanupReason

  const env = (environments ?? []).find((e) => e.id === task?.env_id)
  const argocdBase = env?.argocd_url?.replace(/\/+$/, '') ?? ''

  const syncableItems = useMemo(() => items.filter(isItemSyncable), [items])
  const syncableIdSet = useMemo(() => new Set(syncableItems.map((it) => it.id)), [syncableItems])
  const activeSelectedIds = useMemo(
    () => selectedSyncIds.filter((itemId) => syncableIdSet.has(itemId)),
    [selectedSyncIds, syncableIdSet],
  )
  const allSyncableSelected =
    syncableItems.length > 0 && activeSelectedIds.length === syncableItems.length
  const batchSyncChangedItems = useMemo(
    () => (batchSyncTargets ?? []).filter((it) => it.has_subsequent_changes),
    [batchSyncTargets],
  )

  const [retryModalOpen, setRetryModalOpen] = useState(false)
  const [retryOverwrite, setRetryOverwrite] = useState(false)
  const retrySelectedCount = retryableFailed + (retryOverwrite ? conflictSkipped : 0)

  const columns: ColumnsType<TakeoverTaskItem> = [
    {
      title: '应用名称',
      dataIndex: 'app_name',
      width: 172,
      render: (name: string) => (
        <Space size={6}>
          <AppstoreOutlined style={{ color: ui.runningText }} />
          <Typography.Text strong>{name}</Typography.Text>
        </Space>
      ),
    },
    { title: '命名空间', dataIndex: 'namespace', width: 120 },
    {
      title: '状态',
      dataIndex: 'status',
      width: 132,
      render: (status: TakeoverStatus, record) => {
        if (record.graduated_at) {
          return (
            <Tooltip title={`已纳管（${record.graduated_at}）：ArgoCD 与 GitOps 配置目录已归属该应用`}>
              <Tag color="purple">已纳管</Tag>
            </Tooltip>
          )
        }
        if (record.cleanup_argo_status === 'verified_absent') return <Tag color="green">清理已核验</Tag>
        if (hasPendingCleanup(record)) return <Tag color="warning">清理待核验</Tag>
        const sync =
          status === 'success' && record.sync_status ? syncStatusMeta[record.sync_status] : undefined
        const showSubsequentTag =
          record.has_subsequent_changes &&
          status === 'success' &&
          (record.sync_status === 'pending' || record.sync_status === 'failed')
        return (
          <Space size={4} wrap>
            {sync ? <Tag color={sync.color}>{sync.label}</Tag> : <ItemStatusTag status={status} />}
            {showSubsequentTag ? (
              <Tooltip title="该应用接管后已有新的发布或运行配置提交，同步时会将新增变更一并下发，可能触发 Pod 滚动更新">
                <Tag color="orange">接管后有变更</Tag>
              </Tooltip>
            ) : null}
          </Space>
        )
      },
    },
    {
      title: '应用管理',
      key: 'registration',
      width: 132,
      render: (_, record) => (
        <Space className="task-row-actions" size={8} wrap>
          {record.application_id ? (
            <Button type="link" onClick={() => navigate(`/applications/${record.application_id}`)}>
              查看应用
            </Button>
          ) : null}
          {record.application_id && record.registration_review_required && !record.graduated_at ? (
            <Tag color="warning">登记待核验</Tag>
          ) : null}
          {record.status === 'success' &&
          record.argocd_app_name &&
          !record.graduated_at &&
          !record.cleanup_argo_status &&
          canTakeover &&
          isAdminUser(user) &&
          (!record.application_id || record.registration_review_required) ? (
            <Button
              type="link"
              size="small"
              loading={registerMutation.isPending && registerMutation.variables?.id === record.id}
              onClick={() => registerMutation.mutate(record)}
            >
              {record.application_id ? '核验登记' : '登记到应用管理'}
            </Button>
          ) : null}
          {record.registration_error ? (
            <Typography.Text type="danger">{record.registration_error}</Typography.Text>
          ) : null}
        </Space>
      ),
    },
    {
      title: 'ArgoCD',
      dataIndex: 'argocd_app_name',
      width: 210,
      render: (v: string, record) =>
        record.status === 'success' && v ? (
          <Typography.Link
            href={argocdBase ? `${argocdBase}/applications/${v}` : undefined}
            target="_blank"
            rel="noreferrer"
            style={{ fontSize: 13, whiteSpace: 'nowrap' }}
          >
            {v} <ExportOutlined aria-hidden="true" />
          </Typography.Link>
        ) : (
          '-'
        ),
    },
    {
      title: '错误 / 原因',
      dataIndex: 'error',
      width: 240,
      render: (reason: string, record) => {
        const text = [reason, record.sync_error].filter(Boolean).join('\n')
        if (!text) return '-'
        return (
          <Typography.Text
            type={record.status === 'failed' || record.sync_status === 'failed' ? 'danger' : 'warning'}
            style={{ fontSize: 12, whiteSpace: 'pre-wrap', wordBreak: 'break-word' }}
          >
            {text}
          </Typography.Text>
        )
      },
    },
    {
      title: '操作',
      key: 'operation',
      width: 108,
      fixed: 'right',
      render: (_, record) => {
        if (canVerifyCleanup && canVerifyItemCleanup(record)) {
          return (
            <Button
              type="link"
              disabled={!canReadCleanup || cleanupMutation.isPending}
              onClick={() => setCleanupEvidence({ item: record, reason: '' })}
            >
              核验清理
            </Button>
          )
        }
        if (!canTakeover || !isItemSyncable(record)) return null
        if (env?.require_approval) {
          return (
            <Tooltip title="目标环境已开启部署审批，不支持在此直接同步；请前往应用详情发起部署走审批流程，或在检查差异后由管理员在 ArgoCD 控制台人工同步">
              <span>
                <Button type="link" disabled>
                  {record.sync_status === 'failed' ? '重试同步' : '同步'}
                </Button>
              </span>
            </Tooltip>
          )
        }
        return (
          <Tooltip title="将 GitOps 清单同步到集群（需同步状态为待同步/失败且环境未开启审批）">
            <Button
              type="link"
              loading={syncMutation.isPending && syncMutation.variables === record.id}
              onClick={() =>
                Modal.confirm({
                  title: `确认同步 ${record.app_name}？`,
                  content: record.has_subsequent_changes
                    ? '注意：该应用在接管后已有新增发布或运行配置变更，本次 ArgoCD Sync 将把后续变更一并应用到集群，可能修改现有 Deployment 并触发 Pod 滚动更新。请确认后再同步。'
                    : '将执行 ArgoCD Sync，把 GitOps 清单应用到集群。此操作可能修改现有 Deployment、Service、Ingress 等资源，请先检查 ArgoCD 差异。',
                  okText: '确认同步',
                  cancelText: '取消',
                  onOk: () => syncMutation.mutateAsync(record.id).then(() => undefined),
                })
              }
            >
              {record.sync_status === 'failed' ? '重试同步' : '同步'}
            </Button>
          </Tooltip>
        )
      },
    },
  ]

  if (!id) {
    return <Result status="404" title="缺少任务 ID" />
  }

  const taskLabel = task
    ? ({
        success: '接管成功',
        failed: '接管失败',
        rolled_back: '已回滚',
        pending: '等待中',
        running: '接管进行中',
        skipped: '已跳过',
      }[task.status] ?? task.status)
    : ''
  const displayTaskLabel =
    (task?.status === 'success' ? batchSyncStatus?.label : undefined) ?? taskLabel
  const duration = task?.finished_at
    ? Math.max(0, Math.round((Date.parse(task.finished_at) - Date.parse(task.created_at)) / 1000))
    : null
  const allSucceeded = task?.status === 'success' && task.total > 0 && counts.success === task.total

  // 语义化任务结果图标：消除「绿色对勾 + 黄色已接管未同步」自相矛盾
  const renderOutcomeIcon = () => {
    if (!task) return null
    if (task.status === 'success') {
      if (syncStatus === 'pending' || syncStatus === 'unknown') {
        return <ClockCircleFilled className="task-outcome-icon warning" data-testid="outcome-icon-warning" />
      }
      if (syncStatus === 'syncing') {
        return <SyncOutlined spin className="task-outcome-icon running" data-testid="outcome-icon-running" />
      }
      return <CheckCircleFilled className="task-outcome-icon success" data-testid="outcome-icon-success" />
    }
    return (
      <InfoCircleFilled
        className={`task-outcome-icon ${task.status === 'failed' ? 'failure' : ''}`}
        data-testid={task.status === 'failed' ? 'outcome-icon-failure' : 'outcome-icon-info'}
      />
    )
  }

  return (
    <Space
      className="takeover-page takeover-task-detail"
      direction="vertical"
      size={14}
      style={{ width: '100%' }}
    >
      <div className="task-heading">
        <Space size={10} wrap>
          <Button
            type="text"
            aria-label="返回存量纳管"
            icon={<ArrowLeftOutlined />}
            onClick={() => navigate('/takeover')}
          />
          <Typography.Title level={3} style={{ margin: 0, fontSize: 19, lineHeight: '26px' }}>
            接管任务详情
          </Typography.Title>
          {task ? (
            <Tag
              color={
                task.status === 'success'
                  ? batchSyncStatus?.color ?? 'success'
                  : task.status === 'failed'
                    ? 'error'
                    : 'default'
              }
            >
              {displayTaskLabel}
            </Tag>
          ) : null}
        </Space>
        <Space wrap>
          {task && TERMINAL_TASK_STATUS.includes(task.status) && canTakeover ? (
            <Tooltip title={retryableCount === 0 ? '没有可重试的应用' : '重新执行失败/冲突的应用'}>
              <Button
                icon={<SyncOutlined />}
                loading={retryMutation.isPending}
                disabled={retryableCount === 0 || !!error || isFetching}
                onClick={() => {
                  setRetryOverwrite(retryableFailed === 0 && conflictSkipped > 0)
                  setRetryModalOpen(true)
                }}
              >
                重试失败应用
              </Button>
            </Tooltip>
          ) : null}
          {task && TERMINAL_TASK_STATUS.includes(task.status) && canVerifyCleanup ? (
            <Popconfirm
              title={`批量补登记 ${unregisteredCount} 个应用？`}
              description="将对接管成功但未登记应用管理的应用逐个登记，失败的项不影响其他应用。"
              okText="补登记"
              cancelText="取消"
              disabled={unregisteredCount === 0}
              onConfirm={() => registerFailedMutation.mutateAsync()}
            >
              <Tooltip title={unregisteredCount === 0 ? '没有待登记的应用' : '登记接管成功但未入应用管理的应用'}>
                <Button
                  icon={<AppstoreOutlined />}
                  loading={registerFailedMutation.isPending}
                  disabled={unregisteredCount === 0}
                >
                  批量补登记
                </Button>
              </Tooltip>
            </Popconfirm>
          ) : null}
        </Space>
      </div>

      {error ? (
        <Alert
          type="error"
          showIcon
          message="任务查询失败"
          description={extractErrorMessage(error)}
        />
      ) : null}

      {env?.require_approval ? (
        <Alert
          type="info"
          showIcon
          message={`目标环境「${env.name}」已开启部署审批，暂不支持在任务页直接触发同步`}
          description="请点击明细行「查看应用」进入应用详情发起部署并走审批流程，或在核对差异后由具备权限的管理员在 ArgoCD 控制台执行人工同步。"
        />
      ) : null}

      {hasUnconfirmedSync ? (
        <Alert
          type="warning"
          showIcon
          message="平台只回查本次 ArgoCD 操作，不会重复发送同步请求。结果确认前不能重试该项同步。"
        />
      ) : null}
      {hasPendingCleanupItems && (
        <Alert
          type="warning"
          showIcon
          message="有未完成的历史清理"
          description="平台不再发起新的外部清理。管理员可在原明细核验 ArgoCD 和配置仓证据；证据不足时保留清理记录。"
        />
      )}

      <Modal
        title={`核验清理「${cleanupEvidence?.item.app_name ?? ''}」`}
        open={cleanupEvidence !== null}
        okText="只读核验"
        cancelText="取消"
        confirmLoading={cleanupMutation.isPending}
        closable={!cleanupMutation.isPending}
        maskClosable={false}
        cancelButtonProps={{ disabled: cleanupMutation.isPending }}
        okButtonProps={{ disabled: !canSubmitCleanup }}
        onCancel={() => {
          if (!cleanupMutation.isPending) setCleanupEvidence(null)
        }}
        onOk={() => {
          if (canSubmitCleanup && cleanupEvidence && !cleanupMutation.isPending) {
            cleanupMutation.mutate({ item: cleanupEvidence.item, reason: cleanupReason })
          }
        }}
      >
        <p>只读取本条原清理记录的目标，不删除 ArgoCD 应用、Git 文件或集群工作负载。核验依据会写入审计。</p>
        {(!cleanupMatches || error || !canVerifyCleanup) && (
          <Alert type="warning" showIcon message="原明细或权限已变化，请关闭窗口后重新读取。" />
        )}
        <Input.TextArea
          aria-label="核验依据或工单编号"
          placeholder="核验依据或工单编号（请勿填写凭据）"
          value={cleanupEvidence?.reason ?? ''}
          onChange={(e) =>
            setCleanupEvidence((prior) => prior && { ...prior, reason: e.target.value })
          }
          disabled={!canReadCleanup || !cleanupMatches || !canVerifyCleanup || cleanupMutation.isPending}
          status={cleanupReason && !validCleanupReason ? 'error' : undefined}
          rows={2}
        />
      </Modal>

      <Modal
        title={`确认批量同步 ${batchSyncTargets?.length ?? 0} 个应用？`}
        open={batchSyncTargets !== null}
        okText={`确认同步（${batchSyncTargets?.length ?? 0}）`}
        cancelText="取消"
        confirmLoading={batchSyncMutation.isPending}
        okButtonProps={{ disabled: !batchSyncTargets || batchSyncTargets.length === 0 }}
        onOk={() => {
          if (!batchSyncTargets || batchSyncTargets.length === 0) return
          batchSyncMutation.mutate(batchSyncTargets.map((it) => it.id))
        }}
        onCancel={() => {
          if (!batchSyncMutation.isPending) setBatchSyncTargets(null)
        }}
      >
        <Space direction="vertical" size={10} style={{ width: '100%' }}>
          <Typography.Text>
            将按受控并发（最多同时 5 个）依次执行 ArgoCD Sync，将各应用的 GitOps 清单同步到集群；纯存量首同步已通过 Pod 模板零差异门禁，不会触发业务 Pod 重启。
          </Typography.Text>
          {batchSyncChangedItems.length > 0 ? (
            <Alert
              type="warning"
              showIcon
              message={`以下 ${batchSyncChangedItems.length} 个应用在接管后存在新增发布或运行配置变更`}
              description={`同步会将这些新增变更一并下发至集群，可能触发 Pod 滚动更新：${batchSyncChangedItems
                .slice(0, 8)
                .map((it) => it.app_name)
                .join('、')}${batchSyncChangedItems.length > 8 ? ` 等 ${batchSyncChangedItems.length} 个` : ''}`}
            />
          ) : null}
          {batchSyncTargets && batchSyncTargets.length > 0 ? (
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              本次同步范围：{batchSyncTargets.slice(0, 6).map((it) => it.app_name).join('、')}
              {batchSyncTargets.length > 6 ? ` 等共 ${batchSyncTargets.length} 个应用` : ''}
            </Typography.Text>
          ) : null}
        </Space>
      </Modal>

      <Modal
        title={`重试 ${retrySelectedCount} 个失败/冲突应用？`}
        open={retryModalOpen}
        okText="重试"
        cancelText="取消"
        confirmLoading={retryMutation.isPending}
        okButtonProps={{ disabled: retrySelectedCount === 0 }}
        onOk={() =>
          retryMutation
            .mutateAsync({ includeOverwriteSkipped: retryOverwrite })
            .then(() => setRetryModalOpen(false))
            .catch(() => {})
        }
        onCancel={() => setRetryModalOpen(false)}
      >
        <Space direction="vertical" size={8}>
          <Typography.Text type="secondary">
            将重新执行完整流水线（反推 → 渲染验证 → 写入 → 创建 ArgoCD Application）。
          </Typography.Text>
          <Checkbox
            checked={retryOverwrite}
            onChange={(e) => setRetryOverwrite(e.target.checked)}
          >
            同时覆盖已存在的配置文件（overwrite）
          </Checkbox>
          <Typography.Text type="warning" style={{ fontSize: 12 }}>
            勾选后，配置文件冲突导致的跳过项也会以 overwrite 重新执行。每个任务最多重试 3 次。
          </Typography.Text>
        </Space>
      </Modal>

      {isLoading ? (
        <GlassCard>
          <Skeleton active paragraph={{ rows: 6 }} />
        </GlassCard>
      ) : task ? (
        <>
          <GlassCard>
            <div className="task-outcome">
              {renderOutcomeIcon()}
              <div>
                <Typography.Title level={4} style={{ margin: '0 0 6px' }}>
                  {allSucceeded
                    ? batchSyncStatus?.label ?? '全部应用接管完成'
                    : task.status === 'success'
                      ? '接管任务已完成'
                      : taskLabel}
                </Typography.Title>
                <Typography.Text type="secondary">
                  本次共处理 {task.total} 个应用
                  {duration !== null && Number.isFinite(duration) ? `，耗时 ${duration} 秒` : ''}。
                </Typography.Text>
              </div>
            </div>
            <Space direction="vertical" size={16} style={{ width: '100%' }}>
              <Descriptions
                size="small"
                column={{ xs: 1, md: 3 }}
                items={[
                  {
                    key: 'id',
                    label: '任务 ID',
                    children: (
                      <Typography.Text className="takeover-task-id" copyable>
                        {task.id}
                      </Typography.Text>
                    ),
                  },
                  { key: 'env', label: '环境', children: env?.name ?? task.env_id },
                  { key: 'by', label: '发起人', children: task.created_by },
                  {
                    key: 'retry',
                    label: '重试次数',
                    children: `重试 ${task.retry_count}/3`,
                  },
                  {
                    key: 'time',
                    label: '创建时间',
                    children: new Date(task.created_at).toLocaleString(),
                  },
                  {
                    key: 'finished',
                    label: '结束时间',
                    children: task.finished_at ? new Date(task.finished_at).toLocaleString() : '-',
                  },
                ]}
              />
              {!TERMINAL_TASK_STATUS.includes(task.status) ? (
                <Progress
                  percent={Math.round((doneCount / Math.max(items.length, 1)) * 100)}
                  status={task.status === 'pending' ? 'normal' : 'active'}
                  size="small"
                />
              ) : null}
            </Space>
          </GlassCard>

          <div className="ud-statline is-5col">
            <div className="ud-statline-cell">
              <span className="ud-statline-label">应用总数</span>
              <span className="ud-statline-val">{task.total}</span>
            </div>
            <div className="ud-statline-cell">
              <span className="ud-statline-label">已接管</span>
              <span
                className="ud-statline-val"
                style={{ color: counts.success ? ui.successText : ui.textTertiary }}
              >
                {counts.success}
              </span>
            </div>
            <div className="ud-statline-cell">
              <span className="ud-statline-label">失败</span>
              <span
                className="ud-statline-val"
                style={{ color: counts.failed ? ui.errorText : ui.textTertiary }}
              >
                {counts.failed}
              </span>
            </div>
            <div className="ud-statline-cell">
              <span className="ud-statline-label">已跳过</span>
              <span
                className="ud-statline-val"
                style={{ color: counts.skipped ? ui.warningText : ui.textTertiary }}
              >
                {counts.skipped}
              </span>
            </div>
            <div className="ud-statline-cell">
              <span className="ud-statline-label">等待 / 进行中</span>
              <span
                className="ud-statline-val"
                style={{ color: counts.pending + counts.running ? ui.runningText : ui.textTertiary }}
              >
                {counts.pending + counts.running}
              </span>
            </div>
          </div>

          <GlassCard>
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                flexWrap: 'wrap',
                gap: 10,
                marginBottom: 12,
              }}
            >
              <Space size={10} wrap>
                <Typography.Text strong style={{ fontSize: 15 }}>
                  应用明细（{items.length}）
                </Typography.Text>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  共 {items.length} 个应用
                  {syncableItems.length > 0 ? ` · 待同步 ${syncableItems.length}` : ''}
                  {activeSelectedIds.length > 0 ? ` · 已选 ${activeSelectedIds.length}` : ''}
                </Typography.Text>
              </Space>
              {canTakeover && syncableItems.length > 0 ? (
                <Space size={8} wrap>
                  {env?.require_approval ? (
                    <Tooltip title="目标环境已开启部署审批，不支持在任务页直接触发批量同步">
                      <span>
                        <Button icon={<SyncOutlined />} disabled>
                          批量同步
                        </Button>
                      </span>
                    </Tooltip>
                  ) : (
                    <>
                      <Button
                        size="small"
                        onClick={() =>
                          setSelectedSyncIds(
                            allSyncableSelected ? [] : syncableItems.map((it) => it.id),
                          )
                        }
                      >
                        {allSyncableSelected
                          ? '取消全选'
                          : `全选待同步（${syncableItems.length}）`}
                      </Button>
                      <Button
                        type="primary"
                        size="small"
                        icon={<SyncOutlined />}
                        loading={batchSyncMutation.isPending}
                        onClick={() => {
                          const targets =
                            activeSelectedIds.length > 0
                              ? syncableItems.filter((it) => activeSelectedIds.includes(it.id))
                              : syncableItems
                          setBatchSyncTargets(targets)
                        }}
                      >
                        {activeSelectedIds.length > 0
                          ? `批量同步所选（${activeSelectedIds.length}）`
                          : `一键同步全部（${syncableItems.length}）`}
                      </Button>
                    </>
                  )}
                </Space>
              ) : null}
            </div>
            {items.length === 0 ? (
              <EmptyState description="任务暂无明细记录" />
            ) : (
              <Table<TakeoverTaskItem>
                rowKey="id"
                size="middle"
                columns={columns}
                scroll={{ x: 'max-content' }}
                dataSource={items}
                rowSelection={
                  canTakeover && !env?.require_approval && syncableItems.length > 0
                    ? {
                        selectedRowKeys: activeSelectedIds,
                        preserveSelectedRowKeys: true,
                        onChange: (keys) => setSelectedSyncIds(keys.map(String)),
                        getCheckboxProps: (record) => ({
                          disabled: !isItemSyncable(record),
                        }),
                      }
                    : undefined
                }
                pagination={{
                  current: tablePage,
                  pageSize: tablePageSize,
                  showSizeChanger: true,
                  pageSizeOptions: [20, 50, 100],
                  showTotal: (t) => `共 ${t} 条`,
                  hideOnSinglePage: items.length <= 20,
                  onChange: (page, size) => {
                    if (size !== tablePageSize) {
                      setTablePageSize(size)
                      setTablePage(1)
                    } else {
                      setTablePage(page)
                    }
                  },
                }}
              />
            )}
          </GlassCard>
        </>
      ) : null}
    </Space>
  )
}
