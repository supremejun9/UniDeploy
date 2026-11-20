import { useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, PlusOutlined, ReloadOutlined, RightOutlined } from '@ant-design/icons'
import { Alert, Button, Checkbox, Input, Modal, Select, Space, Table, Tag, Tooltip, message } from 'antd'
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
import GradientButton from '../../components/ui/GradientButton'
import GlassCard from '../../components/ui/GlassCard'
import RelativeTime from '../../components/ui/RelativeTime'
import { alpha, colors, fontMono, shadows, ui } from '../../theme/tokens'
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
  // 两段式删除确认：Modal 打开时拉取在管 ArgoCD 清单，勾选清理后才删 ArgoCD 侧应用
  const [deleting, setDeleting] = useState<Application | null>(null)
  const [cleanupArgo, setCleanupArgo] = useState(false)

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
    data: managedApps,
    isFetching: managedLoading,
    isError: managedError,
  } = useQuery({
    queryKey: ['managed-argo-apps', deleting?.id],
    queryFn: () => listManagedArgoApps(deleting!.id),
    enabled: !!deleting,
  })

  const deleteMutation = useMutation({
    mutationFn: ({ id, cleanupArgo: cleanup }: { id: string; cleanupArgo: boolean }) =>
      deleteApplication(id, cleanup),
    onSuccess: async () => {
      message.success('应用已删除')
      setDeleting(null)
      await queryClient.invalidateQueries({ queryKey: ['applications'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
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
                    setCleanupArgo(false)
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
              aria-label="按部署环境筛选"
              placeholder="全部部署环境"
              allowClear
              showSearch
              optionFilterProp="label"
              style={{ width: 170 }}
              value={params.environment_id || undefined}
              onChange={(v) => setParams((p) => ({ ...p, environment_id: v, page: 1 }))}
              options={(locationOptions?.environments ?? []).map((e) => ({
                label: e.name,
                value: e.id,
              }))}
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
            <GradientButton icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
              新建应用
            </GradientButton>
        </Space>
      </div>      <Space wrap size={8} style={{ marginBottom: 16 }}>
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
                background: active ? (tab.danger ? '#FEF2F2' : alpha.primarySoftBg) : undefined,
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
        onCancel={() => setDeleting(null)}
        okText="删除"
        okButtonProps={{
          danger: true,
          loading: deleteMutation.isPending,
          disabled: cleanupArgo && (managedLoading || managedError),
        }}
        onOk={() => {
          if (!deleting) return
          deleteMutation.mutate({ id: deleting.id, cleanupArgo })
        }}
      >
        <p>软删除后历史部署数据将保留用于审计。</p>
        {deleting?.takeover?.status === 'registered' && (
          <Alert
            type="warning"
            showIcon
            style={{ marginBottom: 12 }}
            message="该应用处于接管登记中"
            description={
              cleanupArgo
                ? '将退出接管：删除绑定的 ArgoCD Application 与模板仓 values 文件（共享 chart 保留），随后删除应用；任一清理失败会中止并可重试。'
                : '不勾选清理将仅删除平台记录，ArgoCD Application 与模板仓文件会留孤儿，需人工到 ArgoCD/模板仓清理。'
            }
          />
        )}
        {(managedApps?.length ?? 0) > 0 && (
          <>
            <Table
              rowKey={(r) => `${r.name}-${r.environment_id}`}
              size="small"
              loading={managedLoading}
              pagination={false}
              dataSource={managedApps}
              columns={[
                { title: 'ArgoCD Application', dataIndex: 'name' },
                { title: '部署环境', dataIndex: 'environment_name', width: 160 },
              ]}
            />
          </>
        )}
        {managedError && <p role="alert">ArgoCD 应用清单加载失败，请关闭后重试。</p>}
        <Checkbox
          disabled={managedLoading || managedError}
          checked={cleanupArgo}
          onChange={(e) => setCleanupArgo(e.target.checked)}
          style={{ marginTop: 12 }}
        >
          {deleting?.takeover?.status === 'registered'
            ? '退出接管并清理（删绑定 ArgoCD Application + 模板仓 values，保留集群工作负载）'
            : '同时删除对应 ArgoCD 应用（保留集群工作负载）'}
        </Checkbox>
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
            background: 'rgba(220, 38, 38, 0.08)',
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
