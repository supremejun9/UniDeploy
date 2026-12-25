import { useEffect } from 'react'
import { Alert, Checkbox, Form, Modal, Typography } from 'antd'
import { extractErrorMessage } from '../../api/client'

export interface ExecuteFormValues {
  overwrite: boolean
}

export interface TakeoverExecuteModalProps {
  targetNames?: string[]
  loading: boolean
  isError: boolean
  error: unknown
  description: string
  onConfirm: (opts: ExecuteFormValues) => void
  onCancel: () => void
}

export default function TakeoverExecuteModal({
  targetNames,
  loading,
  isError,
  error,
  description,
  onConfirm,
  onCancel,
}: TakeoverExecuteModalProps) {
  const [form] = Form.useForm<ExecuteFormValues>()
  const open = !!targetNames

  useEffect(() => {
    if (open) {
      form.resetFields()
    }
  }, [open, form])

  return (
    <Modal
      title={`确认接管（${targetNames?.length ?? 0} 个应用）`}
      open={open}
      confirmLoading={loading}
      okText="开始接管"
      cancelText="取消"
      destroyOnHidden
      onOk={() =>
        form
          .validateFields()
          .then((opts) => onConfirm(opts))
          .catch(() => undefined)
      }
      onCancel={onCancel}
    >
      <Typography.Paragraph type="secondary" style={{ fontSize: 13 }}>
        {description}
      </Typography.Paragraph>
      <Typography.Paragraph style={{ fontSize: 13 }}>
        <Typography.Text strong>接管列表：</Typography.Text>
        <Typography.Paragraph code style={{ marginTop: 4, marginBottom: 0 }}>
          {(targetNames ?? []).join('、')}
        </Typography.Paragraph>
      </Typography.Paragraph>
      <Form form={form} layout="vertical" initialValues={{ overwrite: false }}>
        <Form.Item name="overwrite" valuePropName="checked" style={{ marginBottom: 8 }}>
          <Checkbox>GitOps 清单文件已存在时允许覆盖</Checkbox>
        </Form.Item>
      </Form>
      {isError ? (
        <Alert
          style={{ marginTop: 12 }}
          type="error"
          showIcon
          message={extractErrorMessage(error)}
        />
      ) : null}
    </Modal>
  )
}
