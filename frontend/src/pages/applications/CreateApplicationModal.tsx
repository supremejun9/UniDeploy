import { useEffect } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Alert, Button, Col, Form, Input, Modal, Row, Select, message } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { createApplication } from '../../api/applications'
import { listEnvironments, listEnvironmentNamespaces } from '../../api/environments'
import { listCredentialOptions, listCredentialProjects } from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { ui } from '../../theme/tokens'
import DockerfileSourceFields from '../../components/build/DockerfileSourceFields'

interface FormValues {
  environment_id: string
  namespace: string
  name: string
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
}

interface Props {
  open: boolean
  onClose: () => void
  onSuccess: () => void | Promise<void>
}

const registryTypeOptions = [
  { label: 'Harbor', value: 'harbor' },
  { label: 'Docker Hub', value: 'dockerhub' },
  { label: '华为云 SWR', value: 'huaweicloud_swr' },
]

// 双列字段排布（设计稿）：左列 应用名称/K8s 环境/镜像凭证，右列 Git 地址/命名空间/项目；
// 仓库类型与 Dockerfile 路径为次级可选项收进次行，消灭弹窗内纵向滚动
const itemStyle = { marginBottom: 14 } as const

export default function CreateApplicationModal({ open, onClose, onSuccess }: Props) {
  const [form] = Form.useForm<FormValues>()
  const environmentId = Form.useWatch('environment_id', form)
  const registryType = Form.useWatch('registry_type', form)
  const credentialId = Form.useWatch('registry_credential_id', form)
  const matchedType = registryType === 'harbor' || registryType === 'huaweicloud_swr'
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
  const credentialsQuery = useQuery({
    queryKey: ['credential-options'],
    queryFn: listCredentialOptions,
    retry: false,
  })
  const projectsQuery = useQuery({
    queryKey: ['credential-projects', credentialId],
    queryFn: () => listCredentialProjects(credentialId!),
    enabled: matchedType && !!credentialId,
    retry: false,
  })
  const credentialOptions = (credentialsQuery.data ?? [])
    .filter((c) => !registryType || c.type === registryType)
    .map((c) => ({ value: c.id, label: `${c.name}（${c.username}）` }))
  const projectLabel = registryType === 'huaweicloud_swr' ? 'SWR 组织（项目）' : 'Harbor 项目'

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
    const source = values.dockerfile_source ?? 'repo'
    createMutation.mutate({
      environment_id: values.environment_id,
      namespace: values.namespace,
      name: values.name,
      git_repo: values.git_repo,
      dockerfile_source: source,
      dockerfile_path: source === 'repo' ? values.dockerfile_path || undefined : undefined,
      build_template_id: source === 'template' ? values.build_template_id : undefined,
      build_template_params: source === 'template' ? values.build_template_params ?? {} : undefined,
      dockerfile_inline: source === 'inline' ? values.dockerfile_inline : undefined,
      registry_type: values.registry_type || undefined,
      // Harbor/SWR 地址由后端按「凭证地址 + 项目」派生，仅 Docker Hub 保留命名空间输入
      registry_url: values.registry_type === 'dockerhub' ? values.registry_url || undefined : undefined,
      registry_project: values.registry_project || undefined,
      registry_credential_id: values.registry_credential_id || undefined,
    })
  }

  return (
    <Modal
      title="新建应用"
      open={open}
      centered
      width={720}
      onOk={handleOk}
      onCancel={onClose}
      confirmLoading={createMutation.isPending}
      okButtonProps={{ disabled: namespacesQuery.isFetching || namespacesQuery.isError }}
      okText="创建"
      cancelText="取消"
      destroyOnHidden
      styles={{
        mask: { background: 'rgba(0, 0, 0, 0.45)', backdropFilter: 'blur(4px)' },
      }}
    >
      <Form
        form={form}
        layout="vertical"
        autoComplete="off"
        initialValues={{ dockerfile_path: '/Dockerfile', dockerfile_source: 'repo', registry_type: 'harbor' }}
      >
        <Row gutter={16}>
          {/* 左列：应用名称 / K8s 环境 / 镜像凭证 */}
          <Col span={12}>
            <Form.Item
              name="name"
              label="应用名称"
              style={itemStyle}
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
              name="environment_id"
              label="K8s 环境"
              style={itemStyle}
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
            <Form.Item
              name="registry_credential_id"
              label="镜像凭证"
              style={itemStyle}
              extra={
                credentialsQuery.isError
                  ? '凭证列表加载失败，请刷新重试'
                  : '在「系统设置 → 镜像凭证」维护'
              }
              rules={[{ required: !!registryType, message: '请选择镜像凭证' }]}
            >
              <Select
                allowClear
                showSearch
                optionFilterProp="label"
                loading={credentialsQuery.isLoading}
                placeholder="选择镜像凭证"
                options={credentialOptions}
                onChange={() => form.setFieldValue('registry_project', undefined)}
                notFoundContent={credentialsQuery.isError ? '凭证列表加载失败' : '暂无可用凭证'}
              />
            </Form.Item>
          </Col>
          {/* 右列：源码 Git 地址 / 命名空间 / Harbor 项目 */}
          <Col span={12}>
            <Form.Item
              name="git_repo"
              label="源码 Git 地址"
              style={itemStyle}
              rules={[{ required: true, message: 'Git 仓库地址不能为空' }]}
            >
              <Input placeholder="https://git.example.com/team/user-service.git" />
            </Form.Item>
            <Form.Item
              name="namespace"
              label="命名空间"
              style={itemStyle}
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
            {matchedType ? (
              <Form.Item
                name="registry_project"
                label={projectLabel}
                style={itemStyle}
                extra="镜像地址自动取自凭证地址 + 项目"
                rules={[{ required: true, message: '请选择项目' }]}
              >
                <Select
                  showSearch
                  optionFilterProp="label"
                  loading={projectsQuery.isFetching}
                  disabled={!credentialId}
                  placeholder={credentialId ? '选择项目（自动读取项目列表）' : '请先选择镜像凭证'}
                  options={(projectsQuery.data ?? []).map((name) => ({ value: name, label: name }))}
                  notFoundContent={
                    !credentialId
                      ? '请先选择镜像凭证'
                      : projectsQuery.isError
                        ? extractErrorMessage(projectsQuery.error)
                        : '该凭证下暂无项目'
                  }
                />
              </Form.Item>
            ) : (
              // 未选 Harbor/SWR 时占位对齐三行高度（dockerhub 命名空间/留白）
              registryType === 'dockerhub' ? (
                <Form.Item
                  name="registry_url"
                  label="Docker Hub 命名空间（可选）"
                  style={itemStyle}
                >
                  <Input placeholder="https://hub.docker.com/myuser" />
                </Form.Item>
              ) : null
            )}
          </Col>
        </Row>

        {/* 次级可选行：仓库类型（Dockerfile 来源三选一独立成区）。
            此处填写的是各环境初始值：创建后每个环境可在详情页「构建配置」独立修改 */}
        <Alert
          type="info"
          showIcon
          message="以下镜像仓库与 Dockerfile 为各环境的初始构建配置"
          description="创建后可在应用详情页各环境选项卡的「构建配置」中按环境独立修改（如测试用 Harbor、生产用华为云 SWR）。"
          style={{ marginBottom: 12 }}
        />
        <Row gutter={16}>
          <Col span={12}>
            <Form.Item name="registry_type" label="仓库类型（可选，默认 Harbor）" style={itemStyle}>
              <Select
                allowClear
                placeholder="Harbor / Docker Hub / SWR"
                options={registryTypeOptions}
                onChange={() => {
                  form.setFieldValue('registry_credential_id', undefined)
                  form.setFieldValue('registry_project', undefined)
                  form.setFieldValue('registry_url', undefined)
                }}
              />
            </Form.Item>
          </Col>
        </Row>
        <DockerfileSourceFields form={form} enableInlineParams={false} />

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
            style={{ marginBottom: 12 }}
          />
        )}
        {namespacesQuery.isError && (
          <Alert
            type="error"
            showIcon
            message={extractErrorMessage(namespacesQuery.error)}
            style={{ marginBottom: 12 }}
          />
        )}
        {environmentId && (
          <Button
            size="small"
            icon={<ReloadOutlined />}
            loading={namespacesQuery.isFetching}
            onClick={() => {
              form.setFieldValue('namespace', undefined)
              void namespacesQuery.refetch()
            }}
            style={{ marginBottom: 12 }}
          >
            刷新名称空间
          </Button>
        )}

        {/* 精简后的单行提示条（设计稿：蓝底圆角条，突出 GitOps 自动化行为） */}
        <div
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '10px 12px',
            background: 'var(--ud-info-soft)',
            border: '1px solid var(--ud-info-border)',
            borderRadius: 12,
            fontSize: 12,
            color: 'var(--ud-info-text)',
          }}
        >
          <span style={{ fontWeight: 700, color: ui.primaryText }}>ⓘ</span>
          <span>
            系统将在 GitOps 仓库自动生成{' '}
            <code style={{ background: 'var(--ud-bg-subtle)', padding: '0 4px', borderRadius: 4 }}>
              apps/应用名/values.yaml
            </code>
            ，发起部署后自动创建 ArgoCD 应用。
          </span>
        </div>
      </Form>
    </Modal>
  )
}
