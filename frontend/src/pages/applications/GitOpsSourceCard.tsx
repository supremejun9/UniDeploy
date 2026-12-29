import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { BranchesOutlined, ExportOutlined, SettingOutlined } from '@ant-design/icons'
import { Button, Segmented, Space, Tag, Tooltip, Typography, message } from 'antd'
import { updateGitOpsSyncPolicy } from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import GlassCard from '../../components/ui/GlassCard'
import { CardTitle, CodeValue, InfoRow, TextValue } from './fields'
import { IgnoreFieldTags, TakeoverIgnoreFieldsModal } from './TakeoverIgnoreFields'
import type { Application, ApplicationGitOpsBinding, ManifestSummary } from '../../types/application'
import { resolveEnvironmentBinding } from '../../utils/applicationBinding'
import { pipelineNodeTypes } from '../../theme/tokens'

interface GitOpsSourceCardProps {
  app: Application
  /** ArgoCD 控制台中该应用的 URL（环境 argocd_url + 应用名），为空时不可跳转 */
  argocdUrl?: string
  /** 环境选项卡场景：只展示属于该环境的绑定 */
  environmentId?: string
  /** krusty 渲染后的结构化运行态摘要 */
  manifestSummary?: ManifestSummary | null
  /** 环境清单仍在拉取中时避免回退应用级 default_replicas 闪烁 */
  valuesLoading?: boolean
  /** 免管字段与自愈开关管理权限（applications:edit） */
  canManage?: boolean
  /** 保存成功后的父级刷新 */
  onRefresh?: () => void
}

/** 右卡「GitOps 配置」：展示 ArgoCD 应用 / GitOps 仓库 / 分支 / envs/<env>/<app> 目录 / workload_name / target_container / hpa_managed / auto_sync & self_heal 开关 */
export default function GitOpsSourceCard({
  app,
  argocdUrl,
  environmentId,
  manifestSummary,
  canManage,
  onRefresh,
}: GitOpsSourceCardProps) {
  const queryClient = useQueryClient()
  const binding = resolveEnvironmentBinding(app, environmentId)
  const [ignoreOpen, setIgnoreOpen] = useState(false)
  const isRegisteredTakeover = binding === app.takeover && app.takeover?.status === 'registered'
  const ignoreEnvId = binding?.environment_id || environmentId
  const canConfigureIgnore = isRegisteredTakeover || (!!binding && !!ignoreEnvId)
  const locations = app.deployment_locations ?? []
  const boundEnv = binding
    ? (locations.find((l) => l.environment_id === binding.environment_id)?.environment_name ??
      binding.environment_id ??
      '')
    : ''
  const argoProject = binding?.project || 'default'
  const argoApp = binding?.argocd_application ?? (boundEnv ? `${app.name}-${boundEnv}` : '')

  const v2Binding = binding as ApplicationGitOpsBinding | undefined
  const kustomizeDir =
    v2Binding?.kustomize_path ||
    v2Binding?.values_path ||
    (boundEnv ? `envs/${boundEnv}/${app.name}` : undefined)
  const workloadKind = manifestSummary?.workload_kind || v2Binding?.workload_kind || 'Deployment'
  const workloadName = manifestSummary?.workload_name || v2Binding?.workload_name || app.name
  const targetContainer = manifestSummary?.target_container || v2Binding?.target_container || app.name
  const hpaManaged = Boolean(manifestSummary?.hpa_managed || v2Binding?.hpa_managed)
  const autoSync = v2Binding?.auto_sync ?? true
  const selfHeal = v2Binding?.self_heal ?? false
  const syncMode: 'manual' | 'auto' | 'self_heal' = autoSync
    ? selfHeal
      ? 'self_heal'
      : 'auto'
    : 'manual'

  const syncPolicyMutation = useMutation({
    mutationFn: (mode: 'manual' | 'auto' | 'self_heal') =>
      updateGitOpsSyncPolicy(app.id, {
        environment_id: ignoreEnvId!,
        auto_sync: mode !== 'manual',
        self_heal: mode === 'self_heal',
      }),
    onSuccess: (updated) => {
      if (updated?.self_heal) {
        message.success('已切换为「自动同步 + 自愈」')
      } else if (updated?.auto_sync) {
        message.success('已切换为「自动同步」（集群手改仅报漂移，不自动覆盖）')
      } else {
        message.success('已切换为「手动同步」')
      }
      void queryClient.invalidateQueries({ queryKey: ['application', app.id] })
      onRefresh?.()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  return (
    <GlassCard
      title={<CardTitle icon={<BranchesOutlined style={{ color: pipelineNodeTypes.approval }} />} text="GitOps 配置" />}
      extra={
        <Space size={10} align="center">
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            ArgoCD 项目：{argoProject || '-'}
          </Typography.Text>
          {argocdUrl ? (
            <Button
              size="small"
              type="link"
              icon={<ExportOutlined />}
              href={argocdUrl}
              target="_blank"
              rel="noreferrer"
              style={{ padding: 0, fontSize: 12 }}
            >
              在 ArgoCD 中打开
            </Button>
          ) : null}
        </Space>
      }
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 2, marginTop: 4 }}>
        <InfoRow label="ArgoCD 应用">
          {argoApp ? (
            argocdUrl ? (
              <CodeValue value={argoApp} href={argocdUrl} />
            ) : (
              <TextValue value={argoApp} />
            )
          ) : (
            <Typography.Text type="secondary">-</Typography.Text>
          )}
        </InfoRow>
        <InfoRow label="GitOps 仓库">
          <CodeValue value={binding?.repo_url} href={binding?.repo_url} />
        </InfoRow>
        <InfoRow label="配置目录">
          <Space size={6} wrap align="center">
            <CodeValue value={kustomizeDir} />
            {binding?.revision ? (
              <Tag className="ud-mono" style={{ marginInlineEnd: 0, fontSize: 12 }}>
                @{binding.revision}
              </Tag>
            ) : null}
          </Space>
        </InfoRow>
        <InfoRow label="工作负载">
          <Space size={6} wrap align="center">
            <CodeValue value={`${workloadKind}/${workloadName}`} />
            {workloadName !== app.name && (
              <Tag color="geekblue" style={{ marginInlineEnd: 0 }}>
                异名绑定
              </Tag>
            )}
            <Tag style={{ marginInlineEnd: 0, fontSize: 12 }}>
              主容器：<span className="ud-mono">{targetContainer}</span>
            </Tag>
            {hpaManaged ? (
              <Tag color="processing" style={{ marginInlineEnd: 0 }}>
                HPA 动态接管（hpa_managed）
              </Tag>
            ) : null}
          </Space>
        </InfoRow>
        {binding && (
          <InfoRow label="同步策略">
            <Tooltip title="手动同步：仅平台发布/同步时更新；自动同步：Git 变更自动上线，手改集群仅告警不覆盖；自动同步 + 自愈：手改集群也会自动还原为 Git 版本">
              <Segmented<'manual' | 'auto' | 'self_heal'>
                size="small"
                aria-label="同步策略切换"
                value={syncMode}
                disabled={!canManage || !ignoreEnvId || syncPolicyMutation.isPending}
                options={[
                  { value: 'manual', label: '手动' },
                  { value: 'auto', label: '自动同步' },
                  { value: 'self_heal', label: '自动+自愈' },
                ]}
                onChange={(mode) => {
                  if (mode !== syncMode) syncPolicyMutation.mutate(mode)
                }}
              />
            </Tooltip>
          </InfoRow>
        )}
        {canConfigureIgnore && (
          <InfoRow label="免管字段">
            {isRegisteredTakeover ? (
              <IgnoreFieldTags fields={app.takeover?.ignore_fields} />
            ) : (
              <Typography.Text type="secondary">按 ArgoCD 实时配置</Typography.Text>
            )}
            {canManage && (
              <Button
                size="small"
                type="link"
                icon={<SettingOutlined />}
                style={{ marginLeft: 4, padding: 0 }}
                onClick={() => setIgnoreOpen(true)}
              >
                设置
              </Button>
            )}
          </InfoRow>
        )}
      </div>
      {isRegisteredTakeover && (app.takeover?.ignore_fields?.length ?? 0) > 0 && (
        <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 8 }}>
          以上字段不再参与漂移检测（ArgoCD ignoreDifferences）
        </Typography.Text>
      )}
      {!binding ? (
        <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 12 }}>
          {environmentId
            ? '本环境暂无 GitOps 绑定：接入环境后将自动登记 envs/<env>/<app>/ 配置目录'
            : '未绑定独立 GitOps 仓库，部署由平台流程统一管理'}
        </Typography.Text>
      ) : null}
      {canConfigureIgnore && (
        <TakeoverIgnoreFieldsModal
          appId={app.id}
          appName={app.name}
          environmentId={ignoreEnvId}
          useGitOpsApi={!isRegisteredTakeover}
          fields={isRegisteredTakeover ? (app.takeover?.ignore_fields ?? []) : []}
          open={ignoreOpen}
          onClose={() => setIgnoreOpen(false)}
          onSaved={onRefresh}
        />
      )}
    </GlassCard>
  )
}
