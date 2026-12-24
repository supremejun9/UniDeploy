import { useState } from 'react'
import { BranchesOutlined, ExportOutlined, SettingOutlined } from '@ant-design/icons'
import { Button, Typography } from 'antd'
import GlassCard from '../../components/ui/GlassCard'
import { CardTitle, CodeValue, InfoRow, TextValue } from './fields'
import { IgnoreFieldTags, TakeoverIgnoreFieldsModal } from './TakeoverIgnoreFields'
import type { Application } from '../../types/application'
import { resolveEnvironmentBinding } from '../../utils/applicationBinding'
import { pipelineNodeTypes } from '../../theme/tokens'

interface GitOpsSourceCardProps {
  app: Application
  /** ArgoCD 控制台中该应用的 URL（环境 argocd_url + 应用名），为空时不可跳转 */
  argocdUrl?: string
  /** 环境选项卡场景：只展示属于该环境的绑定（跨环境接管时接管与毕业绑定分属两环境）；缺省回退 takeover ?? gitops */
  environmentId?: string
  /** 免管字段设置入口（接管登记应用 + applications:edit 权限） */
  canManage?: boolean
  /** 免管字段保存成功后的父级刷新 */
  onRefresh?: () => void
}

/** 右卡「GitOps 配置」：ArgoCD 应用（可跳转）/ GitOps 仓库 / 分支 / Chart 路径 / Values 路径 / 默认副本数；
 * 标题旁标注 ArgoCD 项目。环境与命名空间在页头已展示，此处不再重复。 */
export default function GitOpsSourceCard({ app, argocdUrl, environmentId, canManage, onRefresh }: GitOpsSourceCardProps) {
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
  const argoProject = binding?.project || boundEnv
  // 毕业迁移保留既有 ArgoCD 应用名；普通应用按 {app}-{环境名} 拼装（与后端部署命名一致）。
  // 以当前环境的 binding 为准，避免跨环境接管时在毕业环境仍显示接管环境的 ArgoCD 应用
  const argoApp = binding?.argocd_application ?? (boundEnv ? `${app.name}-${boundEnv}` : '')

  return (
    <GlassCard
      title={<CardTitle icon={<BranchesOutlined style={{ color: pipelineNodeTypes.approval }} />} text="GitOps 配置" />}
      extra={
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          ArgoCD 项目：{argoProject || '-'}
        </Typography.Text>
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
        <InfoRow label="分支">
          <CodeValue value={binding?.revision} />
        </InfoRow>
        <InfoRow label="Chart 路径">
          <CodeValue value={binding?.chart_path} />
        </InfoRow>
        <InfoRow label="Values 路径">
          <CodeValue value={binding?.values_path} />
        </InfoRow>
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
        <InfoRow label="默认副本数">
          <CodeValue value={String(app.default_replicas)} />
        </InfoRow>
      </div>
      {isRegisteredTakeover && (app.takeover?.ignore_fields?.length ?? 0) > 0 && (
        <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 8 }}>
          以上字段不再参与漂移检测（ArgoCD ignoreDifferences）
        </Typography.Text>
      )}
      {binding === app.takeover && !!app.gitops ? (
        <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 12 }}>
          当前展示接管中的绑定；既有毕业绑定保留（Values：{app.gitops.values_path}）
        </Typography.Text>
      ) : null}
      {!binding ? (
        <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 12 }}>
          {environmentId
            ? '本环境暂无 GitOps 绑定：绑定按环境独立，接管登记或首次发布毕业后在此出现'
            : '未绑定独立 GitOps 仓库，部署由平台流程统一管理'}
        </Typography.Text>
      ) : null}
      {argocdUrl ? (
        <div style={{ marginTop: 16 }}>
          <Button size="small" icon={<ExportOutlined />} href={argocdUrl} target="_blank" rel="noreferrer">
            在 ArgoCD 中打开
          </Button>
        </div>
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
