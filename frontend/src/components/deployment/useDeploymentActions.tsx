import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Alert, Form, Input, Modal, Select, Space, Typography, message } from 'antd'
import dayjs from 'dayjs'
import {
  createDeployment,
  extractWorkloadChangeDetail,
  promoteDeployment,
  rollbackDeployment,
} from '../../api/deployments'
import { listEnvironments } from '../../api/environments'
import { invalidateDeployments, queryKeys } from '../../api/queryKeys'
import { extractErrorMessage } from '../../api/client'
import PromotePreviewPanel from './PromotePreviewPanel'
import RollbackPreviewPanel from './RollbackPreviewPanel'
import WorkloadChangeConfirmModal from './WorkloadChangeConfirmModal'
import DeploymentDiagnosticsModal from './DeploymentDiagnosticsModal'
import type { DiagnosticsMode } from './DeploymentDiagnosticsModal'
import type {
  CreateDeploymentPayload,
  DeploymentRecord,
  PromoteDeploymentPayload,
  RollbackMode,
  WorkloadChangeDetail,
} from '../../types/deployment'
import { deploymentActive } from '../../types/deployment'

const HIGHLIGHT_MS = 30000

type PendingForceAction =
  | { kind: 'retry'; recordId: string; body: CreateDeploymentPayload }
  | { kind: 'promote'; sourceId: string; body: PromoteDeploymentPayload }

/**
 * 部署记录操作（重试 / 回滚 / 环境晋升 / 诊断）共享逻辑：部署历史页、部署详情页与应用详情部署历史 Tab 共用。
 * 重试与晋升命中 40901 工作负载差异时均弹确认后带 force 重提交。
 */
export function useDeploymentActions() {
  const queryClient = useQueryClient()
  const [rollbackTarget, setRollbackTarget] = useState<DeploymentRecord | null>(null)
  const [rollbackMode, setRollbackMode] = useState<RollbackMode>('image_only')
  const [rollbackSubmitting, setRollbackSubmitting] = useState(false)
  const [promoteTarget, setPromoteTarget] = useState<DeploymentRecord | null>(null)
  const [promoteCrossRegistry, setPromoteCrossRegistry] = useState(false)
  const [promoteSubmitting, setPromoteSubmitting] = useState(false)
  const [retryingId, setRetryingId] = useState<string | null>(null)
  const [highlightId, setHighlightId] = useState<string | null>(null)
  const [workloadDetail, setWorkloadDetail] = useState<WorkloadChangeDetail | null>(null)
  const [diagnosis, setDiagnosis] = useState<{ record: DeploymentRecord; mode: DiagnosticsMode } | null>(null)
  const pendingForceRef = useRef<PendingForceAction | null>(null)
  const [form] = Form.useForm<{ reason: string }>()
  const [promoteForm] = Form.useForm<{ target_environment_id: string; description?: string }>()
  const rollbackReason = Form.useWatch('reason', form) ?? ''
  const promoteTargetEnvId = Form.useWatch('target_environment_id', promoteForm)

  const promoteEnvsQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: !!promoteTarget,
    staleTime: 30_000,
    retry: false,
  })
  const promoteTargetEnvs = (promoteEnvsQuery.data ?? [])
    .filter((env) => (env.env_type ?? 'gitops') !== 'host' && env.id !== promoteTarget?.environment_id)
    .sort((a, b) => (a.sort_order ?? 0) - (b.sort_order ?? 0))
  const promoteEnvOptions = promoteTargetEnvs.map((env) => ({
    value: env.id,
    label: env.is_production ? `${env.name}（生产）` : env.name,
  }))

  useEffect(() => {
    if (!promoteTarget || promoteTargetEnvId) return
    const nextEnv = promoteTargetEnvs.find((env) => env.promote_from_env_id === promoteTarget.environment_id)
    if (nextEnv) {
      promoteForm.setFieldValue('target_environment_id', nextEnv.id)
    }
  }, [promoteTarget, promoteTargetEnvs, promoteTargetEnvId, promoteForm])

  const invalidate = () => invalidateDeployments(queryClient)

  const closeRollbackModal = () => {
    setRollbackTarget(null)
    setRollbackMode('image_only')
    form.resetFields()
  }

  const openRollback = (record: DeploymentRecord) => {
    setRollbackTarget(record)
    setRollbackMode('image_only')
    form.resetFields()
  }

  const closePromoteModal = () => {
    setPromoteTarget(null)
    setPromoteCrossRegistry(false)
    promoteForm.resetFields()
  }

  const openPromote = (record: DeploymentRecord) => {
    setPromoteTarget(record)
    setPromoteCrossRegistry(false)
    promoteForm.resetFields()
  }

  const openDiagnosis = (record: DeploymentRecord, mode: DiagnosticsMode = 'logs') => {
    setDiagnosis({ record, mode })
  }

  const handleRollback = async () => {
    if (!rollbackTarget) return
    try {
      const values = await form.validateFields()
      setRollbackSubmitting(true)
      const newRecord = await rollbackDeployment(rollbackTarget.id, values.reason.trim(), {
        mode: rollbackMode,
      })
      message.success('回滚已发起，正在跟踪新部署状态')
      closeRollbackModal()
      setHighlightId(newRecord.id)
      window.setTimeout(() => setHighlightId(null), HIGHLIGHT_MS)
      await invalidate()
    } catch (error) {
      if (error && typeof error === 'object' && 'errorFields' in error) return
      message.error(extractErrorMessage(error))
    } finally {
      setRollbackSubmitting(false)
    }
  }

  const submitPromote = async (sourceId: string, body: PromoteDeploymentPayload, force = false) => {
    setPromoteSubmitting(true)
    try {
      const newRecord = await promoteDeployment(sourceId, { ...body, force })
      message.success(
        newRecord.status === 'pending_approval'
          ? '晋升申请已提交审批，批准后将自动发布到目标环境'
          : '环境晋升已发起，正在跟踪目标环境部署状态',
      )
      closePromoteModal()
      setHighlightId(newRecord.id)
      window.setTimeout(() => setHighlightId(null), HIGHLIGHT_MS)
      await invalidate()
    } catch (error) {
      const detail = extractWorkloadChangeDetail(error)
      if (detail) {
        pendingForceRef.current = { kind: 'promote', sourceId, body }
        setWorkloadDetail(detail)
        return
      }
      message.error(extractErrorMessage(error))
    } finally {
      setPromoteSubmitting(false)
    }
  }

  const handlePromote = async () => {
    if (!promoteTarget) return
    try {
      const values = await promoteForm.validateFields()
      await submitPromote(promoteTarget.id, {
        target_environment_id: values.target_environment_id,
        description: values.description?.trim() || undefined,
        ...(promoteCrossRegistry ? { auto_sync_image: true } : {}),
      })
    } catch (error) {
      if (error && typeof error === 'object' && 'errorFields' in error) return
    }
  }

  const submitRetry = async (recordId: string, body: CreateDeploymentPayload, force = false) => {
    setRetryingId(recordId)
    try {
      const record = await createDeployment({ ...body, force })
      message.success('重试部署已发起，正在跟踪新部署状态')
      setHighlightId(record.id)
      window.setTimeout(() => setHighlightId(null), HIGHLIGHT_MS)
      await invalidate()
    } catch (error) {
      const detail = extractWorkloadChangeDetail(error)
      if (detail) {
        pendingForceRef.current = { kind: 'retry', recordId, body }
        setWorkloadDetail(detail)
        return
      }
      message.error(extractErrorMessage(error))
    } finally {
      setRetryingId(null)
    }
  }

  const handleRetry = (r: DeploymentRecord) => {
    void submitRetry(r.id, {
      application_id: r.application_id,
      environment_id: r.environment_id,
      image_tag: r.image_tag,
      target_revision: r.target_revision ?? undefined,
      path: r.path ?? undefined,
    })
  }

  const modals = (
    <>
      <Modal
        title="回滚确认"
        open={!!rollbackTarget}
        width="min(680px, 94vw)"
        onOk={handleRollback}
        onCancel={closeRollbackModal}
        confirmLoading={rollbackSubmitting}
        okText="确认回滚"
        okButtonProps={{ danger: true, disabled: rollbackReason.trim() === '' }}
        cancelText="取消"
        destroyOnHidden
      >
        {rollbackTarget && (
          <Space direction="vertical" size={12} style={{ width: '100%' }}>
            <div
              style={{
                padding: '10px 12px',
                borderRadius: 10,
                border: '1px solid var(--ud-border)',
                background: 'var(--ud-bg-faint)',
                display: 'flex',
                flexDirection: 'column',
                gap: 4,
              }}
            >
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                目标回滚版本（回滚后集群工作负载将切换至此版本）
              </Typography.Text>
              <div>
                <Typography.Text strong>
                  {rollbackTarget.application?.name ?? rollbackTarget.application_id}
                </Typography.Text>
                {rollbackTarget.environment?.name ? (
                  <>
                    {' @ '}
                    <Typography.Text code>{rollbackTarget.environment.name}</Typography.Text>
                  </>
                ) : null}
                {' · '}
                <Typography.Text strong code>
                  {rollbackTarget.image_tag}
                </Typography.Text>
              </div>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                原发布人：{rollbackTarget.operator} · 发布时间：{dayjs(rollbackTarget.created_at).format('YYYY-MM-DD HH:mm:ss')}
              </Typography.Text>
            </div>
            <Typography.Text type="secondary" style={{ display: 'block', fontSize: 12 }}>
              若目标环境已开启「回滚审批」，提交后将先进入审批；审批通过后自动执行回滚。
            </Typography.Text>
            <RollbackPreviewPanel
              deploymentId={rollbackTarget.id}
              mode={rollbackMode}
              onModeChange={setRollbackMode}
              gitCommitSha={rollbackTarget.git_commit_sha}
            />
            <Form form={form} layout="vertical">
              <Form.Item
                name="reason"
                label="回滚原因"
                rules={[{ required: true, message: '回滚原因不能为空' }]}
                style={{ marginBottom: 0 }}
              >
                <Input.TextArea
                  rows={3}
                  maxLength={200}
                  showCount
                  placeholder="如：v1.2.3 存在内存泄漏，回退到上一稳定版本"
                />
              </Form.Item>
            </Form>
          </Space>
        )}
      </Modal>

      <Modal
        title="环境晋升（Promote）"
        open={!!promoteTarget}
        width="min(620px, 94vw)"
        onOk={handlePromote}
        onCancel={closePromoteModal}
        confirmLoading={promoteSubmitting}
        okText="确认晋升"
        okButtonProps={{ disabled: !promoteTargetEnvId }}
        cancelText="取消"
        destroyOnHidden
      >
        {promoteTarget && (
          <Space direction="vertical" size={12} style={{ width: '100%' }}>
            <Alert
              type="info"
              showIcon
              message="将直接携带本次已验证的镜像版本与摘要发布到目标环境，完整遵循目标环境审批链与权限门禁。"
            />
            <p style={{ margin: 0 }}>
              来源：<Typography.Text strong>{promoteTarget.application?.name ?? promoteTarget.application_id}</Typography.Text>{' '}
              @ <Typography.Text code>{promoteTarget.environment?.name ?? promoteTarget.environment_id}</Typography.Text>{' '}
              · 镜像 <Typography.Text code>{promoteTarget.image_tag}</Typography.Text>
              {promoteTarget.image_digest ? (
                <>
                  {' '}
                  <Typography.Text type="secondary" code style={{ fontSize: 11 }}>
                    {promoteTarget.image_digest.slice(0, 19)}…
                  </Typography.Text>
                </>
              ) : null}
            </p>
            <Form form={promoteForm} layout="vertical">
              <Form.Item
                name="target_environment_id"
                label="目标环境"
                rules={[{ required: true, message: '请选择目标环境' }]}
              >
                <Select
                  showSearch
                  optionFilterProp="label"
                  loading={promoteEnvsQuery.isLoading}
                  placeholder="选择要晋升到的 GitOps 环境（如 staging / prod）"
                  options={promoteEnvOptions}
                  notFoundContent={promoteEnvsQuery.isLoading ? '加载环境中…' : '暂无其他可用的 GitOps 环境'}
                />
              </Form.Item>
              <PromotePreviewPanel
                deploymentId={promoteTarget.id}
                targetEnvironmentId={promoteTargetEnvId}
                onCrossRegistryDetected={setPromoteCrossRegistry}
              />
              <Form.Item name="description" label="发布说明（可选）" style={{ marginTop: 12, marginBottom: 0 }}>
                <Input.TextArea
                  rows={2}
                  maxLength={200}
                  showCount
                  placeholder="留空将自动填充来源环境与版本信息"
                />
              </Form.Item>
            </Form>
          </Space>
        )}
      </Modal>

      <WorkloadChangeConfirmModal
        open={workloadDetail !== null}
        detail={workloadDetail}
        loading={retryingId !== null || promoteSubmitting}
        onCancel={() => {
          setWorkloadDetail(null)
          pendingForceRef.current = null
        }}
        onConfirm={() => {
          const pending = pendingForceRef.current
          if (!pending) return
          setWorkloadDetail(null)
          pendingForceRef.current = null
          if (pending.kind === 'retry') {
            void submitRetry(pending.recordId, pending.body, true)
          } else {
            void submitPromote(pending.sourceId, pending.body, true)
          }
        }}
      />

      {diagnosis && (
        <DeploymentDiagnosticsModal
          deploymentId={diagnosis.record.id}
          open={diagnosis !== null}
          mode={diagnosis.mode}
          active={deploymentActive(diagnosis.record.status)}
          pipelineRunId={diagnosis.record.pipeline_run_id}
          onClose={() => setDiagnosis(null)}
        />
      )}
    </>
  )

  return { handleRetry, openRollback, openPromote, openDiagnosis, retryingId, highlightId, modals }
}
