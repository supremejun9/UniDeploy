import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Checkbox, Modal, Radio, Typography, message } from 'antd'
import { graduateApplication } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import type { Application } from '../../types/application'

interface GraduateApplicationModalProps {
  app: Application
  open: boolean
  crossEnvGraduation: boolean
  onClose: () => void
}

/** 接管应用毕业确认弹窗（页头菜单与托管状态横幅共用，单一数据源） */
export default function GraduateApplicationModal({
  app,
  open,
  crossEnvGraduation,
  onClose,
}: GraduateApplicationModalProps) {
  const queryClient = useQueryClient()
  const [graduateUnbindOnly, setGraduateUnbindOnly] = useState(false)
  const [unbindAcknowledged, setUnbindAcknowledged] = useState(false)

  useEffect(() => {
    if (open) {
      setGraduateUnbindOnly(false)
      setUnbindAcknowledged(false)
    }
  }, [open, app.id])

  const graduateMutation = useMutation({
    mutationFn: (unbindOnly?: boolean) =>
      unbindOnly === undefined
        ? graduateApplication(app.id)
        : graduateApplication(app.id, { unbindOnly }),
    onSuccess: (_, unbindOnly) => {
      if (crossEnvGraduation && unbindOnly) {
        message.success('已解除当前环境接管托管，未登记为新环境')
      } else if (crossEnvGraduation) {
        message.success('毕业完成，本环境已转为应用常驻绑定，其他环境保持不变')
      } else {
        message.success('毕业完成，应用已转入独立 GitOps 生命周期管理')
      }
      onClose()
      void queryClient.invalidateQueries({ queryKey: ['application', app.id] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <Modal
      title={`完成毕业（转为应用独立管理）· ${app.name}`}
      open={open}
      confirmLoading={graduateMutation.isPending}
      okButtonProps={{ disabled: crossEnvGraduation && graduateUnbindOnly && !unbindAcknowledged }}
      onOk={() => graduateMutation.mutate(crossEnvGraduation ? graduateUnbindOnly : undefined)}
      onCancel={() => {
        if (!graduateMutation.isPending) onClose()
      }}
      okText="确认毕业"
      cancelText="取消"
      destroyOnHidden
    >
      <p>毕业后，该环境的 GitOps 配置（ArgoCD 应用与模板仓 values.yaml）将从接管托管转为由本应用独立管理：</p>
      {crossEnvGraduation ? (
        <>
          <Typography.Text type="warning" style={{ display: 'block', margin: '8px 0' }}>
            该应用已有其他已绑定环境，本次为跨环境毕业。默认「转正保留」会将当前接管环境保留为该应用的新增环境，其他环境不受影响；选择「仅解除接管」则不会把本环境登记到应用下。
          </Typography.Text>
          <Radio.Group
            value={graduateUnbindOnly}
            onChange={(e) => {
              setGraduateUnbindOnly(e.target.value)
              if (!e.target.value) setUnbindAcknowledged(false)
            }}
            style={{ marginBottom: 8 }}
          >
            <Radio value={false}>转正保留（推荐）：保留本环境绑定，其他环境不变</Radio>
            <Radio value={true}>解除离开：仅解除本环境接管托管，不登记新环境</Radio>
          </Radio.Group>
          {graduateUnbindOnly ? (
            <Checkbox
              checked={unbindAcknowledged}
              onChange={(e) => setUnbindAcknowledged(e.target.checked)}
              style={{ display: 'block', marginBottom: 8 }}
            >
              我确认放弃本环境绑定（毕业后该环境从应用详情消失，不可恢复）
            </Checkbox>
          ) : null}
        </>
      ) : null}
      <ul style={{ paddingLeft: 20, margin: '8px 0' }}>
        <li>后续发布、版本回滚、删除与接入新环境均走应用自身流程</li>
        <li>原接管历史记录中该项将保留快照并标记为「已毕业」，便于审计回溯</li>
        <li>毕业后即可继续为本应用接入其他环境（如 uat / prod）</li>
      </ul>
      <Typography.Text type="warning">
        毕业操作不可撤销。如需针对同一工作负载重新走接管流程，请先删除应用释放应用名，并自行核对既有 ArgoCD 应用与模板仓文件。
      </Typography.Text>
    </Modal>
  )
}
