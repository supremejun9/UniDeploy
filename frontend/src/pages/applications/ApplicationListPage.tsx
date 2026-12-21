import { useEffect, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, MoreOutlined, PlusOutlined, ReloadOutlined, RightOutlined } from '@ant-design/icons'
import { Alert, Button, Checkbox, Dropdown, Input, Modal, Select, Space, Table, Tag, Tooltip, message } from 'antd'
import type { ColumnsType, TablePaginationConfig } from 'antd/es/table'
import {
  deleteApplication,
  listApplications,
  listDeploymentLocationOptions,
  listManagedArgoApps,
  listLiveCleanupTargets,
} from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { invalidateApplications } from '../../api/queryKeys'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm, isAdminUser, isOpsOrAdminUser } from '../../auth/permissions'
import EmptyState from '../../components/EmptyState'
import PrimaryButton from '../../components/ui/PrimaryButton'
import GlassCard from '../../components/ui/GlassCard'
import PageHeader from '../../components/ui/PageHeader'
import RelativeTime from '../../components/ui/RelativeTime'
import { alpha, colors, fontMono, hexToRgba, ui } from '../../theme/tokens'
import { pageParam } from '../../utils/params'
import type { Application, DeploymentLocation } from '../../types/application'
import CreateApplicationModal from './CreateApplicationModal'

const monoText: React.CSSProperties = { fontFamily: fontMono, fontSize: 12 }

// 状态 Tab 快捷筛选：计数来自 with_runtime 装配的全量健康统计
const STATUS_TABS = [
  { key: '', label: '全部应用', countKey: 'total' as const, danger: false },
  { key: 'healthy', label: '运行正常', countKey: 'healthy' as const, danger: false },
  { key: 'unhealthy', label: '异常告警', countKey: 'unhealthy' as const, danger: true },
]

export default function ApplicationListPage() {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDelete = hasPerm(user, permissions, PERM.ApplicationsDelete)
  const canCreate = hasPerm(user, permissions, PERM.ApplicationsCreate)
  const canLiveCleanup = isOpsOrAdminUser(user)

  // 筛选状态 URL 化：q/environment_id/namespace/status/page/page_size 写入地址栏，刷新/分享可还原
  const [searchParams, setSearchParams] = useSearchParams()
  const params = {
    q: searchParams.get('q') ?? '',
    environment_id: searchParams.get('environment_id') ?? undefined,
    namespace: searchParams.get('namespace') ?? undefined,
    status: (searchParams.get('status') ?? '') as '' | 'healthy' | 'unhealthy',
    page: pageParam(searchParams, 'page', 1),
    page_size: pageParam(searchParams, 'page_size', 20),
  }
  const setParams = (updater: (p: typeof params) => typeof params) => {
    const next = updater(params)
    const sp = new URLSearchParams(searchParams)
    const entries: Record<string, string | undefined> = {
      q: next.q || undefined,
      environment_id: next.environment_id,
      namespace: next.namespace,
      status: next.status || undefined,
      page: next.page === 1 ? undefined : String(next.page),
      page_size: next.page_size === 20 ? undefined : String(next.page_size),
    }
    for (const [k, v] of Object.entries(entries)) {
      if (v) sp.set(k, v)
      else sp.delete(k)
    }
    setSearchParams(sp, { replace: true })
  }
  const [searchText, setSearchText] = useState(() => searchParams.get('q') ?? '')
  const [createOpen, setCreateOpen] = useState(false)
  const [deleting, setDeleting] = useState<Application | null>(null)
  const [cleanupEvidence, setCleanupEvidence] = useState<{ confirmation: string; reason: string } | null>(null)
  const [historicalSeen, setHistoricalSeen] = useState<string | null>(null)
  // 实时可选清理（自建应用）：勾选环境 + 输入应用名确认；切换应用时重置
  const [cleanupArgoChecked, setCleanupArgoChecked] = useState<string[]>([])
  const [cleanupGitChecked, setCleanupGitChecked] = useState<string[]>([])
  const [cleanupConfirmName, setCleanupConfirmName] = useState('')
  useEffect(() => {
    setCleanupArgoChecked([])
    setCleanupGitChecked([])
    setCleanupConfirmName('')
  }, [deleting?.id])

  const { data, isFetching, error: listError, refetch } = useQuery({
    // queryKey 展开为原始值，避免 params 每次渲染生成新对象导致无谓 refetch
    queryKey: [
      'applications',
      params.q,
      params.environment_id,
      params.namespace,
      params.status,
      params.page,
      params.page_size,
    ],
    queryFn: () =>
      listApplications({
        q: params.q || undefined,
        environment_id: params.environment_id,
        namespace: params.namespace,
        status: params.status || undefined,
        page: params.page,
        page_size: params.page_size,
        with_runtime: true,
      }),
    placeholderData: keepPreviousData,
  })
  // 部署位置选项：同一应用可部署在多个环境/命名空间，选项按位置维度去重；
  // 选定环境后命名空间选项只取该环境的部署位置（环境→命名空间级联）
  const { data: locationOptions } = useQuery({
    queryKey: ['application-deployment-locations', params.environment_id],
    queryFn: () => listDeploymentLocationOptions(params.environment_id),
    staleTime: 60_000,
  })

  const {
    data: deletionPreview,
    isFetching: managedLoading,
    error: managedError,
    refetch: refetchDeletionPreview,
  } = useQuery({
    queryKey: ['managed-argo-apps', deleting?.id],
    queryFn: () => listManagedArgoApps(deleting!.id),
    enabled: !!deleting,
    retry: false,
  })
  const cleanupInProgress = deletionPreview?.in_progress ?? false
  const hasHistoricalPlan = cleanupInProgress || !!deletionPreview?.confirmation || !!deletionPreview?.items.length
  const needsVerification = hasHistoricalPlan || (!!deleting && historicalSeen === deleting.id)
  // 实时清理目标：仅在无历史清单路径时读取（接管应用走核验收尾；控制项对管理员与运维开放）
  const {
    data: liveCleanupPreview,
    isFetching: liveCleanupLoading,
    error: liveCleanupError,
  } = useQuery({
    queryKey: ['live-cleanup-targets', deleting?.id],
    queryFn: () => listLiveCleanupTargets(deleting!.id),
    enabled: !!deleting && !needsVerification,
    retry: false,
  })
  const liveTargets = liveCleanupPreview?.targets ?? []
  const anyCleanupChecked = cleanupArgoChecked.length > 0 || cleanupGitChecked.length > 0
  const cleanupNameValid = !!deleting && cleanupConfirmName.trim() === deleting.name
  useEffect(() => {
    if (deleting && hasHistoricalPlan) setHistoricalSeen(deleting.id)
  }, [deleting, hasHistoricalPlan])
  useEffect(() => {
    if (!managedLoading && !managedError) {
      setCleanupEvidence((prior) => prior?.confirmation === deletionPreview?.confirmation ? prior : null)
    }
  }, [deletionPreview?.confirmation, managedLoading, managedError])
  const reason = cleanupEvidence?.confirmation === deletionPreview?.confirmation ? cleanupEvidence?.reason.trim() ?? '' : ''
  const validReason = reason.length > 0 && new TextEncoder().encode(reason).length <= 1000
  const cleanupReady = anyCleanupChecked && cleanupNameValid && validReason && !liveCleanupLoading && !liveCleanupError
  const deleteDisabled = !canDelete || managedLoading || !!managedError || !deletionPreview ||
    (needsVerification && (!cleanupInProgress || deletionPreview.cleanup_git_files || !isAdminUser(user) || !deletionPreview.confirmation || !validReason))

  const deleteMutation = useMutation({
    mutationFn: ({ id, historical, liveCleanup }: { id: string; historical?: { confirmation: string; reason: string }; liveCleanup?: { argoEnvIds: string[]; gitEnvIds: string[]; confirmed: string; reason: string } }) =>
      deleteApplication(id, historical, liveCleanup),
    retry: false,
    onSuccess: async () => {
      message.success(anyCleanupChecked ? '应用记录与外部清理已完成' : '平台应用记录已删除')
      setDeleting(null)
      await invalidateApplications(queryClient)
    },
    onError: async (error, { id }) => {
      message.error(extractErrorMessage(error))
      setCleanupEvidence((prior) => prior && { ...prior, reason: '' })
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['managed-argo-apps', id] }),
        queryClient.invalidateQueries({ queryKey: ['live-cleanup-targets', id] }),
      ])
    },
  })

  const counts = data?.status_counts
  const filtered = !!(params.status || params.q || params.environment_id || params.namespace)

  // 位置列通用渲染：多部署位置逐个 Tag 展示；未部署过显示灰色占位
  const renderLocations = (
    record: Application,
    pick: (l: DeploymentLocation) => string,
    tagColor: (v: string, record: Application) => string,
  ) => {
    const locs = record.deployment_locations ?? []
    if (locs.length === 0) return <span style={{ color: ui.textTertiary }}>未部署</span>
    const values = [...new Set(locs.map(pick).filter(Boolean))]
    return (
      <Space size={4} wrap>
        {values.map((v) => (
          <Tag key={v} color={tagColor(v, record)} style={{ marginInlineEnd: 0 }}>
            {v}
          </Tag>
        ))}
      </Space>
    )
  }

  const columns: ColumnsType<Application> = [
    {
      title: '部署环境',
      dataIndex: 'deployment_locations',
      width: 110,
      responsive: ['md'],
      // 生产环境以显式 is_production 标记渲染红色，非生产沿用蓝色
      render: (_, record) =>
        renderLocations(record, (l) => l.environment_name, (v) =>
          (record.deployment_locations ?? []).some((l) => l.environment_name === v && l.is_production)
            ? 'red'
            : 'blue',
        ),
    },
    {
      title: '命名空间',
      dataIndex: 'deployment_locations',
      width: 130,
      responsive: ['md'],
      // default 命名空间弱化为灰色，业务命名空间用紫色代码徽标区分
      render: (_, record) =>
        renderLocations(record, (l) => l.namespace, (v) =>
          v === 'default' ? 'default' : 'purple',
        ),
    },
    {
      title: '应用名称',
      dataIndex: 'name',
      width: 220,
      render: (_, record) => (
        <Space size={8}>
          <RuntimeDot app={record} />
          <Link to={`/applications/${record.id}`} style={{ fontWeight: 600 }}>
            {record.name}
          </Link>
        </Space>
      ),
    },
    {
      title: 'Git 仓库',
      dataIndex: 'git_repo',
      ellipsis: true,
      width: 240,
      render: (repo: string) =>
        repo ? (
          <a
            href={repo}
            target="_blank"
            rel="noreferrer"
            title={repo}
            style={{
              ...monoText,
              color: ui.textSecondary,
              display: 'inline-block',
              maxWidth: 220,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              verticalAlign: 'bottom',
            }}
          >
            {repo.replace(/^https?:\/\//, '')}
          </a>
        ) : (
          <span style={{ color: ui.textTertiary }}>未配置源码仓库</span>
        ),
    },
    {
      title: 'Dockerfile',
      dataIndex: 'dockerfile_path',
      width: 120,
      responsive: ['md'],
      render: (v: string, record: Application) => {
        // 接管放开后与普通应用同源：repo 显路径，template/inline 显来源
        const text =
          record.dockerfile_source === 'template'
            ? '平台模板'
            : record.dockerfile_source === 'inline'
              ? '自定义'
              : v
        return text ? (
          <span style={{ ...monoText, color: ui.textSecondary }}>{text}</span>
        ) : (
          <span style={{ color: ui.textTertiary }}>未配置</span>
        )
      },
    },
    {
      title: '创建人',
      dataIndex: 'created_by',
      width: 100,
      responsive: ['xxl'],
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 130,
      responsive: ['xxl'],
      render: (t) => <RelativeTime value={t} />,
    },
    {
      title: '操作',
      key: 'action',
      width: canDelete ? 108 : 76,
      // 列宽合计超过 1440 视口，操作列固定右侧保证常驻可见；
      // 无删除权限时仍保留详情入口，删除动作收进「更多」菜单按 canDelete 门控
      fixed: 'right' as const,
      render: (_: unknown, record: Application) => (
        <Space size={4}>
          <Link to={`/applications/${record.id}`}>
            <Button size="small" icon={<RightOutlined />}>
              详情
            </Button>
          </Link>
          {canDelete && (
            <Dropdown
              trigger={['click']}
              menu={{
                items: [
                  {
                    key: 'delete',
                    danger: true,
                    icon: <DeleteOutlined />,
                    label: '删除应用',
                  },
                ],
                onClick: () => {
                  setCleanupEvidence(null)
                  setHistoricalSeen(null)
                  setDeleting(record)
                },
              }}
            >
              <Button size="small" icon={<MoreOutlined />} aria-label="更多操作" />
            </Dropdown>
          )}
        </Space>
      ),
    },
  ]

  const pagination: TablePaginationConfig = {
    current: params.page,
    pageSize: params.page_size,
    total: data?.total ?? 0,
    showSizeChanger: true,
    showTotal: (total) => `共 ${total} 个应用`,
    onChange: (page, pageSize) => setParams((p) => ({ ...p, page, page_size: pageSize })),
  }

  return (
    <div>
      <PageHeader
        title="应用管理"
        subtitle="应用清单、部署位置与生命周期管理"
        extra={
          <Space wrap>
            <Input.Search
              aria-label="搜索应用"
              placeholder="搜索应用名称 / 仓库..."
              allowClear
              style={{ width: 220 }}
              value={searchText}
              onChange={(e) => {
                setSearchText(e.target.value)
                // allowClear 点 × 只触发 onChange：输入框清空时同步重置过滤条件
                if (!e.target.value) setParams((p) => ({ ...p, q: '', page: 1 }))
              }}
              onSearch={(q) => setParams((p) => ({ ...p, q, page: 1 }))}
            />
            <Select
              aria-label="按环境筛选"
              placeholder="全部环境"
              allowClear
              showSearch
              optionFilterProp="label"
              style={{ width: 150 }}
              value={params.environment_id || undefined}
              onChange={(v) =>
                // 切环境后旧命名空间可能不属于新环境，命名空间选项已按环境级联，筛选值一并重置
                setParams((p) => ({ ...p, environment_id: v || undefined, namespace: undefined, page: 1 }))
              }
              options={(locationOptions?.environments ?? []).map((e) => ({ label: e.name, value: e.id }))}
            />
            <Select
              aria-label="按命名空间筛选"
              placeholder="全部命名空间"
              allowClear
              showSearch
              style={{ width: 170 }}
              value={params.namespace || undefined}
              onChange={(v) => setParams((p) => ({ ...p, namespace: v, page: 1 }))}
              options={(locationOptions?.namespaces ?? []).map((n) => ({ label: n, value: n }))}
            />
            <Button icon={<ReloadOutlined />} aria-label="刷新应用列表" onClick={() => refetch()} />
            {canCreate && (
              <PrimaryButton icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
                新建应用
              </PrimaryButton>
            )}
          </Space>
        }
      />
      <Space wrap size={8} style={{ marginBottom: 16 }}>
        {STATUS_TABS.map((tab) => {
          const active = params.status === tab.key
          const count = counts?.[tab.countKey]
          const tone = tab.danger ? ui.errorText : ui.primaryText
          return (
            <Button
              key={tab.key}
              aria-pressed={active}
              onClick={() =>
                setParams((p) => ({ ...p, status: tab.key as typeof p.status, page: 1 }))
              }
              style={{
                borderRadius: 8,
                fontWeight: active ? 700 : 500,
                borderColor: active ? tone : undefined,
                background: active
                  ? (tab.danger ? hexToRgba(colors.error, 0.08) : alpha.primarySoftBg)
                  : undefined,
                color: tab.danger ? ui.errorText : active ? tone : ui.textSecondary,
              }}
            >
              {tab.danger && (
                <span
                  className="app-status-dot is-unhealthy"
                  style={{ marginRight: 6, opacity: count === 0 ? 0.3 : undefined }}
                />
              )}
              {tab.label}
              {count !== undefined ? ` (${count})` : ''}
            </Button>
          )
        })}
      </Space>
      {listError && (
        <Alert
          type="error"
          showIcon
          data-testid="applications-error"
          style={{ marginBottom: 12 }}
          message={`应用列表加载失败：${extractErrorMessage(listError)}`}
          action={(
            <Button size="small" loading={isFetching} onClick={() => void refetch()}>
              重新加载
            </Button>
          )}
        />
      )}
      <GlassCard>
        <Table<Application>
          rowKey="id"
          columns={columns}
          dataSource={data?.items ?? []}
          loading={isFetching}
          pagination={pagination}
          scroll={{ x: 'max-content' }}
          rowClassName={(record) =>
            record.runtime_status?.status === 'unhealthy' ? 'ud-row-bad' : ''
          }
          locale={{
            emptyText:
              isFetching && !data ? (
                // 首次加载中不闪现「还没有应用」空态
                <div style={{ minHeight: 160 }} />
              ) : listError ? (
                // 接口失败不能落成「还没有应用」空态，否则用户会误以为数据被清空
                <EmptyState description="应用列表暂时无法加载，请点击上方重新加载" />
              ) : !filtered && !isAdminUser(user) ? (
                <div style={{ padding: '24px 16px', maxWidth: 520, margin: '0 auto', textAlign: 'left' }}>
                  <Alert
                    type="info"
                    showIcon
                    data-testid="member-isolation-empty"
                    message="当前账号暂无可见应用"
                    description="平台已启用应用成员权限隔离，列表仅展示您参与的应用。如需访问团队已有应用，请联系管理员或对应应用负责人（owner）将您添加为成员；您也可以直接新建属于自己的应用。"
                    action={
                      canCreate ? (
                        <Button type="primary" size="small" onClick={() => setCreateOpen(true)}>
                          新建应用
                        </Button>
                      ) : undefined
                    }
                  />
                </div>
              ) : (
                <EmptyState
                  description={filtered ? '没有符合条件的应用' : '还没有应用，从新建第一个应用开始'}
                  action={
                    filtered || !canCreate
                      ? undefined
                      : { label: '新建应用', onClick: () => setCreateOpen(true) }
                  }
                />
              ),
          }}
        />
      </GlassCard>
      <CreateApplicationModal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        onSuccess={async () => {
          // 关闭动作交给向导的「去应用列表」；这里只刷新列表，保留创建结果页
          await invalidateApplications(queryClient)
        }}
      />
      <Modal
        title={`删除应用「${deleting?.name ?? ''}」`}
        open={!!deleting}
        onCancel={() => { if (!deleteMutation.isPending) setDeleting(null) }}
        closable={!deleteMutation.isPending}
        maskClosable={!deleteMutation.isPending}
        cancelButtonProps={{ disabled: deleteMutation.isPending }}
        okText={needsVerification ? '核验并收尾' : anyCleanupChecked ? '清理并删除记录' : '仅删除平台记录'}
        okButtonProps={{
          danger: true,
          loading: deleteMutation.isPending,
          disabled: deleteDisabled || (anyCleanupChecked && !cleanupReady),
        }}
        onOk={() => {
          if (!deleting || !deletionPreview || deleteDisabled || deleteMutation.isPending) return
          if (anyCleanupChecked && !cleanupReady) return
          deleteMutation.mutate({
            id: deleting.id,
            historical: cleanupInProgress ? { confirmation: deletionPreview.confirmation, reason } : undefined,
            liveCleanup: !cleanupInProgress && anyCleanupChecked
              ? { argoEnvIds: cleanupArgoChecked, gitEnvIds: cleanupGitChecked, confirmed: cleanupConfirmName.trim(), reason }
              : undefined,
          })
        }}
      >
        <p>
          {anyCleanupChecked
            ? '历史部署数据将保留用于审计。当前已勾选实时清理项，确认后将同步清理所选环境的 ArgoCD 应用（级联删除集群工作负载）或 GitOps 目录，清理操作不可恢复。'
            : '历史部署数据将保留用于审计。未勾选实时清理项时，仅删除平台应用记录，不会删除 ArgoCD 应用、Git 文件或集群工作负载。'}
        </p>
        {needsVerification && (
          <Alert
            type="warning"
            showIcon
            style={{ marginBottom: 12 }}
            message={cleanupInProgress ? '有未完成的历史清理' : '原清单状态已变化'}
            description={cleanupInProgress
              ? '管理员只能按原清单只读核验；证据不足时保留清单，不能改为仅删除平台记录。'
              : '请关闭弹窗并重新读取原清单，不会自动改为仅删除平台记录。'}
          />
        )}
        {deletionPreview?.cleanup_git_files && (
          <Alert
            type="info"
            showIcon
            style={{ marginBottom: 12 }}
            message="请先在原接管任务明细核验 ArgoCD 和 Git 清理结果。"
          />
        )}
        {!!deletionPreview?.items.length && (
          <Table
            rowKey={(r) => `${r.environment_id}/${r.name}`}
            size="small"
            loading={managedLoading}
            pagination={false}
            dataSource={deletionPreview.items}
            columns={[
              { title: 'ArgoCD Application', dataIndex: 'name' },
              { title: '环境 / 项目', render: (_, r) => `${r.environment_name || r.environment_id} / ${r.project}` },
              { title: '清理状态', render: (_, r) => r.state === 'done' ? '已完成' : r.state === 'acknowledged' ? '待核对' : r.state === 'sent' ? '回执未知' : '待清理' },
            ]}
          />
        )}
        {managedError && (
          <Alert
            type="error"
            showIcon
            message={`ArgoCD 应用清单加载失败：${extractErrorMessage(managedError)}`}
            action={(
              <Button
                size="small"
                loading={managedLoading}
                disabled={deleteMutation.isPending}
                onClick={() => void refetchDeletionPreview()}
              >
                重新读取清单
              </Button>
            )}
          />
        )}
        {!needsVerification && canLiveCleanup && !!liveTargets.length && (
          <div style={{ marginBottom: 12 }}>
            <Alert
              type="warning"
              showIcon
              style={{ marginBottom: 8 }}
              message="可选实时清理：按环境分别勾选删除 ArgoCD 应用（级联删除集群工作负载）与 GitOps values 目录，勾选项不可恢复；保留 GitOps 文件可在重建同名应用时直接复用。"
            />
            <Table
              rowKey="environment_id"
              size="small"
              loading={liveCleanupLoading}
              pagination={false}
              dataSource={liveTargets}
              columns={[
                { title: '环境', dataIndex: 'environment_name' },
                {
                  title: '删 ArgoCD 应用',
                  render: (_, r) => (
                    <label style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                      <Checkbox
                        aria-label={`删ArgoCD-${r.environment_name}`}
                        checked={cleanupArgoChecked.includes(r.environment_id)}
                        onChange={(e) => setCleanupArgoChecked((prev) => e.target.checked ? [...prev, r.environment_id] : prev.filter((v) => v !== r.environment_id))}
                      />
                      {r.argo_app}
                    </label>
                  ),
                },
                {
                  title: '删 GitOps 目录',
                  render: (_, r) => (
                    <label style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                      <Checkbox
                        aria-label={`删GitOps-${r.environment_name}`}
                        checked={cleanupGitChecked.includes(r.environment_id)}
                        onChange={(e) => setCleanupGitChecked((prev) => e.target.checked ? [...prev, r.environment_id] : prev.filter((v) => v !== r.environment_id))}
                      />
                      {r.values_dir}
                    </label>
                  ),
                },
              ]}
            />
            <Input
              aria-label="输入应用名确认清理"
              placeholder={`输入应用名「${deleting?.name ?? ''}」确认清理`}
              value={cleanupConfirmName}
              onChange={(e) => setCleanupConfirmName(e.target.value)}
              disabled={deleteMutation.isPending || liveCleanupLoading}
              style={{ marginTop: 8 }}
            />
            <Input.TextArea
              aria-label="清理依据或工单编号"
              placeholder="清理依据或工单编号（勾选清理时必填，请勿填写凭据）"
              value={cleanupEvidence?.confirmation === '' ? cleanupEvidence.reason : ''}
              onChange={(e) => setCleanupEvidence({ confirmation: '', reason: e.target.value })}
              disabled={deleteMutation.isPending}
              status={anyCleanupChecked && !validReason ? 'error' : undefined}
              rows={2}
              style={{ marginTop: 8 }}
            />
          </div>
        )}
        {!needsVerification && !canLiveCleanup && !!liveTargets.length && (
          <p style={{ color: 'var(--ud-text-tertiary, #94a3b8)' }}>实时清理仅管理员或运维可用，可仅删除平台记录。</p>
        )}
        {cleanupInProgress && (!isAdminUser(user) ? (
          <p>请联系管理员核验历史清理。</p>
        ) : deletionPreview?.confirmation ? (
          <Input.TextArea
            aria-label="核验依据或工单编号"
            placeholder="核验依据或工单编号（请勿填写凭据）"
            value={cleanupEvidence?.confirmation === deletionPreview.confirmation ? cleanupEvidence.reason : ''}
            onChange={(e) => setCleanupEvidence({ confirmation: deletionPreview.confirmation, reason: e.target.value })}
            disabled={managedLoading || !!managedError || deleteMutation.isPending}
            status={reason && !validReason ? 'error' : undefined}
            rows={2}
            style={{ marginTop: 12 }}
          />
        ) : <p>原清单不可核验，未删除应用。</p>)}
      </Modal>
    </div>
  )
}

// RuntimeDot 运行状态灯：healthy 绿点 / unhealthy 红点呼吸 / unknown 灰点；
// Tooltip 展开各部署位置明细（多环境应用的异常定位）
function RuntimeDot({ app }: { app: Application }) {
  const rs = app.runtime_status
  const st = rs?.status ?? 'unknown'
  const tip =
    rs?.locations?.map((l) => {
      const state = l.error
        ? `读取失败：${l.error}`
        : l.not_found
          ? '未部署'
          : `${l.ready_replicas}/${l.desired_replicas}`
      return `${l.environment_name} / ${l.namespace}：${state}`
    }) ?? []
  // 状态不能只靠颜色表达：给读屏与键盘用户提供文本语义
  const statusLabel = st === 'healthy' ? '健康' : st === 'unhealthy' ? '异常' : '未知'
  return (
    <Tooltip title={tip.length > 0 ? tip.map((t) => <div key={t}>{t}</div>) : '运行状态未知'}>
      <span
        className={`app-status-dot is-${st}`}
        role="img"
        tabIndex={0}
        aria-label={`运行状态：${statusLabel}`}
      />
    </Tooltip>
  )
}
