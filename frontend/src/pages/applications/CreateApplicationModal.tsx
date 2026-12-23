import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Alert, AutoComplete, Button, Form, Input, Modal, Radio, Select, message } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { createApplication } from '../../api/applications'
import { listEnvironments, listEnvironmentNamespaces } from '../../api/environments'
import {
  listBaseImageOptions,
  listBuildTemplateOptions,
  listCredentialOptions,
  listCredentialProjects,
  listDeployHostOptions,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm } from '../../auth/permissions'
import DockerfileSourceFields from '../../components/build/DockerfileSourceFields'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
import CreateAppConfirmStep from './CreateAppConfirmStep'
import CreateAppDoneStep from './CreateAppDoneStep'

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
  // 非 K8s 主机应用一步初始化字段
  host_base_image?: string
  host_runtime_base_image?: string
  host_ids?: string[]
  host_ports?: string
  host_restart_policy?: string
  host_env_vars?: string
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
const K8S_STEPS = [
  { title: '基本信息', sub: '名称 · 环境 · 命名空间' },
  { title: '镜像与构建', sub: '仓库 · 凭证 · Dockerfile' },
  { title: '确认创建', sub: '核对并生成配置' },
  { title: '完成', sub: '生成文件 · 下一步' },
]

const HOST_STEPS = [
  { title: '基本信息', sub: '名称 · 主机环境 · Git' },
  { title: '编译与镜像', sub: '仓库 · Dockerfile · 基础镜像' },
  { title: '部署目标与确认', sub: '服务器 · 端口 · 确认创建' },
  { title: '完成', sub: '流水线已就绪 · 立即发布' },
]

const STEP0_FIELDS = ['name', 'environment_id', 'namespace', 'git_repo']

const itemStyle = { marginBottom: 14 } as const

/** 从 Git 仓库地址自动提取合规的应用名建议（小写字母/数字/中划线），减轻新人手填负担 */
function suggestAppNameFromGitRepo(repo: string): string {
  const trimmed = repo.trim().replace(/\/+$/, '').replace(/\.git$/i, '')
  if (!trimmed) return ''
  const lastSegment = trimmed.split(/[/:]/).pop() ?? ''
  const normalized = lastSegment
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 63)
  return /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(normalized) ? normalized : ''
}

export default function CreateApplicationModal({ open, onClose, onSuccess }: Props) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canEdit = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const canConfigurePipeline = hasPerm(user, permissions, PERM.PipelinesConfigure)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const [form] = Form.useForm<FormValues>()
  const [step, setStep] = useState(0)
  const [targetKind, setTargetKind] = useState<'gitops' | 'host'>('gitops')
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
  const filteredEnvironments = (environmentsQuery.data ?? []).filter(
    (env) => (env.env_type ?? 'gitops') === targetKind,
  )
  const selectedEnvironment = (environmentsQuery.data ?? []).find((env) => env.id === environmentId)
  const isHostEnv = targetKind === 'host' || selectedEnvironment?.env_type === 'host'
  const namespacesQuery = useQuery({
    queryKey: ['environment-namespaces', environmentId],
    queryFn: () => listEnvironmentNamespaces(environmentId!),
    enabled: open && !!environmentId && !isHostEnv,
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
  const baseImagesQuery = useQuery({
    queryKey: ['base-image-options'],
    queryFn: listBaseImageOptions,
    enabled: open && isHostEnv,
    retry: false,
  })
  const deployHostsQuery = useQuery({
    queryKey: ['deploy-host-options', selectedEnvironment?.id ?? ''],
    queryFn: () => listDeployHostOptions(selectedEnvironment?.id),
    enabled: open && isHostEnv && !!selectedEnvironment,
    retry: false,
  })
  const baseImageAutoOptions = useMemo(
    () =>
      (baseImagesQuery.data ?? []).map((img) => ({
        value: img.image_ref,
        label: `${img.name}（${img.image_ref}）`,
      })),
    [baseImagesQuery.data],
  )
  const deployHostOptions = useMemo(
    () =>
      (deployHostsQuery.data ?? []).map((h) => ({
        value: h.id,
        label: `${h.name} (${h.username}@${h.host}:${h.port})`,
      })),
    [deployHostsQuery.data],
  )
  const wizardSteps = isHostEnv ? HOST_STEPS : K8S_STEPS

  const credentialOptions = (credentialsQuery.data ?? [])
    .filter((c) => !registryType || c.type === registryType)
    .map((c) => ({ value: c.id, label: `${c.name}（${c.username}）` }))
  const projectLabel = registryType === 'huaweicloud_swr' ? 'SWR 组织（项目）' : 'Harbor 项目'

  const environmentName = selectedEnvironment?.name ?? ''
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
      setTargetKind('gitops')
      setCreated(null)
    }
  }, [open, form])

  // S16：选中配置了默认值的环境时，自动回填默认命名空间与默认镜像凭证/项目
  useEffect(() => {
    if (!open || !selectedEnvironment) return
    if (
      !isHostEnv &&
      selectedEnvironment.default_namespace &&
      !form.getFieldValue('namespace') &&
      namespacesQuery.data?.includes(selectedEnvironment.default_namespace)
    ) {
      form.setFieldValue('namespace', selectedEnvironment.default_namespace)
    }
  }, [open, selectedEnvironment, isHostEnv, namespacesQuery.data, form])

  useEffect(() => {
    if (!open || !selectedEnvironment?.default_registry_credential_id) return
    if (form.isFieldTouched('registry_credential_id')) return
    const defaultCred = (credentialsQuery.data ?? []).find(
      (c) => c.id === selectedEnvironment.default_registry_credential_id,
    )
    if (!defaultCred) return
    form.setFieldsValue({
      registry_type: defaultCred.type,
      registry_credential_id: defaultCred.id,
      ...(selectedEnvironment.default_registry_project
        ? { registry_project: selectedEnvironment.default_registry_project }
        : {}),
    })
  }, [open, selectedEnvironment, credentialsQuery.data, form])

  const appliedEnvDefaults = Boolean(
    selectedEnvironment?.default_registry_credential_id &&
      credentialId === selectedEnvironment.default_registry_credential_id,
  )

  const createMutation = useMutation({
    mutationFn: createApplication,
    onSuccess: async (application) => {
      message.success(isHostEnv ? 'Docker 主机应用已创建并初始化 DAG 流水线' : '应用和基础部署模板已创建')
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
    if (isHostEnv) return true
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

  const step0Fields = isHostEnv ? ['name', 'environment_id', 'git_repo'] : STEP0_FIELDS

  const handleNext = async () => {
    if (step === 0) {
      try {
        await form.validateFields(step0Fields)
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
      await form.validateFields(step0Fields)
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
      namespace: isHostEnv ? '' : values.namespace,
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
      ...(isHostEnv
        ? {
            host_deploy_config: {
              base_image: values.host_base_image?.trim() || undefined,
              runtime_base_image: values.host_runtime_base_image?.trim() || undefined,
              host_ids: values.host_ids?.length ? values.host_ids : undefined,
              transport: 'direct',
              deploy_mode: 'docker_run',
              container_name: values.name,
              ports: values.host_ports?.trim() || undefined,
              restart_policy: values.host_restart_policy || 'unless-stopped',
              env_vars: values.host_env_vars || undefined,
            },
          }
        : {}),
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
          {wizardSteps.map((s, i) => (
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
            host_restart_policy: 'unless-stopped',
          }}
        >
          <div className={`ud-wz-body${step === 3 ? ' is-wide' : ''}`}>
            <div>
              {/* 步骤 1：基本信息 */}
              <div className={`ud-wz-panel${step === 0 ? ' is-active' : ''}`}>
                <Form.Item label="部署形态" style={itemStyle}>
                  <Radio.Group
                    optionType="button"
                    buttonStyle="solid"
                    value={targetKind}
                    options={[
                      { value: 'gitops', label: 'K8s / GitOps 应用' },
                      { value: 'host', label: 'Docker 主机应用（非 K8s）' },
                    ]}
                    onChange={(e) => {
                      const next = e.target.value as 'gitops' | 'host'
                      setTargetKind(next)
                      form.setFieldValue('environment_id', undefined)
                      form.setFieldValue('namespace', undefined)
                      if (next === 'host') {
                        form.setFieldValue('registry_type', undefined)
                        form.setFieldValue('registry_credential_id', undefined)
                        form.setFieldValue('registry_project', undefined)
                      } else {
                        form.setFieldValue('registry_type', 'harbor')
                      }
                    }}
                  />
                </Form.Item>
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
                    label="部署环境"
                    style={itemStyle}
                    rules={[{ required: true, message: isHostEnv ? '请选择 Docker 主机环境' : '请选择部署环境' }]}
                  >
                    <Select
                      showSearch
                      optionFilterProp="label"
                      placeholder={isHostEnv ? '选择 Docker 主机环境' : '选择 K8s 环境后读取命名空间'}
                      loading={environmentsQuery.isFetching}
                      options={filteredEnvironments.map((env) => ({
                        value: env.id,
                        label: env.env_type === 'host' ? `${env.name}（Docker 主机）` : env.name,
                      }))}
                      onChange={() => form.setFieldValue('namespace', undefined)}
                      notFoundContent={
                        environmentsQuery.isError
                          ? '环境加载失败'
                          : isHostEnv
                            ? '暂无 Docker 主机环境，请先在「环境管理」新建'
                            : '暂无启用的 K8s 环境'
                      }
                    />
                  </Form.Item>
                  {isHostEnv ? (
                    <Alert
                      type="info"
                      showIcon
                      style={{ marginBottom: 14, gridColumn: '1 / -1' }}
                      message="Docker 主机发布模式（非 K8s）"
                      description="无需选择 K8s 命名空间或初始化 GitOps 模板仓库；创建后将自动初始化该环境的 DAG 流水线，可直接套用主机发布模板通过 SSH 部署容器。"
                    />
                  ) : (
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
                        placeholder={environmentId ? '选择已有命名空间' : '请先选择部署环境'}
                        disabled={!environmentId || namespacesQuery.isFetching || namespacesQuery.isError}
                        loading={namespacesQuery.isFetching}
                        options={(namespacesQuery.data ?? []).map((ns) => ({ value: ns, label: ns }))}
                        notFoundContent="该环境暂无可用命名空间"
                      />
                    </Form.Item>
                  )}
                  <Form.Item
                    name="git_repo"
                    label="源码 Git 地址"
                    style={{ ...itemStyle, gridColumn: '1 / -1' }}
                    rules={[{ required: true, message: 'Git 仓库地址不能为空' }]}
                    extra="粘贴仓库地址后，若未填应用名称将自动提取仓库名作为建议"
                  >
                    <Input
                      placeholder="https://git.example.com/team/user-service.git"
                      onChange={(e) => {
                        if (!form.getFieldValue('name') && !form.isFieldTouched('name')) {
                          const suggested = suggestAppNameFromGitRepo(e.target.value)
                          if (suggested) form.setFieldValue('name', suggested)
                        }
                      }}
                    />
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
                {!isHostEnv && namespacesQuery.isError && (
                  <Alert
                    type="error"
                    showIcon
                    message={extractErrorMessage(namespacesQuery.error)}
                    style={{ marginBottom: 12 }}
                  />
                )}
                {environmentId && !isHostEnv && (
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
                  。{isHostEnv
                    ? '创建后名称不可修改，可在应用内继续接入更多主机或 K8s 环境。'
                    : '创建后名称与命名空间不可修改，环境可在应用内继续添加。'}
                </div>
              </div>

              {/* 步骤 2：镜像与构建 */}
              <div className={`ud-wz-panel${step === 1 ? ' is-active' : ''}`}>
                {appliedEnvDefaults && (
                  <Alert
                    type="success"
                    showIcon
                    style={{ marginBottom: 14 }}
                    message={`已自动带入环境「${environmentName}」的默认镜像仓库配置，如无需调整可直接点击下一步`}
                  />
                )}
                <div className="ud-wz-grid">
                  <Form.Item
                    name="registry_type"
                    label={isHostEnv ? '镜像仓库类型（可选）' : '镜像仓库类型'}
                    style={itemStyle}
                    rules={isHostEnv ? [] : [{ required: true, message: '请选择仓库类型' }]}
                  >
                    <Select
                      allowClear={isHostEnv}
                      placeholder={isHostEnv ? '可留空（直接拉取公共镜像或稍后在构建配置设置）' : 'Harbor / Docker Hub / SWR'}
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

                {isHostEnv && (
                  <div style={{ marginTop: 6 }}>
                    <Form.Item
                      name="host_base_image"
                      label="编译基础镜像（BUILD_BASE_IMAGE，可选）"
                      style={itemStyle}
                      extra="如 Maven/Node/Go 编译镜像，留空则用 Dockerfile 自带 FROM"
                    >
                      <AutoComplete
                        allowClear
                        style={{ width: '100%' }}
                        options={baseImageAutoOptions}
                        filterOption={(input, option) =>
                          String(option?.label ?? '').toLowerCase().includes(input.toLowerCase()) ||
                          String(option?.value ?? '').toLowerCase().includes(input.toLowerCase())
                        }
                        placeholder="下拉选择或粘贴如 zh-harbor.xxx/builder/maven:3.6.3"
                      />
                    </Form.Item>
                    <Form.Item
                      name="host_runtime_base_image"
                      label="运行基础镜像（RUNTIME_BASE_IMAGE，可选）"
                      style={itemStyle}
                      extra="如 Alpine JDK8 运行镜像，留空则用 Dockerfile 自带 FROM"
                    >
                      <AutoComplete
                        allowClear
                        style={{ width: '100%' }}
                        options={baseImageAutoOptions}
                        filterOption={(input, option) =>
                          String(option?.label ?? '').toLowerCase().includes(input.toLowerCase()) ||
                          String(option?.value ?? '').toLowerCase().includes(input.toLowerCase())
                        }
                        placeholder="下拉选择或粘贴如 zh-harbor.xxx/runtime/alpine:jdk8"
                      />
                    </Form.Item>
                  </div>
                )}

                <div className="ud-wz-infobar">
                  这些值是各环境的<b>初始</b>构建配置。创建后可在应用详情 →「构建配置」里按环境独立修改（如测试用 Harbor、生产用 SWR）。
                </div>
              </div>

              {/* 步骤 3：部署目标（仅非 K8s）与确认创建 */}
              <div className={`ud-wz-panel${step === 2 ? ' is-active' : ''}`}>
                <CreateAppConfirmStep
                  isHostEnv={isHostEnv}
                  name={name}
                  environmentName={environmentName}
                  namespace={form.getFieldValue('namespace')}
                  gitRepo={form.getFieldValue('git_repo')}
                  imageAddress={imageAddress}
                  dockerfileSummary={dockerfileSummary}
                  deployHostOptions={deployHostOptions}
                  deployHostsFetching={deployHostsQuery.isFetching}
                />
              </div>

              {/* 步骤 4：完成 */}
              <div className={`ud-wz-panel${step === 3 ? ' is-active' : ''}`}>
                <CreateAppDoneStep
                  created={created}
                  name={name}
                  environmentId={environmentId}
                  environmentName={environmentName}
                  imageAddress={imageAddress}
                  isHostEnv={isHostEnv}
                  canEdit={canEdit}
                  canConfigurePipeline={canConfigurePipeline}
                  canDeploy={canDeploy}
                  onNavigate={go}
                />
              </div>
            </div>

            {step < 3 && (
              <aside className="ud-wz-side">
                <h4>填写规则</h4>
                <ul>
                  <li>
                    {isHostEnv
                      ? '应用名称创建后不可修改；Docker 主机应用无需 K8s 命名空间'
                      : '应用名称创建后不可修改，环境内命名空间需已存在'}
                  </li>
                  <li>Harbor / SWR 的镜像地址由「凭证地址 + 项目」自动派生，不需要手填</li>
                  <li>Dockerfile 来源三选一，切换后只展示对应字段，避免无效输入</li>
                  <li>各字段实时校验提示，填写出错时可直接就地修改</li>
                </ul>
                <h4 style={{ marginTop: 14 }}>创建后会发生什么</h4>
                <ul>
                  <li>
                    {isHostEnv
                      ? '自动初始化 DAG 流水线，下一步可一键套用主机发布模板'
                      : '自动生成 values.yaml，后续部署直接引用'}
                  </li>
                  <li>
                    {isHostEnv
                      ? '发布时经 SSH 直连目标主机执行 docker run / compose 部署'
                      : '应用出现在列表，状态为「未部署」直到首次发布'}
                  </li>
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
                disabled={!isHostEnv && (namespacesQuery.isFetching || namespacesQuery.isError)}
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
