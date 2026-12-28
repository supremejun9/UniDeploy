import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Alert, Button, Checkbox, Input, Modal, Table, message } from 'antd'
import {
  deleteApplication,
  listLiveCleanupTargets,
  listManagedArgoApps,
} from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { invalidateApplications } from '../../api/queryKeys'
import { isAdminUser, isOpsOrAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'

export interface DeleteApplicationModalProps {
  deleting: Application | null
  canDelete: boolean
  onClose: () => void
}

export default function DeleteApplicationModal({
  deleting,
  canDelete,
  onClose,
}: DeleteApplicationModalProps) {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const canLiveCleanup = isOpsOrAdminUser(user)

  const [cleanupEvidence, setCleanupEvidence] = useState<{ confirmation: string; reason: string } | null>(null)
  const [historicalSeen, setHistoricalSeen] = useState<string | null>(null)
  const [cleanupArgoChecked, setCleanupArgoChecked] = useState<string[]>([])
  const [cleanupGitChecked, setCleanupGitChecked] = useState<string[]>([])
  const [cleanupConfirmName, setCleanupConfirmName] = useState('')

  useEffect(() => {
    setCleanupEvidence(null)
    setHistoricalSeen(null)
    setCleanupArgoChecked([])
    setCleanupGitChecked([])
    setCleanupConfirmName('')
  }, [deleting?.id])

  const {
    data: deletionPreview,
    isFetching: managedLoading,
    error: managedError,
    refetch: refetchDeletionPreview,
  } = useQuery({
    queryKey: ['managed-argo-apps', deleting?.id],
    queryFn: () => listManagedArgoApps(deleting!.id),
    enabled: !!deleting,
    retry: false,
  })

  const cleanupInProgress = deletionPreview?.in_progress ?? false
  const hasHistoricalPlan =
    cleanupInProgress || !!deletionPreview?.confirmation || !!deletionPreview?.items.length
  const needsVerification = hasHistoricalPlan || (!!deleting && historicalSeen === deleting.id)

  const {
    data: liveCleanupPreview,
    isFetching: liveCleanupLoading,
    error: liveCleanupError,
  } = useQuery({
    queryKey: ['live-cleanup-targets', deleting?.id],
    queryFn: () => listLiveCleanupTargets(deleting!.id),
    enabled: !!deleting && !needsVerification,
    retry: false,
  })

  const liveTargets = liveCleanupPreview?.targets ?? []
  const anyCleanupChecked = cleanupArgoChecked.length > 0 || cleanupGitChecked.length > 0
  const cleanupNameValid = !!deleting && cleanupConfirmName.trim() === deleting.name

  useEffect(() => {
    if (deleting && hasHistoricalPlan) setHistoricalSeen(deleting.id)
  }, [deleting, hasHistoricalPlan])

  useEffect(() => {
    if (!managedLoading && !managedError) {
      setCleanupEvidence((prior) =>
        prior?.confirmation === deletionPreview?.confirmation ? prior : null,
      )
    }
  }, [deletionPreview?.confirmation, managedLoading, managedError])

  const reason =
    cleanupEvidence?.confirmation === deletionPreview?.confirmation
      ? (cleanupEvidence?.reason.trim() ?? '')
      : ''
  const validReason = reason.length > 0 && new TextEncoder().encode(reason).length <= 1000
  const cleanupReady =
    anyCleanupChecked && cleanupNameValid && validReason && !liveCleanupLoading && !liveCleanupError
  const deleteDisabled =
    !canDelete ||
    managedLoading ||
    !!managedError ||
    !deletionPreview ||
    (needsVerification &&
      (!cleanupInProgress ||
        deletionPreview.cleanup_git_files ||
        !isAdminUser(user) ||
        !deletionPreview.confirmation ||
        !validReason))

  const deleteMutation = useMutation({
    mutationFn: ({
      id,
      historical,
      liveCleanup,
    }: {
      id: string
      historical?: { confirmation: string; reason: string }
      liveCleanup?: { argoEnvIds: string[]; gitEnvIds: string[]; confirmed: string; reason: string }
    }) => deleteApplication(id, historical, liveCleanup),
    retry: false,
    onSuccess: async () => {
      message.success(anyCleanupChecked ? '应用记录与外部清理已完成' : '平台应用记录已删除')
      onClose()
      await invalidateApplications(queryClient)
    },
    onError: async (error, { id }) => {
      message.error(extractErrorMessage(error))
      setCleanupEvidence((prior) => prior && { ...prior, reason: '' })
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['managed-argo-apps', id] }),
        queryClient.invalidateQueries({ queryKey: ['live-cleanup-targets', id] }),
      ])
    },
  })

  return (
    <Modal
      title={`删除应用「${deleting?.name ?? ''}」`}
      open={!!deleting}
      width="min(640px, 94vw)"
      onCancel={() => {
        if (!deleteMutation.isPending) onClose()
      }}
      closable={!deleteMutation.isPending}
      maskClosable={!deleteMutation.isPending}
      cancelButtonProps={{ disabled: deleteMutation.isPending }}
      okText={
        needsVerification ? '核验并收尾' : anyCleanupChecked ? '清理并删除记录' : '仅删除平台记录'
      }
      okButtonProps={{
        danger: true,
        loading: deleteMutation.isPending,
        disabled: deleteDisabled || (anyCleanupChecked && !cleanupReady),
      }}
      onOk={() => {
        if (!deleting || !deletionPreview || deleteDisabled || deleteMutation.isPending) return
        if (anyCleanupChecked && !cleanupReady) return
        deleteMutation.mutate({
          id: deleting.id,
          historical: cleanupInProgress
            ? { confirmation: deletionPreview.confirmation, reason }
            : undefined,
          liveCleanup:
            !cleanupInProgress && anyCleanupChecked
              ? {
                  argoEnvIds: cleanupArgoChecked,
                  gitEnvIds: cleanupGitChecked,
                  confirmed: cleanupConfirmName.trim(),
                  reason,
                }
              : undefined,
        })
      }}
    >
      <div
        data-testid="safe-non-cascade-delete-banner"
        style={{
          marginBottom: 12,
          padding: '10px 14px',
          borderRadius: 8,
          border: '1px solid color-mix(in srgb, var(--ud-success, #52c41a) 40%, transparent)',
          background: 'color-mix(in srgb, var(--ud-success, #52c41a) 8%, transparent)',
          fontSize: 13,
          lineHeight: 1.6,
        }}
      >
        <div style={{ fontWeight: 600, color: 'var(--ud-success, #389e0d)' }}>
          仅解除平台纳管（移除 ArgoCD Application 与 GitLab envs/&lt;env&gt;/{deleting?.name ?? '<app>'}/ 配置目录，100% 保留集群内正在运行的业务 Pod）
        </div>
        <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginTop: 2 }}>
          平台创建的 ArgoCD Application 默认不挂载级联删除 Finalizer：无论仅删除平台记录还是勾选下方外部纳管清理，均绝不会销毁或重启目标 K8s 集群中正在运行的真实业务 Pod。
        </div>
      </div>
      <p>
        {anyCleanupChecked
          ? '历史部署数据将保留用于审计。当前已勾选实时清理项，确认后将同步清理所选环境的 ArgoCD 应用（非级联摘除纳管，100% 保留集群内正在运行的业务 Pod）或 GitLab envs/<env>/<app>/ 配置目录。'
          : '历史部署数据将保留用于审计。未勾选实时清理项时，仅删除平台应用记录，不会删除 ArgoCD 应用、Git 文件或集群工作负载（100% 保留集群内正在运行的业务 Pod）。'}
      </p>
      {needsVerification && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message={cleanupInProgress ? '有未完成的历史清理' : '原清单状态已变化'}
          description={
            cleanupInProgress
              ? '管理员只能按原清单只读核验；证据不足时保留清单，不能改为仅删除平台记录。'
              : '请关闭弹窗并重新读取原清单，不会自动改为仅删除平台记录。'
          }
        />
      )}
      {deletionPreview?.cleanup_git_files && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 12 }}
          message="请先在原接管任务明细核验 ArgoCD 和 Git 清理结果。"
        />
      )}
      {!!deletionPreview?.items.length && (
        <Table
          rowKey={(r) => `${r.environment_id}/${r.name}`}
          size="small"
          loading={managedLoading}
          pagination={false}
          dataSource={deletionPreview.items}
          columns={[
            { title: 'ArgoCD Application', dataIndex: 'name' },
            {
              title: '环境 / 项目',
              render: (_, r) => `${r.environment_name || r.environment_id} / ${r.project}`,
            },
            {
              title: '清理状态',
              render: (_, r) =>
                r.state === 'done'
                  ? '已完成'
                  : r.state === 'acknowledged'
                    ? '待核对'
                    : r.state === 'sent'
                      ? '回执未知'
                      : '待清理',
            },
          ]}
        />
      )}
      {managedError && (
        <Alert
          type="error"
          showIcon
          message={`ArgoCD 应用清单加载失败：${extractErrorMessage(managedError)}`}
          action={
            <Button
              size="small"
              loading={managedLoading}
              disabled={deleteMutation.isPending}
              onClick={() => void refetchDeletionPreview()}
            >
              重新读取清单
            </Button>
          }
        />
      )}
      {!needsVerification && canLiveCleanup && !!liveTargets.length && (
        <div style={{ marginBottom: 12 }}>
          <Alert
            type="info"
            showIcon
            style={{ marginBottom: 8 }}
            message="可选实时解除纳管清理：按「先摘除 ArgoCD Application → 再清理 GitLab envs/<env>/<app>/ 配置目录」安全顺序执行，100% 保留集群内正在运行的业务 Pod。"
          />
          <Table
            rowKey="environment_id"
            size="small"
            loading={liveCleanupLoading}
            pagination={false}
            dataSource={liveTargets}
            columns={[
              { title: '环境', dataIndex: 'environment_name' },
              {
                title: '删 ArgoCD 应用',
                render: (_, r) => (
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                    <Checkbox
                      aria-label={`删ArgoCD-${r.environment_name}`}
                      checked={cleanupArgoChecked.includes(r.environment_id)}
                      onChange={(e) =>
                        setCleanupArgoChecked((prev) =>
                          e.target.checked
                            ? [...prev, r.environment_id]
                            : prev.filter((v) => v !== r.environment_id),
                        )
                      }
                    />
                    {r.argo_app}
                  </label>
                ),
              },
              {
                title: '删 GitOps 目录',
                render: (_, r) => (
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                    <Checkbox
                      aria-label={`删GitOps-${r.environment_name}`}
                      checked={cleanupGitChecked.includes(r.environment_id)}
                      onChange={(e) =>
                        setCleanupGitChecked((prev) =>
                          e.target.checked
                            ? [...prev, r.environment_id]
                            : prev.filter((v) => v !== r.environment_id),
                        )
                      }
                    />
                    {r.values_dir}
                  </label>
                ),
              },
            ]}
          />
          <Input
            aria-label="输入应用名确认清理"
            placeholder={`输入应用名「${deleting?.name ?? ''}」确认清理`}
            value={cleanupConfirmName}
            onChange={(e) => setCleanupConfirmName(e.target.value)}
            disabled={deleteMutation.isPending || liveCleanupLoading}
            style={{ marginTop: 8 }}
          />
          <Input.TextArea
            aria-label="清理依据或工单编号"
            placeholder="清理依据或工单编号（勾选清理时必填，请勿填写凭据）"
            value={cleanupEvidence?.confirmation === '' ? cleanupEvidence.reason : ''}
            onChange={(e) => setCleanupEvidence({ confirmation: '', reason: e.target.value })}
            disabled={deleteMutation.isPending}
            status={anyCleanupChecked && !validReason ? 'error' : undefined}
            rows={2}
            style={{ marginTop: 8 }}
          />
        </div>
      )}
      {!needsVerification && !canLiveCleanup && !!liveTargets.length && (
        <p style={{ color: 'var(--ud-text-tertiary, #94a3b8)' }}>
          实时清理仅管理员或运维可用，可仅删除平台记录。
        </p>
      )}
      {cleanupInProgress &&
        (!isAdminUser(user) ? (
          <p>请联系管理员核验历史清理。</p>
        ) : deletionPreview?.confirmation ? (
          <Input.TextArea
            aria-label="核验依据或工单编号"
            placeholder="核验依据或工单编号（请勿填写凭据）"
            value={
              cleanupEvidence?.confirmation === deletionPreview.confirmation
                ? cleanupEvidence.reason
                : ''
            }
            onChange={(e) =>
              setCleanupEvidence({
                confirmation: deletionPreview.confirmation,
                reason: e.target.value,
              })
            }
            disabled={managedLoading || !!managedError || deleteMutation.isPending}
            status={reason && !validReason ? 'error' : undefined}
            rows={2}
            style={{ marginTop: 12 }}
          />
        ) : (
          <p>原清单不可核验，未删除应用。</p>
        ))}
    </Modal>
  )
}
