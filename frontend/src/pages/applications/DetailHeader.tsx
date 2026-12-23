import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  ArrowRightOutlined,
  BranchesOutlined,
  CloudOutlined,
  DownOutlined,
  ReloadOutlined,
  RocketOutlined,
  SendOutlined,
  SwapOutlined,
  SyncOutlined,
} from '@ant-design/icons'
import { Alert, Button, Checkbox, Dropdown, Form, Input, Modal, Select, Space, Tag, Tooltip, Typography, message } from 'antd'
import dayjs from 'dayjs'
import ApplicationEditor from './ApplicationEditor'
import GraduateApplicationModal from './GraduateApplicationModal'
import WorkloadChangeConfirmModal from '../../components/deployment/WorkloadChangeConfirmModal'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, isAdminUser, PERM } from '../../auth/permissions'
import { listApplicationMembers } from '../../api/applications'
import { extractWorkloadChangeDetail, promoteDeployment, rollbackDeployment } from '../../api/deployments'
import { extractErrorMessage } from '../../api/client'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import RelativeTime from '../../components/ui/RelativeTime'
import StatusPill from '../../components/ui/StatusPill'
import { argoTone, environmentTone } from '../../components/ui/statusMeta'
import { ui } from '../../theme/tokens'
import type { Application } from '../../types/application'
import type { DeploymentRecord, PromoteDeploymentPayload, WorkloadChangeDetail } from '../../types/deployment'
import type { Environment } from '../../types/environment'
import { resolveEnvironmentBinding } from '../../utils/applicationBinding'

interface DetailHeaderProps {
  app: Application
  /** 当前环境选项卡的环境 ID：编辑应用的资源/副本跟随该环境的 values */
  environmentId?: string
  /** 当前环境名称：用于编辑应用弹窗提示上下文 */
  environmentName?: string
  /** 跳转到「部署配置」Tab */
  onOpenDeploymentConfig?: () => void
  /** 跳转到「流水线」Tab（主机环境发起部署时直达） */
  onOpenPipeline?: () => void
  /** 点击主「发布」按钮时触发（统一弹窗：K8s/主机） */
  onOpenPublish?: () => void
  /** 当前是否为非 K8s 主机部署环境 */
  isHostEnv?: boolean
  /** ArgoCD Live 状态（health/sync），来自最近一次部署记录的状态接口 */
  argocd?: { health: string; sync: string } | null
  /** 在 ArgoCD 控制台中打开该应用的完整 URL；环境无 ArgoCD 地址时为空 */
  argocdUrl?: string
  onSync: () => void
  syncing: boolean
  syncDisabled: boolean
  onOpenLogs: () => void
  latestDeployment?: DeploymentRecord | null
  /** 当前环境历史部署记录：用于回滚安全对比与定位上一稳定版本 */
  envDeployments?: DeploymentRecord[]
  /** 切换环境后的占位数据：仍展示上一环境记录，但标注陈旧并禁用回滚等操作 */
  dataStale?: boolean
  /** 环境字典：环境胶囊的生产标记以 is_production 为准，不再按名称猜 */
  environments?: Environment[]
}

// 白色圆角卡片承载的页头：
// 第一行 应用名 + 环境/命名空间/分支胶囊 + 健康/同步状态徽标；
// 第二行 镜像 Tag · 最近发布 + 操作人 · Commit 短哈希；
// 右侧操作组：同步（主）、控制台日志、编辑、···（回滚 / 在 ArgoCD 中打开）。
// 所有胶囊统一走 StatusPill，语义 tone 由 statusMeta 提供。

// Commit 短哈希跳转链接：按 GitLab 仓库规则拼 {repo}/-/commit/{sha}；非 GitLab 仓库不做跳转
function gitCommitUrl(gitRepo: string, sha: string): string | undefined {
  if (!gitRepo || !sha) return undefined
  const base = gitRepo.replace(/\.git$/, '').replace(/\/+$/, '')
  return `${base}/-/commit/${sha}`
}

export default function DetailHeader({
  app,
  environmentId,
  environmentName,
  onOpenDeploymentConfig,
  onOpenPipeline,
  onOpenPublish,
  isHostEnv = false,
  argocd,
  argocdUrl,
  onSync,
  syncing,
  syncDisabled,
  onOpenLogs,
  latestDeployment,
  envDeployments,
  dataStale,
  environments,
}: DetailHeaderProps) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const canSync = hasPerm(user, permissions, PERM.DeploymentsCreate)
  // 回滚与同步是后端两个独立权限（deployments:rollback / deployments:create），
  // 自定义角色可能只有其一，前端按真实权限门控，避免「可见可点但 403」
  const canRollbackPerm = hasPerm(user, permissions, PERM.DeploymentsRollback)

  const locations = app.deployment_locations ?? []
  // 当前环境的绑定优先：跨环境场景下避免毕业环境展示接管环境的分支/命名空间
  const binding = resolveEnvironmentBinding(app, environmentId)
  // 环境胶囊：展示全部部署环境，并凸显当前选中环境；仅绑定无位置时回退绑定环境（优先查环境字典名称，避免裸露 UUID）
  const envNames = new Map((environments ?? []).map((e) => [e.id, e.name]))
  const envPills = (() => {
    const map = new Map<string, string>()
    for (const l of locations) {
      if (l.environment_id && !map.has(l.environment_id)) {
        map.set(l.environment_id, l.environment_name || envNames.get(l.environment_id) || l.environment_id)
      }
    }
    if (binding?.environment_id && !map.has(binding.environment_id)) {
      map.set(binding.environment_id, envNames.get(binding.environment_id) || binding.environment_id)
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
  // 环境 ID → is_production：胶囊生产色以显式标记为准
  const envProduction = new Map((environments ?? []).map((e) => [e.id, e.is_production]))

  const commitUrl = latestDeployment?.target_revision
    ? gitCommitUrl(app.git_repo, latestDeployment.target_revision)
    : undefined

  // 回滚目标候选项：优先取本环境「除当前最新记录外的历史成功版本」（即真正的上一稳定版），
  // 若仅有一条成功记录或未传 envDeployments 时回退到 latestDeployment，兼顾安全对比与兼容
  const rollbackCandidates = useMemo(() => {
    const successes = (envDeployments ?? []).filter((d) => d.status === 'success')
    const others = latestDeployment ? successes.filter((d) => d.id !== latestDeployment.id) : successes
    if (others.length > 0) return others
    if (successes.length > 0) return successes
    return latestDeployment ? [latestDeployment] : []
  }, [envDeployments, latestDeployment])

  const [rollbackOpen, setRollbackOpen] = useState(false)
  const [rollbackTargetId, setRollbackTargetId] = useState<string>()
  const [rollbackForm] = Form.useForm<{ reason: string; restore_values?: boolean }>()
  const selectedRollbackTarget =
    rollbackCandidates.find((d) => d.id === rollbackTargetId) ?? rollbackCandidates[0] ?? latestDeployment ?? null

  useEffect(() => {
    if (rollbackOpen) {
      setRollbackTargetId(rollbackCandidates[0]?.id ?? latestDeployment?.id)
    }
  }, [rollbackOpen, rollbackCandidates, latestDeployment?.id])

  const canRollback = canRollbackPerm && !!selectedRollbackTarget && !dataStale
  const rollbackDisabledReason = !canRollbackPerm
    ? '当前账号无回滚权限（deployments:rollback）'
    : dataStale
      ? '正在切换环境，稍后可回滚'
      : !selectedRollbackTarget
        ? '暂无可回滚的历史部署'
        : ''
  const rollbackMutation = useMutation({
    mutationFn: ({ targetId, reason, restoreValues }: { targetId: string; reason: string; restoreValues?: boolean }) =>
      restoreValues ? rollbackDeployment(targetId, reason, true) : rollbackDeployment(targetId, reason),
    onSuccess: () => {
      message.success('已触发回滚，可在发布记录中查看进度')
      void queryClient.invalidateQueries({
        queryKey: ['application-detail-deployments', app.id, environmentId ?? 'all'],
      })
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  // 一键环境晋升（Promote）：将当前环境已验证成功的镜像直接发往其他 GitOps 环境，跳过重新构建
  const promoteTargetEnvs = useMemo(
    () =>
      (environments ?? []).filter(
        (env) => env.is_active && (env.env_type ?? 'gitops') !== 'host' && env.id !== environmentId,
      ),
    [environments, environmentId],
  )
  const canPromote =
    !isHostEnv &&
    canSync &&
    !!latestDeployment &&
    latestDeployment.status === 'success' &&
    !dataStale &&
    promoteTargetEnvs.length > 0
  const [promoteOpen, setPromoteOpen] = useState(false)
  const [promoteProdConfirmed, setPromoteProdConfirmed] = useState(false)
  const [promoteWorkloadDetail, setPromoteWorkloadDetail] = useState<WorkloadChangeDetail | null>(null)
  const [pendingPromoteBody, setPendingPromoteBody] = useState<PromoteDeploymentPayload | null>(null)
  const [promoteForm] = Form.useForm<{ target_environment_id: string; description?: string }>()
  const selectedPromoteEnvId = Form.useWatch('target_environment_id', promoteForm)
  const selectedPromoteEnv = promoteTargetEnvs.find((e) => e.id === selectedPromoteEnvId)

  useEffect(() => {
    setPromoteProdConfirmed(false)
  }, [selectedPromoteEnvId, promoteOpen])

  const promoteMutation = useMutation({
    mutationFn: ({ body, force }: { body: PromoteDeploymentPayload; force?: boolean }) =>
      promoteDeployment(latestDeployment!.id, { ...body, ...(force ? { force: true } : {}) }),
    onSuccess: (rec) => {
      message.success(
        rec.status === 'pending_approval'
          ? '晋升申请已提交审批，批准后将自动发布到目标环境'
          : '环境晋升已发起，正在跳转查看目标环境部署进度',
      )
      setPromoteOpen(false)
      setPromoteWorkloadDetail(null)
      setPendingPromoteBody(null)
      void queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', app.id] })
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] })
      navigate(`/deployments/${rec.id}`)
    },
    onError: (error, vars) => {
      const detail = extractWorkloadChangeDetail(error)
      if (detail) {
        setPendingPromoteBody(vars.body)
        setPromoteWorkloadDetail(detail)
        return
      }
      message.error(extractErrorMessage(error))
    },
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
    enabled: !!user && !isAdminUser(user) && isTakeoverRegistered && canEdit,
  })
  const canGraduate = canEdit && (isAdminUser(user) ||
    members.data?.some((member) => member.user_id === user?.id && member.role === 'owner'))
  // 跨环境毕业：已有毕业绑定时，默认「转正保留」（登记本环境绑定，不丢其他环境）；
  // 可显式选择「解除离开」（旧行为，仅清 takeover 不登记新绑定）
  const crossEnvGraduation =
    isTakeoverRegistered && (!!app.gitops || (app.gitops_bindings?.length ?? 0) > 0)
  const [graduateOpen, setGraduateOpen] = useState(false)
  const openGraduate = () => {
    setGraduateOpen(true)
  }
  const moreItems = [
    ...(!isHostEnv
      ? [
          {
            key: 'resync',
            label: (
              <span>
                重新同步到集群
                {syncDisabled ? (
                  <span style={{ color: ui.textTertiary, fontSize: 12 }}>（无在途发布）</span>
                ) : null}
              </span>
            ),
            icon: <ReloadOutlined spin={syncing} aria-hidden="true" />,
            disabled: syncDisabled || !canSync || syncing,
            onClick: onSync,
          },
        ]
      : []),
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
    ...(isTakeoverRegistered && syncDisabled
      ? [
          {
            key: 'takeover-sync',
            label: '前往接管工作台同步',
            icon: <SyncOutlined aria-hidden="true" />,
            onClick: () => navigate(`/takeover?q=${encodeURIComponent(app.name)}`),
          },
        ]
      : []),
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
          {envPills.map((e) => (
            <StatusPill
              key={e.id}
              tone={environmentTone(e.name, envProduction.get(e.id))}
              icon={<CloudOutlined />}
              active={e.active}
              title={e.active ? '当前环境' : undefined}
            >
              {e.name}
            </StatusPill>
          ))}
          {isHostEnv ? (
            <StatusPill tone="neutral" dot={false}>
              Docker 主机
            </StatusPill>
          ) : (
            namespaces.map((ns) => (
              <StatusPill key={ns} tone="neutral" dot={false}>
                ns: {ns}
              </StatusPill>
            ))
          )}
          {branch ? (
            <StatusPill tone="neutral" icon={<BranchesOutlined />}>
              {branch}
            </StatusPill>
          ) : null}
          {isTakeoverRegistered ? (
            <Tooltip title="该应用已由接管批次接管 GitOps 资源（托管中），首次发布成功后自动毕业，也可手动毕业">
              <StatusPill tone="warning">已接管（托管中）</StatusPill>
            </Tooltip>
          ) : null}
          {isTakeoverRolledBack ? (
            <Tooltip title="接管已回滚（ArgoCD 与模板仓文件已清理），可正常编辑发布或删除释放应用名">
              <StatusPill tone="neutral">已回滚</StatusPill>
            </Tooltip>
          ) : null}
          {argocd?.health ? (
            <StatusPill tone={argoTone('health', argocd.health)}>{argocd.health}</StatusPill>
          ) : null}
          {argocd?.sync ? (
            <StatusPill tone={argoTone('sync', argocd.sync)}>{argocd.sync}</StatusPill>
          ) : null}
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
              <StatusPill tone="warning" title="正在切换环境，以下为上一环境的最近部署">
                更新中
              </StatusPill>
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
          title={!canSync ? '当前账号无部署权限（deployments:create），请联系管理员' : undefined}
        >
          <span style={{ display: 'inline-flex' }}>
            <Button
              type="primary"
              icon={
                <span aria-hidden="true">
                  <RocketOutlined />
                </span>
              }
              disabled={!canSync}
              onClick={() => {
                if (onOpenPublish) {
                  onOpenPublish()
                  return
                }
                if (isHostEnv && onOpenPipeline) {
                  onOpenPipeline()
                  return
                }
                const sp = new URLSearchParams({ application: app.id })
                if (environmentId) sp.set('env', environmentId)
                navigate(`/deployments?${sp.toString()}`)
              }}
            >
              发布
            </Button>
          </span>
        </Tooltip>
        {canPromote && (
          <Tooltip title="将当前环境已验证的镜像直接发布到其他环境（如 dev → uat），跳过重新构建">
            <Button
              icon={<SendOutlined />}
              data-testid="header-promote-btn"
              onClick={() => {
                promoteForm.resetFields()
                setPromoteProdConfirmed(false)
                setPromoteOpen(true)
              }}
            >
              晋升
            </Button>
          </Tooltip>
        )}
        <Button onClick={onOpenLogs}>{isHostEnv ? 'Docker 日志' : '控制台日志'}</Button>
        <ApplicationEditor
          app={app}
          environmentId={environmentId}
          environmentName={environmentName}
          onOpenDeploymentConfig={onOpenDeploymentConfig}
        />
        <Dropdown menu={{ items: moreItems }} trigger={['click']}>
          <Button icon={<DownOutlined />} aria-label="更多操作" />
        </Dropdown>
      </Space>

      <GraduateApplicationModal
        app={app}
        open={graduateOpen}
        crossEnvGraduation={crossEnvGraduation}
        onClose={() => setGraduateOpen(false)}
      />
      <Modal
        title="安全回滚确认"
        open={rollbackOpen}
        width={580}
        confirmLoading={rollbackMutation.isPending}
        onOk={() =>
          rollbackForm
            .validateFields()
            .then(({ reason, restore_values }) =>
              rollbackMutation.mutateAsync({
                targetId: selectedRollbackTarget!.id,
                reason: reason || '-',
                restoreValues: restore_values,
              }),
            )
            .then(() => setRollbackOpen(false))
            .catch(() => undefined)
        }
        onCancel={() => setRollbackOpen(false)}
        okText="确认回滚"
        okButtonProps={{ danger: true, disabled: !selectedRollbackTarget }}
        cancelText="取消"
        destroyOnHidden
      >
        {selectedRollbackTarget && (
          <Space direction="vertical" size={14} style={{ width: '100%' }}>
            <div
              data-testid="rollback-version-compare"
              style={{
                display: 'grid',
                gridTemplateColumns: 'minmax(0, 1fr) auto minmax(0, 1fr)',
                alignItems: 'center',
                gap: 10,
                padding: '12px 14px',
                borderRadius: 10,
                border: '1px solid var(--ud-border)',
                background: 'var(--ud-bg-faint)',
              }}
            >
              <div style={{ minWidth: 0 }}>
                <Typography.Text type="secondary" style={{ fontSize: 11.5, display: 'block' }}>
                  当前线上版本
                </Typography.Text>
                <Typography.Text strong className="ud-mono" style={{ fontSize: 13 }} ellipsis>
                  {latestDeployment?.image_tag ?? '—'}
                </Typography.Text>
                {latestDeployment && (
                  <Typography.Text type="secondary" style={{ fontSize: 11.5, display: 'block', marginTop: 2 }}>
                    {latestDeployment.operator} · {dayjs(latestDeployment.created_at).format('MM-DD HH:mm')}
                  </Typography.Text>
                )}
              </div>
              <ArrowRightOutlined style={{ color: 'var(--ud-primary)', fontSize: 15 }} aria-hidden="true" />
              <div style={{ minWidth: 0 }}>
                <Typography.Text style={{ fontSize: 11.5, display: 'block', color: 'var(--ud-success)', fontWeight: 600 }}>
                  回滚目标版本
                </Typography.Text>
                <Typography.Text strong className="ud-mono" style={{ fontSize: 13 }} ellipsis>
                  {selectedRollbackTarget.image_tag}
                </Typography.Text>
                <Typography.Text type="secondary" style={{ fontSize: 11.5, display: 'block', marginTop: 2 }}>
                  {selectedRollbackTarget.operator} · {dayjs(selectedRollbackTarget.created_at).format('MM-DD HH:mm')}
                </Typography.Text>
              </div>
            </div>

            {rollbackCandidates.length > 1 && (
              <div>
                <Typography.Text style={{ fontSize: 12.5, display: 'block', marginBottom: 6 }}>
                  选择历史稳定版本
                </Typography.Text>
                <Select
                  style={{ width: '100%' }}
                  value={selectedRollbackTarget.id}
                  onChange={setRollbackTargetId}
                  options={rollbackCandidates.map((item, idx) => ({
                    value: item.id,
                    label: `${item.image_tag}${idx === 0 ? '（推荐 · 上一稳定版）' : ''} · ${item.operator} · ${dayjs(item.created_at).format('MM-DD HH:mm')}`,
                  }))}
                />
              </div>
            )}

            <Form form={rollbackForm} layout="vertical">
              {selectedRollbackTarget.git_commit_sha && (
                <Form.Item name="restore_values" valuePropName="checked" style={{ marginBottom: 10 }}>
                  <Checkbox>
                    同时还原该版本的配置快照（Commit{' '}
                    <Typography.Text code>{selectedRollbackTarget.git_commit_sha.slice(0, 8)}</Typography.Text>）
                  </Checkbox>
                </Form.Item>
              )}
              <Form.Item name="reason" label="回滚原因" rules={[{ required: true, message: '请填写回滚原因' }]}>
                <Input.TextArea rows={2} maxLength={200} placeholder="将记录到发布历史，例如：新版本接口报错，回退至上一稳定版" />
              </Form.Item>
            </Form>
          </Space>
        )}
      </Modal>

      <Modal
        title={
          <Space size={8}>
            <SendOutlined style={{ color: '#1677ff' }} />
            <span>环境晋升（{environmentName || '当前环境'} → 目标环境）</span>
          </Space>
        }
        open={promoteOpen}
        width={540}
        confirmLoading={promoteMutation.isPending}
        okText="确认晋升"
        cancelText="取消"
        okButtonProps={{
          disabled: !selectedPromoteEnvId || (!!selectedPromoteEnv?.is_production && !promoteProdConfirmed),
        }}
        onCancel={() => {
          if (!promoteMutation.isPending) setPromoteOpen(false)
        }}
        onOk={() => {
          void promoteForm.validateFields().then((vals) => {
            promoteMutation.mutate({
              body: {
                target_environment_id: vals.target_environment_id,
                description: vals.description?.trim() || undefined,
              },
            })
          })
        }}
        destroyOnHidden
      >
        {latestDeployment && (
          <Space direction="vertical" size={14} style={{ width: '100%' }}>
            <div
              style={{
                padding: '10px 12px',
                borderRadius: 10,
                border: '1px solid var(--ud-border)',
                background: 'var(--ud-bg-faint)',
                display: 'flex',
                flexDirection: 'column',
                gap: 4,
              }}
            >
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                将直接复用当前环境已验证通过的镜像（无需重新构建）
              </Typography.Text>
              <Space wrap size={8}>
                <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                  来源：{environmentName || latestDeployment.environment?.name || '当前环境'}
                </Tag>
                <Typography.Text strong className="ud-mono">
                  {latestDeployment.image_tag}
                </Typography.Text>
                {latestDeployment.image_digest && (
                  <Typography.Text type="secondary" code style={{ fontSize: 11 }}>
                    {latestDeployment.image_digest.slice(0, 19)}…
                  </Typography.Text>
                )}
              </Space>
            </div>

            <Form form={promoteForm} layout="vertical">
              <Form.Item
                name="target_environment_id"
                label="目标环境"
                rules={[{ required: true, message: '请选择要晋升到的目标环境' }]}
                extra="前端项目若在构建期写死了环境域名，请切到目标环境重新构建而非直接晋升。"
              >
                <Select
                  showSearch
                  optionFilterProp="label"
                  placeholder="选择目标环境（如 uat / prod）"
                  options={promoteTargetEnvs.map((env) => ({
                    value: env.id,
                    label: env.is_production ? `${env.name}（生产）` : env.name,
                  }))}
                />
              </Form.Item>
              <Form.Item name="description" label="发布说明（可选）">
                <Input.TextArea
                  rows={2}
                  maxLength={200}
                  placeholder={`留空自动记录：由 ${environmentName || '当前环境'} 晋升 ${latestDeployment.image_tag}`}
                />
              </Form.Item>
            </Form>

            {selectedPromoteEnv?.is_production && (
              <>
                <Alert
                  type="warning"
                  showIcon
                  message={`目标环境「${selectedPromoteEnv.name}」为生产环境`}
                  description="若已开启发布审批，提交后将进入审批流，审批通过后执行发布。"
                />
                <Checkbox
                  checked={promoteProdConfirmed}
                  onChange={(e) => setPromoteProdConfirmed(e.target.checked)}
                >
                  我已核对镜像版本无误，确认晋升到生产环境（{selectedPromoteEnv.name}）
                </Checkbox>
              </>
            )}
          </Space>
        )}
      </Modal>

      <WorkloadChangeConfirmModal
        open={promoteWorkloadDetail !== null}
        detail={promoteWorkloadDetail}
        loading={promoteMutation.isPending}
        onCancel={() => {
          setPromoteWorkloadDetail(null)
          setPendingPromoteBody(null)
        }}
        onConfirm={() => {
          if (!pendingPromoteBody) return
          const body = pendingPromoteBody
          setPromoteWorkloadDetail(null)
          setPendingPromoteBody(null)
          promoteMutation.mutate({ body, force: true })
        }}
      />
    </div>
  )
}
