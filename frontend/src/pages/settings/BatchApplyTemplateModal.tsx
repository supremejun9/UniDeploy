import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { SearchOutlined, SendOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Checkbox,
  Input,
  Modal,
  Select,
  Skeleton,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { listEnvironments } from '../../api/environments'
import { queryKeys } from '../../api/queryKeys'
import {
  batchApplyPipelineTemplate,
  getPipelineTemplateBatchTargets,
  type BatchApplyPipelineTemplateResult,
  type PipelineTemplateBatchTargetItem,
  type PipelineTemplateBatchTargetStatus,
} from '../../api/settings'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../../components/EmptyState'
import type { Environment } from '../../types/environment'
import type { PipelineTemplate } from '../../types/setting'
import { TemplateTopologyStrip } from './PipelineTemplateSettings'

interface BatchApplyTemplateModalProps {
  template: PipelineTemplate | null
  onClose: () => void
}

function isEnvCompatible(env: Environment, targetEnvType: PipelineTemplate['target_env_type']): boolean {
  const isHost = env.env_type === 'host'
  if (targetEnvType === 'host') return isHost
  if (targetEnvType === 'gitops') return !isHost
  return true
}

function isCustomizedStatus(status: PipelineTemplateBatchTargetStatus): boolean {
  return status === 'custom' || status === 'other_template'
}

export default function BatchApplyTemplateModal({ template, onClose }: BatchApplyTemplateModalProps) {
  const queryClient = useQueryClient()
  const [selectedEnvId, setSelectedEnvId] = useState<string>('')
  const [searchText, setSearchText] = useState('')
  const [statusFilter, setStatusFilter] = useState<string>('')
  const [preserveAppConfig, setPreserveAppConfig] = useState(true)
  const [overwriteCustomized, setOverwriteCustomized] = useState(false)
  const [selectedAppIds, setSelectedAppIds] = useState<string[]>([])
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [lastResult, setLastResult] = useState<BatchApplyPipelineTemplateResult | null>(null)

  const envQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: !!template,
    staleTime: 60_000,
  })

  const compatibleEnvs = useMemo(() => {
    if (!template) return []
    return (envQuery.data ?? []).filter((e) => isEnvCompatible(e, template.target_env_type))
  }, [envQuery.data, template])

  const effectiveEnvId = useMemo(() => {
    if (selectedEnvId && compatibleEnvs.some((e) => e.id === selectedEnvId)) {
      return selectedEnvId
    }
    return compatibleEnvs[0]?.id ?? ''
  }, [compatibleEnvs, selectedEnvId])

  const targetsQuery = useQuery({
    queryKey: ['pipeline-template-batch-targets', template?.id, effectiveEnvId],
    queryFn: () => getPipelineTemplateBatchTargets(template!.id, effectiveEnvId),
    enabled: !!template && !!effectiveEnvId,
  })

  const allItems = useMemo(() => targetsQuery.data?.items ?? [], [targetsQuery.data])

  const selectableItems = useMemo(
    () => allItems.filter((it) => overwriteCustomized || !isCustomizedStatus(it.status)),
    [allItems, overwriteCustomized],
  )
  const selectableIdSet = useMemo(
    () => new Set(selectableItems.map((it) => it.application_id)),
    [selectableItems],
  )
  const recommendedItems = useMemo(() => allItems.filter((it) => it.recommended), [allItems])
  const activeSelectedIds = useMemo(
    () => selectedAppIds.filter((id) => selectableIdSet.has(id)),
    [selectedAppIds, selectableIdSet],
  )

  const filteredItems = useMemo(() => {
    const q = searchText.trim().toLowerCase()
    return allItems.filter((it) => {
      if (statusFilter && it.status !== statusFilter) return false
      if (q && !it.application_name.toLowerCase().includes(q)) return false
      return true
    })
  }, [allItems, searchText, statusFilter])

  const applyMutation = useMutation({
    mutationFn: () =>
      batchApplyPipelineTemplate(template!.id, {
        env_id: effectiveEnvId,
        application_ids: activeSelectedIds,
        overwrite_customized: overwriteCustomized,
        preserve_app_config: preserveAppConfig,
      }),
    onSuccess: (res) => {
      setLastResult(res)
      setSelectedAppIds([])
      if (res.applied > 0) {
        message.success(
          `成功下发模板到 ${res.applied} 个应用${res.created > 0 ? `（含新建流水线 ${res.created} 个）` : ''}`,
        )
      } else if (res.skipped.length > 0 && res.failures.length === 0) {
        message.info(`本次下发全部 ${res.skipped.length} 个应用被护栏跳过`)
      }
      if (res.failures.length > 0) {
        message.warning(`有 ${res.failures.length} 个应用下发失败，请查看弹窗明细`)
      }
      void queryClient.invalidateQueries({
        queryKey: ['pipeline-template-batch-targets', template?.id, effectiveEnvId],
      })
      void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
      void queryClient.invalidateQueries({ queryKey: ['applications'] })
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const handleClose = () => {
    if (applyMutation.isPending) return
    setSelectedEnvId('')
    setSearchText('')
    setStatusFilter('')
    setPreserveAppConfig(true)
    setOverwriteCustomized(false)
    setSelectedAppIds([])
    setPage(1)
    setPageSize(20)
    setLastResult(null)
    onClose()
  }

  const columns: ColumnsType<PipelineTemplateBatchTargetItem> = [
    {
      title: '应用名称',
      dataIndex: 'application_name',
      render: (name: string) => <Typography.Text strong>{name}</Typography.Text>,
    },
    {
      title: '当前流水线状态',
      dataIndex: 'status',
      width: 240,
      render: (status: PipelineTemplateBatchTargetStatus, record) => {
        switch (status) {
          case 'unconfigured':
            return <Tag color="blue">未配置（推荐下发）</Tag>
          case 'upgradeable':
            return (
              <Tag color="orange">
                可升级 v{record.current_template_version ?? 0} → v{template?.version ?? 1}
              </Tag>
            )
          case 'up_to_date':
            return <Tag color="green">已最新（v{record.current_template_version ?? 1}）</Tag>
          case 'other_template':
            return (
              <Tooltip title="该应用当前使用其他发布模板；需开启上方「允许覆盖」才可替换">
                <Tag color="purple">
                  其他模板{record.current_template_name ? `：${record.current_template_name}` : ''}
                </Tag>
              </Tooltip>
            )
          case 'custom':
          default:
            return (
              <Tooltip title="该应用流水线已手工自定义；默认受保护跳过，需开启「允许覆盖」才可下发">
                <Tag>已手工自定义</Tag>
              </Tooltip>
            )
        }
      },
    },
    {
      title: '现有节点数',
      dataIndex: 'node_count',
      width: 100,
      align: 'right',
      render: (cnt: number) => (
        <span style={{ fontVariantNumeric: 'tabular-nums' }}>{cnt > 0 ? `${cnt} 个` : '-'}</span>
      ),
    },
  ]

  return (
    <Modal
      title={
        template ? (
          <Space size={8} wrap>
            <SendOutlined />
            <span>批量下发发布模板：{template.name}</span>
            <Tag>v{template.version}</Tag>
          </Space>
        ) : (
          '批量下发发布模板'
        )
      }
      open={!!template}
      centered
      width={860}
      styles={{ body: { maxHeight: '74vh', overflowY: 'auto', paddingRight: 4 } }}
      onCancel={handleClose}
      footer={
        <Space>
          <Button onClick={handleClose} disabled={applyMutation.isPending}>
            关闭
          </Button>
          <Button
            type="primary"
            icon={<SendOutlined />}
            loading={applyMutation.isPending}
            disabled={!effectiveEnvId || activeSelectedIds.length === 0}
            onClick={() => applyMutation.mutate()}
          >
            确认下发（已选 {activeSelectedIds.length} 个）
          </Button>
        </Space>
      }
    >
      {template ? (
        <Space direction="vertical" size={14} style={{ width: '100%' }}>
          <div
            style={{
              padding: '10px 12px',
              borderRadius: 8,
              background: 'var(--ud-bg-faint)',
              border: '1px solid var(--ud-border)',
            }}
          >
            <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginBottom: 6 }}>
              下发拓扑（采用快照复制，自动回填 {'${APP_NAME}'} / {'${ENV_NAME}'}，后续修改模板不会自动影响存量应用）
            </div>
            <TemplateTopologyStrip nodes={template.nodes ?? []} />
          </div>

          <Space wrap size={12} style={{ width: '100%', justifyContent: 'space-between' }}>
            <Space size={8} wrap>
              <Typography.Text strong>目标环境：</Typography.Text>
              <Select
                style={{ width: 220 }}
                placeholder={
                  compatibleEnvs.length === 0 ? '暂无匹配该模板类型的活跃环境' : '选择目标环境'
                }
                loading={envQuery.isLoading}
                value={effectiveEnvId || undefined}
                onChange={(v) => {
                  setSelectedEnvId(v)
                  setSelectedAppIds([])
                  setLastResult(null)
                  setPage(1)
                }}
                options={compatibleEnvs.map((e) => ({
                  value: e.id,
                  label: `${e.name}${e.is_production ? '（生产）' : ''}`,
                }))}
              />
            </Space>

            <Space direction="vertical" size={4}>
              <Checkbox
                checked={preserveAppConfig}
                onChange={(e) => setPreserveAppConfig(e.target.checked)}
              >
                智能保留应用私有构建/部署参数（Git 分支、Dockerfile、构建参数、凭据、主机配置等）
              </Checkbox>
              <Checkbox
                checked={overwriteCustomized}
                onChange={(e) => setOverwriteCustomized(e.target.checked)}
              >
                允许覆盖「已手工自定义」或「已绑定其他模板」的流水线
              </Checkbox>
            </Space>
          </Space>

          {overwriteCustomized ? (
            <Alert
              type="warning"
              showIcon
              message="已开启「允许覆盖自定义流水线」：勾选的自定义应用将被替换为本模板节点拓扑（开启上方参数保留时，会尽量保留原构建与部署私有字段）。"
            />
          ) : null}

          {lastResult ? (
            <Alert
              type={lastResult.failures.length > 0 ? 'warning' : 'success'}
              showIcon
              message={`本次执行结果：成功下发 ${lastResult.applied} 个应用（含新建 ${lastResult.created} 条流水线）${
                lastResult.skipped.length > 0 ? `，跳过 ${lastResult.skipped.length} 个` : ''
              }${lastResult.failures.length > 0 ? `，失败 ${lastResult.failures.length} 个` : ''}`}
              description={
                lastResult.failures.length > 0 || lastResult.skipped.length > 0 ? (
                  <Space direction="vertical" size={2} style={{ fontSize: 12 }}>
                    {lastResult.failures.slice(0, 5).map((f) => (
                      <Typography.Text key={f.application_id} type="danger">
                        失败 · {f.application_name || f.application_id}：{f.reason}
                      </Typography.Text>
                    ))}
                    {lastResult.skipped.slice(0, 5).map((s) => (
                      <Typography.Text key={s.application_id} type="secondary">
                        跳过 · {s.application_name}：{s.reason}
                      </Typography.Text>
                    ))}
                  </Space>
                ) : undefined
              }
            />
          ) : null}

          {!effectiveEnvId ? (
            <EmptyState description="当前没有与该模板适用类型匹配的活跃环境" />
          ) : targetsQuery.isLoading ? (
            <Skeleton active paragraph={{ rows: 5 }} />
          ) : targetsQuery.isError ? (
            <Alert
              type="error"
              showIcon
              message="加载目标应用失败"
              description={extractErrorMessage(targetsQuery.error)}
            />
          ) : (
            <>
              <div
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  flexWrap: 'wrap',
                  gap: 8,
                }}
              >
                <Space size={8} wrap>
                  <Input
                    allowClear
                    size="small"
                    style={{ width: 200 }}
                    prefix={<SearchOutlined />}
                    placeholder="搜索应用名称"
                    value={searchText}
                    onChange={(e) => {
                      setSearchText(e.target.value)
                      setPage(1)
                    }}
                  />
                  <Select
                    allowClear
                    size="small"
                    style={{ width: 148 }}
                    placeholder="全部状态"
                    value={statusFilter || undefined}
                    onChange={(v) => {
                      setStatusFilter(v ?? '')
                      setPage(1)
                    }}
                    options={[
                      { value: 'unconfigured', label: '未配置' },
                      { value: 'upgradeable', label: '可升级' },
                      { value: 'custom', label: '已手工自定义' },
                      { value: 'other_template', label: '其他模板' },
                      { value: 'up_to_date', label: '已最新' },
                    ]}
                  />
                </Space>
                <Space size={8} wrap>
                  {recommendedItems.length > 0 ? (
                    <Button
                      size="small"
                      onClick={() =>
                        setSelectedAppIds(recommendedItems.map((it) => it.application_id))
                      }
                    >
                      选中全部推荐项（{recommendedItems.length}）
                    </Button>
                  ) : null}
                  {selectableItems.length > 0 ? (
                    <Button
                      size="small"
                      onClick={() =>
                        setSelectedAppIds(
                          activeSelectedIds.length === selectableItems.length
                            ? []
                            : selectableItems.map((it) => it.application_id),
                        )
                      }
                    >
                      {activeSelectedIds.length === selectableItems.length
                        ? '取消全选'
                        : `全选可下发（${selectableItems.length}）`}
                    </Button>
                  ) : null}
                </Space>
              </div>

              {filteredItems.length === 0 ? (
                <EmptyState description="当前环境下暂无符合条件的应用" />
              ) : (
                <Table<PipelineTemplateBatchTargetItem>
                  rowKey="application_id"
                  size="small"
                  columns={columns}
                  dataSource={filteredItems}
                  rowSelection={{
                    selectedRowKeys: activeSelectedIds,
                    preserveSelectedRowKeys: true,
                    onChange: (keys) => setSelectedAppIds(keys.map(String)),
                    getCheckboxProps: (record) => ({
                      disabled: !overwriteCustomized && isCustomizedStatus(record.status),
                    }),
                  }}
                  pagination={{
                    current: page,
                    pageSize,
                    showSizeChanger: true,
                    pageSizeOptions: [20, 50, 100],
                    showTotal: (t) => `共 ${t} 个应用`,
                    hideOnSinglePage: filteredItems.length <= 20,
                    onChange: (nextPage, nextSize) => {
                      if (nextSize !== pageSize) {
                        setPageSize(nextSize)
                        setPage(1)
                      } else {
                        setPage(nextPage)
                      }
                    },
                  }}
                />
              )}
            </>
          )}
        </Space>
      ) : null}
    </Modal>
  )
}
