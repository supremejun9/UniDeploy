import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { EditOutlined, InfoCircleOutlined } from '@ant-design/icons'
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
  Tag,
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
import { hasPerm, isAdminUser, PERM } from '../../auth/permissions'
import { ui } from '../../theme/tokens'
import type {
  Application,
  DeploymentConfig,
  UpdateApplicationPayload,
} from '../../types/application'

interface EditValues {
  git_repo: string
  replicas?: number
  containers?: DeploymentConfig['containers']
}

function repositoryPayload(values: EditValues): UpdateApplicationPayload {
  return {
    git_repo: (values.git_repo ?? '').trim(),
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
        borderBottom: '1px solid var(--ud-glass-border)',
        paddingBottom: 8,
        marginBottom: 20,
      }}
    >
      <Typography.Text
        style={{ color: ui.primaryText, fontWeight: 700, fontSize: 12, letterSpacing: '0.06em' }}
      >
        {index}. {title}
      </Typography.Text>
    </div>
  )
}

// 常用容器资源规格档位：新手一键点选，免背 K8s 500m / 1Gi 语法
const RESOURCE_PRESETS = [
  { label: '小型（0.25核 / 256M）', cpu: '250m', mem: '256Mi' },
  { label: '标准（0.5核 / 512M）', cpu: '500m', mem: '512Mi' },
  { label: '中型（1核 / 1G）', cpu: '1000m', mem: '1Gi' },
  { label: '大型（2核 / 2G）', cpu: '2000m', mem: '2Gi' },
  { label: '不限制', cpu: '', mem: '' },
] as const

// GitOps 同步提示：柔和圆角 + 浅蓝底（mockup 蓝底信息卡），与 antd Alert 语义一致
const alertRadius = { borderRadius: 12 } as const

export default function ApplicationEditor({
  app,
  environmentId,
  environmentName,
  onOpenDeploymentConfig,
}: {
  app: Application
  /** 当前环境选项卡的环境 ID：副本与资源跟随该环境的 values 读写（缺省回退应用级绑定） */
  environmentId?: string
  /** 当前环境名称：用于弹窗标题与分区上下文标识 */
  environmentName?: string
  /** 跳转到「部署配置」Tab 以 Diff 评审方式修改 values.yaml */
  onOpenDeploymentConfig?: () => void
}) {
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
    // 与 DeploymentTemplatePanel 保持同一缓存键口径（缺省环境用空串），避免重复请求
    queryKey: ['application-values', user?.id, app.id, environmentId ?? ''],
    queryFn: () =>
      environmentId ? getApplicationValues(app.id, environmentId) : getApplicationValues(app.id),
    enabled: open,
    refetchOnWindowFocus: false,
    retry: false,
  })
  const members = useQuery({
    queryKey: ['application-members', app.id, user?.id],
    queryFn: () => listApplicationMembers(app.id),
    enabled: open && !isAdminUser(user),
    retry: false,
  })
  const permitted =
    canEdit &&
    hasPerm(user, permissions, PERM.DeploymentsCreate) &&
    (isAdminUser(user) ||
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
          const result = environmentId
            ? await saveDeploymentConfig(app.id, deployment, environmentId)
            : await saveDeploymentConfig(app.id, deployment)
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
            form.setFieldsValue({ git_repo: app.git_repo })
            setOriginalRepository(repositoryPayload(app))
            setOpen(true)
          }}
        >
          编辑应用
        </Button>
      ) : null}
      <Modal
        title={environmentName ? `编辑应用基础信息（当前环境：${environmentName}）` : '编辑应用'}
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
          <SectionTitle index="01" title="应用基础元数据（源码仓库）" />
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
                ? '可留空，发布走镜像 Tag。'
                : app.gitops
                  ? '可留空（纯镜像应用）；留空后无法执行源码构建，仅支持按镜像 Tag 发布。'
                  : undefined
            }
          >
            <Input placeholder="https://git.example.com/team/user-service.git" />
          </Form.Item>
          <div className="ud-editor-hint">
            <InfoCircleOutlined />
            <span>镜像仓库与 Dockerfile 按环境独立配置，请在应用详情页对应环境选项卡的「构建配置」中维护。</span>
          </div>
          <SectionTitle
            index="02"
            title={environmentName ? `当前环境副本与资源配额（${environmentName}）` : '副本与资源配额'}
          />
          {onOpenDeploymentConfig && (
            <Alert
              type="info"
              showIcon
              style={{ ...alertRadius, marginBottom: 16 }}
              message="应用基础信息与各环境部署配置职责分离"
              description="此处仅提供当前环境副本与资源配额的快捷修改；如需查看完整 YAML 并走 Diff 评审提交，请前往「部署配置」Tab。"
              action={
                <Button
                  size="small"
                  onClick={() => {
                    setOpen(false)
                    onOpenDeploymentConfig()
                  }}
                >
                  前往部署配置 Tab
                </Button>
              }
            />
          )}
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
              <div className="ud-editor-hint" style={{ marginBottom: 0 }}>
                <InfoCircleOutlined />
                <span>
                  副本和资源读取自 <span className="ud-mono">{snapshot.branch} / {snapshot.file_path}</span>
                  （{snapshot.repo_url}）；保存后同步 Git，ArgoCD 开启自动同步时，提交可能自动部署到集群。
                </span>
              </div>
              {snapshot.read_only_reason ? (
                <Alert type="warning" style={alertRadius} message={snapshot.read_only_reason} />
              ) : null}
              {snapshot.deployment_config_error ? (
                <Alert type="error" style={alertRadius} message={snapshot.deployment_config_error} />
              ) : null}
              {!permitted || !valid ? (
                <Typography.Text type="secondary">
                  副本和资源为只读，仅有应用编辑和部署权限的应用负责人（owner）或管理员可提交有效部署配置。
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
                        <div key={field.key} style={{ marginBottom: 8 }}>
                          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: 8, marginBottom: 8 }}>
                            <Typography.Text strong>
                              容器：{snapshot.deployment_config?.containers[field.name].name}
                            </Typography.Text>
                            {!resourceFieldsDisabled && (
                              <Space size={[4, 4]} wrap>
                                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                                  常用规格：
                                </Typography.Text>
                                {RESOURCE_PRESETS.map((preset) => (
                                  <Tag
                                    key={preset.label}
                                    style={{ cursor: 'pointer', marginInlineEnd: 0, fontSize: 11.5 }}
                                    onClick={() => {
                                      form.setFieldValue(['containers', field.name, 'cpu_limit'], preset.cpu)
                                      form.setFieldValue(['containers', field.name, 'memory_limit'], preset.mem)
                                    }}
                                  >
                                    {preset.label}
                                  </Tag>
                                ))}
                              </Space>
                            )}
                          </div>
                          <Row gutter={16}>
                            <Col span={12}>
                              <Form.Item name={[field.name, 'cpu_limit']} label="CPU 限制">
                                <Input
                                  disabled={resourceFieldsDisabled}
                                  placeholder="例如 500m（0.5 核）；留空表示不限制"
                                />
                              </Form.Item>
                            </Col>
                            <Col span={12}>
                              <Form.Item name={[field.name, 'memory_limit']} label="内存限制">
                                <Input
                                  disabled={resourceFieldsDisabled}
                                  placeholder="例如 1Gi（1 GB）；留空表示不限制"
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
