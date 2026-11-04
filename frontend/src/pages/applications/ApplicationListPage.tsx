import { useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { DeleteOutlined, PlusOutlined, ReloadOutlined, RightOutlined } from '@ant-design/icons'
import { Button, Checkbox, Input, Modal, Select, Space, Table, Tag, Tooltip, message } from 'antd'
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
import PageHeader from '../../components/ui/PageHeader'
import RelativeTime from '../../components/ui/RelativeTime'
import { colors } from '../../theme/tokens'
import { pageParam } from '../../utils/params'
import type { Application, DeploymentLocation } from '../../types/application'
import CreateApplicationModal from './CreateApplicationModal'
import { ReplicaValue, ResourceLimits } from './DeploymentConfigEditor'

export default function ApplicationListPage() {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDelete = hasPerm(user, permissions, PERM.ApplicationsDelete)

  // 筛选状态 URL 化：q/environment_id/namespace/page/page_size 写入地址栏，刷新/分享可还原
  const [searchParams, setSearchParams] = useSearchParams()
  const params = {
    q: searchParams.get('q') ?? '',
    environment_id: searchParams.get('environment_id') ?? undefined,
    namespace: searchParams.get('namespace') ?? undefined,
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
      params.page,
      params.page_size,
    ],
    queryFn: () => listApplications(params),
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

  // 位置列通用渲染：多部署位置逐个 Tag 展示；未部署过显示灰色占位
  const renderLocations = (
    record: Application,
    pick: (l: DeploymentLocation) => string,
    tagColor: string,
  ) => {
    const locs = record.deployment_locations ?? []
    if (locs.length === 0) return <span style={{ color: colors.textTertiary }}>未部署</span>
    const values = [...new Set(locs.map(pick).filter(Boolean))]
    return (
      <Space size={4} wrap>
        {values.map((v) => (
          <Tag key={v} color={tagColor} style={{ marginInlineEnd: 0 }}>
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
      width: 130,
      responsive: ['md'],
      render: (_, record) => renderLocations(record, (l) => l.environment_name, 'geekblue'),
    },
    {
      title: '命名空间',
      dataIndex: 'deployment_locations',
      width: 130,
      responsive: ['md'],
      render: (_, record) => renderLocations(record, (l) => l.namespace, 'purple'),
    },
    {
      title: '应用名称',
      dataIndex: 'name',
      width: 180,
      render: (_, record) => (
        <Tooltip title={record.id}>
          <Link to={`/applications/${record.id}`} style={{ fontWeight: 500 }}>
            {record.name}
          </Link>
        </Tooltip>
      ),
    },
    {
      title: 'Git 仓库',
      dataIndex: 'git_repo',
      ellipsis: true,
      render: (repo: string) =>
        repo ? (
          <TypographyLink text={repo} />
        ) : (
          <span style={{ color: colors.textTertiary }}>未配置源码仓库</span>
        ),
    },
    {
      title: 'Dockerfile',
      dataIndex: 'dockerfile_path',
      render: (v: string, record: Application) => (record.takeover ? '未配置' : v),
      width: 140,
      responsive: ['md'],
    },
    {
      title: '默认副本',
      dataIndex: 'default_replicas',
      render: (_, record: Application) => <ReplicaValue app={record} />,
      width: 90,
      align: 'center',
      responsive: ['lg'],
    },
    {
      title: '资源限制',
      width: 160,
      responsive: ['lg'],
      render: (_, record) => <ResourceLimits app={record} />,
    },
    {
      title: '创建人',
      dataIndex: 'created_by',
      width: 110,
      responsive: ['md'],
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      width: 160,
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
      <PageHeader
        title="应用管理"
        subtitle="应用清单、部署位置与生命周期"
        extra={
          <Space wrap>
            <Input.Search
              placeholder="搜索应用名称 / 仓库"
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
        }
      />
      <GlassCard>
        <Table<Application>
          rowKey="id"
          columns={columns}
          dataSource={data?.items ?? []}
          loading={isFetching}
          pagination={pagination}
          scroll={{ x: 1180 }}
          locale={{
            emptyText: (
              <EmptyState
                description="还没有应用，从新建第一个应用开始"
                action={{ label: '新建应用', onClick: () => setCreateOpen(true) }}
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
          同时删除对应 ArgoCD 应用（保留集群工作负载）
        </Checkbox>
      </Modal>
    </div>
  )
}

function TypographyLink({ text }: { text: string }) {
  return (
    <a href={text} target="_blank" rel="noreferrer" style={{ wordBreak: 'break-all' }}>
      {text}
    </a>
  )
}
