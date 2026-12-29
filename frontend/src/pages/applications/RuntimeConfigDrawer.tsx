import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  DeleteOutlined,
  PlusOutlined,
  SafetyCertificateOutlined,
  SettingOutlined,
  WarningOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Col,
  Divider,
  Drawer,
  Input,
  InputNumber,
  Radio,
  Row,
  Skeleton,
  Space,
  Switch,
  Tag,
  Typography,
  message,
} from 'antd'
import {
  getApplicationValues,
  listApplicationMembers,
  saveDeploymentConfig,
} from '../../api/applications'
import type { ConfigChangeSaveResult } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm, isAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type {
  Application,
  ApplicationEnvPermissions,
  ApplicationGitOpsBinding,
  EnvVarSummary,
  ProbeSpec,
} from '../../types/application'
import type { Environment } from '../../types/environment'
import { resolveEnvActionPermission } from '../../utils/envPermissions'
import {
  isPlaintextSensitiveEnv,
  type ApplicationEnvironmentBinding,
} from '../../utils/applicationBinding'

interface RuntimeConfigDrawerProps {
  open: boolean
  app: Application
  environmentId?: string
  environmentName?: string
  env?: Environment
  binding?: ApplicationEnvironmentBinding
  envPermissions?: ApplicationEnvPermissions
  onClose: () => void
  onOpenYamlTab?: () => void
}

interface ContainerFormState {
  name: string
  cpu_request: string
  memory_request: string
  cpu_limit: string
  memory_limit: string
}

interface LiteralEnvItem {
  id: string
  name: string
  value: string
}

const QUOTA_PRESETS = [
  {
    label: '轻量（100m/256Mi ~ 500m/512Mi）',
    cpu_request: '100m',
    memory_request: '256Mi',
    cpu_limit: '500m',
    memory_limit: '512Mi',
  },
  {
    label: '标准（250m/512Mi ~ 1000m/1Gi）',
    cpu_request: '250m',
    memory_request: '512Mi',
    cpu_limit: '1000m',
    memory_limit: '1Gi',
  },
  {
    label: '大内存/Java（500m/1Gi ~ 2000m/4Gi）',
    cpu_request: '500m',
    memory_request: '1Gi',
    cpu_limit: '2000m',
    memory_limit: '4Gi',
  },
  {
    label: '不限制（清空配额）',
    cpu_request: '',
    memory_request: '',
    cpu_limit: '',
    memory_limit: '',
  },
] as const

export default function RuntimeConfigDrawer({
  open,
  app,
  environmentId,
  environmentName,
  env,
  binding,
  envPermissions,
  onClose,
  onOpenYamlTab,
}: RuntimeConfigDrawerProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)

  const [replicas, setReplicas] = useState<number>(1)
  const [containers, setContainers] = useState<ContainerFormState[]>([])
  const [sidecarContainers, setSidecarContainers] = useState<ContainerFormState[]>([])
  const [literalEnvs, setLiteralEnvs] = useState<LiteralEnvItem[]>([])
  const [baselineLiteralKeys, setBaselineLiteralKeys] = useState<string[]>([])
  const [refEnvs, setRefEnvs] = useState<EnvVarSummary[]>([])
  const [probe, setProbe] = useState<ProbeSpec>({
    enabled: false,
    type: 'http',
    path: '/healthz',
    port: 8080,
  })
  const [probeTouched, setProbeTouched] = useState(false)
  const [unsupportedProbeType, setUnsupportedProbeType] = useState<string | null>(null)
  const [description, setDescription] = useState('')
  const [pendingResult, setPendingResult] = useState<ConfigChangeSaveResult | null>(null)
  const initializedRef = useRef<string | null>(null)

  const valuesQuery = useQuery({
    queryKey: ['application-values', user?.id, app.id, environmentId ?? ''],
    queryFn: () => getApplicationValues(app.id, environmentId),
    enabled: open && !!environmentId,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const membersQuery = useQuery({
    queryKey: ['application-members', app.id, user?.id],
    queryFn: () => listApplicationMembers(app.id),
    enabled: open && !isAdminUser(user),
    retry: false,
  })

  const snapshot = valuesQuery.data
  const summary = snapshot?.manifest_summary
  const deployCfg = snapshot?.deployment_config

  const fallbackCanEdit =
    hasPerm(user, permissions, PERM.ApplicationsEdit) &&
    hasPerm(user, permissions, PERM.DeploymentsCreate) &&
    (isAdminUser(user) ||
      Boolean(membersQuery.data?.some((m) => m.user_id === user?.id && m.role === 'owner')))
  const editPerm = resolveEnvActionPermission(
    envPermissions,
    'edit_config',
    fallbackCanEdit,
    '当前账号无编辑运行配置权限，请联系管理员',
  )
  const permitted = editPerm.allowed

  const bindingMeta = binding as ApplicationGitOpsBinding | undefined
  const hpaManaged = Boolean(
    summary?.hpa_managed || deployCfg?.hpa_managed || bindingMeta?.hpa_managed,
  )
  const requiresApproval = Boolean(
    env?.is_production || env?.require_approval || snapshot?.requires_approval,
  )

  useEffect(() => {
    if (!open) {
      initializedRef.current = null
      setPendingResult(null)
      setDescription('')
      setProbeTouched(false)
      setUnsupportedProbeType(null)
      return
    }
    if (!snapshot || valuesQuery.isFetching) return
    const initKey = `${app.id}:${environmentId ?? ''}`
    if (initializedRef.current === initKey) return
    initializedRef.current = initKey
    setProbeTouched(false)

    const initReplicas = summary?.replicas ?? deployCfg?.replicas ?? app.default_replicas ?? 1
    setReplicas(initReplicas)

    const rawContainers =
      summary?.containers && summary.containers.length > 0
        ? summary.containers
        : deployCfg?.containers && deployCfg.containers.length > 0
          ? deployCfg.containers
          : [
              {
                name: bindingMeta?.target_container || app.name,
                cpu_request: app.cpu_request ?? '',
                memory_request: app.memory_request ?? '',
                cpu_limit: app.cpu_limit ?? '',
                memory_limit: app.memory_limit ?? '',
              },
            ]

    const targetName =
      summary?.containers?.find((c) => c.is_target)?.name ||
      summary?.target_container ||
      bindingMeta?.target_container
    const primaryRaw =
      (targetName ? rawContainers.find((c) => c.name === targetName) : undefined) ??
      rawContainers[0]
    const sidecarsRaw = rawContainers.filter((c) => c !== primaryRaw)

    setContainers(
      primaryRaw
        ? [
            {
              name: primaryRaw.name,
              cpu_request: primaryRaw.cpu_request ?? '',
              memory_request: primaryRaw.memory_request ?? '',
              cpu_limit: primaryRaw.cpu_limit ?? '',
              memory_limit: primaryRaw.memory_limit ?? '',
            },
          ]
        : [],
    )
    setSidecarContainers(
      sidecarsRaw.map((c) => ({
        name: c.name,
        cpu_request: c.cpu_request ?? '',
        memory_request: c.memory_request ?? '',
        cpu_limit: c.cpu_limit ?? '',
        memory_limit: c.memory_limit ?? '',
      })),
    )

    const targetSummaryContainer =
      summary?.containers?.find((c) => c.is_target) ??
      (targetName ? summary?.containers?.find((c) => c.name === targetName) : undefined) ??
      summary?.containers?.[0]
    const allEnvs: EnvVarSummary[] = targetSummaryContainer?.envs ?? deployCfg?.envs ?? []
    const refs = allEnvs.filter((e) => Boolean(e.ref_type))
    const literals = allEnvs.filter((e) => !e.ref_type)
    setRefEnvs(refs)
    setLiteralEnvs(
      literals.map((e, idx) => ({
        id: `env-${idx}-${e.name}`,
        name: e.name,
        value: e.value ?? '',
      })),
    )
    setBaselineLiteralKeys(literals.map((e) => e.name))

    const initProbe = summary?.readiness_probe ?? deployCfg?.readiness_probe
    if (initProbe) {
      const nonStandardProbe =
        Boolean(initProbe.enabled) &&
        ((Boolean(initProbe.type) && initProbe.type !== 'http' && initProbe.type !== 'tcp') ||
          !initProbe.port ||
          Number.isNaN(Number(initProbe.port)))
      if (nonStandardProbe) {
        setUnsupportedProbeType(initProbe.type || 'exec/custom')
        setProbe({
          enabled: true,
          type: 'http',
          path: initProbe.path || '/healthz',
          port: Number(initProbe.port) > 0 ? Number(initProbe.port) : 8080,
          initial_delay_seconds: initProbe.initial_delay_seconds,
          period_seconds: initProbe.period_seconds,
        })
      } else {
        setUnsupportedProbeType(null)
        setProbe({
          enabled: initProbe.enabled,
          type: initProbe.type === 'tcp' ? 'tcp' : 'http',
          path: initProbe.path || '/healthz',
          port: initProbe.port || 8080,
          initial_delay_seconds: initProbe.initial_delay_seconds,
          period_seconds: initProbe.period_seconds,
        })
      }
    } else {
      setUnsupportedProbeType(null)
      setProbe({ enabled: false, type: 'http', path: '/healthz', port: 8080 })
    }
  }, [open, snapshot, valuesQuery.isFetching, summary, deployCfg, app, bindingMeta?.target_container, environmentId])

  const sensitiveEnvNames = useMemo(
    () =>
      literalEnvs
        .filter((e) => e.name.trim() && isPlaintextSensitiveEnv(e.name, e.value))
        .map((e) => e.name.trim()),
    [literalEnvs],
  )

  const duplicateEnvNames = useMemo(() => {
    const counts = new Map<string, number>()
    for (const item of literalEnvs) {
      const k = item.name.trim()
      if (!k) continue
      counts.set(k, (counts.get(k) ?? 0) + 1)
    }
    return Array.from(counts.entries())
      .filter(([, count]) => count > 1)
      .map(([k]) => k)
  }, [literalEnvs])

  const saveMutation = useMutation({
    mutationFn: async () => {
      if (!snapshot) throw new Error('尚未加载当前环境配置基线')
      const currentKeys = new Set(literalEnvs.map((e) => e.name.trim()).filter(Boolean))
      const envPatches = [
        ...literalEnvs
          .filter((e) => e.name.trim())
          .map((e) => ({ name: e.name.trim(), value: e.value })),
        ...baselineLiteralKeys
          .filter((k) => !currentKeys.has(k))
          .map((k) => ({ name: k, delete: true })),
      ]

      return saveDeploymentConfig(
        app.id,
        {
          replicas: hpaManaged ? undefined : replicas,
          containers: containers.map((c) => ({
            name: c.name,
            cpu_request: c.cpu_request.trim(),
            memory_request: c.memory_request.trim(),
            cpu_limit: c.cpu_limit.trim(),
            memory_limit: c.memory_limit.trim(),
          })),
          envs: envPatches,
          replace_all_literal_envs: true,
          ...(probeTouched
            ? {
                readiness_probe: {
                  enabled: probe.enabled,
                  type: probe.type ?? 'http',
                  path:
                    (probe.type ?? 'http') === 'http'
                      ? probe.path?.trim() || '/healthz'
                      : undefined,
                  port: probe.enabled ? Number(probe.port || 8080) : undefined,
                  initial_delay_seconds: probe.initial_delay_seconds,
                  period_seconds: probe.period_seconds,
                },
              }
            : {}),
          last_commit_id: snapshot.last_commit_id,
          base_commit_sha: snapshot.last_commit_id,
          description: description.trim() || undefined,
        },
        environmentId,
      )
    },
    onSuccess: async (res) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['application', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-values'] }),
        queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['approvals'] }),
      ])
      if (res.pending_approval || (!res.commit_id && res.deployment_id)) {
        setPendingResult(res)
        message.success('配置变更审批单已提交，批准后将自动落库并同步集群')
        return
      }
      message.success(
        res.commit_id
          ? `运行配置已同步至 GitLab（Commit ${res.commit_id.slice(0, 8)}）`
          : '运行配置已保存',
      )
      onClose()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const envLabel = environmentName || env?.name || '当前环境'
  const kustomizeDir =
    snapshot?.kustomize_path || bindingMeta?.kustomize_path || `envs/${envLabel}/${app.name}`
  const workloadLabel = `${summary?.workload_kind || bindingMeta?.workload_kind || 'Deployment'}/${
    summary?.workload_name || bindingMeta?.workload_name || app.name
  }`

  const canSubmit =
    permitted &&
    !!snapshot &&
    !valuesQuery.isFetching &&
    sensitiveEnvNames.length === 0 &&
    duplicateEnvNames.length === 0

  return (
    <Drawer
      title={
        <Space wrap size={8}>
          <SettingOutlined />
          <span>环境运行配置 · {app.name}</span>
          <Tag color={env?.is_production ? 'red' : 'blue'}>
            {envLabel}
            {env?.is_production ? '（生产）' : ''}
          </Tag>
        </Space>
      }
      open={open}
      onClose={() => {
        if (!saveMutation.isPending) onClose()
      }}
      width="min(680px, 95vw)"
      destroyOnHidden
      footer={
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <div>
            {onOpenYamlTab && (
              <Button
                type="link"
                style={{ paddingLeft: 0 }}
                onClick={() => {
                  onClose()
                  onOpenYamlTab()
                }}
              >
                前往多文件 Kustomize YAML 面板 →
              </Button>
            )}
          </div>
          <Space>
            <Button disabled={saveMutation.isPending} onClick={onClose}>
              关闭
            </Button>
            {!pendingResult && (
              <Button
                type="primary"
                loading={saveMutation.isPending}
                disabled={!canSubmit}
                onClick={() => saveMutation.mutate()}
              >
                {requiresApproval ? '提交配置变更审批' : '保存并同步 GitLab'}
              </Button>
            )}
          </Space>
        </div>
      }
    >
      {valuesQuery.isLoading ? (
        <Skeleton active paragraph={{ rows: 8 }} />
      ) : valuesQuery.isError || !snapshot ? (
        <Alert
          type="error"
          showIcon
          message="读取当前环境运行配置失败"
          description={extractErrorMessage(valuesQuery.error)}
          action={
            <Button size="small" onClick={() => void valuesQuery.refetch()}>
              重试
            </Button>
          }
        />
      ) : (
        <Space direction="vertical" size={16} style={{ width: '100%' }}>
          {pendingResult && (
            <Alert
              type="success"
              showIcon
              message="配置变更审批单已生成（批准前不会修改 GitLab 线上基线）"
              description="审批人可在「待审批中心」查看 krusty 最终渲染态 K8s YAML Diff，批准瞬间将携带基线乐观锁原子写入 GitLab。"
              action={
                <Space direction="vertical" size={6}>
                  <Button
                    size="small"
                    type="primary"
                    onClick={() => {
                      onClose()
                      navigate('/deployments/pending-approvals')
                    }}
                  >
                    查看待审批单
                  </Button>
                  {pendingResult.deployment_id && (
                    <Button
                      size="small"
                      onClick={() => {
                        onClose()
                        navigate(`/deployments/${pendingResult.deployment_id}`)
                      }}
                    >
                      查看变更详情
                    </Button>
                  )}
                </Space>
              }
            />
          )}

          <div
            style={{
              padding: '10px 14px',
              borderRadius: 10,
              border: env?.is_production
                ? '1.5px solid var(--ud-error)'
                : '1px solid var(--ud-border)',
              background: env?.is_production
                ? 'color-mix(in srgb, var(--ud-error) 6%, transparent)'
                : 'var(--ud-bg-faint)',
              fontSize: 12.5,
            }}
          >
            <Space size={12} wrap>
              <span>
                配置目录：<Typography.Text code>{kustomizeDir}</Typography.Text>
              </span>
              <span>
                目标负载：<Typography.Text code>{workloadLabel}</Typography.Text>
              </span>
              {snapshot.last_commit_id && (
                <span>
                  基线版本：<Typography.Text code>{snapshot.last_commit_id.slice(0, 8)}</Typography.Text>
                </span>
              )}
            </Space>
          </div>

          {requiresApproval && !pendingResult && (
            <Alert
              type="warning"
              showIcon
              icon={<SafetyCertificateOutlined />}
              message={`环境「${envLabel}」已启用变更审批闭环`}
              description="您可正常编辑副本数、Request/Limit 配额、环境变量与探针。提交后将生成 Config-Change 审批单（含最终渲染态 YAML Diff），审批通过后立即生效。"
            />
          )}

          {!permitted && (
            <Alert
              type="info"
              showIcon
              message="当前为只读预览：仅具备应用编辑与部署权限的应用负责人（owner）或管理员可提交运行配置变更。"
            />
          )}

          {/* 1. 副本数 */}
          <div>
            <Divider plain orientation="left" style={{ margin: '0 0 12px' }}>
              1. 实例副本数（Replicas）
            </Divider>
            <Space align="center" size={12} wrap>
              <InputNumber
                aria-label="实例副本数"
                min={0}
                max={200}
                precision={0}
                value={replicas}
                disabled={!permitted || hpaManaged || saveMutation.isPending}
                onChange={(v) => setReplicas(Number(v ?? 0))}
                style={{ width: 140 }}
              />
              {hpaManaged ? (
                <Tag color="processing">由集群 HPA 动态接管</Tag>
              ) : replicas === 0 ? (
                <Tag>休眠停机态（0 副本）</Tag>
              ) : null}
            </Space>
            {hpaManaged && (
              <Typography.Text type="secondary" style={{ display: 'block', fontSize: 12, marginTop: 6 }}>
                当前工作负载关联集群 HorizontalPodAutoscaler，Kustomize 补丁自动省略固定 replicas 并免管 /spec/replicas。
              </Typography.Text>
            )}
          </div>

          {/* 2. 成对资源配额 Request / Limit */}
          <div>
            <Divider plain orientation="left" style={{ margin: '0 0 12px' }}>
              2. 容器资源配额（成对 Request / Limit）
            </Divider>
            {containers.map((container, idx) => (
              <div
                key={container.name}
                style={{
                  padding: '12px 14px',
                  borderRadius: 8,
                  border: '1px solid var(--ud-border)',
                  marginBottom: 10,
                }}
              >
                <div
                  style={{
                    display: 'flex',
                    justifyContent: 'space-between',
                    alignItems: 'center',
                    flexWrap: 'wrap',
                    gap: 8,
                    marginBottom: 10,
                  }}
                >
                  <Space size={6}>
                    <Typography.Text strong>容器：{container.name}</Typography.Text>
                    <Tag color="blue">目标主容器</Tag>
                  </Space>
                  {permitted && (
                    <Space size={[4, 4]} wrap>
                      {QUOTA_PRESETS.map((preset) => (
                        <Tag
                          key={preset.label}
                          style={{ cursor: 'pointer', marginInlineEnd: 0 }}
                          onClick={() => {
                            setContainers((prev) =>
                              prev.map((c, i) =>
                                i === idx
                                  ? {
                                      ...c,
                                      cpu_request: preset.cpu_request,
                                      memory_request: preset.memory_request,
                                      cpu_limit: preset.cpu_limit,
                                      memory_limit: preset.memory_limit,
                                    }
                                  : c,
                              ),
                            )
                          }}
                        >
                          {preset.label}
                        </Tag>
                      ))}
                    </Space>
                  )}
                </div>
                <Row gutter={[12, 10]}>
                  <Col xs={12} sm={6}>
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      CPU Request
                    </Typography.Text>
                    <Input
                      aria-label={`CPU Request-${container.name}`}
                      value={container.cpu_request}
                      disabled={!permitted || saveMutation.isPending}
                      placeholder="如 250m"
                      onChange={(e) =>
                        setContainers((prev) =>
                          prev.map((c, i) => (i === idx ? { ...c, cpu_request: e.target.value } : c)),
                        )
                      }
                    />
                  </Col>
                  <Col xs={12} sm={6}>
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      内存 Request
                    </Typography.Text>
                    <Input
                      aria-label={`内存 Request-${container.name}`}
                      value={container.memory_request}
                      disabled={!permitted || saveMutation.isPending}
                      placeholder="如 512Mi"
                      onChange={(e) =>
                        setContainers((prev) =>
                          prev.map((c, i) =>
                            i === idx ? { ...c, memory_request: e.target.value } : c,
                          ),
                        )
                      }
                    />
                  </Col>
                  <Col xs={12} sm={6}>
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      CPU Limit
                    </Typography.Text>
                    <Input
                      aria-label={`CPU Limit-${container.name}`}
                      value={container.cpu_limit}
                      disabled={!permitted || saveMutation.isPending}
                      placeholder="如 1000m"
                      onChange={(e) =>
                        setContainers((prev) =>
                          prev.map((c, i) => (i === idx ? { ...c, cpu_limit: e.target.value } : c)),
                        )
                      }
                    />
                  </Col>
                  <Col xs={12} sm={6}>
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      内存 Limit
                    </Typography.Text>
                    <Input
                      aria-label={`内存 Limit-${container.name}`}
                      value={container.memory_limit}
                      disabled={!permitted || saveMutation.isPending}
                      placeholder="如 1Gi"
                      onChange={(e) =>
                        setContainers((prev) =>
                          prev.map((c, i) => (i === idx ? { ...c, memory_limit: e.target.value } : c)),
                        )
                      }
                    />
                  </Col>
                </Row>
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 6 }}>
                  提示：留空不限（Request 留空不设预留，Limit 留空清除上限限制）。
                </Typography.Text>
              </div>
            ))}
            {sidecarContainers.length > 0 && (
              <div
                data-testid="sidecar-readonly-notice"
                style={{
                  padding: '8px 12px',
                  borderRadius: 8,
                  background: 'var(--ud-bg-faint)',
                  border: '1px solid var(--ud-border)',
                  fontSize: 12,
                }}
              >
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginBottom: 4 }}>
                  Sidecar 辅助容器（只读保留，抽屉仅提交目标主容器；如需调整 Sidecar 请前往多文件 YAML 面板）：
                </Typography.Text>
                <Space size={[6, 6]} wrap>
                  {sidecarContainers.map((sc) => (
                    <Tag key={sc.name} style={{ marginInlineEnd: 0 }}>
                      <span className="ud-mono">{sc.name}</span> · CPU {sc.cpu_request || '—'}/{sc.cpu_limit || '不限'} · 内存 {sc.memory_request || '—'}/{sc.memory_limit || '不限'}
                    </Tag>
                  ))}
                </Space>
              </div>
            )}
          </div>

          {/* 3. 环境变量（区分引用型只读与普通字面值 + 明文敏感拦截） */}
          <div>
            <Divider plain orientation="left" style={{ margin: '0 0 12px' }}>
              3. 环境变量（Environment Variables）
            </Divider>
            {refEnvs.length > 0 && (
              <div style={{ marginBottom: 10 }}>
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginBottom: 6 }}>
                  Secret / ConfigMap / 字段引用变量（只读保留，不落明文到 Git）：
                </Typography.Text>
                <Space size={[6, 6]} wrap>
                  {refEnvs.map((r) => (
                    <Tag key={r.name} color="purple">
                      <span className="ud-mono">{r.name}</span> ← {r.ref_type}
                      {r.ref_name ? `(${r.ref_name}${r.ref_key ? `.${r.ref_key}` : ''})` : ''}
                    </Tag>
                  ))}
                </Space>
              </div>
            )}

            {sensitiveEnvNames.length > 0 && (
              <Alert
                type="error"
                showIcon
                icon={<WarningOutlined />}
                style={{ marginBottom: 10 }}
                message={`已拦截疑似明文敏感凭证变量：${sensitiveEnvNames.join('、')}`}
                description="严禁将明文密码、Token、API Key 或含账密的连接串直接写入 GitLab 配置仓！请移除明文项并改走平台加密 Secret 引用。"
              />
            )}

            {duplicateEnvNames.length > 0 && (
              <Alert
                type="warning"
                showIcon
                style={{ marginBottom: 10 }}
                message={`存在重复的环境变量键名：${duplicateEnvNames.join('、')}`}
              />
            )}

            <Space direction="vertical" size={8} style={{ width: '100%' }}>
              {literalEnvs.map((item) => {
                const isSensitive =
                  Boolean(item.name.trim()) && isPlaintextSensitiveEnv(item.name, item.value)
                return (
                  <div key={item.id}>
                    <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                      <Input
                        aria-label="环境变量键名"
                        placeholder="KEY（如 SPRING_PROFILES_ACTIVE）"
                        value={item.name}
                        status={isSensitive ? 'error' : undefined}
                        disabled={!permitted || saveMutation.isPending}
                        style={{ width: '42%' }}
                        onChange={(e) =>
                          setLiteralEnvs((prev) =>
                            prev.map((x) => (x.id === item.id ? { ...x, name: e.target.value } : x)),
                          )
                        }
                      />
                      <Input
                        aria-label="环境变量值"
                        placeholder="VALUE（非敏感普通配置值）"
                        value={item.value}
                        status={isSensitive ? 'error' : undefined}
                        disabled={!permitted || saveMutation.isPending}
                        style={{ flex: 1 }}
                        onChange={(e) =>
                          setLiteralEnvs((prev) =>
                            prev.map((x) =>
                              x.id === item.id ? { ...x, value: e.target.value } : x,
                            ),
                          )
                        }
                      />
                      {permitted && (
                        <Button
                          icon={<DeleteOutlined />}
                          danger
                          aria-label={`删除环境变量-${item.name || item.id}`}
                          disabled={saveMutation.isPending}
                          onClick={() =>
                            setLiteralEnvs((prev) => prev.filter((x) => x.id !== item.id))
                          }
                        />
                      )}
                    </div>
                    {isSensitive && (
                      <Typography.Text type="danger" style={{ fontSize: 12 }}>
                        疑似明文密码或密钥，请改走加密 Secret，勿存入 GitLab
                      </Typography.Text>
                    )}
                  </div>
                )
              })}
              {permitted && (
                <Button
                  type="dashed"
                  icon={<PlusOutlined />}
                  disabled={saveMutation.isPending}
                  onClick={() =>
                    setLiteralEnvs((prev) => [
                      ...prev,
                      { id: `env-new-${Date.now()}-${prev.length}`, name: '', value: '' },
                    ])
                  }
                >
                  新增普通环境变量
                </Button>
              )}
            </Space>
          </div>

          {/* 4. 极简 ReadinessProbe 就绪探针开关 */}
          <div>
            <Divider plain orientation="left" style={{ margin: '0 0 12px' }}>
              4. 就绪探针（ReadinessProbe）
            </Divider>
            {unsupportedProbeType && !probeTouched ? (
              <Alert
                type="info"
                showIcon
                message={`检测到存量自定义就绪探针（${unsupportedProbeType}），抽屉默认原样保留不覆盖`}
                description="编辑副本数、资源配额或环境变量时不会覆盖该探针；如需改为标准 HTTP/TCP 探针可点击右侧按钮，复杂 exec/gRPC/命名端口探针请前往多文件 YAML 面板维护。"
                action={
                  permitted ? (
                    <Button
                      size="small"
                      disabled={saveMutation.isPending}
                      onClick={() => {
                        setUnsupportedProbeType(null)
                        setProbeTouched(true)
                      }}
                    >
                      改用 HTTP/TCP 探针
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              <Space direction="vertical" size={10} style={{ width: '100%' }}>
                <Space align="center" size={10}>
                  <Switch
                    aria-label="开启就绪探针"
                    checked={probe.enabled}
                    disabled={!permitted || saveMutation.isPending}
                    onChange={(checked) => {
                      setProbeTouched(true)
                      setProbe((p) => ({ ...p, enabled: checked }))
                    }}
                  />
                  <Typography.Text>
                    {probe.enabled
                      ? '已开启就绪探针（新 Pod 就绪前不切入流量，消除滚动发布 502 闪断）'
                      : '未开启就绪探针'}
                  </Typography.Text>
                </Space>
                {probe.enabled && (
                  <div
                    style={{
                      display: 'flex',
                      flexWrap: 'wrap',
                      gap: 10,
                      alignItems: 'center',
                      padding: '10px 12px',
                      borderRadius: 8,
                      background: 'var(--ud-bg-faint)',
                      border: '1px solid var(--ud-border)',
                    }}
                  >
                    <Radio.Group
                      size="small"
                      optionType="button"
                      buttonStyle="solid"
                      value={probe.type ?? 'http'}
                      disabled={!permitted || saveMutation.isPending}
                      onChange={(e) => {
                        setProbeTouched(true)
                        setProbe((p) => ({ ...p, type: e.target.value }))
                      }}
                      options={[
                        { value: 'http', label: 'HTTP GET' },
                        { value: 'tcp', label: 'TCP Socket' },
                      ]}
                    />
                    {(probe.type ?? 'http') === 'http' && (
                      <Input
                        size="small"
                        aria-label="探针路径"
                        addonBefore="Path"
                        value={probe.path ?? '/healthz'}
                        disabled={!permitted || saveMutation.isPending}
                        onChange={(e) => {
                          setProbeTouched(true)
                          setProbe((p) => ({ ...p, path: e.target.value }))
                        }}
                        style={{ width: 200 }}
                        placeholder="/healthz"
                      />
                    )}
                    <InputNumber
                      size="small"
                      aria-label="探针端口"
                      addonBefore="Port"
                      min={1}
                      max={65535}
                      precision={0}
                      value={probe.port ?? 8080}
                      disabled={!permitted || saveMutation.isPending}
                      onChange={(v) => {
                        setProbeTouched(true)
                        setProbe((p) => ({ ...p, port: Number(v || 8080) }))
                      }}
                      style={{ width: 140 }}
                    />
                  </div>
                )}
              </Space>
            )}
          </div>

          {/* 5. 变更说明 */}
          {permitted && (
            <div>
              <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginBottom: 4 }}>
                变更说明（将写入 Git Commit 或配置变更审批单）
              </Typography.Text>
              <Input
                aria-label="配置变更说明"
                maxLength={200}
                value={description}
                disabled={saveMutation.isPending}
                onChange={(e) => setDescription(e.target.value)}
                placeholder={`如：调整 ${envLabel} 环境副本配额与运行参数`}
              />
            </div>
          )}
        </Space>
      )}
    </Drawer>
  )
}
