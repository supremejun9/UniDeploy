import { useState } from 'react'
import {
  BranchesOutlined,
  CloudOutlined,
  DownOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import { Button, Dropdown, Form, Input, Modal, Space, Typography, message } from 'antd'
import ApplicationEditor from './ApplicationEditor'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, PERM } from '../../auth/permissions'
import { rollbackDeployment } from '../../api/deployments'
import { extractErrorMessage } from '../../api/client'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import RelativeTime from '../../components/ui/RelativeTime'
import { colors, hexToRgba, ui } from '../../theme/tokens'
import type { Application } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'

interface DetailHeaderProps {
  app: Application
  /** ArgoCD Live 状态（health/sync），来自最近一次部署记录的状态接口 */
  argocd?: { health: string; sync: string } | null
  /** 在 ArgoCD 控制台中打开该应用的完整 URL；环境无 ArgoCD 地址时为空 */
  argocdUrl?: string
  onSync: () => void
  syncing: boolean
  syncDisabled: boolean
  onOpenLogs: () => void
  latestDeployment?: DeploymentRecord | null
}

// 白色圆角卡片承载的页头：
// 第一行 应用名 + 环境/命名空间/分支胶囊 + 健康/同步状态徽标；
// 第二行 镜像 Tag · 最近发布 + 操作人 · Commit 短哈希；
// 右侧操作组：同步（主）、控制台日志、编辑、···（回滚 / 在 ArgoCD 中打开）。
const pillStyle = (color: string, bg: string, border?: string) => ({
  display: 'inline-flex',
  alignItems: 'center',
  gap: 5,
  padding: '3px 12px',
  borderRadius: 999,
  fontSize: 13,
  lineHeight: '20px',
  color,
  background: bg,
  border: border ?? 'none',
})

// 状态徽标（原型 .st）：圆点 + 文案，语义色仅用于健康/同步
const statusPill = (text: string, color: string, bg: string) => (
  <span style={{ ...pillStyle(color, bg), fontWeight: 500, fontSize: 12, padding: '3px 10px' }}>
    <span
      style={{ width: 6, height: 6, borderRadius: '50%', background: 'currentColor', display: 'inline-block' }}
    />
    {text}
  </span>
)

const healthMeta: Record<string, { text: string; color: string; bg: string }> = {
  Healthy: { text: 'Healthy', color: colors.success, bg: hexToRgba(colors.success, 0.08) },
  Degraded: { text: 'Degraded', color: colors.error, bg: hexToRgba(colors.error, 0.08) },
  Progressing: { text: 'Progressing', color: colors.running, bg: hexToRgba(colors.running, 0.08) },
  Missing: { text: 'Missing', color: colors.warning, bg: hexToRgba(colors.warning, 0.08) },
  Suspended: { text: 'Suspended', color: colors.warning, bg: hexToRgba(colors.warning, 0.08) },
  Unknown: { text: 'Unknown', color: ui.neutral, bg: hexToRgba(ui.neutral, 0.08) },
}

const syncMeta: Record<string, { text: string; color: string; bg: string }> = {
  Synced: { text: 'Synced', color: colors.success, bg: hexToRgba(colors.success, 0.08) },
  OutOfSync: { text: 'OutOfSync', color: colors.warning, bg: hexToRgba(colors.warning, 0.08) },
  Progressing: { text: 'Progressing', color: colors.running, bg: hexToRgba(colors.running, 0.08) },
  Unknown: { text: 'Unknown', color: ui.neutral, bg: hexToRgba(ui.neutral, 0.08) },
}

// 环境标签语义着色（prod 红 / staging 橙 / dev 蓝 / 其余中性灰），命名空间与分支一律中性灰
function envPillMeta(name: string): { color: string; bg: string } {
  const n = name.toLowerCase()
  if (n.includes('prod')) return { color: colors.error, bg: hexToRgba(colors.error, 0.08) }
  if (n.includes('stag')) return { color: colors.warning, bg: hexToRgba(colors.warning, 0.08) }
  if (n.includes('dev')) return { color: colors.running, bg: hexToRgba(colors.running, 0.08) }
  return { color: ui.neutral, bg: hexToRgba(ui.neutral, 0.08) }
}

// Commit 短哈希跳转链接：按 GitLab 仓库规则拼 {repo}/-/commit/{sha}；非 GitLab 仓库不做跳转
function gitCommitUrl(gitRepo: string, sha: string): string | undefined {
  if (!gitRepo || !sha) return undefined
  const base = gitRepo.replace(/\.git$/, '').replace(/\/+$/, '')
  return `${base}/-/commit/${sha}`
}

export default function DetailHeader({
  app,
  argocd,
  argocdUrl,
  onSync,
  syncing,
  syncDisabled,
  onOpenLogs,
  latestDeployment,
}: DetailHeaderProps) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const queryClient = useQueryClient()
  const canSync = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const locations = app.deployment_locations ?? []
  const binding = app.takeover ?? app.gitops
  const envNames = [
    ...new Set(
      locations.length > 0
        ? locations.map((l) => l.environment_name).filter(Boolean)
        : binding?.environment_id
          ? [
              (locations.find((l) => l.environment_id === binding.environment_id)?.environment_name ??
                binding.environment_id),
            ]
          : [],
    ),
  ]
  const namespaces = [
    ...new Set(
      locations.length > 0
        ? locations.map((l) => l.namespace).filter(Boolean)
        : binding?.namespace
          ? [binding.namespace]
          : [],
    ),
  ]
  const branch = binding?.revision

  const health = argocd?.health ? healthMeta[argocd.health] : undefined
  const sync = argocd?.sync ? syncMeta[argocd.sync] : undefined
  const commitUrl = latestDeployment?.target_revision
    ? gitCommitUrl(app.git_repo, latestDeployment.target_revision)
    : undefined

  // ··· 菜单：回滚最近一次部署（弹原因确认）；重启待后端端点补充后再加入
  const [rollbackOpen, setRollbackOpen] = useState(false)
  const [rollbackForm] = Form.useForm<{ reason: string }>()
  const canRollback = canSync && !!latestDeployment
  const rollbackMutation = useMutation({
    mutationFn: (reason: string) => rollbackDeployment(latestDeployment!.id, reason),
    onSuccess: () => {
      message.success('已触发回滚，可在部署历史中查看进度')
      void queryClient.invalidateQueries({ queryKey: ['application-detail-deployments'] })
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })
  const moreItems = [
    {
      key: 'rollback',
      label: '回滚最近部署',
      disabled: !canRollback,
      onClick: () => {
        rollbackForm.resetFields()
        setRollbackOpen(true)
      },
    },
    ...(argocdUrl
      ? [
          {
            key: 'argocd',
            label: '在 ArgoCD 中打开',
            onClick: () => window.open(argocdUrl, '_blank', 'noopener'),
          },
        ]
      : []),
  ]

  return (
    <div
      className="ud-glass"
      style={{
        borderRadius: 16,
        padding: '20px 24px',
        display: 'flex',
        alignItems: 'flex-start',
        justifyContent: 'space-between',
        flexWrap: 'wrap',
        gap: 16,
        marginBottom: 16,
      }}
    >
      <div style={{ minWidth: 0 }}>
        <Space size={10} wrap align="center">
          <Typography.Title level={3} className="ud-page-title" style={{ margin: 0, fontWeight: 700, fontSize: 18, lineHeight: '26px' }}>
            {app.name}
          </Typography.Title>
          {envNames.map((env) => {
            const meta = envPillMeta(env)
            return (
              <span key={env} style={pillStyle(meta.color, meta.bg)}>
                <CloudOutlined style={{ fontSize: 13 }} />
                {env}
              </span>
            )
          })}
          {namespaces.map((ns) => (
            <span key={ns} style={pillStyle(ui.neutral, hexToRgba(ui.neutral, 0.08))}>
              ns: {ns}
            </span>
          ))}
          {branch ? (
            <span style={pillStyle(ui.neutral, hexToRgba(ui.neutral, 0.08))}>
              <BranchesOutlined style={{ fontSize: 13 }} />
              {branch}
            </span>
          ) : null}
          {health ? statusPill(health.text, health.color, health.bg) : null}
          {sync ? statusPill(sync.text, sync.color, sync.bg) : null}
        </Space>
        {latestDeployment ? (
          <Space
            size={10}
            wrap
            split={<span style={{ color: '#d9dde5' }}>|</span>}
            style={{ marginTop: 10, display: 'flex' }}
          >
            <Typography.Text type="secondary" style={{ fontSize: 13 }}>
              镜像{' '}
              <Typography.Text className="ud-mono" style={{ fontSize: 13 }}>
                {latestDeployment.image_tag}
              </Typography.Text>
            </Typography.Text>
            <Typography.Text type="secondary" style={{ fontSize: 13 }}>
              最近发布{' '}
              <RelativeTime
                value={latestDeployment.finished_at ?? latestDeployment.started_at ?? latestDeployment.created_at}
              />
              {' · '}
              {latestDeployment.operator}
            </Typography.Text>
            {commitUrl ? (
              <Typography.Text type="secondary" style={{ fontSize: 13 }}>
                Commit{' '}
                <a href={commitUrl} target="_blank" rel="noreferrer">
                  <Typography.Text className="ud-mono" style={{ fontSize: 13 }} code>
                    {latestDeployment.target_revision?.slice(0, 7)}
                  </Typography.Text>
                </a>
              </Typography.Text>
            ) : null}
          </Space>
        ) : null}
      </div>
      <Space wrap>
        <Button
          type="primary"
          icon={
            <span aria-hidden="true">
              <ReloadOutlined />
            </span>
          }
          loading={syncing}
          disabled={syncDisabled || !canSync}
          onClick={onSync}
        >
          同步
        </Button>
        <Button onClick={onOpenLogs}>控制台日志</Button>
        <ApplicationEditor app={app} />
        <Dropdown menu={{ items: moreItems }} trigger={['click']}>
          <Button icon={<DownOutlined />} aria-label="更多操作" />
        </Dropdown>
      </Space>

      <Modal
        title={`回滚最近部署${latestDeployment ? `（${latestDeployment.image_tag}）` : ''}`}
        open={rollbackOpen}
        confirmLoading={rollbackMutation.isPending}
        onOk={() =>
          rollbackForm
            .validateFields()
            .then(({ reason }) => rollbackMutation.mutateAsync(reason || '-'))
            .then(() => setRollbackOpen(false))
            .catch(() => undefined)
        }
        onCancel={() => setRollbackOpen(false)}
        okText="确认回滚"
        cancelText="取消"
        destroyOnHidden
      >
        <Form form={rollbackForm} layout="vertical">
          <Form.Item name="reason" label="回滚原因" rules={[{ required: true, message: '请填写回滚原因' }]}>
            <Input.TextArea rows={2} maxLength={200} placeholder="将记录到部署历史，例如：发布后接口报错" />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  )
}
