import { Alert, Descriptions, Modal, Table } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import type { WorkloadChangeDetail, WorkloadDiffEntry } from '../../types/deployment'

interface WorkloadChangeConfirmModalProps {
  open: boolean
  detail: WorkloadChangeDetail | null
  loading?: boolean
  onConfirm: () => void
  onCancel: () => void
}

function renderValue(value: unknown): string {
  if (value === undefined) return '（无）'
  if (value === null) return 'null'
  if (typeof value === 'string') return value
  return JSON.stringify(value)
}

const diffColumns: ColumnsType<WorkloadDiffEntry> = [
  { title: '字段路径', dataIndex: 'path', width: 220, render: (p: string) => <code>{p}</code> },
  {
    title: '集群现有',
    dataIndex: 'existing',
    width: 180,
    ellipsis: true,
    render: renderValue,
  },
  {
    title: '本次目标',
    dataIndex: 'rendered',
    width: 180,
    ellipsis: true,
    render: renderValue,
  },
]

/**
 * 接管应用迁移首部署的工作负载差异确认（40901）：
 * 统一部署形态会立即改写现有工作负载，非镜像差异必须用户确认后
 * 带 force: true 重提交，防止 auto-sync 悄悄覆盖集群现状。
 */
export default function WorkloadChangeConfirmModal({
  open,
  detail,
  loading,
  onConfirm,
  onCancel,
}: WorkloadChangeConfirmModalProps) {
  return (
    <Modal
      title="迁移首部署工作负载差异确认"
      open={open}
      okText="确认执行部署"
      cancelText="取消"
      okButtonProps={{ danger: true, loading }}
      onOk={onConfirm}
      onCancel={onCancel}
      maskClosable={false}
      destroyOnHidden
      width={720}
    >
      <Alert
        type="warning"
        showIcon
        style={{ marginBottom: 16 }}
        message="接管应用迁移到统一部署后，除镜像升级外还存在以下工作负载差异"
        description="确认执行后，ArgoCD 将按目标规格改写集群中的工作负载；差异来自模板仓 values 与集群现状的偏差，请核实非人为改动后再确认。"
      />
      <Descriptions bordered size="small" column={1} style={{ marginBottom: 16 }}>
        <Descriptions.Item label="目标镜像">
          {detail?.target_image ?? '-'}
        </Descriptions.Item>
      </Descriptions>
      <Table<WorkloadDiffEntry>
        rowKey="path"
        size="small"
        columns={diffColumns}
        dataSource={detail?.diff ?? []}
        pagination={false}
        scroll={{ y: 320 }}
        locale={{ emptyText: '无差异明细' }}
      />
    </Modal>
  )
}
