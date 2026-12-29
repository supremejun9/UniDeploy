import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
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
  Button,
  Card,
  Drawer,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Select,
  Space,
  Spin,
  Switch,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { listApplicationOptions } from '../api/applications'
import { extractErrorMessage } from '../api/client'
import { listEnvironments } from '../api/environments'
import { invalidateReleaseTrains, queryKeys } from '../api/queryKeys'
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
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import { useAuthStore } from '../stores/authStore'
import { fontMono } from '../theme/tokens'
import type {
  ReleaseTrain,
  ReleaseTrainItem,
  ReleaseTrainItemStatus,
  ReleaseTrainStatus,
} from '../types/releaseTrain'

const TRAIN_STATUS_META: Record<ReleaseTrainStatus, { label: string; color: string }> = {
  draft: { label: '草稿', color: 'default' },
  running: { label: '发布中', color: 'processing' },
  paused: { label: '已暂停', color: 'warning' },
  success: { label: '已完成', color: 'success' },
  failed: { label: '发布失败', color: 'error' },
  rolled_back: { label: '已回滚', color: 'magenta' },
}

const ITEM_STATUS_META: Record<ReleaseTrainItemStatus, { label: string; color: string }> = {
  pending: { label: '待发布', color: 'default' },
  deploying: { label: '发布中', color: 'processing' },
  success: { label: '成功', color: 'success' },
  failed: { label: '失败', color: 'error' },
  skipped: { label: '已跳过', color: 'warning' },
  rolled_back: { label: '已回滚', color: 'magenta' },
}

const TRAIN_ITEM_GRID_COLUMNS = 'minmax(0, 1.4fr) minmax(0, 1.1fr) 96px 32px'

interface CreateTrainFormValues {
  name: string
  description?: string
  environment_id: string
  auto_advance?: boolean
  items: Array<{
    application_id?: string
    image_tag: string
    wave_order: number
  }>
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
  })

  const detailQuery = useQuery({
    queryKey: selectedTrainId ? queryKeys.releaseTrains.detail(selectedTrainId) : ['release-train-none'],
    queryFn: () => getReleaseTrain(selectedTrainId!),
    enabled: !!selectedTrainId,
    refetchInterval: (query) => (query.state.data?.status === 'running' ? 5000 : false),
  })

  const syncTrainDetail = (train: ReleaseTrain) => {
    queryClient.setQueryData(queryKeys.releaseTrains.detail(train.id), train)
    void invalidateReleaseTrains(queryClient)
  }

  const invalidateTrainSideEffects = () => {
    void queryClient.invalidateQueries({ queryKey: ['deployments'] })
    void queryClient.invalidateQueries({ queryKey: ['approvals'] })
    void queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] })
  }

  const createMutation = useMutation({
    mutationFn: async (values: CreateTrainFormValues) => {
      const items = (values.items ?? []).map((item) => ({
        application_id: item.application_id ?? '',
        image_tag: item.image_tag.trim(),
        wave_order: Number(item.wave_order || 1),
      }))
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
      message.success('已启动第 1 批发布')
      syncTrainDetail(updated)
      invalidateTrainSideEffects()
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
      items: [{ application_id: undefined, image_tag: '', wave_order: 1 }],
    })
    setCreateOpen(true)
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
      title: '当前批次',
      dataIndex: 'current_wave',
      width: 110,
      render: (wave: number) => (wave > 0 ? <Tag color="blue">第 {wave} 批</Tag> : <span>-</span>),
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
  const canStart = detailTrain?.status === 'draft' && canCreate
  const canPause = detailTrain?.status === 'running' && canCreate
  const canAdvance =
    detailTrain &&
    (detailTrain.status === 'running' || detailTrain.status === 'paused') &&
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
        width="min(720px, 94vw)"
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
              rules={[{ required: true, message: '请输入发版单名称' }]}
            >
              <Input placeholder="例如 2026-12 支付链路升级" />
            </Form.Item>
            <Form.Item
              name="environment_id"
              label="目标环境"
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
            <Input.TextArea
              rows={2}
              maxLength={200}
              placeholder="说明本次多服务协同发布顺序、依赖关系与回滚注意事项"
            />
          </Form.Item>
          <Form.Item
            name="auto_advance"
            label="波次自动推进"
            valuePropName="checked"
            extra="开启后，当前波次全部服务发布成功并通过观察期后自动推进下一波次（运行中可随时一键暂停）"
            style={{ marginBottom: 14 }}
          >
            <Switch aria-label="波次自动推进" />
          </Form.Item>

          <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
            发版服务清单与批次顺序（Wave 1 最先发布，依次推进）
          </Typography.Text>
          <Form.List name="items">
            {(fields, { add, remove }) => (
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                <div
                  style={{
                    display: 'grid',
                    gridTemplateColumns: TRAIN_ITEM_GRID_COLUMNS,
                    gap: 8,
                    fontSize: 12,
                    color: 'var(--ud-text-secondary)',
                    paddingInline: 2,
                  }}
                >
                  <span>应用</span>
                  <span>目标镜像 Tag</span>
                  <span>发布批次</span>
                  <span />
                </div>
                {fields.map(({ key, name, ...restField }) => (
                  <div
                    key={key}
                    style={{
                      display: 'grid',
                      gridTemplateColumns: TRAIN_ITEM_GRID_COLUMNS,
                      gap: 8,
                      alignItems: 'start',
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
                      name={[name, 'image_tag']}
                      style={{ marginBottom: 0 }}
                      rules={[{ required: true, message: '请输入镜像 Tag' }]}
                    >
                      <Input placeholder="镜像 Tag，如 v2.3.0" style={{ fontFamily: fontMono }} />
                    </Form.Item>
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
                ))}
                <Button
                  type="dashed"
                  block
                  icon={<PlusOutlined />}
                  onClick={() => add({ application_id: undefined, image_tag: '', wave_order: 1 })}
                >
                  添加发布服务
                </Button>
              </Space>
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
                  {detailTrain.current_wave > 0
                    ? `第 ${detailTrain.current_wave} 批 / 共 ${maxWave} 批`
                    : `未启动（共 ${maxWave} 批）`}
                </Typography.Text>
              </Space>
              <Space wrap size={8}>
                {canStart && (
                  <Popconfirm
                    title="确认启动第 1 批发布？"
                    description="将为第 1 批所有服务发起部署任务。"
                    okText="启动第 1 批"
                    cancelText="取消"
                    onConfirm={() => startMutation.mutate(detailTrain.id)}
                  >
                    <Button
                      type="primary"
                      icon={<PlayCircleOutlined />}
                      loading={startMutation.isPending}
                    >
                      启动第 1 批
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
                        title: '目标镜像 Tag',
                        dataIndex: 'image_tag',
                        render: (tag: string) => (
                          <Typography.Text code style={{ fontFamily: fontMono }}>
                            {tag}
                          </Typography.Text>
                        ),
                      },
                      {
                        title: '状态',
                        dataIndex: 'status',
                        width: 110,
                        render: (status: ReleaseTrainItemStatus) => renderItemStatus(status),
                      },
                      {
                        title: '部署记录 / 异常说明',
                        key: 'deployment',
                        render: (_, item) => (
                          <Space direction="vertical" size={2}>
                            {item.deployment_id ? (
                              <Link to={`/deployments/${item.deployment_id}`}>
                                查看部署 #{item.deployment_id.slice(0, 8)}
                              </Link>
                            ) : (
                              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                                尚未触发
                              </Typography.Text>
                            )}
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
