import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueries, useQuery } from '@tanstack/react-query'
import { AuditOutlined, ReloadOutlined, SearchOutlined } from '@ant-design/icons'
import { Alert, Button, Input, Pagination, Segmented, Select, Space, Tabs } from 'antd'
import dayjs from 'dayjs'
import EmptyState from '../components/EmptyState'
import { getDeploymentApproval, listDeployments } from '../api/deployments'
import { listPipelineApprovals } from '../api/pipelines'
import { extractErrorMessage } from '../api/client'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import StatusPill from '../components/ui/StatusPill'
import type { DeploymentRecord } from '../types/deployment'
import type { PipelineApprovalItem } from '../types/pipeline'
import {
  TAB_LABEL,
  TAB_QUERY,
  expiryRemaining,
  slaWarning,
  type ApprovalKindFilter,
  type ApprovalTab,
  type DecisionTarget,
  type UnifiedApproval,
} from './approvals/approvalHelpers'
import { ApprovalRow, PipelineApprovalRow } from './approvals/ApprovalRows'
import {
  ApprovalDrawer,
  DecisionModal,
  PipelineApprovalDrawer,
} from './approvals/ApprovalDrawersAndModal'

const PAGE_SIZE = 20

export default function PendingApprovalsPage() {
  const navigate = useNavigate()
  const [tab, setTab] = useState<ApprovalTab>('pending')
  const [keyword, setKeyword] = useState('')
  const [kindFilter, setKindFilter] = useState<ApprovalKindFilter>('all')
  const [envFilter, setEnvFilter] = useState<string | undefined>(undefined)
  const [page, setPage] = useState(1)
  const [detail, setDetail] = useState<
    | { kind: 'deployment'; record: DeploymentRecord }
    | { kind: 'pipeline'; item: PipelineApprovalItem }
    | null
  >(null)
  const [decision, setDecision] = useState<DecisionTarget | null>(null)

  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canApprove = hasPerm(user, permissions, PERM.ApprovalsApprove)
  const canReject = hasPerm(user, permissions, PERM.ApprovalsReject)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['approvals', tab],
    queryFn: () => listDeployments({ ...TAB_QUERY[tab], page: 1, page_size: 50 }),
    refetchInterval: tab === 'pending' ? 60000 : false,
  })

  const pipelineQuery = useQuery({
    queryKey: ['pipeline-approvals', tab],
    queryFn: () => listPipelineApprovals({ status: tab, page: 1, page_size: 50 }),
    refetchInterval: tab === 'pending' ? 60000 : false,
    retry: false,
  })

  const items = useMemo<UnifiedApproval[]>(() => {
    const merged: UnifiedApproval[] = [
      ...(data?.items ?? []).map((record) => ({
        kind: 'deployment' as const,
        key: `deploy:${record.id}`,
        createdAt: record.created_at,
        updatedAt: record.updated_at,
        record,
      })),
      ...(pipelineQuery.data?.items ?? []).map((item) => ({
        kind: 'pipeline' as const,
        key: `pipeline:${item.id}`,
        createdAt: item.created_at,
        updatedAt: item.updated_at,
        item,
      })),
    ]
    return tab === 'pending'
      ? merged.sort((a, b) => dayjs(a.createdAt).valueOf() - dayjs(b.createdAt).valueOf())
      : merged.sort((a, b) => dayjs(b.updatedAt).valueOf() - dayjs(a.updatedAt).valueOf())
  }, [data, pipelineQuery.data, tab])

  // 记忆最近一次 pending 总数，切到「已通过 / 已拒绝」时标签角标不消失，且不额外发重复轮询
  const deployTotal = data?.total ?? (data?.items?.length ?? 0)
  const pipelineTotal = pipelineQuery.data?.total ?? (pipelineQuery.data?.items?.length ?? 0)
  const totalCombined = deployTotal + pipelineTotal
  const isTruncated = (data?.total ?? 0) > 50 || (pipelineQuery.data?.total ?? 0) > 50

  const rememberedPendingRef = useRef<number | null>(null)
  useEffect(() => {
    if (tab === 'pending' && (data !== undefined || pipelineQuery.data !== undefined)) {
      rememberedPendingRef.current = totalCombined
    }
  }, [tab, data, pipelineQuery.data, totalCombined])
  const pendingCountBadge = tab === 'pending' ? totalCombined : rememberedPendingRef.current

  const envOptions = useMemo(() => {
    const map = new Map<string, string>()
    for (const r of data?.items ?? []) {
      const name = r.environment?.name
      if (r.environment_id && name) map.set(r.environment_id, name)
    }
    return Array.from(map.entries()).map(([value, label]) => ({ value, label }))
  }, [data?.items])

  const hasFilters = Boolean(keyword.trim() || kindFilter !== 'all' || envFilter)

  const filteredItems = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return items.filter((entry) => {
      if (kindFilter !== 'all' && entry.kind !== kindFilter) return false
      if (envFilter) {
        if (entry.kind !== 'deployment' || entry.record.environment_id !== envFilter) return false
      }
      if (!q) return true
      if (entry.kind === 'deployment') {
        const r = entry.record
        const haystack = [
          r.application?.name,
          r.environment?.name,
          r.image_tag,
          r.operator,
          r.description,
        ]
          .filter(Boolean)
          .join(' ')
          .toLowerCase()
        return haystack.includes(q)
      }
      const p = entry.item
      const haystack = [p.application_name, p.node_name, p.triggered_by, p.comment]
        .filter(Boolean)
        .join(' ')
        .toLowerCase()
      return haystack.includes(q)
    })
  }, [items, keyword, kindFilter, envFilter])

  const pagedItems = useMemo(() => {
    const start = (page - 1) * PAGE_SIZE
    return filteredItems.slice(start, start + PAGE_SIZE)
  }, [filteredItems, page])

  // 仅对当前可见页的待审批部署单按需查询 expires_at（60s 缓存与抽屉共享），避免一次并发 50 个 N+1 请求
  const visiblePendingDeployIds = useMemo(
    () =>
      tab === 'pending'
        ? pagedItems
            .filter((e): e is Extract<UnifiedApproval, { kind: 'deployment' }> => e.kind === 'deployment')
            .map((e) => e.record.id)
        : [],
    [tab, pagedItems],
  )
  const approvalDetailQueries = useQueries({
    queries: visiblePendingDeployIds.map((deployId) => ({
      queryKey: ['approval-detail', deployId],
      queryFn: () => getDeploymentApproval(deployId),
      retry: false,
      staleTime: 60_000,
    })),
  })
  const expiresAtByDeploymentId = useMemo(() => {
    const map = new Map<string, string>()
    visiblePendingDeployIds.forEach((deployId, index) => {
      const expiresAt = approvalDetailQueries[index]?.data?.expires_at
      if (expiresAt) map.set(deployId, expiresAt)
    })
    return map
  }, [visiblePendingDeployIds, approvalDetailQueries])

  const loadingAny = isFetching || pipelineQuery.isFetching
  const refetchAll = () => {
    void refetch()
    void pipelineQuery.refetch()
  }

  const urgentCount = useMemo(() => {
    if (tab !== 'pending') return 0
    return items.filter((entry) => {
      const sla = slaWarning(entry.createdAt)
      if (sla) return true
      const exp =
        entry.kind === 'pipeline'
          ? expiryRemaining(entry.item.expires_at)
          : expiryRemaining(expiresAtByDeploymentId.get(entry.record.id))
      return Boolean(exp?.urgent)
    }).length
  }, [items, tab, expiresAtByDeploymentId])

  const deployCount = deployTotal
  const pipelineCount = pipelineTotal

  const subtitle = useMemo(() => {
    if (tab !== 'pending') {
      return isTruncated
        ? `共 ${totalCombined} 条${TAB_LABEL[tab]}记录（当前展示最近 ${items.length} 条）`
        : `${totalCombined} 条${TAB_LABEL[tab]}的审批记录`
    }
    if (items.length === 0) return '统一处理部署发布审批与 DAG 流水线人工审批，批准后自动继续执行'
    const first = items[0]
    const firstExpiresAt =
      first.kind === 'pipeline'
        ? first.item.expires_at
        : expiresAtByDeploymentId.get(first.record.id)
    const exp = expiryRemaining(firstExpiresAt)
    const truncSuffix = isTruncated ? `（当前仅展示最近 ${items.length} 条，更早记录已截断）` : ''
    return exp
      ? `${totalCombined} 条待处理 · 最早一条${exp.text}${truncSuffix}`
      : `${totalCombined} 条待处理 · 最早提交于 ${dayjs(first.createdAt).format('MM-DD HH:mm')}${truncSuffix}`
  }, [items, tab, expiresAtByDeploymentId, totalCombined, isTruncated])

  const resetFilters = () => {
    setKeyword('')
    setKindFilter('all')
    setEnvFilter(undefined)
    setPage(1)
  }

  return (
    <div>
      <PageHeader
        title="待审批"
        subtitle={subtitle}
        extra={
          <Space wrap>
            <StatusPill tone="warning">SLA 4 小时</StatusPill>
            <Button icon={<ReloadOutlined />} onClick={refetchAll} loading={loadingAny}>
              刷新
            </Button>
          </Space>
        }
      />

      <div className="ud-statline" style={{ marginBottom: 14 }}>
        <div className="ud-statline-cell">
          <span className="ud-statline-label">{TAB_LABEL[tab]}总数</span>
          <span className="ud-statline-val">{totalCombined}</span>
        </div>
        <div className="ud-statline-cell">
          <span className="ud-statline-label">部署 / 流水线</span>
          <span className="ud-statline-val">
            {deployCount} / {pipelineCount}
          </span>
        </div>
        <div className="ud-statline-cell">
          <span className="ud-statline-label">临近或超 SLA</span>
          <span className="ud-statline-val" data-tone={urgentCount > 0 ? 'warn' : undefined}>
            {tab === 'pending' ? urgentCount : '—'}
          </span>
        </div>
        <div className="ud-statline-cell">
          <span className="ud-statline-label">职责分离 (SoD)</span>
          <span className="ud-statline-val" style={{ fontSize: 13 }}>
            本人发起禁自批
          </span>
        </div>
      </div>

      <GlassCard
        title={
          <Space>
            <AuditOutlined />
            <span>审批中心（部署与流水线）</span>
          </Space>
        }
      >
        <Tabs
          activeKey={tab}
          onChange={(key) => {
            setDetail(null)
            setTab(key as ApprovalTab)
            setEnvFilter(undefined)
            setPage(1)
          }}
          items={(['pending', 'approved', 'rejected'] as ApprovalTab[]).map((key) => ({
            key,
            label:
              key === 'pending' && pendingCountBadge != null && pendingCountBadge > 0
                ? `${TAB_LABEL[key]} · ${pendingCountBadge}`
                : TAB_LABEL[key],
          }))}
        />

        {(items.length > 0 || hasFilters) && (
          <div className="ud-approval-toolbar" role="group" aria-label="审批筛选">
            <Input
              allowClear
              prefix={<SearchOutlined />}
              placeholder="搜索应用、镜像 Tag、节点或发起人"
              aria-label="搜索审批记录"
              className="ud-approval-toolbar-search"
              value={keyword}
              onChange={(e) => {
                setKeyword(e.target.value)
                setPage(1)
              }}
            />
            <Segmented
              aria-label="审批类型"
              value={kindFilter}
              onChange={(val) => {
                setKindFilter(val as ApprovalKindFilter)
                setPage(1)
              }}
              options={[
                { label: '全部类型', value: 'all' },
                { label: '部署发布', value: 'deployment' },
                { label: 'DAG 节点', value: 'pipeline' },
              ]}
            />
            {envOptions.length > 0 && (
              <Select
                allowClear
                aria-label="筛选环境"
                placeholder="全部环境"
                style={{ minWidth: 132 }}
                value={envFilter}
                options={envOptions}
                onChange={(val) => {
                  setEnvFilter(val)
                  setPage(1)
                }}
              />
            )}
            {hasFilters && (
              <Button onClick={resetFilters}>重置筛选</Button>
            )}
          </div>
        )}

        {isError && items.length === 0 ? (
          <Alert
            type="error"
            showIcon
            message="审批列表加载失败"
            description={extractErrorMessage(error)}
            action={
              <Button size="small" onClick={refetchAll}>
                重试
              </Button>
            }
          />
        ) : (
          <>
            {isError && (
              <Alert
                type="error"
                showIcon
                style={{ marginBottom: 12 }}
                message="部署审批列表加载失败，当前仅展示流水线审批"
                description={extractErrorMessage(error)}
                action={
                  <Button size="small" onClick={() => void refetch()}>
                    重试
                  </Button>
                }
              />
            )}
            {pipelineQuery.isError && (
              <Alert
                type="warning"
                showIcon
                style={{ marginBottom: 12 }}
                message="流水线审批列表加载失败，当前仅展示部署审批"
                action={
                  <Button size="small" onClick={() => void pipelineQuery.refetch()}>
                    重试
                  </Button>
                }
              />
            )}
            {isTruncated && (
              <Alert
                type="warning"
                showIcon
                style={{ marginBottom: 12 }}
                message={
                  tab === 'pending'
                    ? `当前共有 ${totalCombined} 条待审批记录，单次最多加载前 50 条部署审批与 50 条流水线审批；部分较早提交的待审批单未在当前页展示，请优先处理积压审批单`
                    : `当前共有 ${totalCombined} 条${TAB_LABEL[tab]}记录，列表仅展示最近 ${items.length} 条`
                }
              />
            )}
            {filteredItems.length === 0 && !loadingAny ? (
              hasFilters ? (
                <EmptyState
                  description="未找到符合筛选条件的审批记录"
                  action={{ label: '重置筛选', onClick: resetFilters }}
                  kind="approval"
                />
              ) : tab === 'pending' ? (
                <EmptyState
                  description={
                    canDeploy
                      ? '当前没有待审批的部署或流水线申请，去「部署控制台」发起一个？'
                      : '当前没有待审批的部署或流水线申请'
                  }
                  action={
                    canDeploy
                      ? { label: '前往部署控制台', onClick: () => navigate('/deployments') }
                      : undefined
                  }
                  kind="approval"
                />
              ) : (
                <EmptyState description={`暂无${TAB_LABEL[tab]}的审批记录`} kind="approval" />
              )
            ) : (
              <>
                <div className="ud-approval-list" aria-busy={loadingAny}>
                  {pagedItems.map((entry) =>
                    entry.kind === 'deployment' ? (
                      <ApprovalRow
                        key={entry.key}
                        record={entry.record}
                        tab={tab}
                        expiresAt={expiresAtByDeploymentId.get(entry.record.id)}
                        canApprove={canApprove}
                        canReject={canReject}
                        currentUsername={user?.username}
                        onOpen={() => setDetail({ kind: 'deployment', record: entry.record })}
                        onDecide={(action) => setDecision({ kind: 'deployment', record: entry.record, action })}
                      />
                    ) : (
                      <PipelineApprovalRow
                        key={entry.key}
                        item={entry.item}
                        tab={tab}
                        canApprove={canApprove}
                        canReject={canReject}
                        currentUsername={user?.username}
                        onOpen={() => setDetail({ kind: 'pipeline', item: entry.item })}
                        onOpenRun={() => navigate(`/pipelines/dag-runs/${entry.item.run_id}`)}
                        onDecide={(action) => setDecision({ kind: 'pipeline', item: entry.item, action })}
                      />
                    ),
                  )}
                </div>
                {filteredItems.length > PAGE_SIZE && (
                  <Pagination
                    className="ud-record-pagination"
                    size="small"
                    current={page}
                    pageSize={PAGE_SIZE}
                    total={filteredItems.length}
                    showSizeChanger={false}
                    onChange={(p) => setPage(p)}
                  />
                )}
              </>
            )}
          </>
        )}
      </GlassCard>
      {detail?.kind === 'deployment' && (
        <ApprovalDrawer
          record={detail.record}
          tab={tab}
          onClose={() => setDetail(null)}
          onDecide={(action) => setDecision({ kind: 'deployment', record: detail.record, action })}
        />
      )}
      {detail?.kind === 'pipeline' && (
        <PipelineApprovalDrawer
          item={detail.item}
          onClose={() => setDetail(null)}
          onOpenRun={() => navigate(`/pipelines/dag-runs/${detail.item.run_id}`)}
          onDecide={(action) => setDecision({ kind: 'pipeline', item: detail.item, action })}
        />
      )}
      {decision && (
        <DecisionModal
          key={`${decision.kind}-${decision.kind === 'deployment' ? decision.record.id : decision.item.id}-${decision.action}`}
          target={decision}
          onClose={() => setDecision(null)}
          onSuccess={() => {
            setDecision(null)
            setDetail(null)
          }}
        />
      )}
    </div>
  )
}
