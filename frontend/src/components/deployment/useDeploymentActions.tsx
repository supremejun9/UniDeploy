import { useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Alert, Form, Input, Modal, Typography, message } from 'antd'
import dayjs from 'dayjs'
import { createDeployment, extractWorkloadChangeDetail, rollbackDeployment } from '../../api/deployments'
import { invalidateDeployments } from '../../api/queryKeys'
import { extractErrorMessage } from '../../api/client'
import WorkloadChangeConfirmModal from './WorkloadChangeConfirmModal'
import DeploymentDiagnosticsModal from './DeploymentDiagnosticsModal'
import type { DiagnosticsMode } from './DeploymentDiagnosticsModal'
import type { CreateDeploymentPayload, DeploymentRecord, WorkloadChangeDetail } from '../../types/deployment'
import { deploymentActive } from '../../types/deployment'

const HIGHLIGHT_MS = 30000

interface RetryPayload {
  recordId: string
  body: CreateDeploymentPayload
}

/**
 * 部署记录操作（重试 / 回滚 / 诊断）共享逻辑：部署历史页与应用详情部署历史 Tab 共用。
 * 重试 = 以原参数重新受理部署；命中 40901 工作负载差异时弹确认后带 force 重提交。
 * 返回操作入口与需要挂载在页面上的弹窗（回滚确认 + 工作负载差异确认 + 运行时诊断）。
 */
export function useDeploymentActions() {
  const queryClient = useQueryClient()
  const [rollbackTarget, setRollbackTarget] = useState<DeploymentRecord | null>(null)
  const [rollbackSubmitting, setRollbackSubmitting] = useState(false)
  const [retryingId, setRetryingId] = useState<string | null>(null)
  const [highlightId, setHighlightId] = useState<string | null>(null)
  const [workloadDetail, setWorkloadDetail] = useState<WorkloadChangeDetail | null>(null)
  const [diagnosis, setDiagnosis] = useState<{ record: DeploymentRecord; mode: DiagnosticsMode } | null>(null)
  const retryPayloadRef = useRef<RetryPayload | null>(null)
  const [form] = Form.useForm<{ reason: string }>()
  const rollbackReason = Form.useWatch('reason', form) ?? ''

  const invalidate = () => invalidateDeployments(queryClient)

  const closeRollbackModal = () => {
    setRollbackTarget(null)
    form.resetFields()
  }

  const openRollback = (record: DeploymentRecord) => {
    setRollbackTarget(record)
    form.resetFields()
  }

  const openDiagnosis = (record: DeploymentRecord, mode: DiagnosticsMode = 'logs') => {
    setDiagnosis({ record, mode })
  }

  const handleRollback = async () => {
    if (!rollbackTarget) return
    try {
      const values = await form.validateFields()
      setRollbackSubmitting(true)
      const newRecord = await rollbackDeployment(rollbackTarget.id, values.reason.trim())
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

  const submitRetry = async (payload: RetryPayload, force = false) => {
    setRetryingId(payload.recordId)
    try {
      const record = await createDeployment({ ...payload.body, force })
      message.success('重试部署已发起，正在跟踪新部署状态')
      setHighlightId(record.id)
      window.setTimeout(() => setHighlightId(null), HIGHLIGHT_MS)
      await invalidate()
    } catch (error) {
      const detail = extractWorkloadChangeDetail(error)
      if (detail) {
        retryPayloadRef.current = payload
        setWorkloadDetail(detail)
        return
      }
      message.error(extractErrorMessage(error))
    } finally {
      setRetryingId(null)
    }
  }

  const handleRetry = (r: DeploymentRecord) => {
    void submitRetry({
      recordId: r.id,
      body: {
        application_id: r.application_id,
        environment_id: r.environment_id,
        image_tag: r.image_tag,
        target_revision: r.target_revision ?? undefined,
        path: r.path ?? undefined,
      },
    })
  }

  const modals = (
    <>
      <Modal
        title="回滚确认"
        open={!!rollbackTarget}
        onOk={handleRollback}
        onCancel={closeRollbackModal}
        confirmLoading={rollbackSubmitting}
        okText="确认回滚"
        okButtonProps={{ danger: true, disabled: rollbackReason.trim() === '' }}
        cancelText="取消"
        destroyOnHidden
      >
        {rollbackTarget && (
          <>
            <Alert
              type="info"
              showIcon
              style={{ marginBottom: 12 }}
              message="若目标环境已开启「回滚审批」，提交后将进入待审批，审批人批准后才会执行回滚。"
            />
            <p>
              将应用{' '}
              <Typography.Text strong>
                {rollbackTarget.application?.name ?? rollbackTarget.application_id}
              </Typography.Text>{' '}
              回滚到镜像版本 <Typography.Text code>{rollbackTarget.image_tag}</Typography.Text>
              （部署于 {dayjs(rollbackTarget.created_at).format('YYYY-MM-DD HH:mm:ss')}）。
            </p>
            <p>ArgoCD 将回滚该环境的工作负载，此后版本记录会被标记为「已回滚」。</p>
            <Form form={form} layout="vertical">
              <Form.Item
                name="reason"
                label="回滚原因"
                rules={[{ required: true, message: '回滚原因不能为空' }]}
              >
                <Input.TextArea
                  rows={3}
                  maxLength={200}
                  showCount
                  placeholder="如：v1.2.3 存在内存泄漏，回退到上一稳定版本"
                />
              </Form.Item>
            </Form>
          </>
        )}
      </Modal>

      <WorkloadChangeConfirmModal
        open={workloadDetail !== null}
        detail={workloadDetail}
        loading={retryingId !== null}
        onCancel={() => {
          setWorkloadDetail(null)
          retryPayloadRef.current = null
        }}
        onConfirm={() => {
          const payload = retryPayloadRef.current
          if (!payload) return
          setWorkloadDetail(null)
          retryPayloadRef.current = null
          void submitRetry(payload, true)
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

  return { handleRetry, openRollback, openDiagnosis, retryingId, highlightId, modals }
}
