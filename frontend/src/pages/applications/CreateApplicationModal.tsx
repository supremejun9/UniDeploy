import { useEffect } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Alert, Button, Form, Input, Modal, Select, message } from 'antd'
import { createApplication } from '../../api/applications'
import { listEnvironments, listEnvironmentNamespaces } from '../../api/environments'
import { listCredentials } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import type { RegistryCredential } from '../../types/setting'

interface FormValues {
  environment_id: string
  namespace: string
  name: string
  git_repo: string
  dockerfile_path?: string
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
  const environmentId = Form.useWatch('environment_id', form)
  const environmentsQuery = useQuery({
    queryKey: ['environments', { is_active: true }],
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: open,
    retry: false,
  })
  const namespacesQuery = useQuery({
    queryKey: ['environment-namespaces', environmentId],
    queryFn: () => listEnvironmentNamespaces(environmentId!),
    enabled: open && !!environmentId,
    staleTime: 0,
    retry: false,
  })

  useEffect(() => {
    if (open) {
      form.resetFields()
    }
  }, [open, form])

  const createMutation = useMutation({
    mutationFn: createApplication,
    onSuccess: async () => {
      message.success('应用和基础部署模板已创建')
      await onSuccess()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const handleOk = async () => {
    const values = await form.validateFields()
    if (
      namespacesQuery.isFetching ||
      namespacesQuery.isError ||
      !namespacesQuery.data?.includes(values.namespace)
    ) {
      message.error('请刷新名称空间列表并重新选择')
      return
    }
    createMutation.mutate({
      environment_id: values.environment_id,
      namespace: values.namespace,
      name: values.name,
      git_repo: values.git_repo,
      dockerfile_path: values.dockerfile_path || undefined,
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
      okButtonProps={{ disabled: namespacesQuery.isFetching || namespacesQuery.isError }}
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
              pattern: /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/,
              max: 63,
              message: '仅支持小写字母、数字和中划线，最长 63 字符',
            },
          ]}
        >
          <Input placeholder="如 user-service" />
        </Form.Item>
        <Form.Item
          name="git_repo"
          label="源码 Git 仓库地址"
          rules={[{ required: true, message: 'Git 仓库地址不能为空' }]}
        >
          <Input placeholder="https://git.example.com/team/user-service.git" />
        </Form.Item>
        <Form.Item name="dockerfile_path" label="Dockerfile 路径" initialValue="/Dockerfile">
          <Input placeholder="/Dockerfile" />
        </Form.Item>
        <Form.Item
          name="environment_id"
          label="K8s 环境"
          rules={[{ required: true, message: '请选择 K8s 环境' }]}
        >
          <Select
            showSearch
            optionFilterProp="label"
            placeholder="选择环境后读取名称空间"
            loading={environmentsQuery.isFetching}
            options={(environmentsQuery.data ?? []).map((env) => ({
              value: env.id,
              label: env.name,
            }))}
            onChange={() => form.setFieldValue('namespace', undefined)}
            notFoundContent={environmentsQuery.isError ? '环境加载失败' : '暂无启用的环境'}
          />
        </Form.Item>
        {environmentsQuery.isError && (
          <Alert
            type="error"
            showIcon
            message={extractErrorMessage(environmentsQuery.error)}
            action={
              <Button size="small" onClick={() => void environmentsQuery.refetch()}>
                重试
              </Button>
            }
            style={{ marginBottom: 16 }}
          />
        )}
        <Form.Item
          name="namespace"
          label="名称空间"
          rules={[{ required: true, message: '请选择名称空间' }]}
        >
          <Select
            showSearch
            optionFilterProp="label"
            placeholder={environmentId ? '选择已有名称空间' : '请先选择 K8s 环境'}
            disabled={!environmentId || namespacesQuery.isFetching || namespacesQuery.isError}
            loading={namespacesQuery.isFetching}
            options={(namespacesQuery.data ?? []).map((name) => ({ value: name, label: name }))}
            notFoundContent="该环境暂无可用名称空间"
          />
        </Form.Item>
        {environmentId && (
          <Button
            size="small"
            loading={namespacesQuery.isFetching}
            onClick={() => {
              form.setFieldValue('namespace', undefined)
              void namespacesQuery.refetch()
            }}
            style={{ marginBottom: 16 }}
          >
            刷新名称空间
          </Button>
        )}
        {namespacesQuery.isError && (
          <Alert
            type="error"
            showIcon
            message={extractErrorMessage(namespacesQuery.error)}
            style={{ marginBottom: 16 }}
          />
        )}
        <Alert
          type="info"
          showIcon
          message="创建时自动生成基础部署模板"
          description="自动在系统配置的 GitOps 仓库生成 apps/<应用名>/values.yaml，使用所选名称空间并复用通用模板。已有配置名称空间不匹配时会提示冲突；发起部署后自动创建 ArgoCD 应用。"
          style={{ marginBottom: 16 }}
        />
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
