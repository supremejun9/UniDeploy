import './takeover.css'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { ArrowLeftOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Empty,
  Select,
  Space,
  Spin,
  Tabs,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import { listEnvironments } from '../../api/environments'
import { queryKeys } from '../../api/queryKeys'
import { executeTakeover, previewTakeover } from '../../api/takeover'
import { extractErrorMessage } from '../../api/client'
import YamlBlock from '../../components/takeover/YamlBlock'
import GlassCard from '../../components/ui/GlassCard'
import PageHeader from '../../components/ui/PageHeader'
import type { TakeoverPreviewItem } from '../../types/takeover'
import TakeoverExecuteModal, { type ExecuteFormValues } from './TakeoverExecuteModal'

const PREVIEW_EXECUTE_DESCRIPTION =
  '将清洗后的原生 deployment.yaml + kustomization.yaml（及伴生 service.yaml / ingress.yaml）写入 GitOps 配置仓 envs/<env>/<app>/ 并创建 ArgoCD Application；首同步零差异保证现网 Pod 0 重启。'

function resolvePreviewFiles(item: TakeoverPreviewItem) {
  const files = item.files ?? {}
  const deploymentYaml =
    item.deployment_yaml ??
    files['deployment.yaml'] ??
    `apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: ${item.workload_name || item.app}\n  namespace: ${item.namespace}\n`
  const kustomizationYaml =
    item.kustomization_yaml ??
    files['kustomization.yaml'] ??
    `apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - deployment.yaml\n`
  const serviceYaml = item.service_yaml ?? files['service.yaml']
  const ingressYaml = item.ingress_yaml ?? files['ingress.yaml']
  const renderedYaml = item.rendered_yaml ?? files['rendered.yaml']
  return { deploymentYaml, kustomizationYaml, serviceYaml, ingressYaml, renderedYaml }
}

export default function TakeoverPreviewPage() {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const envId = searchParams.get('env_id') ?? ''
  const allowPlaintextParam = searchParams.get('allow_plaintext_env') === '1'
  const apps = useMemo(
    () => (searchParams.get('apps') ?? '').split(',').filter(Boolean),
    [searchParams],
  )
  const [executeTarget, setExecuteTarget] = useState<string[]>()
  const [targetContainers, setTargetContainers] = useState<Record<string, string>>({})

  const { data: environments, isLoading: envsLoading } = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: !!envId,
  })
  const isProdEnv = Boolean(environments?.find((e) => e.id === envId)?.is_production)
  const effectiveAllowPlaintextEnv = Boolean(environments && !isProdEnv && allowPlaintextParam)

  const { data, isLoading, error } = useQuery({
    queryKey: ['takeover-preview', envId, apps.join(',')],
    queryFn: () => previewTakeover(envId, apps),
    enabled: !!envId && apps.length > 0 && !!environments,
  })

  const previews = useMemo(() => data?.previews ?? [], [data])

  useEffect(() => {
    if (previews.length === 0) return
    setTargetContainers((prev) => {
      const next = { ...prev }
      for (const item of previews) {
        const key = `${item.namespace}/${item.app}`
        if (!next[key]) {
          next[key] =
            item.target_container ||
            item.containers?.find((c) => c === item.app) ||
            item.containers?.[0] ||
            item.app
        }
      }
      return next
    })
  }, [previews])

  const isBlocked = useCallback(
    (item: TakeoverPreviewItem) =>
      Boolean(item.error) ||
      (!effectiveAllowPlaintextEnv && (item.plaintext_sensitive_env?.length ?? 0) > 0),
    [effectiveAllowPlaintextEnv],
  )

  const eligiblePreviews = useMemo(
    () => previews.filter((p) => !isBlocked(p)),
    [previews, isBlocked],
  )

  const executeMutation = useMutation({
    mutationFn: ({ names, opts }: { names: string[]; opts: ExecuteFormValues }) => {
      const selectedContainerMap: Record<string, string> = {}
      for (const n of names) {
        if (targetContainers[n]) selectedContainerMap[n] = targetContainers[n]
      }
      return executeTakeover(envId, names, {
        auto_sync: false,
        create_mr: false,
        commit_message: '',
        overwrite: opts.overwrite,
        ...(effectiveAllowPlaintextEnv ? { allow_plaintext_sensitive_env: true } : {}),
        ...(Object.keys(selectedContainerMap).length > 0
          ? { target_containers: selectedContainerMap }
          : {}),
      })
    },
    onSuccess: (result) => {
      message.success(`存量导入任务已创建（共 ${result.total} 个应用）`)
      navigate(`/takeover/tasks/${result.task_id}`)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const openExecute = (names: string[]) => {
    if (names.length === 0) return
    executeMutation.reset()
    setExecuteTarget(names)
  }

  const appTabs = (item: TakeoverPreviewItem) => {
    const { deploymentYaml, kustomizationYaml, serviceYaml, ingressYaml, renderedYaml } =
      resolvePreviewFiles(item)
    return [
      {
        key: 'deployment',
        label: 'deployment.yaml',
        children: <YamlBlock value={deploymentYaml} />,
      },
      {
        key: 'kustomization',
        label: 'kustomization.yaml',
        children: <YamlBlock value={kustomizationYaml} maxHeight={340} />,
      },
      ...(serviceYaml
        ? [
            {
              key: 'service',
              label: 'service.yaml',
              children: <YamlBlock value={serviceYaml} maxHeight={300} />,
            },
          ]
        : []),
      ...(ingressYaml
        ? [
            {
              key: 'ingress',
              label: 'ingress.yaml',
              children: <YamlBlock value={ingressYaml} maxHeight={300} />,
            },
          ]
        : []),
      ...(renderedYaml
        ? [
            {
              key: 'rendered',
              label: 'rendered.yaml（只读试渲染）',
              children: <YamlBlock value={renderedYaml} />,
            },
          ]
        : []),
    ]
  }

  if (!envId || apps.length === 0) {
    return (
      <div
        style={{
          minHeight: '60vh',
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          justifyContent: 'center',
          gap: 16,
        }}
      >
        <Typography.Title level={4} style={{ margin: 0 }}>
          原生清单预览
        </Typography.Title>
        <Empty description="缺少扫描参数：请从存量纳管页选择 Deployment 后再进入预览">
          <Button type="primary" onClick={() => navigate('/takeover')}>
            返回接管页
          </Button>
        </Empty>
      </div>
    )
  }

  return (
    <Space direction="vertical" size={14} style={{ width: '100%' }}>
      <PageHeader
        title="原生 Kustomize 清单预览"
        subtitle="核对清洗后的原生 deployment.yaml + kustomization.yaml 与目标主容器（首同步零差异，现网 Pod 0 重启）"
        extra={
          <Space>
            <Button icon={<ArrowLeftOutlined />} onClick={() => navigate('/takeover')}>
              取消
            </Button>
            <Button
              type="primary"
              disabled={eligiblePreviews.length === 0}
              onClick={() => openExecute(eligiblePreviews.map((p) => `${p.namespace}/${p.app}`))}
            >
              全部接管（{eligiblePreviews.length}）
            </Button>
          </Space>
        }
      />

      {error ? (
        <Alert
          type="error"
          showIcon
          message="预览失败"
          description={extractErrorMessage(error)}
          action={
            <Button size="small" onClick={() => navigate('/takeover')}>
              返回接管页
            </Button>
          }
        />
      ) : null}

      {envsLoading || isLoading ? (
        <GlassCard>
          <div style={{ textAlign: 'center', padding: 32 }}>
            <Spin tip="正在清洗集群 YAML 并执行 krusty 内存试渲染校验…" size="large">
              <div style={{ minHeight: 60 }} />
            </Spin>
          </div>
        </GlassCard>
      ) : null}

      {previews.map((item) => {
        const key = `${item.namespace}/${item.app}`
        const containers =
          item.containers && item.containers.length > 0
            ? item.containers
            : [item.target_container || item.app]
        const blocked = isBlocked(item)
        return (
          <GlassCard key={key} className="ud-takeover-preview-card">
            <div className="ud-takeover-preview-header">
              <Space wrap size={8}>
                <Typography.Text strong style={{ fontSize: 15 }}>
                  {item.app}
                </Typography.Text>
                <Typography.Text type="secondary" style={{ fontSize: 13 }}>
                  ns: {item.namespace}
                </Typography.Text>
                <Tag color="green">首同步 0 Pod 重启</Tag>
                {item.hpa_managed && (
                  <Tooltip title="关联 HPA 动态扩缩容：自动省略固定 replicas 补丁并注入 ArgoCD /spec/replicas ignoreDifferences">
                    <Tag color="processing">HPA 副本免管</Tag>
                  </Tooltip>
                )}
              </Space>
              <Space wrap size={8}>
                <Space size={4}>
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    主容器：
                  </Typography.Text>
                  <Select
                    size="small"
                    aria-label={`主容器-${item.app}`}
                    style={{ minWidth: 150 }}
                    value={targetContainers[key] ?? containers[0]}
                    onChange={(v) => setTargetContainers((prev) => ({ ...prev, [key]: v }))}
                    options={containers.map((c) => ({ value: c, label: c }))}
                  />
                </Space>
                {blocked ? (
                  <Tooltip title={item.error || '存在明文敏感环境变量，已拦截直接导入'}>
                    <span>
                      <Button size="small" disabled>
                        接管
                      </Button>
                    </span>
                  </Tooltip>
                ) : (
                  <Button
                    size="small"
                    type="primary"
                    onClick={() => openExecute([key])}
                  >
                    接管
                  </Button>
                )}
              </Space>
            </div>

            {blocked && (
              <Alert
                type="error"
                showIcon
                style={{ marginBottom: 10 }}
                message={
                  item.error ||
                  `存在明文敏感环境变量（${item.plaintext_sensitive_env?.join('、')}），请改为加密 Secret 引用后重新预览`
                }
              />
            )}
            {!blocked && effectiveAllowPlaintextEnv && (item.plaintext_sensitive_env?.length ?? 0) > 0 && (
              <Alert
                type="warning"
                showIcon
                style={{ marginBottom: 10 }}
                message={`已开启非生产放行：包含明文敏感环境变量（${item.plaintext_sensitive_env?.join('、')}），接管后将写入私有 GitOps 仓`}
              />
            )}

            <Tabs items={appTabs(item)} size="small" />
          </GlassCard>
        )
      })}

      <TakeoverExecuteModal
        targetNames={executeTarget}
        loading={executeMutation.isPending}
        isError={executeMutation.isError}
        error={executeMutation.error}
        description={PREVIEW_EXECUTE_DESCRIPTION}
        plaintextEnvNotice={
          effectiveAllowPlaintextEnv
            ? '已开启非生产环境明文敏感 env 放行：敏感环境变量将写入私有 GitOps 仓，建议后续迁移至平台「加密 Secret」。'
            : undefined
        }
        onConfirm={(opts) => executeMutation.mutate({ names: executeTarget!, opts })}
        onCancel={() => setExecuteTarget(undefined)}
      />
    </Space>
  )
}
