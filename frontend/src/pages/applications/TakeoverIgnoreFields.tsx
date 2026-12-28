import { useEffect, useState } from 'react'
import { Alert, Button, Form, Modal, Select, Spin, Tag, Typography, message } from 'antd'
import { getGitOpsIgnoreFields, updateGitOpsIgnoreFields, updateTakeoverIgnoreFields } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { fontMono } from '../../theme/tokens'

const MAX_FIELDS = 32

const EXAMPLE_PLACEHOLDER = '/spec/template/metadata/annotations/cattle.io~1timestamp'

interface TakeoverIgnoreFieldsModalProps {
  appId: string
  appName: string
  /** 环境 ID：传入时读写对应环境的 ArgoCD Application（同时覆盖接管中与已毕业 GitOps 应用） */
  environmentId?: string
  /** 是否使用统一 GitOps 接口（覆盖已毕业与普通 GitOps 应用）；false 保留旧接管接口兼容 */
  useGitOpsApi?: boolean
  fields: string[]
  open: boolean
  onClose: () => void
  onSaved?: () => void
}

/** GitOps / 接管免管字段编辑。保存后透传 ArgoCD ignoreDifferences 并自动开启 RespectIgnoreDifferences=true。 */
export function TakeoverIgnoreFieldsModal({
  appId,
  appName,
  environmentId,
  useGitOpsApi,
  fields,
  open,
  onClose,
  onSaved,
}: TakeoverIgnoreFieldsModalProps) {
  const [value, setValue] = useState<string[]>([])
  const [checksumFields, setChecksumFields] = useState<string[]>([])
  const [loading, setLoading] = useState(false)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [reloadSeq, setReloadSeq] = useState(0)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    if (!open) return
    if (!useGitOpsApi) {
      setValue(fields ?? [])
      setChecksumFields([])
      setLoadError(null)
      return
    }
    let active = true
    setLoading(true)
    setLoadError(null)
    setChecksumFields([])
    getGitOpsIgnoreFields(appId, environmentId)
      .then((res) => {
        if (!active) return
        setValue(res.fields ?? [])
        setChecksumFields(res.checksum_fields ?? [])
      })
      .catch((err) => {
        if (active) setLoadError(extractErrorMessage(err) || '加载免管字段失败，请重试')
      })
      .finally(() => {
        if (active) setLoading(false)
      })
    return () => {
      active = false
    }
    // useGitOpsApi 模式由接口拉取权威列表，避免父组件内联 [] 触发重复重置
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, appId, environmentId, useGitOpsApi, reloadSeq])

  const handleSave = async () => {
    setSaving(true)
    try {
      if (useGitOpsApi) {
        await updateGitOpsIgnoreFields(appId, value, environmentId)
      } else {
        await updateTakeoverIgnoreFields(appId, value)
      }
      message.success('免管字段已更新并触发 ArgoCD 刷新')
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
      okButtonProps={{ disabled: loading || Boolean(loadError) }}
      confirmLoading={saving}
      width={640}
    >
      <Spin spinning={loading}>
        {loadError && (
          <Alert
            type="error"
            showIcon
            message="免管字段加载失败"
            description={loadError}
            action={
              <Button size="small" onClick={() => setReloadSeq((n) => n + 1)}>
                重试
              </Button>
            }
            style={{ marginBottom: 16 }}
          />
        )}
        <Alert
          type="warning"
          showIcon
          message="这些字段将不再参与漂移检测"
          description="配置后透传 ArgoCD ignoreDifferences（同时保留 checksum/* 注解免管并启用 RespectIgnoreDifferences=true）：Rancher 等旁路注入的 live-only 字段不再造成 OutOfSync 假漂移。免管是精确字段级豁免，请只放行确认无害的元数据字段。"
          style={{ marginBottom: 16 }}
        />
        <Form layout="vertical">
          <Form.Item
            label="免管字段列表（JSON Pointer，整体覆写）"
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
            />
          </Form.Item>
          {checksumFields.length > 0 && (
            <Form.Item label="系统自动保留的 checksum 免管（只读）">
              <IgnoreFieldTags fields={checksumFields} />
            </Form.Item>
          )}
        </Form>
      </Spin>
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
