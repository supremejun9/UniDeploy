import { Alert, Descriptions, Modal } from 'antd'

interface ProdDeployConfirmModalProps {
  open: boolean
  applicationName: string
  environmentName: string
  imageTag: string
  /** 该环境的审批人列表（未开启审批时为空数组） */
  approvers: string[]
  /** 环境是否开启审批流（决定确认后的执行方式文案） */
  requiresApproval: boolean
  loading?: boolean
  onConfirm: () => void
  onCancel: () => void
}

/**
 * 生产环境部署二次确认：prod 链路上最便宜的防误操作防线
 * （审批流只覆盖开启审批的环境，免审批 prod 环境此前无任何拦截）。
 * 展示应用名 / 镜像 Tag / 目标环境 / 审批人，确认后才发起。
 */
export default function ProdDeployConfirmModal({
  open,
  applicationName,
  environmentName,
  imageTag,
  approvers,
  requiresApproval,
  loading,
  onConfirm,
  onCancel,
}: ProdDeployConfirmModalProps) {
  return (
    <Modal
      title="生产环境部署确认"
      open={open}
      okText="确认部署"
      cancelText="取消"
      okButtonProps={{ danger: true, loading }}
      onOk={onConfirm}
      onCancel={onCancel}
      maskClosable={false}
      destroyOnHidden
    >
      <Alert
        type="warning"
        showIcon
        style={{ marginBottom: 16 }}
        message={`即将向生产环境「${environmentName}」发起部署`}
        description={
          requiresApproval
            ? '该环境已开启审批：确认后提交审批人放行，批准后自动执行部署。'
            : '该环境未开启审批：确认后将立即执行部署。'
        }
      />
      <Descriptions bordered size="small" column={1}>
        <Descriptions.Item label="应用">{applicationName}</Descriptions.Item>
        <Descriptions.Item label="镜像 Tag">{imageTag}</Descriptions.Item>
        <Descriptions.Item label="目标环境">{environmentName}</Descriptions.Item>
        <Descriptions.Item label="审批人">
          {approvers.length > 0 ? approvers.join('、') : requiresApproval ? '未配置' : '无需审批'}
        </Descriptions.Item>
      </Descriptions>
    </Modal>
  )
}
