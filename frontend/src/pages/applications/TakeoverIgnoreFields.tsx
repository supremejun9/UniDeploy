import { useEffect, useState } from 'react'
import { Alert, Form, Modal, Select, Tag, Typography, message } from 'antd'
import { updateTakeoverIgnoreFields } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { fontMono } from '../../theme/tokens'

const MAX_FIELDS = 32

const EXAMPLE_PLACEHOLDER = '/spec/template/metadata/annotations/cattle.io~1timestamp'

interface TakeoverIgnoreFieldsModalProps {
  appId: string
  appName: string
  fields: string[]
  open: boolean
  onClose: () => void
  onSaved?: () => void
}

/** 接管设置：免管字段编辑。保存后这些字段透传 ArgoCD ignoreDifferences，不再参与漂移检测。 */
export function TakeoverIgnoreFieldsModal({
  appId,
  appName,
  fields,
  open,
  onClose,
  onSaved,
}: TakeoverIgnoreFieldsModalProps) {
  const [value, setValue] = useState<string[]>([])
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    if (open) setValue(fields ?? [])
  }, [open, fields])

  const handleSave = async () => {
    setSaving(true)
    try {
      await updateTakeoverIgnoreFields(appId, value)
      message.success('免管字段已更新，ArgoCD 差异检测即将生效')
      onSaved?.()
      onClose()
    } catch (e) {
      message.error(extractErrorMessage(e) || '免管字段保存失败')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal
      open={open}
      title={`免管字段 · ${appName}`}
      onCancel={onClose}
      onOk={handleSave}
      okText="保存"
      confirmLoading={saving}
      width={640}
    >
      <Alert
        type="warning"
        showIcon
        message="这些字段将不再参与漂移检测"
        description="配置后透传 ArgoCD ignoreDifferences（合并 checksum/* 注解免管）：Rancher 等旁路注入的 live-only 字段不再造成 OutOfSync 假漂移。免管是精确字段级豁免，请只放行确认无害的元数据字段。"
        style={{ marginBottom: 16 }}
      />
      <Form layout="vertical">
        <Form.Item
          label="免管字段列表（JSON Pointer，整体覆写）"
          required
          extra={`最多 ${MAX_FIELDS} 条；路径中的 / 写作 ~1，如注解键 cattle.io/timestamp 对应 ${EXAMPLE_PLACEHOLDER}`}
        >
          <Select
            mode="tags"
            value={value}
            onChange={setValue}
            placeholder={EXAMPLE_PLACEHOLDER}
            tokenSeparators={['\n']}
            open={false}
            style={{ width: '100%' }}
            maxTagCount="responsive"
          />
        </Form.Item>
      </Form>
    </Modal>
  )
}

/** 免管字段标签组：空列表渲染「未配置」弱文案 */
export function IgnoreFieldTags({ fields }: { fields?: string[] }) {
  if (!fields || fields.length === 0) {
    return (
      <Typography.Text type="secondary">未配置</Typography.Text>
    )
  }
  return (
    <span>
      {fields.slice(0, 3).map((f) => (
        <Tag key={f} style={{ fontFamily: fontMono, fontSize: 12 }}>
          {f}
        </Tag>
      ))}
      {fields.length > 3 && <Tag>+{fields.length - 3}</Tag>}
    </span>
  )
}
