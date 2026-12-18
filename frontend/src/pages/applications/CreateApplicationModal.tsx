import { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Alert, Button, Form, Input, Modal, Select, message } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { createApplication } from '../../api/applications'
import { listEnvironments, listEnvironmentNamespaces } from '../../api/environments'
import {
  listBuildTemplateOptions,
  listCredentialOptions,
  listCredentialProjects,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm } from '../../auth/permissions'
import DockerfileSourceFields from '../../components/build/DockerfileSourceFields'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'

interface FormValues {
  environment_id: string
  namespace: string
  name: string
  git_repo: string
  dockerfile_path?: string
  dockerfile_source?: 'repo' | 'template' | 'inline'
  build_template_id?: string
  build_template_version?: number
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

// 4 步向导：字段按归属拆分，条件字段只在所属步骤出现
const STEPS = [
  { title: '基本信息', sub: '名称 · 环境 · 命名空间' },
  { title: '镜像与构建', sub: '仓库 · 凭证 · Dockerfile' },
  { title: '确认创建', sub: '核对并生成配置' },
  { title: '完成', sub: '生成文件 · 下一步' },
]

const STEP0_FIELDS = ['name', 'environment_id', 'namespace', 'git_repo']

const itemStyle = { marginBottom: 14 } as const

export default function CreateApplicationModal({ open, onClose, onSuccess }: Props) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canEdit = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const canConfigurePipeline = hasPerm(user, permissions, PERM.PipelinesConfigure)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const [form] = Form.useForm<FormValues>()
  const [step, setStep] = useState(0)
  const [created, setCreated] = useState<Application | null>(null)

  const name = Form.useWatch('name', form)
  const environmentId = Form.useWatch('environment_id', form)
  const registryType = Form.useWatch('registry_type', form)
  const credentialId = Form.useWatch('registry_credential_id', form)
  const project = Form.useWatch('registry_project', form)
  const dockerfileSource = Form.useWatch('dockerfile_source', form)
  const dockerfilePath = Form.useWatch('dockerfile_path', form)
  const buildTemplateId = Form.useWatch('build_template_id', form)
  const buildTemplateVersion = Form.useWatch('build_template_version', form)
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
    enabled: open,
    retry: false,
  })
  const projectsQuery = useQuery({
    queryKey: ['credential-projects', credentialId],
    queryFn: () => listCredentialProjects(credentialId!),
    enabled: open && matchedType && !!credentialId,
    retry: false,
  })
  // 与 DockerfileSourceFields 共用缓存：确认页需要模板名称
  const templatesQuery = useQuery({
    queryKey: ['build-template-options'],
    queryFn: listBuildTemplateOptions,
    enabled: open,
    retry: false,
  })

  const credentialOptions = (credentialsQuery.data ?? [])
    .filter((c) => !registryType || c.type === registryType)
    .map((c) => ({ value: c.id, label: `${c.name}（${c.username}）` }))
  const projectLabel = registryType === 'huaweicloud_swr' ? 'SWR 组织（项目）' : 'Harbor 项目'

  const environmentName =
    (environmentsQuery.data ?? []).find((env) => env.id === environmentId)?.name ?? ''
  const selectedCredential = (credentialsQuery.data ?? []).find((c) => c.id === credentialId)
  // Harbor/SWR 的镜像地址由「凭证地址 + 项目 + 应用名」派生，不在表单里手填
  const imageAddress = (() => {
    if (!name) return ''
    if (matchedType) {
      const base = selectedCredential?.registry_url?.trim().replace(/\/$/, '')
      if (!base || !project) return ''
      return `${base}/${project}/${name}`
    }
    if (registryType === 'dockerhub') return `docker.io/${name}`
    return ''
  })()
  const templateName = (templatesQuery.data ?? []).find((t) => t.id === buildTemplateId)?.name
  const dockerfileSummary =
    dockerfileSource === 'template'
      ? `平台模板 · ${templateName ?? '已选择模板'}${buildTemplateVersion ? `（v${buildTemplateVersion}）` : ''}`
      : dockerfileSource === 'inline'
        ? '自定义内容'
        : `仓库内文件 · ${dockerfilePath || '/Dockerfile'}`

  useEffect(() => {
    if (open) {
      form.resetFields()
      setStep(0)
      setCreated(null)
    }
  }, [open, form])

  const createMutation = useMutation({
    mutationFn: createApplication,
    onSuccess: async (application) => {
      message.success('应用和基础部署模板已创建')
      setCreated(application)
      setStep(3)
      await onSuccess()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const handleClose = () => {
    if (createMutation.isPending) return
    onClose()
  }

  const verifyNamespace = (value?: string) => {
    if (
      namespacesQuery.isFetching ||
      namespacesQuery.isError ||
      !namespacesQuery.data?.includes(value ?? '')
    ) {
      message.error(
        namespacesQuery.isError
          ? extractErrorMessage(namespacesQuery.error)
          : '请刷新命名空间列表并重新选择',
      )
      return false
    }
    return true
  }

  const handleNext = async () => {
    if (step === 0) {
      try {
        await form.validateFields(STEP0_FIELDS)
      } catch {
        return
      }
      if (!verifyNamespace(form.getFieldValue('namespace'))) return
      setStep(1)
      return
    }
    if (step === 1) {
      try {
        await form.validateFields()
      } catch {
        return
      }
      setStep(2)
    }
  }

  const handleCreate = async () => {
    try {
      await form.validateFields(STEP0_FIELDS)
    } catch {
      setStep(0)
      return
    }
    if (!verifyNamespace(form.getFieldValue('namespace'))) {
      setStep(0)
      return
    }
    try {
      await form.validateFields()
    } catch {
      setStep(1)
      return
    }
    const values = form.getFieldsValue(true)
    const source = values.dockerfile_source ?? 'repo'
    createMutation.mutate({
      environment_id: values.environment_id,
      namespace: values.namespace,
      name: values.name,
      git_repo: values.git_repo,
      dockerfile_source: source,
      dockerfile_path: source === 'repo' ? values.dockerfile_path || undefined : undefined,
      build_template_id: source === 'template' ? values.build_template_id : undefined,
      build_template_version:
        source === 'template' ? values.build_template_version : undefined,
      build_template_params: source === 'template' ? values.build_template_params ?? {} : undefined,
      dockerfile_inline: source === 'inline' ? values.dockerfile_inline : undefined,
      registry_type: values.registry_type || undefined,
      // Harbor/SWR 地址由后端按「凭证地址 + 项目」派生，仅 Docker Hub 保留命名空间输入
      registry_url: values.registry_type === 'dockerhub' ? values.registry_url || undefined : undefined,
      registry_project: values.registry_project || undefined,
      registry_credential_id: values.registry_credential_id || undefined,
    })
  }

  const go = (path: string) => {
    onClose()
    navigate(path)
  }

  return (
    <Modal
      title="新建应用"
      open={open}
      centered
      width={880}
      footer={null}
      onCancel={handleClose}
      closable={!createMutation.isPending}
      maskClosable={false}
      keyboard={!createMutation.isPending}
      destroyOnHidden
      styles={{
        body: { padding: 0 },
        mask: { background: 'rgba(0, 0, 0, 0.45)', backdropFilter: 'blur(4px)' },
      }}
    >
      <div className="ud-wizard">
        <div className="ud-wz-steps">
          {STEPS.map((s, i) => (
            <button
              type="button"
              key={s.title}
              className={`ud-wz-step${i === step ? ' is-active' : ''}${i < step ? ' is-done' : ''}`}
              onClick={() => {
                if (i < step) setStep(i)
              }}
              aria-current={i === step ? 'step' : undefined}
            >
              <span className="n" aria-hidden>{i < step ? '✓' : i + 1}</span>
              <span>
                <span className="t">{s.title}</span>
                <span className="s">{s.sub}</span>
              </span>
            </button>
          ))}
        </div>

        <Form
          form={form}
          layout="vertical"
          autoComplete="off"
          initialValues={{
            dockerfile_path: '/Dockerfile',
            dockerfile_source: 'repo',
            registry_type: 'harbor',
          }}
        >
          <div className={`ud-wz-body${step === 3 ? ' is-wide' : ''}`}>
            <div>
              {/* 步骤 1：基本信息 */}
              <div className={`ud-wz-panel${step === 0 ? ' is-active' : ''}`}>
                <div className="ud-wz-grid">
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
                      placeholder="选择环境后读取命名空间"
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
                    name="namespace"
                    label="命名空间"
                    style={{ ...itemStyle, gridColumn: '1 / -1' }}
                    rules={[{ required: true, message: '请选择命名空间' }]}
                    extra="来自所选环境的集群命名空间列表；切换环境会清空已选值"
                  >
                    <Select
                      showSearch
                      optionFilterProp="label"
                      placeholder={environmentId ? '选择已有命名空间' : '请先选择 K8s 环境'}
                      disabled={!environmentId || namespacesQuery.isFetching || namespacesQuery.isError}
                      loading={namespacesQuery.isFetching}
                      options={(namespacesQuery.data ?? []).map((ns) => ({ value: ns, label: ns }))}
                      notFoundContent="该环境暂无可用命名空间"
                    />
                  </Form.Item>
                  <Form.Item
                    name="git_repo"
                    label="源码 Git 地址"
                    style={{ ...itemStyle, gridColumn: '1 / -1' }}
                    rules={[{ required: true, message: 'Git 仓库地址不能为空' }]}
                  >
                    <Input placeholder="https://git.example.com/team/user-service.git" />
                  </Form.Item>
                </div>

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
                    刷新命名空间
                  </Button>
                )}

                <div className="ud-wz-infobar">
                  应用标识将生成为{' '}
                  <b>{environmentName || '环境'} / {name || '应用名'}</b>
                  。创建后名称与命名空间不可修改，环境可在应用内继续添加。
                </div>
              </div>

              {/* 步骤 2：镜像与构建 */}
              <div className={`ud-wz-panel${step === 1 ? ' is-active' : ''}`}>
                <div className="ud-wz-grid">
                  <Form.Item
                    name="registry_type"
                    label="镜像仓库类型"
                    style={itemStyle}
                    rules={[{ required: true, message: '请选择仓库类型' }]}
                  >
                    <Select
                      placeholder="Harbor / Docker Hub / SWR"
                      options={registryTypeOptions}
                      onChange={() => {
                        form.setFieldValue('registry_credential_id', undefined)
                        form.setFieldValue('registry_project', undefined)
                        form.setFieldValue('registry_url', undefined)
                      }}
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
                  {matchedType ? (
                    <Form.Item
                      name="registry_project"
                      label={projectLabel}
                      style={itemStyle}
                      rules={[{ required: true, message: '请选择项目' }]}
                    >
                      <Select
                        showSearch
                        optionFilterProp="label"
                        loading={projectsQuery.isFetching}
                        disabled={!credentialId}
                        placeholder={credentialId ? '选择项目（自动读取项目列表）' : '请先选择镜像凭证'}
                        options={(projectsQuery.data ?? []).map((p) => ({ value: p, label: p }))}
                        notFoundContent={
                          !credentialId
                            ? '请先选择镜像凭证'
                            : projectsQuery.isError
                              ? extractErrorMessage(projectsQuery.error)
                              : '该凭证下暂无项目'
                        }
                      />
                    </Form.Item>
                  ) : registryType === 'dockerhub' ? (
                    <Form.Item
                      name="registry_url"
                      label="Docker Hub 命名空间（可选）"
                      style={itemStyle}
                    >
                      <Input placeholder="https://hub.docker.com/myuser" />
                    </Form.Item>
                  ) : (
                    <div />
                  )}
                  <div className="ud-wz-field" style={{ ...itemStyle, gridColumn: '1 / -1' }}>
                    <label>镜像地址（自动派生）</label>
                    <div className="ud-wz-readonly" data-testid="image-address">
                      {imageAddress || '选择仓库类型、凭证与项目后自动生成'}
                    </div>
                  </div>
                </div>

                <DockerfileSourceFields
                  form={form}
                  enableInlineParams={false}
                  variant="cards"
                />

                <div className="ud-wz-infobar">
                  这些值是各环境的<b>初始</b>构建配置。创建后可在应用详情 →「构建配置」里按环境独立修改（如测试用 Harbor、生产用 SWR）。
                </div>
              </div>

              {/* 步骤 3：确认创建 */}
              <div className={`ud-wz-panel${step === 2 ? ' is-active' : ''}`}>
                <div className="ud-wz-summary">
                  <div className="ud-wz-summary-head">
                    <h3>核对信息</h3>
                    <span className="pill">将创建 1 个应用</span>
                  </div>
                  <dl className="ud-wz-sum-grid">
                    <dt>应用名称</dt>
                    <dd><b>{name || '—'}</b></dd>
                    <dt>环境 / 命名空间</dt>
                    <dd>{environmentName || '—'} / {form.getFieldValue('namespace') || '—'}</dd>
                    <dt>源码仓库</dt>
                    <dd className="mono">{form.getFieldValue('git_repo') || '—'}</dd>
                    <dt>镜像地址</dt>
                    <dd className="mono">{imageAddress || '构建时按环境注入'}</dd>
                    <dt>Dockerfile</dt>
                    <dd className="mono">{dockerfileSummary}</dd>
                  </dl>
                </div>
                <div className="ud-wz-summary">
                  <div className="ud-wz-summary-head">
                    <h3>创建后自动完成</h3>
                  </div>
                  <ul className="ud-wz-auto">
                    <li>
                      <span className="ck" aria-hidden>✓</span>
                      <div>在 GitOps 仓库生成 <span className="mono">apps/{environmentName || '环境'}/{name || '应用名'}/values.yaml</span></div>
                    </li>
                    <li>
                      <span className="ck" aria-hidden>✓</span>
                      <div>为 {environmentName || '所选环境'} 建立部署配置，首次部署时自动创建 ArgoCD 应用</div>
                    </li>
                    <li>
                      <span className="ck" aria-hidden>✓</span>
                      <div>写入镜像凭证与构建配置，可在「构建配置 / 部署配置」中按环境调整</div>
                    </li>
                  </ul>
                </div>
              </div>

              {/* 步骤 4：完成 */}
              <div className={`ud-wz-panel${step === 3 ? ' is-active' : ''}`}>
                <div className="ud-wz-done-hero">
                  <div className="ud-wz-done-icon" aria-hidden>✓</div>
                  <h3>{created?.name ?? name} 已创建</h3>
                  <p>已登记到 {environmentName || '所选环境'}，并生成 GitOps values 文件</p>
                </div>
                <div className="ud-wz-grid" style={{ marginTop: 14 }}>
                  <div className="ud-wz-summary" style={{ margin: 0 }}>
                    <div className="ud-wz-summary-head">
                      <h3>应用</h3>
                      <span className="pill ok">已登记</span>
                    </div>
                    <div className="ud-wz-kv"><dt>标识</dt><dd>{environmentName || '—'} / {created?.name ?? name}</dd></div>
                    <div className="ud-wz-kv"><dt>镜像</dt><dd className="mono">{imageAddress || '构建时按环境注入'}</dd></div>
                  </div>
                  <div className="ud-wz-summary" style={{ margin: 0 }}>
                    <div className="ud-wz-summary-head">
                      <h3>生成文件</h3>
                      <span className="pill">未部署</span>
                    </div>
                    <div className="ud-wz-kv">
                      <dt>Values</dt>
                      <dd className="mono">apps/{environmentName || '环境'}/{created?.name ?? name}/values.yaml</dd>
                    </div>
                    <div className="ud-wz-kv"><dt>ArgoCD</dt><dd>首次部署时创建</dd></div>
                  </div>
                </div>
                <div className="ud-wz-infobar" style={{ marginTop: 12 }}>
                  {canConfigurePipeline
                    ? '下一步：配置并触发首次流水线构建，或在「构建配置 / 部署配置」中调整参数；也可以先邀请成员。'
                    : canDeploy
                      ? '下一步：邀请团队成员、调整构建配置，或在镜像就绪后前往部署控制台发布。'
                      : '下一步：邀请团队成员或在应用详情中查看配置与状态。'}
                </div>
                <div className="ud-wz-done-actions">
                  <Button onClick={() => created && go(`/applications/${created.id}?tab=members`)}>
                    邀请成员
                  </Button>
                  {canEdit && (
                    <Button onClick={() => created && go(`/applications/${created.id}?tab=buildconf`)}>
                      编辑构建配置
                    </Button>
                  )}
                  <Button
                    type={!canConfigurePipeline && !canDeploy ? 'primary' : 'default'}
                    onClick={() => created && go(`/applications/${created.id}`)}
                  >
                    查看应用详情
                  </Button>
                  {canDeploy && (
                    <Button
                      type={!canConfigurePipeline ? 'primary' : 'default'}
                      onClick={() => {
                        if (!created) return
                        const sp = new URLSearchParams({ application: created.id })
                        if (environmentId) sp.set('env', environmentId)
                        go(`/deployments?${sp.toString()}`)
                      }}
                    >
                      前往部署
                    </Button>
                  )}
                  {canConfigurePipeline && (
                    <Button type="primary" onClick={() => created && go(`/applications/${created.id}?tab=pipeline`)}>
                      去配置流水线
                    </Button>
                  )}
                </div>
              </div>
            </div>

            {step < 3 && (
              <aside className="ud-wz-side">
                <h4>填写规则</h4>
                <ul>
                  <li>应用名称创建后不可修改，环境内命名空间需已存在</li>
                  <li>Harbor / SWR 的镜像地址由「凭证地址 + 项目」自动派生，不需要手填</li>
                  <li>Dockerfile 来源三选一，切换后只展示对应字段，避免无效输入</li>
                  <li>字段校验就地提示，不因单个错误整页重排</li>
                </ul>
                <h4 style={{ marginTop: 14 }}>创建后会发生什么</h4>
                <ul>
                  <li>自动生成 values.yaml，后续部署直接引用</li>
                  <li>应用出现在列表，状态为「未部署」直到首次发布</li>
                  <li>构建配置按环境独立，互不影响</li>
                </ul>
              </aside>
            )}
          </div>

          <div className="ud-wz-foot">
            <span className="ud-wz-foot-hint">
              {step === 3 ? '应用已创建完成' : `步骤 ${step + 1} / 4 · 可随时返回上一步修改`}
            </span>
            <span style={{ flex: 1 }} />
            {step < 3 && (
              <Button onClick={() => setStep((s) => Math.max(0, s - 1))} disabled={step === 0}>
                上一步
              </Button>
            )}
            {step < 2 && (
              <Button type="primary" onClick={() => void handleNext()}>
                下一步
              </Button>
            )}
            {step === 2 && (
              <Button
                type="primary"
                loading={createMutation.isPending}
                disabled={namespacesQuery.isFetching || namespacesQuery.isError}
                onClick={() => void handleCreate()}
              >
                创建应用
              </Button>
            )}
            {step === 3 && (
              <Button type="primary" onClick={handleClose}>
                去应用列表
              </Button>
            )}
          </div>
        </Form>
      </div>
    </Modal>
  )
}
