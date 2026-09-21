import { useEffect } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Form, Input, InputNumber, Modal, Select, message } from 'antd'
import { createApplication } from '../../api/applications'
import { listCredentials } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import type { RegistryCredential } from '../../types/setting'

interface FormValues {
  name: string
  git_repo: string
  dockerfile_path?: string
  default_replicas?: number
  cpu_limit?: string
  memory_limit?: string
  registry_type?: string
  registry_url?: string
  registry_credential_id?: string
}

interface Props {
  open: boolean
  onClose: () => void
  onSuccess: () => void | Promise<void>
}

export default function CreateApplicationModal({ open, onClose, onSuccess }: Props) {
  const [form] = Form.useForm<FormValues>()

  useEffect(() => {
    if (open) {
      form.resetFields()
    }
  }, [open, form])

  const createMutation = useMutation({
    mutationFn: createApplication,
    onSuccess: async () => {
      message.success('应用创建成功')
      await onSuccess()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const handleOk = async () => {
    const values = await form.validateFields()
    createMutation.mutate({
      name: values.name,
      git_repo: values.git_repo,
      dockerfile_path: values.dockerfile_path || undefined,
      default_replicas: values.default_replicas ?? undefined,
      cpu_limit: values.cpu_limit || undefined,
      memory_limit: values.memory_limit || undefined,
      registry_type: values.registry_type || undefined,
      registry_url: values.registry_url || undefined,
      registry_credential_id: values.registry_credential_id || undefined,
    })
  }

  const registryType = Form.useWatch('registry_type', form)
  // 凭证列表仅管理员可见（接口 Admin 权限）；加载失败时下拉禁用并提示
  const credsQuery = useQuery({
    queryKey: ['credentials'],
    queryFn: listCredentials,
    retry: false,
  })
  const credentialOptions = (credsQuery.data ?? []).map((c: RegistryCredential) => ({
    value: c.id,
    label: `${c.name}（${c.username}）`,
  }))
  const credsUnavailable = credsQuery.isError

  return (
    <Modal
      title="新建应用"
      open={open}
      onOk={handleOk}
      onCancel={onClose}
      confirmLoading={createMutation.isPending}
      okText="创建"
      cancelText="取消"
      destroyOnClose
    >
      <Form form={form} layout="vertical" autoComplete="off">
        <Form.Item
          name="name"
          label="应用名称"
          rules={[
            { required: true, message: '应用名称不能为空' },
            {
              pattern: /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/,
              message: '仅支持小写字母、数字、中划线和点',
            },
          ]}
        >
          <Input placeholder="如 user-service" />
        </Form.Item>
        <Form.Item
          name="git_repo"
          label="Git 仓库地址"
          rules={[{ required: true, message: 'Git 仓库地址不能为空' }]}
        >
          <Input placeholder="https://git.example.com/team/user-service.git" />
        </Form.Item>
        <Form.Item name="dockerfile_path" label="Dockerfile 路径" initialValue="/Dockerfile">
          <Input placeholder="/Dockerfile" />
        </Form.Item>
        <Form.Item name="default_replicas" label="默认副本数" initialValue={1}>
          <InputNumber min={1} max={100} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item name="cpu_limit" label="CPU 限制" initialValue="500m">
          <Input placeholder="500m" />
        </Form.Item>
        <Form.Item name="memory_limit" label="内存限制" initialValue="1Gi">
          <Input placeholder="1Gi" />
        </Form.Item>
        <Form.Item name="registry_type" label="镜像仓库类型">
          <Select
            allowClear
            placeholder="选择镜像仓库（决定部署控制台的镜像列表来源）"
            options={[
              { label: 'Harbor', value: 'harbor' },
              { label: 'Docker Hub', value: 'dockerhub' },
              { label: '华为云 SWR', value: 'huaweicloud_swr' },
            ]}
          />
        </Form.Item>
        {registryType === 'harbor' && (
          <Form.Item
            name="registry_url"
            label="Harbor 地址"
            rules={[{ required: true, message: 'harbor 类型必须配置 registry_url' }]}
          >
            <Input placeholder="https://harbor.example.com/team" />
          </Form.Item>
        )}
        {registryType === 'dockerhub' && (
          <Form.Item name="registry_url" label="Docker Hub 命名空间（可选）">
            <Input placeholder="https://hub.docker.com/myuser" />
          </Form.Item>
        )}
        {registryType && (
          <Form.Item
            name="registry_credential_id"
            label="镜像凭证"
            extra={
              credsUnavailable
                ? '凭证列表需要管理员权限，或前往「系统设置 → 镜像凭证」管理'
                : '选择已配置的仓库凭证（在「系统设置 → 镜像凭证」维护）'
            }
          >
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              disabled={credsUnavailable}
              loading={credsQuery.isLoading}
              placeholder="选择凭证（可选）"
              options={credentialOptions}
              notFoundContent={credsUnavailable ? '无权限查看凭证列表' : '暂无凭证'}
            />
          </Form.Item>
        )}
      </Form>
    </Modal>
  )
}
