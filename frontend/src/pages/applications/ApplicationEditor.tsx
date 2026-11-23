import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { EditOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Col,
  Form,
  Input,
  InputNumber,
  Modal,
  Row,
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
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, PERM } from '../../auth/permissions'
import { colors } from '../../theme/tokens'
import type {
  Application,
  DeploymentConfig,
  UpdateApplicationPayload,
} from '../../types/application'
import RegistryRepoFields from '../../components/registry/RegistryRepoFields'
import DockerfileSourceFields from '../../components/build/DockerfileSourceFields'

interface EditValues {
  git_repo: string
  dockerfile_path?: string
  dockerfile_source?: 'repo' | 'template' | 'inline'
  build_template_id?: string
  build_template_params?: Record<string, string>
  dockerfile_inline?: string
  registry_type?: string
  registry_url?: string
  registry_project?: string
  registry_credential_id?: string
  replicas?: number
  containers?: DeploymentConfig['containers']
}

function repositoryPayload(values: EditValues): UpdateApplicationPayload {
  const registryType = values.registry_type ?? ''
  const source = values.dockerfile_source ?? 'repo'
  return {
    git_repo: (values.git_repo ?? '').trim(),
    dockerfile_source: source,
    dockerfile_path: source !== 'repo' ? undefined : values.dockerfile_path,
    build_template_id: source !== 'template' ? undefined : values.build_template_id ?? '',
    build_template_params:
      source !== 'template' ? undefined : values.build_template_params ?? {},
    dockerfile_inline: source !== 'inline' ? undefined : values.dockerfile_inline ?? '',
    registry_type: registryType,
    // Harbor/SWR 地址由后端按「凭证地址 + 项目」派生（undefined 不改动已保存地址）；
    // 仅 Docker Hub 保留命名空间输入
    registry_url:
      registryType === 'dockerhub' ? (values.registry_url ?? '').trim() : undefined,
    registry_project: registryType ? (values.registry_project ?? '') : '',
    registry_credential_id: registryType ? (values.registry_credential_id ?? '') : '',
  }
}

function formValidationError(error: unknown) {
  return !!error && typeof error === 'object' && 'errorFields' in error
}

// 区块小标题：蓝色编号 + 底部细分割线（对齐 glass.border），区分仓库配置与资源配额两个逻辑区
function SectionTitle({ index, title }: { index: string; title: string }) {
  return (
    <div
      style={{
        borderBottom: '1px solid rgba(226, 232, 240, 0.8)',
        paddingBottom: 8,
        marginBottom: 20,
      }}
    >
      <Typography.Text
        style={{ color: colors.primary, fontWeight: 700, fontSize: 12, letterSpacing: '0.06em' }}
      >
        {index}. {title}
      </Typography.Text>
    </div>
  )
}

// GitOps 同步提示：柔和圆角 + 浅蓝底（mockup 蓝底信息卡），与 antd Alert 语义一致
const alertRadius = { borderRadius: 12 } as const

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
      const repository = repositoryPayload(values)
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
              dockerfile_source: app.dockerfile_source ?? 'repo',
              build_template_id: app.build_template_id || undefined,
              build_template_params: app.build_template_params ?? {},
              dockerfile_inline: app.dockerfile_inline || undefined,
              registry_type: app.registry_type || undefined,
              registry_url: app.registry_url || undefined,
              registry_project: app.registry_project || undefined,
              registry_credential_id: app.registry_credential_id || undefined,
            })
            setOriginalRepository(repositoryPayload(app))
            setOpen(true)
          }}
        >
          编辑应用
        </Button>
      ) : null}
      <Modal
        title="编辑应用"
        open={open}
        width={800}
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
          <SectionTitle index="01" title="仓库与镜像配置" />
          <Form.Item
            name="git_repo"
            label="源码 Git 仓库地址"
            rules={[
              {
                required: !app.takeover && !app.gitops,
                whitespace: !app.takeover && !app.gitops,
                message: 'Git 仓库地址不能为空',
              },
            ]}
            extra={
              app.takeover
                ? '可留空，单独配置镜像仓库。'
                : app.gitops
                  ? '可留空（纯镜像应用）；留空后无法执行源码构建，仅支持按镜像 Tag 发布。'
                  : undefined
            }
          >
            <Input placeholder="https://git.example.com/team/user-service.git" />
          </Form.Item>
          <Row gutter={16}>
            <RegistryRepoFields form={form} grid />
          </Row>
          <DockerfileSourceFields form={form} />
          <SectionTitle index="02" title="副本与资源配额" />
          {query.isFetching ? (
            <Spin />
          ) : query.isError ? (
            <Alert
              type="error"
              showIcon
              style={alertRadius}
              message={extractErrorMessage(query.error)}
              description="仓库信息仍可编辑，重新加载部署配置后可修改副本和资源。"
              action={<Button onClick={() => void query.refetch()}>重新加载</Button>}
            />
          ) : snapshot ? (
            <Space direction="vertical" size={16} style={{ width: '100%' }}>
              <Alert
                type="info"
                showIcon
                style={alertRadius}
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
                <Alert type="warning" style={alertRadius} message={snapshot.read_only_reason} />
              ) : null}
              {snapshot.deployment_config_error ? (
                <Alert type="error" style={alertRadius} message={snapshot.deployment_config_error} />
              ) : null}
              {!permitted || !valid ? (
                <Typography.Text type="secondary">
                  副本和资源为只读，仅有应用编辑和部署权限的应用负责人或管理员可提交有效部署配置。
                </Typography.Text>
              ) : null}
              {snapshot.deployment_config ? (
                <>
                  <Row gutter={16}>
                    <Col span={8}>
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
                    </Col>
                  </Row>
                  <Form.List name="containers">
                    {(fields) =>
                      fields.map((field) => (
                        <div key={field.key}>
                          <Typography.Text strong>
                            容器：{snapshot.deployment_config?.containers[field.name].name}
                          </Typography.Text>
                          <Row gutter={16}>
                            <Col span={12}>
                              <Form.Item name={[field.name, 'cpu_limit']} label="CPU 限制">
                                <Input
                                  disabled={resourceFieldsDisabled}
                                  placeholder="500m；留空为未限制"
                                />
                              </Form.Item>
                            </Col>
                            <Col span={12}>
                              <Form.Item name={[field.name, 'memory_limit']} label="内存限制">
                                <Input
                                  disabled={resourceFieldsDisabled}
                                  placeholder="1Gi；留空为未限制"
                                />
                              </Form.Item>
                            </Col>
                          </Row>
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
