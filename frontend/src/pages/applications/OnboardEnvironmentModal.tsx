import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Alert,
  Button,
  Checkbox,
  Form,
  Input,
  InputNumber,
  Modal,
  Radio,
  Segmented,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { bindApplicationEnvironment, preflightEnvironmentOnboard } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import type {
  Application,
  BindEnvironmentPayload,
  EnvironmentOnboardPreflight,
  ExistingClusterWorkload,
} from '../../types/application'
import type { Environment } from '../../types/environment'
import { isValidRFC1123Label } from '../../utils/applicationBinding'

interface OnboardEnvironmentModalProps {
  open: boolean
  app: Application
  targetEnv: Environment | null
  boundEnvs?: Array<{ id: string; name: string }>
  environments?: Environment[]
  canBind: boolean
  onClose: () => void
  onBound: (envId: string) => void
  onSwitchExistingEnv: (envId: string) => void
}

function normalizeWorkloads(preflight?: EnvironmentOnboardPreflight): ExistingClusterWorkload[] {
  if (!preflight) return []
  if (preflight.existing_workloads && preflight.existing_workloads.length > 0) {
    return preflight.existing_workloads
  }
  const legacy = preflight.conflict_deployments ?? preflight.existing_deployments ?? []
  return legacy.map((d) => ({
    name: d.name,
    namespace: d.namespace,
    kind: 'Deployment',
    images: d.image ? [d.image] : [],
    containers: [d.name],
    replicas: d.replicas,
    ready_replicas: d.ready_replicas,
    hpa_managed: false,
    has_service: false,
    has_ingress: false,
    plaintext_sensitive_env: [],
    managed: d.already_managed,
  }))
}

export default function OnboardEnvironmentModal({
  open,
  app,
  targetEnv,
  boundEnvs = [],
  environments = [],
  canBind,
  onClose,
  onBound,
  onSwitchExistingEnv,
}: OnboardEnvironmentModalProps) {
  const queryClient = useQueryClient()
  const [mode, setMode] = useState<'init' | 'adopt'>('init')
  const [recommendedAdopt, setRecommendedAdopt] = useState(false)
  const [namespace, setNamespace] = useState<string>('')
  const [nsSearch, setNsSearch] = useState('')
  const [initStrategy, setInitStrategy] = useState<'clone' | 'blank'>('blank')
  const [cloneFromEnvId, setCloneFromEnvId] = useState<string>('')
  const [portMode, setPortMode] = useState<'http' | 'worker'>('http')
  const [servicePort, setServicePort] = useState<number>(8080)
  const [createService, setCreateService] = useState<boolean>(true)
  const [ingressHost, setIngressHost] = useState<string>('')
  const [ingressClass, setIngressClass] = useState<string>('')
  const [selectedWorkloadKey, setSelectedWorkloadKey] = useState<string>('')
  const [targetContainer, setTargetContainer] = useState<string>('')
  const [includeServices, setIncludeServices] = useState<boolean>(false)
  const [includeIngresses, setIncludeIngresses] = useState<boolean>(false)
  const [workloadKeyword, setWorkloadKeyword] = useState<string>('')
  const [workloadNsFilter, setWorkloadNsFilter] = useState<string | undefined>(undefined)
  const [onlyUnmanaged, setOnlyUnmanaged] = useState<boolean>(true)
  const [workloadPage, setWorkloadPage] = useState<number>(1)

  const preflightQuery = useQuery({
    queryKey: ['application-env-preflight', app.id, targetEnv?.id ?? ''],
    queryFn: () => preflightEnvironmentOnboard(app.id, targetEnv!.id),
    enabled: open && !!targetEnv,
    retry: false,
    refetchOnWindowFocus: false,
    staleTime: 0,
  })

  const preflight = preflightQuery.data
  const isHostEnv = targetEnv?.env_type === 'host'
  const allowCreateNamespace =
    (preflight?.allow_create_namespace ?? targetEnv?.allow_create_namespace) !== false

  const existingWorkloads = useMemo(() => normalizeWorkloads(preflight), [preflight])

  // 按与当前应用的匹配度排序：同名未纳管 → 相似名称未纳管 → 其他未纳管 → 已纳管
  const sortedWorkloads = useMemo(() => {
    const appLower = app.name.toLowerCase()
    const score = (w: ExistingClusterWorkload): number => {
      const wLower = w.name.toLowerCase()
      if (!w.managed && w.name === app.name) return 0
      if (!w.managed && (wLower.includes(appLower) || appLower.includes(wLower))) return 1
      if (!w.managed) return 2
      if (w.name === app.name) return 3
      return 4
    }
    return [...existingWorkloads].sort((a, b) => {
      const diff = score(a) - score(b)
      if (diff !== 0) return diff
      if (a.namespace !== b.namespace) return a.namespace.localeCompare(b.namespace)
      return a.name.localeCompare(b.name)
    })
  }, [existingWorkloads, app.name])

  const unmanagedWorkloads = useMemo(
    () => sortedWorkloads.filter((w) => !w.managed),
    [sortedWorkloads],
  )

  const workloadNamespaceOptions = useMemo(() => {
    const set = new Set<string>()
    for (const w of sortedWorkloads) {
      if (w.namespace) set.add(w.namespace)
    }
    return [...set].sort().map((ns) => ({ label: ns, value: ns }))
  }, [sortedWorkloads])

  const filteredWorkloads = useMemo(() => {
    const kw = workloadKeyword.trim().toLowerCase()
    return sortedWorkloads.filter((w) => {
      if (onlyUnmanaged && w.managed) return false
      if (workloadNsFilter && w.namespace !== workloadNsFilter) return false
      if (!kw) return true
      return (
        w.name.toLowerCase().includes(kw) ||
        w.namespace.toLowerCase().includes(kw) ||
        w.images.some((img) => img.toLowerCase().includes(kw))
      )
    })
  }, [sortedWorkloads, onlyUnmanaged, workloadNsFilter, workloadKeyword])

  // 计算可克隆的已绑定 K8s 环境（默认推荐 targetEnv.promote_from_env_id 或最近一个上游环境如 uat）
  const cloneCandidates = useMemo(() => {
    const envMap = new Map(environments.map((e) => [e.id, e]))
    const list = boundEnvs.filter((b) => {
      if (b.id === targetEnv?.id) return false
      const meta = envMap.get(b.id)
      return (meta?.env_type ?? 'gitops') !== 'host'
    })
    return list.sort((a, b) => {
      const sa = envMap.get(a.id)?.sort_order ?? 0
      const sb = envMap.get(b.id)?.sort_order ?? 0
      return sb - sa
    })
  }, [boundEnvs, environments, targetEnv?.id])

  useEffect(() => {
    if (!open || preflightQuery.isFetching || !preflight) {
      return
    }
    setNsSearch('')
    const defaultNs =
      preflight.suggested_namespace || targetEnv?.default_namespace || app.name || ''
    setNamespace(defaultNs)

    // 默认克隆推荐：若有已绑定上游环境，优先选 targetEnv.promote_from_env_id，否则选排序最高的已绑定环境
    const preferredClone =
      (targetEnv?.promote_from_env_id &&
        cloneCandidates.find((c) => c.id === targetEnv.promote_from_env_id)?.id) ||
      cloneCandidates[0]?.id ||
      ''
    setCloneFromEnvId(preferredClone)
    setInitStrategy(preferredClone ? 'clone' : 'blank')
    setPortMode('http')
    setServicePort(8080)
    setCreateService(true)
    setIngressHost('')
    setIngressClass('')

    // 智能探测同名或相似未纳管负载 → 自动推荐场景 B（0 重启原地收编）并置顶选中
    setWorkloadKeyword('')
    setWorkloadNsFilter(undefined)
    setOnlyUnmanaged(true)
    setWorkloadPage(1)
    const sameNameWorkload = unmanagedWorkloads.find((w) => w.name === app.name)
    const firstUnmanaged = sameNameWorkload ?? unmanagedWorkloads[0]
    if (sameNameWorkload || preflight.status === 'existing_workload') {
      setMode('adopt')
      setRecommendedAdopt(true)
    } else {
      setMode('init')
      setRecommendedAdopt(false)
    }
    if (firstUnmanaged) {
      setSelectedWorkloadKey(`${firstUnmanaged.namespace}/${firstUnmanaged.name}`)
      const defaultContainer =
        firstUnmanaged.containers.find((c) => c === app.name) ??
        (firstUnmanaged.containers.length === 1 ? firstUnmanaged.containers[0] : firstUnmanaged.containers[0] ?? '')
      setTargetContainer(defaultContainer)
      setIncludeServices(false)
      setIncludeIngresses(false)
    } else {
      setSelectedWorkloadKey('')
      setTargetContainer('')
      setIncludeServices(false)
      setIncludeIngresses(false)
    }
  }, [open, preflight, preflightQuery.isFetching, targetEnv, app.name, cloneCandidates, unmanagedWorkloads])

  const selectedWorkload = useMemo(
    () => existingWorkloads.find((w) => `${w.namespace}/${w.name}` === selectedWorkloadKey),
    [existingWorkloads, selectedWorkloadKey],
  )

  const handleSelectWorkload = (w: ExistingClusterWorkload) => {
    if (w.managed) return
    setSelectedWorkloadKey(`${w.namespace}/${w.name}`)
    const defaultContainer =
      w.containers.find((c) => c === app.name) ?? (w.containers[0] ?? '')
    setTargetContainer(defaultContainer)
    setIncludeServices(false)
    setIncludeIngresses(false)
  }

  const namespaceOptions = useMemo(() => {
    const existing = (preflight?.namespaces ?? []).map((ns) => ({ label: ns, value: ns }))
    const trimmed = nsSearch.trim()
    if (
      allowCreateNamespace &&
      trimmed &&
      !(preflight?.namespaces ?? []).includes(trimmed)
    ) {
      return [
        { value: trimmed, label: `${trimmed}（新建 Namespace · 首次部署自动创建）` },
        ...existing,
      ]
    }
    return existing
  }, [preflight?.namespaces, nsSearch, allowCreateNamespace])

  const isNewNamespace = Boolean(
    !isHostEnv &&
      mode === 'init' &&
      allowCreateNamespace &&
      namespace &&
      isValidRFC1123Label(namespace) &&
      !(preflight?.namespaces ?? []).includes(namespace),
  )

  const buildPayload = (): BindEnvironmentPayload => {
    if (isHostEnv) {
      return {
        environment_id: targetEnv!.id,
        namespace: '',
      }
    }
    if (mode === 'adopt' && selectedWorkload) {
      return {
        environment_id: targetEnv!.id,
        namespace: selectedWorkload.namespace,
        mode: 'adopt',
        workload_name: selectedWorkload.name,
        workload_kind: selectedWorkload.kind || 'Deployment',
        target_container: targetContainer || selectedWorkload.containers[0] || selectedWorkload.name,
        include_services: includeServices,
        include_ingresses: includeIngresses,
      }
    }
    const isClone = initStrategy === 'clone' && !!cloneFromEnvId
    const resolvedPort = portMode === 'worker' ? 0 : servicePort
    return {
      environment_id: targetEnv!.id,
      namespace: namespace.trim(),
      mode: 'init',
      ...(isClone
        ? { clone_from_env_id: cloneFromEnvId }
        : {
            service_port: resolvedPort,
            create_service: portMode === 'worker' ? false : createService,
            ...(portMode !== 'worker' && createService && ingressHost.trim()
              ? {
                  ingress_host: ingressHost.trim(),
                  ...(ingressClass.trim() ? { ingress_class: ingressClass.trim() } : {}),
                }
              : {}),
          }),
    }
  }

  const bindMutation = useMutation({
    mutationFn: () => bindApplicationEnvironment(app.id, buildPayload()),
    onSuccess: async () => {
      message.success(
        isHostEnv
          ? `已接入 Docker 主机环境 ${targetEnv?.name ?? ''} 并初始化 DAG 流水线`
          : mode === 'adopt'
            ? `已 0 重启原地收编环境 ${targetEnv?.name ?? ''} 存量负载并生成 Kustomize 清单`
            : `已接入环境 ${targetEnv?.name ?? ''} 并初始化 envs/${targetEnv?.name ?? ''}/${app.name}/ 配置`,
      )
      if (targetEnv) {
        onBound(targetEnv.id)
      }
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['application', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-values'] }),
        queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['pipeline', app.id] }),
      ])
    },
  })

  useEffect(() => {
    if (open) {
      bindMutation.reset()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, targetEnv?.id])

  const handleClose = () => {
    if (bindMutation.isPending) return
    onClose()
  }

  const initValid =
    isValidRFC1123Label(namespace) &&
    (allowCreateNamespace || (preflight?.namespaces ?? []).includes(namespace.trim()))
  const adoptValid =
    !!selectedWorkload &&
    !selectedWorkload.managed &&
    (selectedWorkload.containers.length <= 1 || !!targetContainer)

  const canConfirmBind =
    canBind && (isHostEnv ? true : mode === 'adopt' ? adoptValid : initValid)

  const workloadColumns: ColumnsType<ExistingClusterWorkload> = [
    {
      title: '工作负载 / 命名空间',
      key: 'name',
      width: 220,
      render: (_, r) => {
        const isExact = r.name === app.name
        const isSimilar =
          !isExact &&
          (r.name.toLowerCase().includes(app.name.toLowerCase()) ||
            app.name.toLowerCase().includes(r.name.toLowerCase()))
        return (
          <div>
            <Space size={4} wrap>
              <Typography.Text strong>{r.name}</Typography.Text>
              {isExact ? (
                <Tag color="green" style={{ marginInlineEnd: 0 }}>
                  同名精准匹配
                </Tag>
              ) : isSimilar ? (
                <Tag color="cyan" style={{ marginInlineEnd: 0 }}>
                  相似名称
                </Tag>
              ) : (
                <Tag style={{ marginInlineEnd: 0 }}>异名</Tag>
              )}
            </Space>
            <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)' }}>ns: {r.namespace}</div>
          </div>
        )
      },
    },
    {
      title: '当前镜像',
      key: 'images',
      ellipsis: true,
      render: (_, r) => <Typography.Text code>{r.images[0] || '-'}</Typography.Text>,
    },
    {
      title: '副本 / 特性',
      key: 'replicas',
      width: 150,
      render: (_, r) => (
        <Space size={4} wrap>
          <span>{r.ready_replicas !== undefined ? `${r.ready_replicas}/${r.replicas}` : r.replicas}</span>
          {r.hpa_managed && <Tag color="processing">HPA 免管</Tag>}
          {r.has_service && <Tag>Svc</Tag>}
          {r.has_ingress && <Tag>Ing</Tag>}
        </Space>
      ),
    },
    {
      title: '状态',
      dataIndex: 'managed',
      key: 'managed',
      width: 100,
      render: (managed: boolean) =>
        managed ? <Tag color="blue">已纳管</Tag> : <Tag color="orange">可收编</Tag>,
    },
  ]

  const renderFooter = () => {
    if (
      !targetEnv ||
      preflightQuery.isLoading ||
      preflightQuery.isFetching ||
      preflightQuery.isError ||
      !preflight
    ) {
      return [
        <Button key="close" onClick={handleClose}>
          关闭
        </Button>,
      ]
    }
    if (preflight.status === 'already_bound') {
      return [
        <Button key="close" onClick={handleClose}>
          关闭
        </Button>,
        <Button
          key="switch"
          type="primary"
          onClick={() => {
            onSwitchExistingEnv(targetEnv.id)
            onClose()
          }}
        >
          切换到该环境
        </Button>,
      ]
    }
    if (preflight.status === 'takeover_locked') {
      return [
        <Button key="close" onClick={handleClose}>
          知道了
        </Button>,
      ]
    }
    return [
      <Button key="cancel" disabled={bindMutation.isPending} onClick={handleClose}>
        取消
      </Button>,
      <Button
        key="bind"
        type="primary"
        loading={bindMutation.isPending}
        disabled={!canConfirmBind}
        onClick={() => bindMutation.mutate()}
      >
        {isHostEnv
          ? '确认接入主机环境'
          : mode === 'adopt'
            ? '确认 0 重启原地收编'
            : '确认接入并初始化配置'}
      </Button>,
    ]
  }

  return (
    <Modal
      title={
        targetEnv
          ? `接入新环境：${targetEnv.name}${isHostEnv ? '（Docker 主机）' : '（K8s 集群）'}`
          : '接入新环境'
      }
      open={open}
      onCancel={handleClose}
      footer={renderFooter()}
      width={680}
      destroyOnHidden
      maskClosable={!bindMutation.isPending}
      closable={!bindMutation.isPending}
    >
      {preflightQuery.isLoading || preflightQuery.isFetching ? (
        <Space direction="vertical" style={{ width: '100%' }} size={12}>
          <Typography.Text type="secondary">
            {isHostEnv
              ? '正在校验 Docker 主机环境接入状态...'
              : '正在探测目标集群存量工作负载与可用命名空间...'}
          </Typography.Text>
          <Skeleton active paragraph={{ rows: 3 }} title={false} />
        </Space>
      ) : preflightQuery.isError ? (
        <Alert
          type="error"
          showIcon
          message="环境接入预检失败"
          description={extractErrorMessage(preflightQuery.error)}
          action={
            <Button size="small" onClick={() => void preflightQuery.refetch()}>
              重试
            </Button>
          }
        />
      ) : preflight?.status === 'takeover_locked' ? (
        <Alert
          type="warning"
          showIcon
          message="当前暂不可接入新环境"
          description={preflight.reason}
        />
      ) : preflight?.status === 'already_bound' ? (
        <Alert
          type="info"
          showIcon
          message="该环境已完成接入"
          description={preflight.reason}
        />
      ) : preflight ? (
        <Space direction="vertical" style={{ width: '100%' }} size={14}>
          {isHostEnv ? (
            <Alert
              type="success"
              showIcon
              message="Docker 主机环境就绪，可直接接入"
              description={`确认后将为应用「${app.name}」在环境「${targetEnv?.name ?? ''}」自动初始化标准 3 节点流水线（git_clone → buildkit → ssh_deploy，无需 K8s 命名空间与 GitOps 仓库），接入后即可在「部署配置」选择主机并一键发起部署。`}
            />
          ) : (
            <>
              <Segmented
                block
                value={mode}
                onChange={(val) => setMode(val as 'init' | 'adopt')}
                options={[
                  {
                    value: 'init',
                    label: '场景 A：无存量全新初始化',
                  },
                  {
                    value: 'adopt',
                    label: `场景 B：收编集群存量负载${unmanagedWorkloads.length > 0 ? `（${unmanagedWorkloads.length}）` : ''}`,
                  },
                ]}
              />

              {recommendedAdopt && mode === 'adopt' && (
                <Alert
                  type="info"
                  showIcon
                  message="检测到目标集群存在未纳管存量负载，已智能推荐「场景 B：0 重启原地收编」"
                  description="直接清洗存量 Deployment 为原生 deployment.yaml + kustomization.yaml，不注入 restartedAt、不改 Pod 模板标签，首同步现网 Pod 100% 零重启，无需跳出到全局导入台。"
                />
              )}

              {mode === 'init' ? (
                <>
                  <Alert
                    type="success"
                    showIcon
                    message="全新初始化原生 Kustomize 环境配置"
                    description={`确认后将在 GitOps 配置仓生成 envs/${targetEnv?.name ?? ''}/${app.name}/{deployment.yaml, kustomization.yaml} 并登记环境绑定。`}
                  />
                  <Form layout="vertical">
                    <Form.Item
                      label="目标 K8s 命名空间"
                      required
                      help={
                        isNewNamespace ? (
                          <Tag color="cyan" style={{ marginTop: 4 }}>
                            首次部署将自动创建该 Namespace（{namespace}）
                          </Tag>
                        ) : allowCreateNamespace ? (
                          '支持选择已有命名空间，或直接输入符合 RFC1123 的新 Namespace 名称（首次部署自动创建）'
                        ) : (preflight.namespaces ?? []).length === 0 ? (
                          '目标集群暂无可用命名空间，请先在集群中创建。'
                        ) : (
                          '首次部署时将在此命名空间创建工作负载，与现有环境相互隔离。'
                        )
                      }
                    >
                      <Select
                        showSearch
                        optionFilterProp="label"
                        placeholder={
                          allowCreateNamespace
                            ? '选择已有命名空间，或输入新 Namespace 名称'
                            : '请选择命名空间'
                        }
                        value={namespace || undefined}
                        onSearch={setNsSearch}
                        onChange={(v) => {
                          setNamespace(v)
                          setNsSearch('')
                        }}
                        onBlur={() => {
                          const trimmed = nsSearch.trim()
                          if (allowCreateNamespace && trimmed && isValidRFC1123Label(trimmed)) {
                            setNamespace(trimmed)
                            setNsSearch('')
                          }
                        }}
                        disabled={bindMutation.isPending || !canBind}
                        options={namespaceOptions}
                      />
                    </Form.Item>

                    <Form.Item label="初始化基线配置来源" style={{ marginBottom: 8 }}>
                      <Radio.Group
                        value={initStrategy}
                        onChange={(e) => setInitStrategy(e.target.value)}
                        style={{ display: 'flex', flexDirection: 'column', gap: 8 }}
                      >
                        {cloneCandidates.length > 0 && (
                          <Radio value="clone">
                            从当前应用已有环境克隆基线配置（推荐：继承端口、探针、配额与环境变量键骨架）
                          </Radio>
                        )}
                        <Radio value="blank">空白标准配置初始化（自定义端口与 Service 暴露）</Radio>
                      </Radio.Group>
                    </Form.Item>

                    {initStrategy === 'clone' && cloneCandidates.length > 0 ? (
                      <Form.Item label="克隆来源环境" style={{ marginBottom: 0 }}>
                        <Select
                          value={cloneFromEnvId || undefined}
                          onChange={setCloneFromEnvId}
                          options={cloneCandidates.map((c, idx) => ({
                            value: c.id,
                            label: `${c.name}${idx === 0 ? '（推荐上游环境）' : ''}`,
                          }))}
                        />
                      </Form.Item>
                    ) : (
                      <div
                        style={{
                          padding: '10px 12px',
                          borderRadius: 8,
                          border: '1px solid var(--ud-border)',
                          background: 'var(--ud-bg-faint)',
                          display: 'flex',
                          flexWrap: 'wrap',
                          alignItems: 'center',
                          gap: 14,
                        }}
                      >
                        <Radio.Group
                          size="small"
                          optionType="button"
                          buttonStyle="solid"
                          value={portMode}
                          onChange={(e) => setPortMode(e.target.value)}
                          options={[
                            { value: 'http', label: '监听服务端口' },
                            { value: 'worker', label: '无端口后台 Worker' },
                          ]}
                        />
                        {portMode === 'http' && (
                          <Space size={12} wrap>
                            <InputNumber
                              size="small"
                              min={1}
                              max={65535}
                              precision={0}
                              addonBefore="Port"
                              value={servicePort}
                              onChange={(v) => setServicePort(Number(v) || 8080)}
                              style={{ width: 140 }}
                            />
                            <Checkbox
                              checked={createService}
                              onChange={(e) => setCreateService(e.target.checked)}
                            >
                              同步生成 service.yaml
                            </Checkbox>
                          </Space>
                        )}
                        {portMode === 'http' && createService && (
                          <div
                            style={{
                              width: '100%',
                              display: 'grid',
                              gridTemplateColumns: 'minmax(0, 1.4fr) minmax(0, 1fr)',
                              gap: 8,
                            }}
                          >
                            <Input
                              size="small"
                              aria-label="Ingress 域名"
                              value={ingressHost}
                              onChange={(e) => setIngressHost(e.target.value)}
                              placeholder="Ingress 域名（可选，如 api.example.com）"
                            />
                            <Input
                              size="small"
                              aria-label="IngressClass"
                              value={ingressClass}
                              onChange={(e) => setIngressClass(e.target.value)}
                              placeholder="IngressClass（可选，如 nginx）"
                            />
                          </div>
                        )}
                      </div>
                    )}
                  </Form>
                </>
              ) : existingWorkloads.length === 0 ? (
                <Alert
                  type="info"
                  showIcon
                  message="目标集群未探测到可收编的存量 Deployment"
                  description="您可切换至「场景 A：无存量全新初始化」创建标准 Kustomize 部署配置。"
                />
              ) : (
                <Space direction="vertical" style={{ width: '100%' }} size={12}>
                  <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
                    同名与相似未纳管 Deployment 已自动置顶，也可筛选绑定其他异名负载（将写入 <Typography.Text code>workload_name</Typography.Text>）：
                  </Typography.Text>
                  <div
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      justifyContent: 'space-between',
                      flexWrap: 'wrap',
                      gap: 8,
                    }}
                  >
                    <Space size={8} wrap>
                      <Input.Search
                        allowClear
                        size="small"
                        style={{ width: 220 }}
                        placeholder="搜索工作负载名 / 镜像..."
                        value={workloadKeyword}
                        onChange={(e) => {
                          setWorkloadKeyword(e.target.value)
                          setWorkloadPage(1)
                        }}
                      />
                      <Select
                        allowClear
                        size="small"
                        style={{ width: 150 }}
                        placeholder="按命名空间筛选"
                        value={workloadNsFilter}
                        onChange={(v) => {
                          setWorkloadNsFilter(v)
                          setWorkloadPage(1)
                        }}
                        options={workloadNamespaceOptions}
                      />
                      <Checkbox
                        checked={onlyUnmanaged}
                        onChange={(e) => {
                          setOnlyUnmanaged(e.target.checked)
                          setWorkloadPage(1)
                        }}
                      >
                        仅看未纳管
                      </Checkbox>
                    </Space>
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      当前显示 {filteredWorkloads.length} / 共 {existingWorkloads.length} 项
                    </Typography.Text>
                  </div>
                  <Table<ExistingClusterWorkload>
                    size="small"
                    pagination={{
                      current: workloadPage,
                      pageSize: 5,
                      hideOnSinglePage: true,
                      onChange: (p) => setWorkloadPage(p),
                    }}
                    rowKey={(r) => `${r.namespace}/${r.name}`}
                    columns={workloadColumns}
                    dataSource={filteredWorkloads}
                    rowSelection={{
                      type: 'radio',
                      selectedRowKeys: selectedWorkloadKey ? [selectedWorkloadKey] : [],
                      onChange: (keys) => {
                        const key = String(keys[0] ?? '')
                        const found = existingWorkloads.find((w) => `${w.namespace}/${w.name}` === key)
                        if (found) handleSelectWorkload(found)
                      },
                      getCheckboxProps: (r) => ({ disabled: r.managed }),
                    }}
                    onRow={(r) => ({
                      onClick: () => handleSelectWorkload(r),
                      style: { cursor: r.managed ? 'not-allowed' : 'pointer' },
                    })}
                  />

                  {selectedWorkload && (
                    <div
                      style={{
                        padding: '12px 14px',
                        borderRadius: 8,
                        border: '1px solid var(--ud-border)',
                        background: 'var(--ud-bg-faint)',
                        display: 'flex',
                        flexDirection: 'column',
                        gap: 10,
                      }}
                    >
                      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
                        <Typography.Text strong style={{ fontSize: 13 }}>
                          收编目标：{selectedWorkload.namespace} / {selectedWorkload.name}
                        </Typography.Text>
                        <Tag color="green">首同步 0 Pod 重启</Tag>
                      </div>

                      {selectedWorkload.hpa_managed && (
                        <Alert
                          type="info"
                          showIcon
                          message="HPA 副本动态托管兼容（hpa_managed）"
                          description="已检测到关联 HPA：平台将自动省略固定 replicas 补丁并向 ArgoCD 注入 /spec/replicas ignoreDifferences，绝不与 HPA 抢夺副本数。"
                        />
                      )}

                      {(selectedWorkload.plaintext_sensitive_env?.length ?? 0) > 0 && (
                        <Alert
                          type="warning"
                          showIcon
                          message="检测到疑似明文敏感环境变量告警"
                          description={`涉及变量：${selectedWorkload.plaintext_sensitive_env!.join('、')}。建议收编后尽快改为平台加密 Secret 引用，避免明文凭证长期留存仓库。`}
                        />
                      )}

                      <div>
                        <Typography.Text style={{ fontSize: 12.5, display: 'block', marginBottom: 4 }}>
                          目标主容器（<Typography.Text code>target_container</Typography.Text>
                          {selectedWorkload.containers.length > 1 ? ' · 多容器必选' : ''}）
                        </Typography.Text>
                        <Select
                          style={{ width: '100%' }}
                          placeholder="选择日常发布镜像的目标主容器"
                          value={targetContainer || undefined}
                          onChange={setTargetContainer}
                          options={selectedWorkload.containers.map((c, idx) => ({
                            value: c,
                            label: `${c}${selectedWorkload.images[idx] ? `（${selectedWorkload.images[idx]}）` : ''}`,
                          }))}
                        />
                      </div>

                      <div>
                        <Space size={16} wrap>
                          <Checkbox
                            checked={includeServices}
                            disabled={!selectedWorkload.has_service}
                            onChange={(e) => setIncludeServices(e.target.checked)}
                          >
                            同步导入伴生 Service{!selectedWorkload.has_service ? '（未探测到）' : ''}
                          </Checkbox>
                          <Checkbox
                            checked={includeIngresses}
                            disabled={!selectedWorkload.has_ingress}
                            onChange={(e) => setIncludeIngresses(e.target.checked)}
                          >
                            同步导入伴生 Ingress{!selectedWorkload.has_ingress ? '（未探测到）' : ''}
                          </Checkbox>
                        </Space>
                        <Typography.Text type="secondary" style={{ fontSize: 11.5, display: 'block', marginTop: 4 }}>
                          默认仅收编工作负载以降低对现网路由/共享网关的影响；可按需勾选，也可后续在「部署清单 (YAML)」页安全补录。
                        </Typography.Text>
                      </div>
                    </div>
                  )}
                </Space>
              )}
            </>
          )}
          {!canBind && (
            <Typography.Text type="secondary">
              仅具备应用编辑权限的应用负责人（owner）或管理员可执行环境接入。
            </Typography.Text>
          )}
          {bindMutation.isError && (
            <Alert
              type="error"
              showIcon
              message="环境接入失败"
              description={extractErrorMessage(bindMutation.error)}
            />
          )}
        </Space>
      ) : null}
    </Modal>
  )
}
