import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Alert, AutoComplete, Button, Checkbox, Form, Input, InputNumber, Modal, Radio, Select, Space, Tag, message } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { createApplication } from '../../api/applications'
import { listEnvironments, listEnvironmentNamespaces } from '../../api/environments'
import { queryKeys } from '../../api/queryKeys'
import { listProjectGroups } from '../../api/projectGroups'
import { toUniqueBaseImageSelectOptions } from '../../utils/baseImageOptions'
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
import { isValidRFC1123Label } from '../../utils/applicationBinding'
import CreateAppConfirmStep from './CreateAppConfirmStep'
import CreateAppDoneStep from './CreateAppDoneStep'

type ResourcePresetKey = 'light' | 'standard' | 'large' | 'custom'

const K8S_RESOURCE_PRESETS: Array<{
  key: Exclude<ResourcePresetKey, 'custom'>
  title: string
  desc: string
  cpu_request: string
  memory_request: string
  cpu_limit: string
  memory_limit: string
}> = [
  {
    key: 'light',
    title: '轻量型',
    desc: '100m / 256Mi ~ 500m / 512Mi',
    cpu_request: '100m',
    memory_request: '256Mi',
    cpu_limit: '500m',
    memory_limit: '512Mi',
  },
  {
    key: 'standard',
    title: '标准型（推荐）',
    desc: '250m / 512Mi ~ 1000m / 1Gi',
    cpu_request: '250m',
    memory_request: '512Mi',
    cpu_limit: '1000m',
    memory_limit: '1Gi',
  },
  {
    key: 'large',
    title: '大内存 / Java',
    desc: '500m / 1Gi ~ 2000m / 4Gi',
    cpu_request: '500m',
    memory_request: '1Gi',
    cpu_limit: '2000m',
    memory_limit: '4Gi',
  },
]

interface FormValues {
  environment_id: string
  namespace: string
  project_id?: string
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
  // v2.0 K8s 原生资源规格与端口配置
  resource_preset?: ResourcePresetKey
  cpu_request?: string
  memory_request?: string
  cpu_limit?: string
  memory_limit?: string
  port_mode?: 'http' | 'worker'
  service_port?: number
  create_service?: boolean
  ingress_host?: string
  ingress_class?: string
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
  const [nsSearch, setNsSearch] = useState('')

  const name = Form.useWatch('name', form)
  const environmentId = Form.useWatch('environment_id', form)
  const namespaceValue = Form.useWatch('namespace', form)
  const registryType = Form.useWatch('registry_type', form)
  const credentialId = Form.useWatch('registry_credential_id', form)
  const project = Form.useWatch('registry_project', form)
  const dockerfileSource = Form.useWatch('dockerfile_source', form)
  const dockerfilePath = Form.useWatch('dockerfile_path', form)
  const buildTemplateId = Form.useWatch('build_template_id', form)
  const buildTemplateVersion = Form.useWatch('build_template_version', form)
  const resourcePreset = Form.useWatch('resource_preset', form) ?? 'standard'
  const cpuRequest = Form.useWatch('cpu_request', form)
  const memoryRequest = Form.useWatch('memory_request', form)
  const cpuLimit = Form.useWatch('cpu_limit', form)
  const memoryLimit = Form.useWatch('memory_limit', form)
  const portMode = Form.useWatch('port_mode', form) ?? 'http'
  const servicePort = Form.useWatch('service_port', form)
  const createService = Form.useWatch('create_service', form)
  const ingressHost = Form.useWatch('ingress_host', form)
  const ingressClass = Form.useWatch('ingress_class', form)
  const matchedType = registryType === 'harbor' || registryType === 'huaweicloud_swr'

  const environmentsQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: open,
    retry: false,
  })
  const projectGroupsQuery = useQuery({
    queryKey: ['project-groups'],
    queryFn: listProjectGroups,
    enabled: open,
    staleTime: 60_000,
    retry: false,
  })
  const filteredEnvironments = (environmentsQuery.data ?? []).filter(
    (env) => (env.env_type ?? 'gitops') === targetKind,
  )
  const selectedEnvironment = (environmentsQuery.data ?? []).find((env) => env.id === environmentId)
  const isHostEnv = targetKind === 'host' || selectedEnvironment?.env_type === 'host'
  const allowCreateNamespace = selectedEnvironment?.allow_create_namespace !== false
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
    () => toUniqueBaseImageSelectOptions(baseImagesQuery.data, { includeRefInLabel: true }),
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
      setNsSearch('')
    }
  }, [open, form])

  // S16 / v2.0：选中配置了默认值的环境时，自动回填默认命名空间（支持尚未创建的新 NS）与默认镜像凭证/项目
  useEffect(() => {
    if (!open || !selectedEnvironment || isHostEnv) return
    const defNs = selectedEnvironment.default_namespace?.trim()
    if (!defNs || form.getFieldValue('namespace')) return
    if (allowCreateNamespace || namespacesQuery.data?.includes(defNs)) {
      form.setFieldValue('namespace', defNs)
    }
  }, [open, selectedEnvironment, isHostEnv, allowCreateNamespace, namespacesQuery.data, form])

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
      registry_project: selectedEnvironment.default_registry_project || undefined,
    })
  }, [open, selectedEnvironment, credentialsQuery.data, form])

  const namespaceOptions = useMemo(() => {
    const existing = (namespacesQuery.data ?? []).map((ns) => ({ value: ns, label: ns }))
    const trimmed = nsSearch.trim()
    if (
      allowCreateNamespace &&
      trimmed &&
      !(namespacesQuery.data ?? []).includes(trimmed)
    ) {
      return [
        { value: trimmed, label: `${trimmed}（新建 Namespace · 首次部署自动创建）` },
        ...existing,
      ]
    }
    return existing
  }, [namespacesQuery.data, nsSearch, allowCreateNamespace])

  const isNewNamespace = Boolean(
    !isHostEnv &&
      allowCreateNamespace &&
      namespaceValue &&
      isValidRFC1123Label(namespaceValue) &&
      namespacesQuery.isSuccess &&
      !(namespacesQuery.data ?? []).includes(namespaceValue),
  )

  const appliedEnvDefaults = Boolean(
    selectedEnvironment?.default_registry_credential_id &&
      credentialId === selectedEnvironment.default_registry_credential_id,
  )

  const createMutation = useMutation({
    mutationFn: createApplication,
    onSuccess: async (application) => {
      message.success(
        isHostEnv
          ? 'Docker 主机应用已创建并初始化 DAG 流水线'
          : '应用已创建并初始化原生 Kustomize 清单',
      )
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
    if (namespacesQuery.isFetching || namespacesQuery.isError) {
      message.error(
        namespacesQuery.isError
          ? extractErrorMessage(namespacesQuery.error)
          : '请等待命名空间列表加载完成',
      )
      return false
    }
    const trimmed = (value ?? '').trim()
    if (!isValidRFC1123Label(trimmed)) {
      message.error('命名空间名称不合法（仅允许小写字母、数字与中划线，最长 63 字符）')
      return false
    }
    if (!allowCreateNamespace && !namespacesQuery.data?.includes(trimmed)) {
      message.error('当前环境已禁止自动新建命名空间，请从已有列表中选择')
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
    const isWorker = values.port_mode === 'worker'
    const resolvedPort = isWorker ? 0 : Number(values.service_port ?? 8080)
    createMutation.mutate({
      environment_id: values.environment_id,
      namespace: isHostEnv ? '' : values.namespace?.trim(),
      ...(values.project_id ? { project_id: values.project_id } : {}),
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
        : {
            cpu_request: values.cpu_request?.trim() || undefined,
            memory_request: values.memory_request?.trim() || undefined,
            cpu_limit: values.cpu_limit?.trim() || undefined,
            memory_limit: values.memory_limit?.trim() || undefined,
            service_port: resolvedPort,
            create_service: isWorker ? false : Boolean(values.create_service ?? true),
            ...(!isWorker && Boolean(values.create_service ?? true) && values.ingress_host?.trim()
              ? {
                  ingress_host: values.ingress_host.trim(),
                  ...(values.ingress_class?.trim()
                    ? { ingress_class: values.ingress_class.trim() }
                    : {}),
                }
              : {}),
          }),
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
        mask: { background: 'rgba(0, 0, 0, 0.45)' },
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
            resource_preset: 'standard',
            cpu_request: '250m',
            memory_request: '512Mi',
            cpu_limit: '1000m',
            memory_limit: '1Gi',
            port_mode: 'http',
            service_port: 8080,
            create_service: true,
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
                      onChange={() => {
                        form.setFieldValue('namespace', undefined)
                        setNsSearch('')
                        if (!form.isFieldTouched('registry_credential_id')) {
                          form.setFieldValue('registry_credential_id', undefined)
                          form.setFieldValue('registry_project', undefined)
                        }
                      }}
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
                      description="无需选择 K8s 命名空间或初始化 GitOps 配置仓库；创建后将自动初始化该环境的 DAG 流水线，可直接套用主机发布模板通过 SSH 部署容器。"
                    />
                  ) : (
                    <Form.Item
                      name="namespace"
                      label="命名空间"
                      style={{ ...itemStyle, gridColumn: '1 / -1' }}
                      rules={[
                        { required: true, message: '请选择或输入命名空间' },
                        {
                          pattern: /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/,
                          max: 63,
                          message: '命名空间须符合 RFC1123 规范：小写字母、数字与中划线，最长 63 字符',
                        },
                      ]}
                      extra={
                        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap', marginTop: 2 }}>
                          <span>
                            {isNewNamespace ? (
                              <Tag color="cyan" style={{ marginTop: 2 }}>
                                首次部署将自动创建该 Namespace（{namespaceValue}）
                              </Tag>
                            ) : allowCreateNamespace ? (
                              '支持从已有 Namespace 下拉选择，或直接输入符合 RFC1123 的新 Namespace 名称'
                            ) : (
                              '当前环境已关闭新建命名空间，仅可从集群已有命名空间列表中选择'
                            )}
                          </span>
                          {environmentId && (
                            <Button
                              size="small"
                              type="link"
                              icon={<ReloadOutlined />}
                              loading={namespacesQuery.isFetching}
                              onClick={() => {
                                form.setFieldValue('namespace', undefined)
                                void namespacesQuery.refetch()
                              }}
                              style={{ paddingInline: 4, height: 'auto' }}
                            >
                              刷新命名空间
                            </Button>
                          )}
                        </div>
                      }
                    >
                      <Select
                        showSearch
                        optionFilterProp="label"
                        placeholder={
                          environmentId
                            ? allowCreateNamespace
                              ? '选择已有命名空间，或直接输入新 Namespace 名称'
                              : '选择已有命名空间'
                            : '请先选择部署环境'
                        }
                        disabled={!environmentId || namespacesQuery.isFetching || namespacesQuery.isError}
                        loading={namespacesQuery.isFetching}
                        options={namespaceOptions}
                        onSearch={setNsSearch}
                        onChange={() => setNsSearch('')}
                        onBlur={() => {
                          const trimmed = nsSearch.trim()
                          if (allowCreateNamespace && trimmed && isValidRFC1123Label(trimmed)) {
                            form.setFieldValue('namespace', trimmed)
                            setNsSearch('')
                          }
                        }}
                        notFoundContent={
                          allowCreateNamespace
                            ? '可直接输入新 Namespace 名称（首次部署自动创建）'
                            : '该环境暂无可用命名空间'
                        }
                      />
                    </Form.Item>
                  )}
                  <Form.Item
                    name="project_id"
                    label="所属项目 / 业务组（可选）"
                    style={{ ...itemStyle, gridColumn: '1 / -1' }}
                    extra="归属项目组后便于按业务域筛选，且组内成员自动继承该应用权限"
                  >
                    <Select
                      allowClear
                      showSearch
                      optionFilterProp="label"
                      placeholder="选择所属项目组（可留空）"
                      loading={projectGroupsQuery.isLoading}
                      options={(projectGroupsQuery.data ?? []).map((g) => ({
                        value: g.id,
                        label: g.code ? `${g.name}（${g.code}）` : g.name,
                      }))}
                    />
                  </Form.Item>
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

                  {!isHostEnv && (
                    <>
                      <div style={{ gridColumn: '1 / -1', marginBottom: 10 }}>
                        <div style={{ fontSize: 13, fontWeight: 500, marginBottom: 8 }}>
                          初始资源规格预设（成对 Request / Limit）
                        </div>
                        <div
                          style={{
                            display: 'grid',
                            gridTemplateColumns: 'repeat(4, minmax(0, 1fr))',
                            gap: 10,
                          }}
                        >
                          {K8S_RESOURCE_PRESETS.map((p) => {
                            const active = resourcePreset === p.key
                            return (
                              <button
                                type="button"
                                key={p.key}
                                data-testid={`preset-card-${p.key}`}
                                onClick={() => {
                                  form.setFieldsValue({
                                    resource_preset: p.key,
                                    cpu_request: p.cpu_request,
                                    memory_request: p.memory_request,
                                    cpu_limit: p.cpu_limit,
                                    memory_limit: p.memory_limit,
                                  })
                                }}
                                style={{
                                  textAlign: 'left',
                                  padding: '10px 12px',
                                  borderRadius: 8,
                                  cursor: 'pointer',
                                  border: active
                                    ? '1.5px solid var(--ud-primary)'
                                    : '1px solid var(--ud-border)',
                                  background: active
                                    ? 'color-mix(in srgb, var(--ud-primary) 8%, transparent)'
                                    : 'var(--ud-bg-faint, transparent)',
                                }}
                              >
                                <div style={{ fontWeight: 600, fontSize: 12.5 }}>{p.title}</div>
                                <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginTop: 3, fontVariantNumeric: 'tabular-nums' }}>
                                  {p.desc}
                                </div>
                              </button>
                            )
                          })}
                          <button
                            type="button"
                            data-testid="preset-card-custom"
                            onClick={() => form.setFieldValue('resource_preset', 'custom')}
                            style={{
                              textAlign: 'left',
                              padding: '10px 12px',
                              borderRadius: 8,
                              cursor: 'pointer',
                              border:
                                resourcePreset === 'custom'
                                  ? '1.5px solid var(--ud-primary)'
                                  : '1px solid var(--ud-border)',
                              background:
                                resourcePreset === 'custom'
                                  ? 'color-mix(in srgb, var(--ud-primary) 8%, transparent)'
                                  : 'var(--ud-bg-faint, transparent)',
                            }}
                          >
                            <div style={{ fontWeight: 600, fontSize: 12.5 }}>自定义规格</div>
                            <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginTop: 3 }}>
                              手动配置 Request / Limit
                            </div>
                          </button>
                        </div>
                        <Form.Item name="resource_preset" hidden>
                          <Input />
                        </Form.Item>
                      </div>

                      {resourcePreset === 'custom' && (
                        <div
                          style={{
                            gridColumn: '1 / -1',
                            display: 'grid',
                            gridTemplateColumns: 'repeat(4, minmax(0, 1fr))',
                            gap: 10,
                            marginBottom: 6,
                          }}
                        >
                          <Form.Item name="cpu_request" label="CPU Request" style={itemStyle}>
                            <Input placeholder="如 250m" />
                          </Form.Item>
                          <Form.Item name="memory_request" label="内存 Request" style={itemStyle}>
                            <Input placeholder="如 512Mi" />
                          </Form.Item>
                          <Form.Item name="cpu_limit" label="CPU Limit" style={itemStyle}>
                            <Input placeholder="如 1000m" />
                          </Form.Item>
                          <Form.Item name="memory_limit" label="内存 Limit" style={itemStyle}>
                            <Input placeholder="如 1Gi" />
                          </Form.Item>
                        </div>
                      )}

                      <div
                        style={{
                          gridColumn: '1 / -1',
                          display: 'flex',
                          flexWrap: 'wrap',
                          alignItems: 'center',
                          gap: 14,
                          marginBottom: 10,
                        }}
                      >
                        <Form.Item name="port_mode" label="服务端口形态" style={{ marginBottom: 0 }}>
                          <Radio.Group
                            size="small"
                            optionType="button"
                            buttonStyle="solid"
                            options={[
                              { value: 'http', label: '监听服务端口' },
                              { value: 'worker', label: '无端口后台 Worker' },
                            ]}
                          />
                        </Form.Item>
                        {portMode !== 'worker' && (
                          <Space size={12} align="center" style={{ marginTop: 22 }} wrap>
                            <Form.Item name="service_port" noStyle>
                              <InputNumber
                                aria-label="服务监听端口"
                                min={1}
                                max={65535}
                                precision={0}
                                addonBefore="Port"
                                style={{ width: 150 }}
                              />
                            </Form.Item>
                            <Form.Item name="create_service" valuePropName="checked" noStyle>
                              <Checkbox>同步生成 service.yaml</Checkbox>
                            </Form.Item>
                          </Space>
                        )}
                      </div>
                      {portMode !== 'worker' && createService !== false && (
                        <div
                          style={{
                            gridColumn: '1 / -1',
                            display: 'grid',
                            gridTemplateColumns: 'minmax(0, 1.4fr) minmax(0, 1fr)',
                            gap: 10,
                            marginBottom: 8,
                          }}
                        >
                          <Form.Item
                            name="ingress_host"
                            label="Ingress 域名（可选）"
                            style={itemStyle}
                            extra="填写后同步生成 ingress.yaml，留空则不创建外部路由"
                          >
                            <Input placeholder="如 api.example.com（可选）" />
                          </Form.Item>
                          <Form.Item
                            name="ingress_class"
                            label="IngressClass（可选）"
                            style={itemStyle}
                            extra="如 nginx / traefik，留空使用集群默认"
                          >
                            <Input placeholder="如 nginx（可选）" />
                          </Form.Item>
                        </div>
                      )}
                    </>
                  )}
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
                    type={
                      isHostEnv || registryType === 'dockerhub' || Boolean(form.getFieldValue('registry_project'))
                        ? 'success'
                        : 'info'
                    }
                    showIcon
                    style={{ marginBottom: 14 }}
                    message={
                      isHostEnv || registryType === 'dockerhub' || Boolean(form.getFieldValue('registry_project'))
                        ? `已自动带入环境「${environmentName}」的默认镜像仓库配置，如无需调整可直接点击下一步`
                        : `已自动带入环境「${environmentName}」的默认镜像仓库凭证，请继续选择或填写项目名称`
                    }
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
                  namespace={namespaceValue}
                  isNewNamespace={isNewNamespace}
                  gitRepo={form.getFieldValue('git_repo')}
                  imageAddress={imageAddress}
                  dockerfileSummary={dockerfileSummary}
                  resourceSummary={
                    !isHostEnv
                      ? cpuRequest?.trim() || memoryRequest?.trim() || cpuLimit?.trim() || memoryLimit?.trim()
                        ? `${cpuRequest?.trim() || '不限'} / ${memoryRequest?.trim() || '不限'} ~ ${cpuLimit?.trim() || '不限'} / ${memoryLimit?.trim() || '不限'}`
                        : '不限制（未配置 Request / Limit）'
                      : undefined
                  }
                  serviceSummary={
                    !isHostEnv
                      ? portMode === 'worker'
                        ? '无端口后台 Worker（0）'
                        : `端口 ${servicePort ?? 8080}${
                            createService !== false
                              ? `（同步生成 service.yaml${
                                  ingressHost?.trim()
                                    ? ` · Ingress: ${ingressHost.trim()}${
                                        ingressClass?.trim() ? ` [${ingressClass.trim()}]` : ''
                                      }`
                                    : ''
                                }）`
                              : '（仅容器端口）'
                          }`
                      : undefined
                  }
                  createService={!isHostEnv && portMode !== 'worker' && createService !== false}
                  createIngress={Boolean(
                    !isHostEnv && portMode !== 'worker' && createService !== false && ingressHost?.trim(),
                  )}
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
                  createService={!isHostEnv && portMode !== 'worker' && createService !== false}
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
                      : allowCreateNamespace
                        ? '应用名称创建后不可修改；支持选择已有命名空间或直接输入新 Namespace（首次部署自动创建）'
                        : '应用名称创建后不可修改，当前环境仅允许选择已有命名空间'}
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
                      : '在 GitOps 配置仓生成原生 envs/<环境>/<应用>/{deployment.yaml, kustomization.yaml}'}
                  </li>
                  <li>
                    {isHostEnv
                      ? '发布时经 SSH 直连目标主机执行 docker run / compose 部署'
                      : '应用出现在列表，状态为「未部署」直到首次发布'}
                  </li>
                  <li>构建配置与 Kustomize 清单按环境独立隔离，零全局模板耦合</li>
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
