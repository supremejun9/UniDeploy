import { useEffect } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Form, Input, Modal, Select, message } from 'antd'
import { savePipelineAsTemplate } from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import type { PipelineTemplateScene, PipelineTemplateTargetEnvType } from '../../../types/setting'

interface SaveAsTemplateModalProps {
  open: boolean
  pipelineId: string
  defaultEnvType?: 'gitops' | 'host'
  onClose: () => void
}

interface FormValues {
  name: string
  scene: PipelineTemplateScene
  target_env_type: PipelineTemplateTargetEnvType
  description?: string
}

export default function SaveAsTemplateModal({
  open,
  pipelineId,
  defaultEnvType,
  onClose,
}: SaveAsTemplateModalProps) {
  const queryClient = useQueryClient()
  const [form] = Form.useForm<FormValues>()

  useEffect(() => {
    if (open) {
      form.resetFields()
      form.setFieldsValue({
        scene: defaultEnvType === 'host' ? 'simple_host' : 'custom',
        target_env_type: defaultEnvType ?? 'any',
      })
    }
  }, [open, defaultEnvType, form])

  const mutation = useMutation({
    mutationFn: (values: FormValues) =>
      savePipelineAsTemplate(pipelineId, {
        name: values.name.trim(),
        scene: values.scene,
        target_env_type: values.target_env_type,
        description: values.description?.trim() ?? '',
      }),
    onSuccess: (created) => {
      message.success(`已另存为模板「${created.name}」（敏感凭证与主机绑定已自动脱敏）`)
      void queryClient.invalidateQueries({ queryKey: ['pipeline-templates'] })
      void queryClient.invalidateQueries({ queryKey: ['pipeline-template-options'] })
      onClose()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  return (
    <Modal
      title="将当前已保存编排另存为模板"
      open={open}
      destroyOnHidden
      onCancel={onClose}
      onOk={() => form.submit()}
      confirmLoading={mutation.isPending}
      okText="保存为模板"
    >
      <Form form={form} layout="vertical" onFinish={(v) => mutation.mutate(v)}>
        <Form.Item name="name" label="模板名称" rules={[{ required: true, message: '请输入模板名称' }]}>
          <Input placeholder="例如：Java 微服务主机发布模板" maxLength={128} />
        </Form.Item>
        <Form.Item name="scene" label="场景分类" rules={[{ required: true }]}>
          <Select
            options={[
              { value: 'simple_host', label: '主机标准发布' },
              { value: 'standard_k8s', label: 'K8s 标准发布' },
              { value: 'prod_approval', label: '生产发布（含审批）' },
              { value: 'custom', label: '自定义场景' },
            ]}
          />
        </Form.Item>
        <Form.Item name="target_env_type" label="适用环境类型" rules={[{ required: true }]}>
          <Select
            options={[
              { value: 'host', label: 'Docker 主机环境' },
              { value: 'gitops', label: 'K8s / GitOps 环境' },
              { value: 'any', label: '通用环境' },
            ]}
          />
        </Form.Item>
        <Form.Item name="description" label="模板说明">
          <Input.TextArea rows={3} placeholder="简要说明适用服务类型与包含的阶段" maxLength={500} />
        </Form.Item>
      </Form>
    </Modal>
  )
}
