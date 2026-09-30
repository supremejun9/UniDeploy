import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import type { UseQueryResult } from '@tanstack/react-query'
import { EditOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Divider,
  Form,
  Input,
  InputNumber,
  Modal,
  Select,
  Space,
  Spin,
  Typography,
  message,
} from 'antd'
import {
  getApplicationValues,
  listApplicationMembers,
  saveDeploymentConfig,
  updateApplication,
} from '../../api/applications'
import { listCredentials } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, PERM } from '../../auth/permissions'
import type {
  Application,
  DeploymentConfig,
  UpdateApplicationPayload,
} from '../../types/application'
import type { RegistryCredential } from '../../types/setting'

interface EditValues {
  git_repo: string
  dockerfile_path?: string
  registry_type?: string
  registry_url?: string
  registry_credential_id?: string
  replicas?: number
  containers?: DeploymentConfig['containers']
}

function repositoryPayload(values: EditValues, takeover: boolean): UpdateApplicationPayload {
  return {
    git_repo: (values.git_repo ?? '').trim(),
    dockerfile_path: takeover ? undefined : values.dockerfile_path,
    registry_type: values.registry_type ?? '',
    registry_url: values.registry_type ? (values.registry_url ?? '').trim() : '',
    registry_credential_id: values.registry_type ? (values.registry_credential_id ?? '') : '',
  }
}

function formValidationError(error: unknown) {
  return !!error && typeof error === 'object' && 'errorFields' in error
}

export default function ApplicationEditor({ app }: { app: Application }) {
  const [open, setOpen] = useState(false)
  const [form] = Form.useForm<EditValues>()
  const [originalRepository, setOriginalRepository] = useState<UpdateApplicationPayload>()
  const [partialSaveError, setPartialSaveError] = useState<string>()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const queryClient = useQueryClient()
  const canEdit = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const valid = !app.takeover || app.takeover.status === 'registered'
  const query = useQuery({
    queryKey: ['application-values', user?.id, app.id],
    queryFn: () => getApplicationValues(app.id),
    enabled: open,
    refetchOnWindowFocus: false,
    retry: false,
  })
  const members = useQuery({
    queryKey: ['application-members', app.id, user?.id],
    queryFn: () => listApplicationMembers(app.id),
    enabled: open && user?.role !== 'admin',
    retry: false,
  })
  const credentials = useQuery({
    queryKey: ['credentials'],
    queryFn: listCredentials,
    enabled: open,
    retry: false,
  })
  const permitted =
    canEdit &&
    hasPerm(user, permissions, PERM.DeploymentsCreate) &&
    (user?.role === 'admin' ||
      members.data?.some((m) => m.user_id === user?.id && m.role === 'owner'))
  const snapshot = query.data
  const editableResources =
    valid &&
    permitted &&
    !!snapshot?.deployment_config &&
    !snapshot?.read_only_reason &&
    !query.isError

  useEffect(() => {
    if (open && snapshot?.deployment_config && !query.isFetching && !query.isError) {
      form.setFieldsValue({
        replicas: snapshot.deployment_config.replicas,
        containers: snapshot.deployment_config.containers.map((container) => ({ ...container })),
      })
    }
  }, [open, snapshot, query.isFetching, query.isError, form])

  const refreshApplication = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ['application', app.id] }),
      queryClient.invalidateQueries({ queryKey: ['applications'] }),
    ])
  const mutation = useMutation({
    onMutate: () => setPartialSaveError(undefined),
    mutationFn: async () => {
      const values = await form.validateFields()
      const repository = repositoryPayload(values, !!app.takeover)
      const repositoryChanged = JSON.stringify(repository) !== JSON.stringify(originalRepository)
      const original = snapshot?.deployment_config
      const deployment =
        editableResources && original
          ? {
              last_commit_id: snapshot!.last_commit_id,
              replicas: values.replicas === original.replicas ? undefined : values.replicas,
              containers: (values.containers ?? []).flatMap((container, index) => {
                const old = original.containers[index]
                const cpu = (container.cpu_limit ?? '').trim()
                const memory = (container.memory_limit ?? '').trim()
                if (cpu === old.cpu_limit && memory === old.memory_limit) return []
                return [
                  {
                    name: old.name,
                    cpu_limit: cpu === old.cpu_limit ? undefined : cpu,
                    memory_limit: memory === old.memory_limit ? undefined : memory,
                  },
                ]
              }),
            }
          : undefined
      const deploymentChanged =
        deployment && (deployment.replicas !== undefined || deployment.containers.length > 0)
      if (repositoryChanged) {
        await updateApplication(app.id, repository)
        setOriginalRepository(repository)
      }
      if (deploymentChanged) {
        try {
          const result = await saveDeploymentConfig(app.id, deployment)
          return { changed: true, commitId: result.commit_id }
        } catch (error) {
          if (repositoryChanged) {
            await refreshApplication()
            setPartialSaveError(`仓库信息已保存，副本和资源同步失败：${extractErrorMessage(error)}`)
          }
          throw error
        }
      }
      return { changed: repositoryChanged, commitId: undefined }
    },
    onSuccess: async (result) => {
      if (result.commitId)
        message.success(`应用已更新并同步 Git，提交版本：${result.commitId.slice(0, 8)}`)
      else if (result.changed) message.success('应用已更新')
      else message.info('没有需要保存的修改')
      setOpen(false)
      if (result.changed) {
        await refreshApplication()
        await queryClient.invalidateQueries({ queryKey: ['application-values'] })
      }
    },
  })

  const resourceFieldsDisabled = !editableResources || query.isFetching || mutation.isPending
  return (
    <>
      {canEdit ? (
        <Button
          aria-label="编辑应用"
          icon={<EditOutlined />}
          onClick={() => {
            mutation.reset()
            form.resetFields()
            form.setFieldsValue({
              git_repo: app.git_repo,
              dockerfile_path: app.dockerfile_path,
              registry_type: app.registry_type || undefined,
              registry_url: app.registry_url || undefined,
              registry_credential_id: app.registry_credential_id || undefined,
            })
            setOriginalRepository(repositoryPayload(app, !!app.takeover))
            setOpen(true)
          }}
        >
          编辑应用
        </Button>
      ) : null}
      <Modal
        title="编辑应用"
        open={open}
        width={720}
        styles={{ body: { maxHeight: '65vh', overflowY: 'auto' } }}
        okText="保存"
        cancelText="取消"
        confirmLoading={mutation.isPending}
        okButtonProps={{
          'aria-label': '保存',
          disabled: !canEdit || query.isFetching || members.isFetching,
        }}
        cancelButtonProps={{ disabled: mutation.isPending }}
        closable={!mutation.isPending}
        maskClosable={false}
        onCancel={() => setOpen(false)}
        onOk={() => mutation.mutate()}
      >
        <Form form={form} layout="vertical" disabled={mutation.isPending}>
          <Divider orientation="left">仓库配置</Divider>
          <RepositoryFields takeover={!!app.takeover} credentials={credentials} form={form} />
          <Divider orientation="left">副本和资源</Divider>
          {query.isFetching ? (
            <Spin />
          ) : query.isError ? (
            <Alert
              type="error"
              showIcon
              message={extractErrorMessage(query.error)}
              description="仓库信息仍可编辑，重新加载部署配置后可修改副本和资源。"
              action={<Button onClick={() => void query.refetch()}>重新加载</Button>}
            />
          ) : snapshot ? (
            <Space direction="vertical" size={16} style={{ width: '100%' }}>
              <Alert
                type="info"
                showIcon
                message="副本和资源从部署配置仓库读取，保存后同步 Git。"
                description={
                  <>
                    {snapshot.repo_url}
                    <br />
                    {snapshot.branch} / {snapshot.file_path}
                    <br />
                    ArgoCD 开启自动同步时，提交可能自动部署到集群。
                  </>
                }
              />
              {snapshot.read_only_reason ? (
                <Alert type="warning" message={snapshot.read_only_reason} />
              ) : null}
              {snapshot.deployment_config_error ? (
                <Alert type="error" message={snapshot.deployment_config_error} />
              ) : null}
              {!permitted || !valid ? (
                <Typography.Text type="secondary">
                  副本和资源为只读，仅有应用编辑和部署权限的应用负责人或管理员可提交有效部署配置。
                </Typography.Text>
              ) : null}
              {snapshot.deployment_config ? (
                <>
                  <Form.Item
                    name="replicas"
                    label="默认副本数"
                    rules={[{ required: editableResources, message: '请输入副本数' }]}
                  >
                    <InputNumber
                      disabled={resourceFieldsDisabled}
                      min={0}
                      precision={0}
                      style={{ width: '100%' }}
                    />
                  </Form.Item>
                  <Form.List name="containers">
                    {(fields) =>
                      fields.map((field) => (
                        <div key={field.key}>
                          <Typography.Text strong>
                            容器：{snapshot.deployment_config?.containers[field.name].name}
                          </Typography.Text>
                          <Space align="baseline" wrap>
                            <Form.Item name={[field.name, 'cpu_limit']} label="CPU 限制">
                              <Input
                                disabled={resourceFieldsDisabled}
                                placeholder="500m；留空为未限制"
                              />
                            </Form.Item>
                            <Form.Item name={[field.name, 'memory_limit']} label="内存限制">
                              <Input
                                disabled={resourceFieldsDisabled}
                                placeholder="1Gi；留空为未限制"
                              />
                            </Form.Item>
                          </Space>
                        </div>
                      ))
                    }
                  </Form.List>
                </>
              ) : null}
            </Space>
          ) : null}
          {mutation.isError && !formValidationError(mutation.error) ? (
            <Alert
              type="error"
              showIcon
              message={partialSaveError ?? extractErrorMessage(mutation.error)}
              description="修改内容已保留。版本冲突时请先记录修改，再重新加载并合并。"
              action={
                <Button
                  disabled={mutation.isPending}
                  onClick={() =>
                    Modal.confirm({
                      title: '重新加载会丢弃未保存的副本和资源修改，是否继续？',
                      onOk: () => query.refetch(),
                    })
                  }
                >
                  重新加载
                </Button>
              }
            />
          ) : null}
        </Form>
      </Modal>
    </>
  )
}

function RepositoryFields({
  form,
  takeover,
  credentials,
}: {
  form: ReturnType<typeof Form.useForm<EditValues>>[0]
  takeover: boolean
  credentials: UseQueryResult<RegistryCredential[]>
}) {
  const registryType = Form.useWatch('registry_type', form)
  return (
    <>
      <Form.Item
        name="git_repo"
        label="源码 Git 仓库地址"
        rules={[{ required: !takeover, whitespace: !takeover, message: 'Git 仓库地址不能为空' }]}
        extra={takeover ? '可留空，单独配置镜像仓库。' : undefined}
      >
        <Input placeholder="https://git.example.com/team/user-service.git" />
      </Form.Item>
      {!takeover ? (
        <Form.Item name="dockerfile_path" label="Dockerfile 路径">
          <Input placeholder="/Dockerfile" />
        </Form.Item>
      ) : null}
      <Form.Item name="registry_type" label="镜像仓库类型">
        <Select
          allowClear
          placeholder="选择镜像仓库"
          options={[
            { label: 'Harbor', value: 'harbor' },
            { label: 'Docker Hub', value: 'dockerhub' },
            { label: '华为云 SWR', value: 'huaweicloud_swr' },
          ]}
        />
      </Form.Item>
      {registryType ? (
        <>
          <Form.Item
            name="registry_url"
            label="仓库地址 / 命名空间"
            rules={
              registryType === 'harbor'
                ? [{ required: true, message: 'harbor 类型必须配置 registry_url' }]
                : []
            }
            extra={
              registryType === 'huaweicloud_swr'
                ? '填写 SWR 组织名（如 team-demo）；区域/AK/SK 在「系统设置 → 华为云 SWR」配置'
                : undefined
            }
          >
            <Input
              placeholder={
                registryType === 'huaweicloud_swr'
                  ? '组织名，如 team-demo'
                  : 'https://harbor.example.com/team'
              }
            />
          </Form.Item>
          <Form.Item
            name="registry_credential_id"
            label="镜像凭证"
            extra={
              credentials.isError
                ? '凭证列表需要管理员权限，或前往「系统设置 → 镜像凭证」管理'
                : '选择已配置的仓库凭证；留空使用全局仓库配置'
            }
          >
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              disabled={credentials.isError}
              loading={credentials.isLoading}
              placeholder="选择凭证（可选）"
              options={(credentials.data ?? []).map((credential) => ({
                value: credential.id,
                label: `${credential.name}（${credential.username}）`,
              }))}
              notFoundContent={credentials.isError ? '无权限查看凭证列表' : '暂无凭证'}
            />
          </Form.Item>
        </>
      ) : null}
    </>
  )
}
