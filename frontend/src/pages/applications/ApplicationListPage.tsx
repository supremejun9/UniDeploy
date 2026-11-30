import { useEffect, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, EnvironmentOutlined, PlusOutlined, ReloadOutlined, RightOutlined } from '@ant-design/icons'
import { Alert, Button, Input, Modal, Select, Space, Table, Tag, Tooltip, message } from 'antd'
import type { ColumnsType, TablePaginationConfig } from 'antd/es/table'
import {
  deleteApplication,
  listApplications,
  listDeploymentLocationOptions,
  listManagedArgoApps,
} from '../../api/applications'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import EmptyState from '../../components/EmptyState'
import PrimaryButton from '../../components/ui/PrimaryButton'
import GlassCard from '../../components/ui/GlassCard'
import RelativeTime from '../../components/ui/RelativeTime'
import { alpha, colors, fontMono, hexToRgba, rose, shadows, ui } from '../../theme/tokens'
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

  // 筛选状态 URL 化：q/environment_id/namespace/status/page/page_size 写入地址栏，刷新/分享可还原
  const [searchParams, setSearchParams] = useSearchParams()
  const params = {
    q: searchParams.get('q') ?? '',
    environment_id: searchParams.get('environment_id') ?? undefined,
    namespace: searchParams.get('namespace') ?? undefined,
    status: (searchParams.get('status') ?? '') as '' | 'healthy' | 'unhealthy',
    page: pageParam(searchParams, 'page', 1),
    page_size: pageParam(searchParams, 'page_size', 10),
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
      page_size: next.page_size === 10 ? undefined : String(next.page_size),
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

  const { data, isFetching, refetch } = useQuery({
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
  // 部署位置选项：同一应用可部署在多个环境/命名空间，选项按位置维度去重
  const { data: locationOptions } = useQuery({
    queryKey: ['application-deployment-locations'],
    queryFn: listDeploymentLocationOptions,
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
  const deleteDisabled = !canDelete || managedLoading || !!managedError || !deletionPreview ||
    (needsVerification && (!cleanupInProgress || deletionPreview.cleanup_git_files || user?.role !== 'admin' || !deletionPreview.confirmation || !validReason))

  const deleteMutation = useMutation({
    mutationFn: ({ id, historical }: { id: string; historical?: { confirmation: string; reason: string } }) =>
      deleteApplication(id, historical),
    retry: false,
    onSuccess: async () => {
      message.success('平台应用记录已删除')
      setDeleting(null)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['applications'] }),
        queryClient.invalidateQueries({ queryKey: ['application-deployment-locations'] }),
      ])
    },
    onError: async (error, { id }) => {
      message.error(extractErrorMessage(error))
      setCleanupEvidence((prior) => prior && { ...prior, reason: '' })
      await queryClient.invalidateQueries({ queryKey: ['managed-argo-apps', id] })
    },
  })

  const counts = data?.status_counts
  const filtered = !!(params.status || params.q || params.environment_id || params.namespace)

  // 位置列通用渲染：多部署位置逐个 Tag 展示；未部署过显示灰色占位
  const renderLocations = (
    record: Application,
    pick: (l: DeploymentLocation) => string,
    tagColor: (v: string) => string,
  ) => {
    const locs = record.deployment_locations ?? []
    if (locs.length === 0) return <span style={{ color: ui.textTertiary }}>未部署</span>
    const values = [...new Set(locs.map(pick).filter(Boolean))]
    return (
      <Space size={4} wrap>
        {values.map((v) => (
          <Tag key={v} color={tagColor(v)} style={{ marginInlineEnd: 0 }}>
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
      render: (_, record) => renderLocations(record, (l) => l.environment_name, () => 'blue'),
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
            style={{ ...monoText, color: ui.textSecondary }}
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
      title: '运行副本 (Ready)',
      key: 'ready',
      width: 130,
      align: 'center',
      render: (_, record: Application) => <ReadyCell app={record} />,
    },
    {
      title: '资源限制',
      key: 'limits',
      width: 150,
      responsive: ['lg'],
      render: (_, record) => <LimitsCell app={record} />,
    },
    {
      title: '创建人',
      dataIndex: 'created_by',
      width: 100,
      responsive: ['md'],
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 130,
      render: (t) => <RelativeTime value={t} />,
    },
    ...(canDelete
      ? [
          {
            title: '操作',
            key: 'action',
            width: 150,
            render: (_: unknown, record: Application) => (
              <Space>
                <Link to={`/applications/${record.id}`}>
                  <Button size="small" icon={<RightOutlined />}>
                    详情
                  </Button>
                </Link>
                <Button
                  danger
                  size="small"
                  icon={<DeleteOutlined />}
                  onClick={() => {
                    setCleanupEvidence(null)
                    setHistoricalSeen(null)
                    setDeleting(record)
                  }}
                >
                  删除
                </Button>
              </Space>
            ),
          } as ColumnsType<Application>[number],
        ]
      : []),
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
      {/* 原型结构：标题块与工具栏同卡（bg-white p-4 rounded-xl border shadow-sm） */}
      <div
        style={{
          background: ui.containerBg,
          border: ui.border,
          borderRadius: 12,
          padding: 16,
          boxShadow: shadows.card,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 12,
          marginBottom: 12,
        }}
      >
        <div>
          <div style={{ fontSize: 18, fontWeight: 700, lineHeight: '26px', color: ui.textPrimary }}>
            应用管理
          </div>
          <div style={{ fontSize: 12, color: ui.textSecondary, marginTop: 2 }}>
            应用清单、部署位置与生命周期管理
          </div>
        </div>
        <Space wrap>
            <Input.Search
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
              aria-label="按命名空间筛选"
              placeholder="全部命名空间"
              allowClear
              showSearch
              style={{ width: 170 }}
              value={params.namespace || undefined}
              onChange={(v) => setParams((p) => ({ ...p, namespace: v, page: 1 }))}
              options={(locationOptions?.namespaces ?? []).map((n) => ({ label: n, value: n }))}
            />
            <Button icon={<ReloadOutlined />} onClick={() => refetch()} />
            <PrimaryButton icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
              新建应用
            </PrimaryButton>
        </Space>
      </div>
      {/* 环境下划线选项卡（GitLab 风格）：与状态 pill 行分开两个维度，共用 environment_id 参数 */}
      <div
        role="tablist"
        aria-label="按部署环境筛选"
        style={{ display: 'flex', gap: 4, marginBottom: 12, borderBottom: '1px solid var(--ud-glass-border)' }}
      >
        {[
          { id: '', name: '全部环境', icon: null as React.ReactNode },
          ...(locationOptions?.environments ?? []).map((e) => ({
            ...e,
            icon: <EnvironmentOutlined style={{ fontSize: 13 }} />,
          })),
        ].map((env) => {
          const active = (params.environment_id ?? '') === env.id
          return (
            <button
              key={env.id || 'all-envs'}
              role="tab"
              aria-selected={active}
              onClick={() =>
                setParams((p) => ({ ...p, environment_id: env.id || undefined, page: 1 }))
              }
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: 6,
                padding: '7px 14px',
                marginBottom: -1,
                border: 'none',
                borderBottom: `2px solid ${active ? colors.primary : 'transparent'}`,
                background: 'transparent',
                cursor: 'pointer',
                fontSize: 13,
                fontWeight: active ? 600 : 500,
                color: active ? colors.primary : ui.textSecondary,
              }}
            >
              {env.icon}
              {env.name}
            </button>
          )
        })}
      </div>
      <Space wrap size={8} style={{ marginBottom: 16 }}>
        {STATUS_TABS.map((tab) => {
          const active = params.status === tab.key
          const count = counts?.[tab.countKey]
          const tone = tab.danger ? colors.error : colors.primary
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
                background: active ? (tab.danger ? rose[50] : alpha.primarySoftBg) : undefined,
                color: tab.danger ? colors.error : active ? tone : ui.textSecondary,
              }}
            >
              {tab.danger && (
                <span className="app-status-dot is-unhealthy" style={{ marginRight: 6 }} />
              )}
              {tab.label}
              {count !== undefined ? ` (${count})` : ''}
            </Button>
          )
        })}
      </Space>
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
            emptyText: (
              <EmptyState
                description={filtered ? '没有符合条件的应用' : '还没有应用，从新建第一个应用开始'}
                action={
                  filtered ? undefined : { label: '新建应用', onClick: () => setCreateOpen(true) }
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
          setCreateOpen(false)
          await queryClient.invalidateQueries({ queryKey: ['applications'] })
        }}
      />
      <Modal
        title={`删除应用「${deleting?.name ?? ''}」`}
        open={!!deleting}
        onCancel={() => { if (!deleteMutation.isPending) setDeleting(null) }}
        closable={!deleteMutation.isPending}
        maskClosable={!deleteMutation.isPending}
        cancelButtonProps={{ disabled: deleteMutation.isPending }}
        okText={needsVerification ? '核验并收尾' : '仅删除平台记录'}
        okButtonProps={{
          danger: true,
          loading: deleteMutation.isPending,
          disabled: deleteDisabled,
        }}
        onOk={() => {
          if (!deleting || !deletionPreview || deleteDisabled || deleteMutation.isPending) return
          deleteMutation.mutate({
            id: deleting.id,
            historical: cleanupInProgress ? { confirmation: deletionPreview.confirmation, reason } : undefined,
          })
        }}
      >
        <p>历史部署数据将保留用于审计。平台不会删除 ArgoCD 应用、Git 文件或集群工作负载。</p>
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
        {cleanupInProgress && (user?.role !== 'admin' ? (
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
  return (
    <Tooltip title={tip.length > 0 ? tip.map((t) => <div key={t}>{t}</div>) : '运行状态未知'}>
      <span className={`app-status-dot is-${st}`} />
    </Tooltip>
  )
}

// ReadyCell 运行副本：ready / desired；异常红色加粗，未知灰显
function ReadyCell({ app }: { app: Application }) {
  const rs = app.runtime_status
  if (!rs) return <span style={{ color: ui.textTertiary }}>—</span>
  const text = `${rs.ready_replicas} / ${rs.desired_replicas}`
  if (rs.status === 'unhealthy') {
    return (
      <Tooltip title="存在副本未就绪，请检查 Pod 事件">
        <span
          style={{
            ...monoText,
            color: colors.error,
            fontWeight: 700,
            background: hexToRgba(colors.error, 0.08),
            padding: '2px 8px',
            borderRadius: 6,
          }}
        >
          {text}
        </span>
      </Tooltip>
    )
  }
  if (rs.status === 'unknown') {
    return (
      <Tooltip title="集群读取失败，运行状态未知">
        <span style={{ ...monoText, color: ui.textTertiary, fontWeight: 600 }}>{text}</span>
      </Tooltip>
    )
  }
  return (
    <span
      style={{
        ...monoText,
        fontWeight: 600,
        color: rs.desired_replicas === 0 ? ui.textSecondary : colors.success,
      }}
    >
      {text}
    </span>
  )
}

// LimitsCell 资源限制：单容器直接展示 CPU / 内存，多容器在 Tooltip 展开
function LimitsCell({ app }: { app: Application }) {
  const cfg = app.deployment_config
  // containers 可能缺失/为 null（库内快照残缺，如空对象），不能假定字段存在
  if (!cfg || !cfg.containers || cfg.containers.length === 0) {
    return (
      <Tooltip title={app.deployment_config_error || '部署配置尚未同步'}>
        <span style={{ color: ui.textTertiary }}>未同步</span>
      </Tooltip>
    )
  }
  const first = cfg.containers[0]
  const text = `${first.cpu_limit || '未限制'} / ${first.memory_limit || '未限制'}`
  return (
    <Tooltip
      title={
        cfg.containers.length > 1 ? (
          <>
            {cfg.containers.map((c) => (
              <div key={c.name}>
                {c.name}: {c.cpu_limit || '未限制'} / {c.memory_limit || '未限制'}
              </div>
            ))}
          </>
        ) : undefined
      }
    >
      <span style={{ ...monoText, color: ui.textSecondary }}>{text}</span>
    </Tooltip>
  )
}
