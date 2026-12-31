import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BranchesOutlined,
  CloudUploadOutlined,
  DeleteOutlined,
  EyeOutlined,
  FastForwardOutlined,
  MinusCircleOutlined,
  PauseCircleOutlined,
  PlayCircleOutlined,
  PlusOutlined,
  ReloadOutlined,
  RollbackOutlined,
} from '@ant-design/icons'
import {
  Alert,
  AutoComplete,
  Button,
  Card,
  Drawer,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Segmented,
  Select,
  Space,
  Spin,
  Switch,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { FormInstance } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { listApplicationImages, listApplicationOptions } from '../api/applications'
import { extractErrorMessage } from '../api/client'
import { listEnvironments } from '../api/environments'
import { getApplicationPipeline } from '../api/pipelines'
import { invalidateReleaseTrains, queryKeys } from '../api/queryKeys'
import { isSSEHealthy } from '../api/sse'
import {
  advanceReleaseTrain,
  createReleaseTrain,
  deleteReleaseTrain,
  getReleaseTrain,
  listReleaseTrains,
  pauseReleaseTrain,
  rollbackReleaseTrain,
  startReleaseTrain,
} from '../api/releaseTrains'
import { PERM, hasPerm } from '../auth/permissions'
import DisabledWithReason from '../components/DisabledWithReason'
import EmptyState from '../components/EmptyState'
import GitRefSelect from '../components/pipeline/editor/GitRefSelect'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import { useAuthStore } from '../stores/authStore'
import { fontMono } from '../theme/tokens'
import type { ImageTagInfo } from '../types/application'
import type {
  ReleaseTrain,
  ReleaseTrainItem,
  ReleaseTrainItemSourceType,
  ReleaseTrainItemStatus,
  ReleaseTrainStatus,
} from '../types/releaseTrain'

const TRAIN_STATUS_META: Record<ReleaseTrainStatus, { label: string; color: string }> = {
  draft: { label: '草稿', color: 'default' },
  building: { label: '构建中', color: 'geekblue' },
  running: { label: '发布中', color: 'processing' },
  paused: { label: '已暂停', color: 'warning' },
  success: { label: '已完成', color: 'success' },
  failed: { label: '发布失败', color: 'error' },
  rolled_back: { label: '已回滚', color: 'magenta' },
}

const ITEM_STATUS_META: Record<ReleaseTrainItemStatus, { label: string; color: string }> = {
  pending: { label: '待发布', color: 'default' },
  building: { label: '构建中', color: 'geekblue' },
  deploying: { label: '发布中', color: 'processing' },
  success: { label: '成功', color: 'success' },
  failed: { label: '失败', color: 'error' },
  skipped: { label: '已跳过', color: 'warning' },
  rolled_back: { label: '已回滚', color: 'magenta' },
}

const TRAIN_ITEM_GRID_COLUMNS = 'minmax(170px, 1.2fr) 172px minmax(220px, 1.55fr) 86px 32px'

interface CreateTrainItemFormValue {
  application_id?: string
  source_type?: ReleaseTrainItemSourceType
  image_tag?: string
  git_ref?: string
  wave_order: number
}

interface CreateTrainFormValues {
  name: string
  description?: string
  environment_id: string
  auto_advance?: boolean
  items: CreateTrainItemFormValue[]
}

function renderImageTagOption(item: ImageTagInfo) {
  const timeStr = item.pushed_at || item.created_at
  const formattedTime = timeStr && dayjs(timeStr).isValid() ? dayjs(timeStr).format('MM-DD HH:mm') : ''
  return {
    value: item.tag,
    label: (
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
        <Typography.Text strong style={{ fontFamily: fontMono, fontSize: 12 }}>
          {item.tag}
        </Typography.Text>
        {formattedTime && (
          <Typography.Text type="secondary" style={{ fontSize: 11, whiteSpace: 'nowrap' }}>
            {formattedTime}
          </Typography.Text>
        )}
      </div>
    ),
  }
}

interface TrainItemSourceCellProps {
  form: FormInstance<CreateTrainFormValues>
  fieldName: number
  envId?: string
  appId?: string
  sourceType: ReleaseTrainItemSourceType
}

function TrainItemSourceCell({
  form,
  fieldName,
  envId,
  appId,
  sourceType,
}: TrainItemSourceCellProps) {
  const imagesQuery = useQuery({
    queryKey: ['release-train-images', appId ?? '', envId ?? ''],
    queryFn: () => listApplicationImages(appId!, 20, envId),
    enabled: sourceType === 'image' && !!appId && !!envId,
    staleTime: 60 * 1000,
    retry: false,
  })

  const pipelineQuery = useQuery({
    queryKey: ['release-train-pipeline', appId ?? '', envId ?? ''],
    queryFn: () => getApplicationPipeline(appId!, envId),
    enabled: sourceType === 'build' && !!appId && !!envId,
    staleTime: 60 * 1000,
    retry: false,
  })

  const imageOptions = useMemo(
    () => (imagesQuery.data ?? []).map(renderImageTagOption),
    [imagesQuery.data],
  )

  if (sourceType === 'build') {
    const hasAppAndEnv = !!appId && !!envId
    const missingPipeline = hasAppAndEnv && !pipelineQuery.isLoading && (!pipelineQuery.data || pipelineQuery.isError)
    return (
      <div>
        <Form.Item
          name={[fieldName, 'git_ref']}
          style={{ marginBottom: 0 }}
        >
          <GitRefSelect
            pipelineId={pipelineQuery.data?.id}
            placeholder="分支/Tag（留空走默认分支）"
          />
        </Form.Item>
        {hasAppAndEnv && (
          <div style={{ marginTop: 4, fontSize: 11.5, lineHeight: 1.4 }}>
            {pipelineQuery.isLoading ? (
              <Typography.Text type="secondary">正在校验该环境流水线…</Typography.Text>
            ) : missingPipeline ? (
              <Typography.Text type="danger">
                该环境未配置流水线，无法代码构建
              </Typography.Text>
            ) : (
              <Typography.Text type="secondary">
                已关联流水线 · 构建后自动回填镜像 Tag
              </Typography.Text>
            )}
          </div>
        )}
      </div>
    )
  }

  return (
    <Form.Item
      name={[fieldName, 'image_tag']}
      style={{ marginBottom: 0 }}
      rules={[{ required: true, message: '请选择或输入镜像 Tag' }]}
    >
      <AutoComplete
        style={{ width: '100%' }}
        options={imageOptions}
        filterOption={(input, option) =>
          String(option?.value ?? '').toLowerCase().includes(input.toLowerCase())
        }
        onSelect={(val) => {
          form.setFieldValue(['items', fieldName, 'image_tag'], String(val))
        }}
        notFoundContent={imagesQuery.isFetching ? <Spin size="small" /> : null}
      >
        <Input
          placeholder="选择或输入镜像 Tag，如 v2.3.0"
          style={{ fontFamily: fontMono }}
        />
      </AutoComplete>
    </Form.Item>
  )
}

function renderTrainStatus(status: ReleaseTrainStatus) {
  const meta = TRAIN_STATUS_META[status] ?? { label: status, color: 'default' }
  return (
    <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>
      {meta.label}
    </Tag>
  )
}

function renderItemStatus(status: ReleaseTrainItemStatus) {
  const meta = ITEM_STATUS_META[status] ?? { label: status, color: 'default' }
  return (
    <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>
      {meta.label}
    </Tag>
  )
}

export default function ReleaseTrainsPage() {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canCreate = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const canRollback = hasPerm(user, permissions, PERM.DeploymentsRollback)

  const [envFilter, setEnvFilter] = useState<string | undefined>(undefined)
  const [statusFilter, setStatusFilter] = useState<string | undefined>(undefined)
  const [page, setPage] = useState(1)
  const [createOpen, setCreateOpen] = useState(false)
  const [selectedTrainId, setSelectedTrainId] = useState<string | null>(null)
  const [deletingId, setDeletingId] = useState<string | null>(null)
  const [form] = Form.useForm<CreateTrainFormValues>()
  const watchedEnvId = Form.useWatch('environment_id', form)
  const watchedItemsRaw = Form.useWatch('items', form)
  const watchedItems = useMemo(() => watchedItemsRaw ?? [], [watchedItemsRaw])
  const hasAnyBuildItemInForm = useMemo(
    () => watchedItems.some((it) => it?.source_type === 'build'),
    [watchedItems],
  )

  const envsQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
  })
  const gitopsEnvs = useMemo(
    () => (envsQuery.data ?? []).filter((e) => (e.env_type ?? 'gitops') !== 'host'),
    [envsQuery.data],
  )

  const appsQuery = useQuery({
    queryKey: queryKeys.applications.options,
    queryFn: () => listApplicationOptions(),
    enabled: createOpen,
  })

  const listQuery = useQuery({
    queryKey: [...queryKeys.releaseTrains.all, envFilter ?? '', statusFilter ?? '', page],
    queryFn: () =>
      listReleaseTrains({
        environment_id: envFilter,
        status: statusFilter,
        page,
        page_size: 20,
      }),
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some((t) => t.status === 'building' || t.status === 'running')
      if (!hasActive) return false
      return isSSEHealthy() ? 30_000 : 10_000
    },
  })

  const detailQuery = useQuery({
    queryKey: selectedTrainId ? queryKeys.releaseTrains.detail(selectedTrainId) : ['release-train-none'],
    queryFn: () => getReleaseTrain(selectedTrainId!),
    enabled: !!selectedTrainId,
    refetchInterval: (query) =>
      query.state.data?.status === 'running' || query.state.data?.status === 'building'
        ? 5000
        : false,
  })

  const syncTrainDetail = (train: ReleaseTrain) => {
    queryClient.setQueryData(queryKeys.releaseTrains.detail(train.id), train)
    void queryClient.invalidateQueries({
      queryKey: queryKeys.releaseTrains.all,
      predicate: (q) => q.queryKey[1] !== 'detail',
    })
  }

  const invalidateTrainSideEffects = () => {
    void queryClient.invalidateQueries({ queryKey: ['deployments'] })
    void queryClient.invalidateQueries({ queryKey: ['approvals'] })
    void queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] })
  }

  const createMutation = useMutation({
    mutationFn: async (values: CreateTrainFormValues) => {
      const items = (values.items ?? []).map((item) => {
        const sourceType: ReleaseTrainItemSourceType = item.source_type === 'build' ? 'build' : 'image'
        if (sourceType === 'build') {
          return {
            application_id: item.application_id ?? '',
            source_type: 'build' as const,
            git_ref: item.git_ref?.trim() || undefined,
            image_tag: item.image_tag?.trim() || undefined,
            wave_order: Number(item.wave_order || 1),
          }
        }
        return {
          application_id: item.application_id ?? '',
          source_type: 'image' as const,
          image_tag: (item.image_tag ?? '').trim(),
          wave_order: Number(item.wave_order || 1),
        }
      })
      if (items.length === 0) {
        throw new Error('请至少添加一个发布服务')
      }
      const seen = new Set<string>()
      for (const item of items) {
        if (seen.has(item.application_id)) {
          throw new Error('同一组合发版单不能重复添加相同应用')
        }
        seen.add(item.application_id)
      }
      return createReleaseTrain({
        name: values.name.trim(),
        description: values.description?.trim() || undefined,
        environment_id: values.environment_id,
        ...(values.auto_advance ? { auto_advance: true } : {}),
        items,
      })
    },
    onSuccess: (created) => {
      message.success(`组合发版单「${created.name}」已创建`)
      setCreateOpen(false)
      form.resetFields()
      syncTrainDetail(created)
      setSelectedTrainId(created.id)
    },
    onError: (err) =>
      message.error(err instanceof Error && !('isAxiosError' in err) ? err.message : extractErrorMessage(err)),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => {
      setDeletingId(id)
      return deleteReleaseTrain(id)
    },
    onSuccess: (_, id) => {
      message.success('组合发版单已删除')
      if (selectedTrainId === id) setSelectedTrainId(null)
      void invalidateReleaseTrains(queryClient)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
    onSettled: () => setDeletingId(null),
  })

  const startMutation = useMutation({
    mutationFn: (id: string) => startReleaseTrain(id),
    onSuccess: (updated) => {
      message.success(
        updated.status === 'building'
          ? '已启动并行构建阶段，全部构建完成后将自动按波次发布'
          : '已启动第 1 批发布',
      )
      syncTrainDetail(updated)
      invalidateTrainSideEffects()
      void queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] })
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const advanceMutation = useMutation({
    mutationFn: (id: string) => advanceReleaseTrain(id),
    onSuccess: (updated) => {
      message.success(`已推进至第 ${updated.current_wave} 批发布`)
      syncTrainDetail(updated)
      invalidateTrainSideEffects()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const pauseMutation = useMutation({
    mutationFn: (id: string) => pauseReleaseTrain(id),
    onSuccess: (updated) => {
      message.success('已暂停组合发版单自动推进')
      syncTrainDetail(updated)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const rollbackMutation = useMutation({
    mutationFn: (id: string) => rollbackReleaseTrain(id),
    onSuccess: (updated) => {
      message.success('已触发组合发版单联动回滚')
      syncTrainDetail(updated)
      invalidateTrainSideEffects()
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const openCreateModal = () => {
    form.resetFields()
    form.setFieldsValue({
      name: '',
      description: '',
      environment_id: envFilter,
      auto_advance: false,
      items: [{ application_id: undefined, source_type: 'image', image_tag: '', git_ref: '', wave_order: 1 }],
    })
    setCreateOpen(true)
  }

  const switchAllItemSource = (target: ReleaseTrainItemSourceType) => {
    const current = form.getFieldValue('items') as CreateTrainItemFormValue[] | undefined
    if (!current || current.length === 0) return
    form.setFieldValue(
      'items',
      current.map((item) => ({
        ...item,
        source_type: target,
        // 切换发布方式时清空互斥输入，避免已有镜像 Tag 残留为构建模式的目标 Tag
        image_tag: target === 'build' ? '' : item.image_tag,
        git_ref: target === 'image' ? '' : item.git_ref,
      })),
    )
  }

  const columns: ColumnsType<ReleaseTrain> = [
    {
      title: '发版单名称',
      dataIndex: 'name',
      width: 200,
      render: (name: string, row) => (
        <div>
          <Button
            type="link"
            style={{ padding: 0, height: 'auto', fontWeight: 600 }}
            onClick={() => setSelectedTrainId(row.id)}
          >
            {name}
          </Button>
          {row.description && (
            <div>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {row.description}
              </Typography.Text>
            </div>
          )}
        </div>
      ),
    },
    {
      title: '目标环境',
      key: 'environment',
      width: 150,
      render: (_, row) => (
        <Space size={6}>
          <span>{row.environment?.name || row.environment_id}</span>
          {row.environment?.is_production && (
            <Tag color="red" style={{ marginInlineEnd: 0 }}>
              生产
            </Tag>
          )}
        </Space>
      ),
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 140,
      render: (status: ReleaseTrainStatus, row) => (
        <Space size={4} wrap>
          {renderTrainStatus(status)}
          {row.auto_advance && (
            <Tag color="cyan" style={{ marginInlineEnd: 0 }}>
              自动推进
            </Tag>
          )}
        </Space>
      ),
    },
    {
      title: '当前进度',
      dataIndex: 'current_wave',
      width: 110,
      render: (wave: number, row) => {
        if (row.status === 'building') return <Tag color="geekblue">构建阶段</Tag>
        return wave > 0 ? <Tag color="blue">第 {wave} 批</Tag> : <span>-</span>
      },
    },
    {
      title: '服务数',
      key: 'item_count',
      width: 90,
      render: (_, row) => <span>{row.items?.length ?? 0} 个</span>,
    },
    {
      title: '创建人 / 时间',
      key: 'created',
      width: 190,
      render: (_, row) => (
        <div>
          <div>{row.created_by || '-'}</div>
          <Typography.Text type="secondary" style={{ fontSize: 12, fontFamily: fontMono }}>
            {dayjs(row.created_at).format('MM-DD HH:mm')}
          </Typography.Text>
        </div>
      ),
    },
    {
      title: '操作',
      key: 'actions',
      width: 160,
      align: 'right',
      render: (_, row) => (
        <Space size={6}>
          <Button size="small" icon={<EyeOutlined />} onClick={() => setSelectedTrainId(row.id)}>
            查看详情
          </Button>
          {row.status === 'draft' && canCreate && (
            <Popconfirm
              title={`确定删除组合发版单「${row.name}」？`}
              okText="删除"
              okButtonProps={{ danger: true }}
              cancelText="取消"
              onConfirm={() => deleteMutation.mutate(row.id)}
            >
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                loading={deletingId === row.id}
              >
                删除
              </Button>
            </Popconfirm>
          )}
        </Space>
      ),
    },
  ]

  const detailTrain = detailQuery.data
  const waveGroups = useMemo(() => {
    const map = new Map<number, ReleaseTrainItem[]>()
    for (const item of detailTrain?.items ?? []) {
      const wave = item.wave_order || 1
      const list = map.get(wave) ?? []
      list.push(item)
      map.set(wave, list)
    }
    return [...map.entries()].sort((a, b) => a[0] - b[0])
  }, [detailTrain?.items])

  const maxWave = waveGroups.length > 0 ? waveGroups[waveGroups.length - 1][0] : 0
  const nextWave = detailTrain
    ? (waveGroups.find(([wave]) => wave > detailTrain.current_wave)?.[0] ?? null)
    : null
  const hasPendingBuilds = useMemo(
    () =>
      (detailTrain?.items ?? []).some(
        (item) => item.source_type === 'build' && !item.built_image_ref && !item.deployment_id,
      ),
    [detailTrain?.items],
  )
  const canStart =
    (detailTrain?.status === 'draft' || detailTrain?.status === 'paused') && canCreate
  const canPause =
    (detailTrain?.status === 'running' || detailTrain?.status === 'building') && canCreate
  const canAdvance =
    detailTrain &&
    (detailTrain.status === 'running' || detailTrain.status === 'paused') &&
    detailTrain.current_wave > 0 &&
    nextWave !== null &&
    canCreate
  const canTriggerRollback =
    detailTrain &&
    detailTrain.status !== 'draft' &&
    detailTrain.status !== 'rolled_back' &&
    canRollback

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <PageHeader
        title="组合发版单"
        subtitle="编排多服务按波次（Wave）顺序协同发布、波次自动推进与一键联动回滚"
        extra={
          <Space wrap size={8}>
            <Select
              allowClear
              style={{ width: 160 }}
              placeholder="按环境筛选"
              value={envFilter}
              onChange={(val) => {
                setEnvFilter(val)
                setPage(1)
              }}
              options={gitopsEnvs.map((e) => ({
                value: e.id,
                label: e.is_production ? `${e.name}（生产）` : e.name,
              }))}
            />
            <Select
              allowClear
              style={{ width: 140 }}
              placeholder="按状态筛选"
              value={statusFilter}
              onChange={(val) => {
                setStatusFilter(val)
                setPage(1)
              }}
              options={Object.entries(TRAIN_STATUS_META).map(([value, meta]) => ({
                value,
                label: meta.label,
              }))}
            />
            <Button
              icon={<ReloadOutlined />}
              loading={listQuery.isFetching}
              onClick={() => void listQuery.refetch()}
            >
              刷新
            </Button>
            {canCreate ? (
              <Button type="primary" icon={<PlusOutlined />} onClick={openCreateModal}>
                新建组合发版单
              </Button>
            ) : (
              <DisabledWithReason reason="需要 deployments:create 权限">
                <Button type="primary" icon={<PlusOutlined />} disabled>
                  新建组合发版单
                </Button>
              </DisabledWithReason>
            )}
          </Space>
        }
      />
      <GlassCard>
        {listQuery.isError && (
          <Alert
            type="error"
            showIcon
            style={{ marginBottom: 14 }}
            message={`组合发版单加载失败：${extractErrorMessage(listQuery.error)}`}
            action={
              <Button size="small" onClick={() => void listQuery.refetch()}>
                重试
              </Button>
            }
          />
        )}

        <Table<ReleaseTrain>
          rowKey="id"
          loading={listQuery.isLoading}
          dataSource={listQuery.data?.items ?? []}
          columns={columns}
          scroll={{ x: 'max-content' }}
          pagination={{
            current: page,
            pageSize: 20,
            total: listQuery.data?.total ?? 0,
            onChange: setPage,
            hideOnSinglePage: true,
          }}
          locale={{
            emptyText: (
              <EmptyState
                kind="detail"
                description="暂无组合发版单，可编排多服务按批次（Wave 1 / 2 / 3）顺序发布并支持一键联动回滚"
              />
            ),
          }}
        />
      </GlassCard>

      <Modal
        title="新建组合发版单"
        open={createOpen}
        width="min(920px, 95vw)"
        okText="创建发版单"
        cancelText="取消"
        confirmLoading={createMutation.isPending}
        onCancel={() => {
          if (!createMutation.isPending) setCreateOpen(false)
        }}
        onOk={() => form.submit()}
        destroyOnHidden
      >
        <Form
          form={form}
          layout="vertical"
          onFinish={(vals) => createMutation.mutate(vals)}
        >
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
            <Form.Item
              name="name"
              label="发版单名称"
              style={{ marginBottom: 12 }}
              rules={[{ required: true, message: '请输入发版单名称' }]}
            >
              <Input placeholder="例如 2026-12 支付链路升级" />
            </Form.Item>
            <Form.Item
              name="environment_id"
              label="目标环境"
              style={{ marginBottom: 12 }}
              rules={[{ required: true, message: '请选择目标环境' }]}
            >
              <Select
                showSearch
                optionFilterProp="label"
                placeholder="选择目标 GitOps 环境"
                options={gitopsEnvs.map((e) => ({
                  value: e.id,
                  label: e.is_production ? `${e.name}（生产）` : e.name,
                }))}
              />
            </Form.Item>
          </div>
          <Form.Item name="description" label="发版说明（可选）" style={{ marginBottom: 12 }}>
            <Input
              maxLength={200}
              placeholder="说明本次多服务协同发布顺序、依赖关系与回滚注意事项"
            />
          </Form.Item>

          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 12,
              padding: '10px 12px',
              marginBottom: 14,
              borderRadius: 8,
              border: '1px solid var(--ud-border)',
              background: 'var(--ud-bg-faint)',
            }}
          >
            <div style={{ minWidth: 0 }}>
              <Typography.Text strong style={{ display: 'block', fontSize: 13 }}>
                波次自动推进
              </Typography.Text>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                开启后，当前波次全部服务发布成功并通过观察期后自动推进下一波次（运行中可随时暂停）
              </Typography.Text>
            </div>
            <Form.Item
              name="auto_advance"
              valuePropName="checked"
              style={{ marginBottom: 0, flexShrink: 0 }}
            >
              <Switch aria-label="波次自动推进" />
            </Form.Item>
          </div>

          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: 8,
              marginBottom: 8,
            }}
          >
            <Space size={8} align="center">
              <Typography.Text strong>
                发版服务清单与批次顺序
              </Typography.Text>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                Wave 1 最先发布，依次推进 · 共 {watchedItems.length} 项
              </Typography.Text>
            </Space>
            <Space size={6}>
              <Button
                size="small"
                icon={<BranchesOutlined />}
                onClick={() => switchAllItemSource('build')}
              >
                全部先构建
              </Button>
              <Button
                size="small"
                icon={<CloudUploadOutlined />}
                onClick={() => switchAllItemSource('image')}
              >
                全部已有镜像
              </Button>
            </Space>
          </div>

          {hasAnyBuildItemInForm && (
            <Alert
              type="info"
              showIcon
              style={{ marginBottom: 10 }}
              message="先构建再按波次发布：启动后将先并行构建所有「代码构建」服务（自动跳过流水线内自动部署与审批节点），全部构建成功后自动按 Wave 1 → 2 → … 依次部署；任一构建失败即熔断，不会触发集群变更。"
            />
          )}

          <Form.List name="items">
            {(fields, { add, remove }) => (
              <div
                style={{
                  border: '1px solid var(--ud-border)',
                  borderRadius: 10,
                  overflow: 'hidden',
                }}
              >
                <div
                  style={{
                    display: 'grid',
                    gridTemplateColumns: TRAIN_ITEM_GRID_COLUMNS,
                    gap: 10,
                    fontSize: 12,
                    fontWeight: 500,
                    color: 'var(--ud-text-secondary)',
                    padding: '8px 12px',
                    background: 'var(--ud-bg-faint)',
                    borderBottom: '1px solid var(--ud-border)',
                  }}
                >
                  <span>应用</span>
                  <span>发布方式</span>
                  <span>目标镜像 Tag / 构建分支</span>
                  <span>发布批次</span>
                  <span />
                </div>
                <div
                  style={{
                    maxHeight: 320,
                    overflowY: 'auto',
                  }}
                >
                  {fields.map(({ key, name, ...restField }, idx) => {
                    const rowVal = watchedItems[name]
                    const rowSource: ReleaseTrainItemSourceType =
                      rowVal?.source_type === 'build' ? 'build' : 'image'
                    return (
                      <div
                        key={key}
                        style={{
                          display: 'grid',
                          gridTemplateColumns: TRAIN_ITEM_GRID_COLUMNS,
                          gap: 10,
                          alignItems: 'start',
                          padding: '10px 12px',
                          borderBottom:
                            idx < fields.length - 1 ? '1px solid var(--ud-border)' : undefined,
                        }}
                      >
                        <Form.Item
                          {...restField}
                          name={[name, 'application_id']}
                          style={{ marginBottom: 0 }}
                          rules={[{ required: true, message: '请选择应用' }]}
                        >
                          <Select
                            showSearch
                            aria-label="选择应用"
                            optionFilterProp="label"
                            placeholder="选择应用"
                            loading={appsQuery.isLoading}
                            options={(appsQuery.data ?? []).map((a) => ({
                              value: a.id,
                              label: a.name,
                            }))}
                          />
                        </Form.Item>
                        <Form.Item
                          {...restField}
                          name={[name, 'source_type']}
                          style={{ marginBottom: 0 }}
                          initialValue="image"
                        >
                          <Segmented
                            size="middle"
                            block
                            aria-label="发布方式"
                            options={[
                              { value: 'image', label: '已有镜像' },
                              { value: 'build', label: '代码构建' },
                            ]}
                            onChange={(nextVal) => {
                              if (nextVal === 'build') {
                                form.setFieldValue(['items', name, 'image_tag'], '')
                              } else {
                                form.setFieldValue(['items', name, 'git_ref'], '')
                              }
                            }}
                          />
                        </Form.Item>
                        <TrainItemSourceCell
                          form={form}
                          fieldName={name}
                          envId={watchedEnvId}
                          appId={rowVal?.application_id}
                          sourceType={rowSource}
                        />
                        <Form.Item
                          {...restField}
                          name={[name, 'wave_order']}
                          style={{ marginBottom: 0 }}
                          rules={[{ required: true, message: '请填批次' }]}
                        >
                          <InputNumber
                            min={1}
                            max={20}
                            style={{ width: '100%' }}
                            prefix="W"
                            aria-label="发布批次"
                          />
                        </Form.Item>
                        <Button
                          type="text"
                          danger
                          aria-label="移除服务"
                          icon={<MinusCircleOutlined />}
                          disabled={fields.length <= 1}
                          onClick={() => remove(name)}
                        />
                      </div>
                    )
                  })}
                </div>
                <div
                  style={{
                    padding: '8px 12px',
                    borderTop: '1px solid var(--ud-border)',
                    background: 'var(--ud-bg-faint)',
                  }}
                >
                  <Button
                    type="dashed"
                    block
                    icon={<PlusOutlined />}
                    onClick={() =>
                      add({
                        application_id: undefined,
                        source_type: hasAnyBuildItemInForm ? 'build' : 'image',
                        image_tag: '',
                        git_ref: '',
                        wave_order: 1,
                      })
                    }
                  >
                    添加发布服务
                  </Button>
                </div>
              </div>
            )}
          </Form.List>
        </Form>
      </Modal>

      <Drawer
        title={
          detailTrain ? (
            <Space wrap size={8}>
              <span>{detailTrain.name}</span>
              {detailTrain.environment && (
                <Tag color={detailTrain.environment.is_production ? 'red' : 'blue'}>
                  {detailTrain.environment.name}
                </Tag>
              )}
              {renderTrainStatus(detailTrain.status)}
            </Space>
          ) : (
            '组合发版单详情'
          )
        }
        open={!!selectedTrainId}
        width="min(760px, 94vw)"
        onClose={() => setSelectedTrainId(null)}
        extra={
          <Button
            size="small"
            icon={<ReloadOutlined />}
            loading={detailQuery.isFetching}
            onClick={() => void detailQuery.refetch()}
          >
            刷新状态
          </Button>
        }
      >
        {detailQuery.isLoading ? (
          <Spin style={{ display: 'block', margin: '48px auto' }} />
        ) : detailQuery.isError ? (
          <Alert
            type="error"
            showIcon
            message={`加载发版单详情失败：${extractErrorMessage(detailQuery.error)}`}
            action={
              <Button size="small" onClick={() => void detailQuery.refetch()}>
                重试
              </Button>
            }
          />
        ) : detailTrain ? (
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            {detailTrain.description && (
              <Typography.Text type="secondary">{detailTrain.description}</Typography.Text>
            )}

            <div
              data-testid="release-train-actions"
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                flexWrap: 'wrap',
                gap: 10,
                padding: '12px 14px',
                borderRadius: 10,
                border: '1px solid var(--ud-border)',
                background: 'var(--ud-bg-faint)',
              }}
            >
              <Space wrap size={8}>
                <Typography.Text type="secondary">当前进度：</Typography.Text>
                <Typography.Text strong>
                  {detailTrain.status === 'building'
                    ? `并行构建阶段（构建全部完成后自动启动第 1 批，共 ${maxWave} 批）`
                    : detailTrain.current_wave > 0
                      ? `第 ${detailTrain.current_wave} 批 / 共 ${maxWave} 批`
                      : `未启动（共 ${maxWave} 批）`}
                </Typography.Text>
              </Space>
              <Space wrap size={8}>
                {canStart && (
                  <Popconfirm
                    title={
                      detailTrain.status === 'paused'
                        ? '确认恢复当前组合发版单？'
                        : hasPendingBuilds
                          ? '确认启动构建并按波次发布？'
                          : '确认启动第 1 批发布？'
                    }
                    description={
                      hasPendingBuilds
                        ? '将先并行构建所有「代码构建」服务（自动跳过流水线部署节点），全部构建成功后自动拉起第 1 批发布。'
                        : '将为当前波次服务发起部署任务。'
                    }
                    okText={
                      detailTrain.status === 'paused'
                        ? '继续执行'
                        : hasPendingBuilds
                          ? '开始构建并发布'
                          : '启动第 1 批'
                    }
                    cancelText="取消"
                    onConfirm={() => startMutation.mutate(detailTrain.id)}
                  >
                    <Button
                      type="primary"
                      icon={<PlayCircleOutlined />}
                      loading={startMutation.isPending}
                    >
                      {detailTrain.status === 'paused'
                        ? '继续执行'
                        : hasPendingBuilds
                          ? '开始构建并发布'
                          : '启动第 1 批'}
                    </Button>
                  </Popconfirm>
                )}
                {canPause && (
                  <Popconfirm
                    title="确认暂停当前组合发版单？"
                    description="暂停后正在部署的当前批次不受影响，但不会自动推进下一批次；后续可手动推进恢复。"
                    okText="暂停发版单"
                    cancelText="取消"
                    onConfirm={() => pauseMutation.mutate(detailTrain.id)}
                  >
                    <Button
                      icon={<PauseCircleOutlined />}
                      loading={pauseMutation.isPending}
                    >
                      暂停发版单
                    </Button>
                  </Popconfirm>
                )}
                {canAdvance && nextWave !== null && (
                  <Popconfirm
                    title={`确认推进至第 ${nextWave} 批？`}
                    description="请确保当前批次所有服务已稳定就绪后再推进下一批次。"
                    okText="推进下一批"
                    cancelText="取消"
                    onConfirm={() => advanceMutation.mutate(detailTrain.id)}
                  >
                    <Button
                      type="primary"
                      icon={<FastForwardOutlined />}
                      loading={advanceMutation.isPending}
                    >
                      推进下一批
                    </Button>
                  </Popconfirm>
                )}
                {canTriggerRollback && (
                  <Popconfirm
                    title="确认联动回滚本发版单？"
                    description="将把本发版单已部署的所有服务依次回滚到各自发版前的稳定版本。"
                    okText="确认联动回滚"
                    okButtonProps={{ danger: true }}
                    cancelText="取消"
                    onConfirm={() => rollbackMutation.mutate(detailTrain.id)}
                  >
                    <Button
                      danger
                      icon={<RollbackOutlined />}
                      loading={rollbackMutation.isPending}
                    >
                      联动回滚
                    </Button>
                  </Popconfirm>
                )}
              </Space>
            </div>

            {waveGroups.length === 0 ? (
              <EmptyState kind="detail" description="该组合发版单暂未配置服务项" />
            ) : (
              waveGroups.map(([wave, items]) => (
                <Card
                  key={wave}
                  size="small"
                  data-testid={`release-train-wave-${wave}`}
                  title={
                    <Space size={8}>
                      <span>第 {wave} 批（Wave {wave}）</span>
                      {detailTrain.current_wave === wave && detailTrain.status === 'running' && (
                        <Tag color="processing" style={{ marginInlineEnd: 0 }}>
                          当前批次
                        </Tag>
                      )}
                    </Space>
                  }
                >
                  <Table<ReleaseTrainItem>
                    rowKey="id"
                    size="small"
                    pagination={false}
                    dataSource={items}
                    columns={[
                      {
                        title: '应用',
                        key: 'app',
                        render: (_, item) => (
                          <Typography.Text strong>
                            {item.application?.name || item.application_id}
                          </Typography.Text>
                        ),
                      },
                      {
                        title: '发布来源 / 镜像 Tag',
                        key: 'source_and_tag',
                        render: (_, item) => (
                          <Space direction="vertical" size={2}>
                            {item.source_type === 'build' ? (
                              <Space size={4} wrap>
                                <Tag color="purple" style={{ marginInlineEnd: 0 }}>
                                  代码构建
                                </Tag>
                                <Typography.Text type="secondary" style={{ fontSize: 12, fontFamily: fontMono }}>
                                  {item.git_ref || '默认分支'}
                                </Typography.Text>
                              </Space>
                            ) : null}
                            {item.image_tag ? (
                              <Typography.Text code style={{ fontFamily: fontMono }}>
                                {item.image_tag}
                              </Typography.Text>
                            ) : (
                              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                                构建完成后自动生成
                              </Typography.Text>
                            )}
                          </Space>
                        ),
                      },
                      {
                        title: '状态',
                        dataIndex: 'status',
                        width: 110,
                        render: (status: ReleaseTrainItemStatus) => renderItemStatus(status),
                      },
                      {
                        title: '构建 / 部署记录',
                        key: 'deployment',
                        render: (_, item) => (
                          <Space direction="vertical" size={2}>
                            {item.pipeline_run_id && (
                              <Link
                                to={
                                  !item.pipeline_run?.provider || item.pipeline_run.provider === 'dag'
                                    ? `/pipelines/dag-runs/${item.pipeline_run_id}`
                                    : '/pipelines'
                                }
                              >
                                查看构建 #{item.pipeline_run_id.slice(0, 8)}
                              </Link>
                            )}
                            {item.deployment_id ? (
                              <Link to={`/deployments/${item.deployment_id}`}>
                                查看部署 #{item.deployment_id.slice(0, 8)}
                              </Link>
                            ) : !item.pipeline_run_id ? (
                              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                                尚未触发
                              </Typography.Text>
                            ) : null}
                            {(item.error_message || item.deployment?.error_message) && (
                              <Typography.Text type="danger" style={{ fontSize: 12 }}>
                                {item.error_message || item.deployment?.error_message}
                              </Typography.Text>
                            )}
                          </Space>
                        ),
                      },
                    ]}
                  />
                </Card>
              ))
            )}
          </Space>
        ) : null}
      </Drawer>
    </Space>
  )
}
