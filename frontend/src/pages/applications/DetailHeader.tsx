import { useState } from 'react'
import {
  BranchesOutlined,
  CloudOutlined,
  DownOutlined,
  ReloadOutlined,
  SwapOutlined,
} from '@ant-design/icons'
import { Button, Checkbox, Dropdown, Form, Input, Modal, Radio, Space, Tooltip, Typography, message } from 'antd'
import ApplicationEditor from './ApplicationEditor'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, PERM } from '../../auth/permissions'
import { graduateApplication, listApplicationMembers } from '../../api/applications'
import { rollbackDeployment } from '../../api/deployments'
import { extractErrorMessage } from '../../api/client'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import RelativeTime from '../../components/ui/RelativeTime'
import { colors, hexToRgba, ui } from '../../theme/tokens'
import type { Application } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'
import { resolveEnvironmentBinding } from '../../utils/applicationBinding'

interface DetailHeaderProps {
  app: Application
  /** 当前环境选项卡的环境 ID：编辑应用的资源/副本跟随该环境的 values */
  environmentId?: string
  /** ArgoCD Live 状态（health/sync），来自最近一次部署记录的状态接口 */
  argocd?: { health: string; sync: string } | null
  /** 在 ArgoCD 控制台中打开该应用的完整 URL；环境无 ArgoCD 地址时为空 */
  argocdUrl?: string
  onSync: () => void
  syncing: boolean
  syncDisabled: boolean
  onOpenLogs: () => void
  latestDeployment?: DeploymentRecord | null
  /** 切换环境后的占位数据：仍展示上一环境记录，但标注陈旧并禁用回滚等操作 */
  dataStale?: boolean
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
  environmentId,
  argocd,
  argocdUrl,
  onSync,
  syncing,
  syncDisabled,
  onOpenLogs,
  latestDeployment,
  dataStale,
}: DetailHeaderProps) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const queryClient = useQueryClient()
  const canSync = hasPerm(user, permissions, PERM.DeploymentsCreate)
  // 回滚与同步是后端两个独立权限（deployments:rollback / deployments:create），
  // 自定义角色可能只有其一，前端按真实权限门控，避免「可见可点但 403」
  const canRollbackPerm = hasPerm(user, permissions, PERM.DeploymentsRollback)

  const locations = app.deployment_locations ?? []
  // 当前环境的绑定优先：跨环境场景下避免毕业环境展示接管环境的分支/命名空间
  const binding = resolveEnvironmentBinding(app, environmentId)
  // 环境胶囊：展示全部部署环境，并凸显当前选中环境；仅绑定无位置时回退绑定环境
  const envPills = (() => {
    const map = new Map<string, string>()
    for (const l of locations) {
      if (l.environment_id && !map.has(l.environment_id)) {
        map.set(l.environment_id, l.environment_name || l.environment_id)
      }
    }
    if (binding?.environment_id && !map.has(binding.environment_id)) {
      map.set(binding.environment_id, binding.environment_id)
    }
    return [...map].map(([id, name]) => ({ id, name, active: id === environmentId }))
  })()
  // 命名空间只展示当前环境，避免跨环境命名空间混排
  const scopedLocations = environmentId
    ? locations.filter((l) => l.environment_id === environmentId)
    : locations
  const namespaces = [
    ...new Set(
      (scopedLocations.length > 0
        ? scopedLocations.map((l) => l.namespace)
        : environmentId && binding?.environment_id === environmentId && binding.namespace
          ? [binding.namespace]
          : []
      ).filter(Boolean),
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
  const canRollback = canRollbackPerm && !!latestDeployment && !dataStale
  const rollbackDisabledReason = !canRollbackPerm
    ? '当前账号无回滚权限（deployments:rollback）'
    : dataStale
      ? '正在切换环境，稍后可回滚'
      : !latestDeployment
        ? '暂无部署记录可回滚'
        : ''
  const rollbackMutation = useMutation({
    mutationFn: (reason: string) => rollbackDeployment(latestDeployment!.id, reason),
    onSuccess: () => {
      message.success('已触发回滚，可在部署历史中查看进度')
      void queryClient.invalidateQueries({
        queryKey: ['application-detail-deployments', app.id, environmentId ?? 'all'],
      })
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  // 毕业手动入口（接管 registered）：绑定转移 GitOps，发布/回滚/删除归应用生命周期。
  // 环境选项卡场景下按当前环境判断，避免毕业环境仍显示「已接管」
  const isTakeoverRegistered =
    app.takeover?.status === 'registered' &&
    (!environmentId || app.takeover.environment_id === environmentId)
  const isTakeoverRolledBack =
    app.takeover?.status === 'rolled_back' &&
    (!environmentId || app.takeover.environment_id === environmentId)
  const canEdit = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const members = useQuery({
    queryKey: ['application-members', app.id, user?.id],
    queryFn: () => listApplicationMembers(app.id),
    enabled: !!user && user.role !== 'admin' && isTakeoverRegistered && canEdit,
  })
  const canGraduate = canEdit && (user?.role === 'admin' ||
    members.data?.some((member) => member.user_id === user?.id && member.role === 'owner'))
  // 跨环境毕业：已有毕业绑定时，默认「转正保留」（登记本环境绑定，不丢其他环境）；
  // 可显式选择「解除离开」（旧行为，仅清 takeover 不登记新绑定）
  const crossEnvGraduation = isTakeoverRegistered && !!app.gitops
  const [graduateOpen, setGraduateOpen] = useState(false)
  const [graduateUnbindOnly, setGraduateUnbindOnly] = useState(false)
  const [unbindAcknowledged, setUnbindAcknowledged] = useState(false)
  const openGraduate = () => {
    setGraduateUnbindOnly(false)
    setUnbindAcknowledged(false)
    setGraduateOpen(true)
  }
  const graduateMutation = useMutation({
    mutationFn: (unbindOnly?: boolean) =>
      unbindOnly === undefined
        ? graduateApplication(app.id)
        : graduateApplication(app.id, { unbindOnly }),
    onSuccess: (_, unbindOnly) => {
      if (crossEnvGraduation && unbindOnly) {
        message.success('已解除当前环境接管绑定，未登记新环境（解除离开）')
      } else if (crossEnvGraduation) {
        message.success('毕业完成，本环境已登记为新绑定，其他环境保持不变')
      } else {
        message.success('毕业完成，绑定已转移为 GitOps 管理')
      }
      setGraduateOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['application', app.id] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })
  const moreItems = [
    {
      key: 'rollback',
      label: (
        <span>
          回滚最近部署
          {!canRollback && rollbackDisabledReason ? (
            <span style={{ color: ui.textTertiary, fontSize: 12 }}>（{rollbackDisabledReason}）</span>
          ) : null}
        </span>
      ),
      disabled: !canRollback,
      onClick: () => {
        rollbackForm.resetFields()
        setRollbackOpen(true)
      },
    },
    ...(isTakeoverRegistered && canGraduate
      ? [
          {
            key: 'graduate',
            label: '毕业（归属转移）',
            icon: <SwapOutlined aria-hidden="true" />,
            onClick: openGraduate,
          },
        ]
      : []),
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
          {envPills.map((e) => {
            const meta = envPillMeta(e.name)
            return (
              <span
                key={e.id}
                title={e.active ? '当前环境' : undefined}
                style={{
                  ...pillStyle(
                    meta.color,
                    e.active ? meta.bg : hexToRgba(ui.neutral, 0.05),
                    e.active ? `1px solid ${hexToRgba(meta.color, 0.45)}` : '1px solid transparent',
                  ),
                  fontWeight: e.active ? 600 : 400,
                  opacity: e.active ? 1 : 0.75,
                }}
              >
                <CloudOutlined style={{ fontSize: 13 }} />
                {e.name}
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
          {isTakeoverRegistered ? (
            <Tooltip title="该应用已由接管批次接管 GitOps 资源（托管中），首次发布成功后自动毕业，也可手动毕业">
              <span style={{ ...pillStyle(colors.warning, hexToRgba(colors.warning, 0.08)), cursor: 'default' }}>
                已接管（托管中）
              </span>
            </Tooltip>
          ) : null}
          {isTakeoverRolledBack ? (
            <Tooltip title="接管已回滚（ArgoCD 与模板仓文件已清理），可正常编辑发布或删除释放应用名">
              <span style={{ ...pillStyle(ui.neutral, hexToRgba(ui.neutral, 0.08)), cursor: 'default' }}>
                已回滚
              </span>
            </Tooltip>
          ) : null}
          {health ? statusPill(health.text, health.color, health.bg) : null}
          {sync ? statusPill(sync.text, sync.color, sync.bg) : null}
        </Space>
        {latestDeployment ? (
          <Space
            size={10}
            wrap
            split={<span style={{ color: 'var(--ud-border)' }}>|</span>}
            style={{ marginTop: 10, display: 'flex' }}
          >
            <Typography.Text type="secondary" style={{ fontSize: 13 }}>
              镜像{' '}
              <Typography.Text className="ud-mono" style={{ fontSize: 13 }}>
                {latestDeployment.image_tag}
              </Typography.Text>
            </Typography.Text>
            {dataStale ? (
              <span
                style={{ ...pillStyle(colors.warning, hexToRgba(colors.warning, 0.08)), cursor: 'default' }}
                title="正在切换环境，以下为上一环境的最近部署"
              >
                更新中
              </span>
            ) : null}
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
        <Tooltip
          title={
            syncDisabled
              ? '没有在途发布可重新同步；Git YAML 变更由 ArgoCD 自动同步（约 3 分钟），也可在“在 ArgoCD 中打开”里手动同步'
              : undefined
          }
        >
          <span style={{ display: 'inline-flex' }}>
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
          </span>
        </Tooltip>
        <Button onClick={onOpenLogs}>控制台日志</Button>
        <ApplicationEditor app={app} environmentId={environmentId} />
        <Dropdown menu={{ items: moreItems }} trigger={['click']}>
          <Button icon={<DownOutlined />} aria-label="更多操作" />
        </Dropdown>
      </Space>

      <Modal
        title={`毕业（归属转移）${app.name}`}
        open={graduateOpen}
        confirmLoading={graduateMutation.isPending}
        okButtonProps={{ disabled: crossEnvGraduation && graduateUnbindOnly && !unbindAcknowledged }}
        onOk={() => graduateMutation.mutate(crossEnvGraduation ? graduateUnbindOnly : undefined)}
        onCancel={() => setGraduateOpen(false)}
        okText="确认毕业"
        cancelText="取消"
      >
        <p>毕业后该应用的 GitOps 资源（ArgoCD Application、模板仓 values）从接管批次转入应用生命周期管理：</p>
        {crossEnvGraduation ? (
          <>
            <Typography.Text type="warning" style={{ display: 'block', margin: '8px 0' }}>
              该应用已有毕业绑定环境，本次为跨环境毕业。默认「转正保留」会把当前接管环境登记为该应用的新绑定，
              其他环境不会消失；选择「解除离开」则仅解除当前接管、不登记新环境（旧行为，本环境绑定将丢失）。
            </Typography.Text>
            <Radio.Group
              value={graduateUnbindOnly}
              onChange={(e) => {
                setGraduateUnbindOnly(e.target.value)
                if (!e.target.value) setUnbindAcknowledged(false)
              }}
              style={{ marginBottom: 8 }}
            >
              <Radio value={false}>转正保留（推荐）：登记本环境，其他环境不变</Radio>
              <Radio value={true}>解除离开：仅解除本环境接管，不登记新绑定</Radio>
            </Radio.Group>
            {graduateUnbindOnly ? (
              <Checkbox
                checked={unbindAcknowledged}
                onChange={(e) => setUnbindAcknowledged(e.target.checked)}
                style={{ display: 'block', marginBottom: 8 }}
              >
                我确认放弃本环境绑定（毕业后该环境从应用详情消失，不可恢复）
              </Checkbox>
            ) : null}
          </>
        ) : null}
        <ul style={{ paddingLeft: 20, margin: '8px 0' }}>
          <li>后续发布、回滚、删除走应用自身流程，接管批次整批回滚不再触碰该应用</li>
          <li>绑定元组随登记快照留痕于接管批次，审计可回溯</li>
          <li>接管任务详情中该项将标记为「已毕业」</li>
        </ul>
        <Typography.Text type="warning">
          毕业不可撤销，接管批次整批回滚也会跳过已毕业项。如需重新接管，先删除应用释放应用名；
          删除不会清理其 ArgoCD Application 与模板仓 values，重新登记接管前需自行处置这些既有资源。
        </Typography.Text>
      </Modal>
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
