import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Alert, Button, List, Modal, Spin, Tag, Tooltip, Typography } from 'antd'
import { getDeploymentEvents } from '../../api/deployments'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import { radius, ui } from '../../theme/tokens'
import RelativeTime from '../../components/ui/RelativeTime'
import type { ApplicationRuntimeConfig } from '../../types/application'
import type { PodSummary } from '../../types/pod'

interface GitOpsHealthBannerProps {
  /** 集群实际运行记录（读取自 Deployment） */
  rows: ApplicationRuntimeConfig[]
  loading: boolean
  /** 集群 Pod 列表：用于点名异常 Pod 与 waiting reason */
  pods?: PodSummary[]
  /** ArgoCD health（Progressing 不视为异常，页头徽标单独呈现） */
  argocdHealth?: string | null
  /** 最近一次部署记录 id：查看 Pod 事件接口按部署记录寻址 */
  deploymentId?: string
  /** 是否开启制品库能力（决定是否显示「在制品中查找该 Tag」） */
  artifactsEnabled?: boolean
  onOpenPods: () => void
  onOpenArtifacts: () => void
  onSync: () => void
  syncing: boolean
  syncDisabled: boolean
}

const IMAGE_PULL_REASONS = ['ImagePullBackOff', 'ErrImagePull']
const CRASH_REASONS = ['CrashLoopBackOff']
const UNHEALTHY_HEALTH = ['Degraded', 'Missing', 'Suspended', 'Unknown']

/** 异常 Pod 择优：拉取镜像 > 崩溃重启 > Pending > 其他 reason > 非 Running */
function pickBadPod(pods?: PodSummary[]): PodSummary | undefined {
  if (!pods || pods.length === 0) return undefined
  return (
    pods.find((p) => p.reason && IMAGE_PULL_REASONS.includes(p.reason)) ??
    pods.find((p) => p.reason && CRASH_REASONS.includes(p.reason)) ??
    pods.find((p) => p.reason === 'Pending') ??
    pods.find((p) => p.reason) ??
    pods.find((p) => p.status && p.status !== 'Running' && p.status !== 'Succeeded')
  )
}

/** Pod 事件弹窗：按部署记录 + Pod 名拉取事件（接口 /deployments/{id}/events） */
function PodEventsModal({
  open,
  deploymentId,
  podName,
  onClose,
}: {
  open: boolean
  deploymentId?: string
  podName?: string
  onClose: () => void
}) {
  const eventsQuery = useQuery({
    queryKey: ['application-banner-events', deploymentId, podName],
    queryFn: () => getDeploymentEvents(deploymentId!, podName),
    enabled: open && !!deploymentId,
  })
  return (
    <Modal
      title={`Pod 事件${podName ? ` · ${podName}` : ''}`}
      open={open}
      footer={null}
      onCancel={onClose}
      width={720}
      destroyOnHidden
    >
      {eventsQuery.isLoading ? (
        <div style={{ textAlign: 'center', padding: 24 }}>
          <Spin />
        </div>
      ) : eventsQuery.isError ? (
        <Typography.Text type="danger">事件读取失败，请稍后重试。</Typography.Text>
      ) : (eventsQuery.data ?? []).length === 0 ? (
        <Typography.Text type="secondary">暂无事件记录。</Typography.Text>
      ) : (
        <List
          size="small"
          dataSource={eventsQuery.data}
          renderItem={(e) => (
            <List.Item style={{ padding: '8px 0' }}>
              <div style={{ minWidth: 0 }}>
                <span style={{ display: 'inline-flex', gap: 8, alignItems: 'center' }}>
                  <Tag color={e.type === 'Warning' ? 'error' : 'default'} style={{ marginInlineEnd: 0 }}>
                    {e.reason}
                  </Tag>
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    {e.count} 次 · 最近 {e.last_seen}
                  </Typography.Text>
                </span>
                <Typography.Paragraph style={{ marginBottom: 0, marginTop: 4, fontSize: 13 }}>
                  {e.message}
                </Typography.Paragraph>
              </div>
            </List.Item>
          )}
        />
      )}
    </Modal>
  )
}

/**
 * GitOps vs Live 异常告警横幅：仅在副本未就绪、读取失败或 ArgoCD health 异常时渲染。
 * 按 Pod waiting reason 给出对症的排查动作（全部描边样式），不统一给「重新 Sync」。
 */
export default function GitOpsHealthBanner({
  rows,
  loading,
  pods,
  argocdHealth,
  deploymentId,
  artifactsEnabled = false,
  onOpenPods,
  onOpenArtifacts,
  onSync,
  syncing,
  syncDisabled,
}: GitOpsHealthBannerProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canManageSettings = hasPerm(user, permissions, PERM.SettingsManage)
  const [eventsOpen, setEventsOpen] = useState(false)
  if (loading && rows.length === 0) return null
  const live = rows.filter((r) => !r.not_found)
  if (live.length === 0 && !(argocdHealth && UNHEALTHY_HEALTH.includes(argocdHealth))) return null

  const totalReady = live.reduce((sum, r) => sum + r.ready_replicas, 0)
  const totalDesired = live.reduce((sum, r) => sum + r.desired_replicas, 0)
  const degraded = live.some((r) => !r.error && r.ready_replicas < r.desired_replicas)
  const failedRead = live.filter((r) => r.error)
  const unhealthyHealth = !!argocdHealth && UNHEALTHY_HEALTH.includes(argocdHealth)
  if (!degraded && failedRead.length === 0 && !unhealthyHealth) return null

  const badPod = pickBadPod(pods)
  const badReason = badPod?.reason ?? ''
  const badImage = badPod?.containers?.[0]?.image

  // 标题描述具体问题 + 开始时间（以异常 Pod 创建时间近似，接口无状态转换时间）
  const title = (() => {
    let text: string
    if (failedRead.length > 0 && !degraded) {
      text = '运行状态读取失败'
    } else if (IMAGE_PULL_REASONS.includes(badReason)) {
      text = '镜像拉取失败，应用不可用'
    } else if (CRASH_REASONS.includes(badReason)) {
      text = 'Pod 反复崩溃，应用可能不可用'
    } else if (badReason === 'Pending') {
      text = 'Pod 处于 Pending，未能调度运行'
    } else {
      text = '集群运行副本数不符合期望'
    }
    return (
      <span style={{ display: 'inline-flex', alignItems: 'baseline', gap: 8 }}>
        {text}
        {badPod?.created_at ? (
          <Typography.Text type="secondary" style={{ fontSize: 12, fontWeight: 400 }}>
            约 <RelativeTime value={badPod.created_at} suffix=" 开始" />
          </Typography.Text>
        ) : null}
      </span>
    )
  })()

  // 对症操作按钮（全部描边；第一动作红色描边强调）
  const viewEventsBtn =
    deploymentId && badPod ? (
      <Button key="events" onClick={() => setEventsOpen(true)}>
        查看 Pod 事件
      </Button>
    ) : null
  const action = (() => {
    if (IMAGE_PULL_REASONS.includes(badReason)) {
      return (
        <span style={{ display: 'inline-flex', gap: 10, flexWrap: 'wrap' }}>
          {artifactsEnabled && (
            <Button danger onClick={onOpenArtifacts}>
              在制品中查找该 Tag
            </Button>
          )}
          {canManageSettings && (
            <Button onClick={() => navigate('/settings?tab=credentials')}>检查仓库凭证</Button>
          )}
          {viewEventsBtn}
        </span>
      )
    }
    if (CRASH_REASONS.includes(badReason)) {
      return (
        <span style={{ display: 'inline-flex', gap: 10, flexWrap: 'wrap' }}>
          <Button danger onClick={onOpenPods}>
            查看日志
          </Button>
          {viewEventsBtn}
        </span>
      )
    }
    if (badReason === 'Pending') {
      return (
        <span style={{ display: 'inline-flex', gap: 10, flexWrap: 'wrap' }}>
          <Button danger onClick={viewEventsBtn ? () => setEventsOpen(true) : undefined} disabled={!viewEventsBtn}>
            查看事件
          </Button>
        </span>
      )
    }
    // 副本偏差 / health 异常：给出 Sync 与 Pod 事件入口
    return (
      <span style={{ display: 'inline-flex', gap: 10, flexWrap: 'wrap' }}>
        {!failedRead.length ? (
          <Tooltip
            title={
              syncDisabled
                ? '没有在途发布可重新同步；ArgoCD 正在自动收敛，可等待约 3 分钟或到 ArgoCD 控制台手动同步'
                : undefined
            }
          >
            <span style={{ display: 'inline-flex' }}>
              <Button danger icon={undefined} loading={syncing} disabled={syncDisabled} onClick={onSync}>
                同步
              </Button>
            </span>
          </Tooltip>
        ) : null}
        {viewEventsBtn}
      </span>
    )
  })()

  return (
    <>
      <Alert
        type="error"
        showIcon
        message={title}
        description={
          <div>
            <span style={{ display: 'block' }}>
              期望 <Typography.Text strong style={{ color: ui.dangerText }}>{totalDesired}</Typography.Text> 个副本，
              实际 <Typography.Text strong style={{ color: ui.dangerText }}>{totalReady}</Typography.Text>{' '}
              个就绪
              {badPod ? (
                <>
                  。Pod{' '}
                  <Typography.Text className="ud-mono" style={{ fontSize: 12 }} code>
                    {badPod.name}
                  </Typography.Text>{' '}
                  处于{' '}
                  <Typography.Text strong style={{ color: ui.dangerText }}>
                    {badReason || badPod.status}
                  </Typography.Text>
                </>
              ) : null}
              。
            </span>
            {IMAGE_PULL_REASONS.includes(badReason) && badImage ? (
              <ul style={{ margin: '10px 0 0', paddingInlineStart: 18, fontSize: 13, color: ui.dangerText }}>
                <li>
                  镜像 <Typography.Text className="ud-mono" style={{ fontSize: 12 }} code>{badImage}</Typography.Text>{' '}
                  在仓库中可能不存在
                </li>
                <li>或集群的镜像拉取凭证（imagePullSecret）已失效</li>
              </ul>
            ) : null}
            {failedRead.length > 0 ? (
              <span style={{ display: 'block', marginTop: 8 }}>
                {failedRead.map((r) => (
                  <Tag key={`${r.environment_id}-${r.namespace}`} color="error" style={{ marginInlineEnd: 8 }}>
                    {r.environment_name}：{r.error}
                  </Tag>
                ))}
              </span>
            ) : null}
          </div>
        }
        action={action}
        style={{ marginBottom: 16, borderRadius: radius.control }}
      />
      <PodEventsModal
        open={eventsOpen}
        deploymentId={deploymentId}
        podName={badPod?.name}
        onClose={() => setEventsOpen(false)}
      />
    </>
  )
}
