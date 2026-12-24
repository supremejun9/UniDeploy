import './takeover.css'
import { useEffect, useMemo, useRef, useState } from 'react'
import type { Key, ReactNode } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { InfoCircleOutlined, ScanOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Checkbox,
  Input,
  Select,
  Skeleton,
  Space,
  Table,
  Tabs,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { listEnvironments } from '../../api/environments'
import { executeTakeover, scanTakeoverDeployments } from '../../api/takeover'
import { extractErrorMessage } from '../../api/client'
import { ui } from '../../theme/tokens'
import EmptyState from '../../components/EmptyState'
import GlassCard from '../../components/ui/GlassCard'
import PageHeader from '../../components/ui/PageHeader'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { ScannedDeployment } from '../../types/takeover'

import TakeoverExecuteModal, { type ExecuteFormValues } from './TakeoverExecuteModal'
import TakeoverHistory from './TakeoverHistory'
import { defaults, filterResources, readPreferences, resourceKey } from './workbench'
import type { Preferences } from './workbench'

/** 是否可选：未被本平台接管、未被纳管、无其它 owner、匹配到了模板，且无阻断级护栏 */
function isSelectable(d: ScannedDeployment): boolean {
  if (d.platform_managed) return false
  if (d.has_hpa || (d.plaintext_sensitive_env?.length ?? 0) > 0) return false
  return !d.already_managed && !d.owner_referenced && d.matched_template !== ''
}

/** 行不可选原因文案 */
function blockReason(d: ScannedDeployment): string {
  if (d.platform_managed) {
    if (d.platform_binding_status === 'registered') {
      if (d.platform_cross_env_locked)
        return `同名应用已在其他环境接管（环境 ${d.platform_managed_env}），请先完成毕业或删除应用释放应用名后再接管本环境`
      return d.platform_managed_env
        ? `已被本平台接管（环境 ${d.platform_managed_env}），不能重复接管`
        : '已被本平台接管，不能重复接管'
    }
    if (d.platform_binding_status === 'rolled_back')
      return '存在本环境历史接管记录（已回滚），请先在应用管理删除后重试'
    if (d.platform_managed_env)
      return `已被本平台应用管理（环境 ${d.platform_managed_env}），不能重复接管`
    return '已被本平台普通应用占用，请先在应用管理处理同名应用后重试'
  }
  if (d.already_managed) return '已有管理标记或匹配到 ArgoCD 应用，需核对管理归属'
  if (d.owner_referenced) return '被其它资源（ownerReferences）管理'
  if (d.matched_template === '') return '未匹配到通用模板，无法反推接管'
  if (d.has_hpa) return '存在指向本 Deployment 的 HPA，接管后副本管理冲突，请先删除 HPA 或调整其目标'
  if ((d.plaintext_sensitive_env?.length ?? 0) > 0)
    return `存在明文敏感环境变量（${d.plaintext_sensitive_env!.join('、')}），请改为 Secret 引用后重试`
  return ''
}

/** 跨环境可挂靠提示文案 */
function crossEnvHint(d: ScannedDeployment): string {
  return d.platform_managed_env
    ? `同名应用已在环境 ${d.platform_managed_env} 纳管，本次接管将挂靠该应用为新增环境`
    : '同名应用已在其他环境纳管，本次接管将挂靠该应用为新增环境'
}

const EXECUTE_DESCRIPTION =
  '将反推 values → 渲染验证 → 写入模板仓 → 创建 ArgoCD Application。接管完成后不会自动同步；请在任务详情确认后手动同步。'

export default function TakeoverPage() {
  const userID = useAuthStore((s) => s.user?.id ?? 'anonymous')
  return <Workbench key={userID} userID={userID} />
}

function Workbench({ userID }: { userID: string }) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const requestedEnv = searchParams.get('env') ?? ''
  const requestedQuery = searchParams.get('q') ?? ''
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canTakeover = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const queryClient = useQueryClient()
  const storageKey = `takeover-workbench:v1:${userID}`
  const [prefs, setPrefs] = useState<Preferences>(() => {
    const stored = readPreferences(storageKey)
    if (requestedEnv || requestedQuery) {
      return {
        ...stored,
        env: requestedEnv || stored.env,
        q: requestedQuery || stored.q,
        namespace: '',
        status: '',
        template: '',
        tab: 'resources',
        page: 1,
      }
    }
    return stored
  })
  useEffect(() => {
    if (!requestedEnv && !requestedQuery) return
    setPrefs((p) => ({
      ...p,
      env: requestedEnv || p.env,
      q: requestedQuery || p.q,
      namespace: '',
      status: '',
      template: '',
      tab: 'resources',
      page: 1,
    }))
    setSelectedNames([])
  }, [requestedEnv, requestedQuery])

  const envId = prefs.env
  const selectionKey = useMemo(() => ['takeover-preview-selection', userID, envId], [userID, envId])
  const [selectedNames, setSelectedNames] = useState<Key[]>(
    () => queryClient.getQueryData<Key[]>(selectionKey) ?? [],
  )
  useEffect(() => {
    queryClient.removeQueries({ queryKey: selectionKey, exact: true })
  }, [queryClient, selectionKey])
  useEffect(() => {
    try {
      localStorage.setItem(storageKey, JSON.stringify(prefs))
    } catch {
      /* Storage may be unavailable. */
    }
  }, [prefs, storageKey])

  // 跨搜索、命名空间、状态与模板筛选保留已选清单，仅重置页码到第 1 页
  const changeFilters = (changes: Partial<Preferences>) => {
    setPrefs((p) => ({ ...p, ...changes, page: 1 }))
  }

  const [executeTarget, setExecuteTarget] = useState<string[]>()
  const [introExpanded, setIntroExpanded] = useState(false)

  const { data: environments, isLoading: envLoading } = useQuery({
    queryKey: ['environments-active', userID],
    queryFn: () => listEnvironments({ is_active: true }),
  })

  useEffect(() => {
    if (!environments) return
    if (!environments.some((e) => e.id === envId)) {
      setPrefs((p) => ({
        ...p,
        env: environments.length === 1 ? environments[0].id : undefined,
        namespace: '',
        page: 1,
      }))
      setSelectedNames([])
    }
  }, [environments, envId])

  const validEnv = !!environments?.some((e) => e.id === envId)
  const scanQuery = useQuery({
    queryKey: ['takeover-scan', userID, envId],
    queryFn: () => scanTakeoverDeployments(envId!),
    enabled: validEnv && prefs.tab === 'resources',
    staleTime: 120000,
    gcTime: 900000,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const previousScan = useRef(scanQuery.dataUpdatedAt)
  useEffect(() => {
    if (previousScan.current !== scanQuery.dataUpdatedAt) {
      setSelectedNames([])
      previousScan.current = scanQuery.dataUpdatedAt
    }
  }, [scanQuery.dataUpdatedAt])

  const executeMutation = useMutation({
    mutationFn: ({ names, opts }: { names: string[]; opts: ExecuteFormValues }) =>
      executeTakeover(envId!, names, {
        auto_sync: false,
        create_mr: false,
        commit_message: '',
        overwrite: opts.overwrite,
      }),
    onSuccess: (result) => {
      message.success(`接管任务已创建（共 ${result.total} 个应用）`)
      setExecuteTarget(undefined)
      setSelectedNames([])
      void queryClient.invalidateQueries({ queryKey: ['takeover-scan', userID, envId] })
      navigate(`/takeover/tasks/${result.task_id}`)
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const deployments = useMemo(() => scanQuery.data?.deployments ?? [], [scanQuery.data])
  const selectable = useMemo(() => deployments.filter(isSelectable), [deployments])
  const selectedRows = useMemo(
    () => deployments.filter((d) => selectedNames.includes(resourceKey(d)) && isSelectable(d)),
    [deployments, selectedNames],
  )

  const summaryCounts = useMemo(() => {
    let blocked = 0
    let managed = 0
    for (const d of deployments) {
      if (d.platform_managed || d.already_managed || d.owner_referenced) {
        managed += 1
      } else if (!d.matched_template || d.has_hpa || (d.plaintext_sensitive_env?.length ?? 0) > 0) {
        blocked += 1
      }
    }
    return { total: deployments.length, ready: selectable.length, blocked, managed }
  }, [deployments, selectable.length])

  const openExecute = (names: string[]) => {
    if (names.length === 0) return
    executeMutation.reset()
    setExecuteTarget(names)
  }

  const goPreview = () => {
    const names = selectedRows.map(resourceKey)
    if (names.length === 0) return
    const params = new URLSearchParams({ env_id: envId!, apps: names.join(',') })
    queryClient.setQueryData(selectionKey, selectedNames)
    navigate(`/takeover/preview?${params.toString()}`)
  }

  const removeSelectedKey = (key: string) => {
    setSelectedNames((prev) => prev.filter((k) => k !== key))
  }

  const columns: ColumnsType<ScannedDeployment> = [
    {
      title: '应用名',
      dataIndex: 'name',
      width: 180,
      render: (v: string, record) =>
        isSelectable(record) ? (
          <Typography.Text strong>{v}</Typography.Text>
        ) : (
          <Tooltip title={blockReason(record)}>
            <span style={{ color: ui.textSecondary }}>{v}</span>
          </Tooltip>
        ),
    },
    { title: '命名空间', dataIndex: 'namespace', width: 132 },
    {
      title: '镜像版本',
      dataIndex: 'image',
      width: 280,
      ellipsis: true,
      render: (v: string) => (
        <Typography.Text
          copyable={{ text: v }}
          ellipsis={{ tooltip: v }}
          style={{ fontSize: 12, maxWidth: '100%' }}
        >
          {v}
        </Typography.Text>
      ),
    },
    {
      title: '匹配模板',
      dataIndex: 'matched_template',
      width: 132,
      render: (v: string) => (v ? <Tag color="blue">{v}</Tag> : <Tag>未匹配</Tag>),
    },
    {
      title: '置信度',
      dataIndex: 'confidence',
      width: 92,
      render: (v: number, record) => {
        if (!record.matched_template) return '-'
        const pct = Math.round(v * 100)
        const color = pct >= 80 ? 'green' : pct >= 60 ? 'orange' : 'red'
        return <Tag color={color}>{pct}%</Tag>
      },
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 138,
      render: (_: string, record) => {
        if (record.platform_managed) {
          if (record.platform_cross_env_locked)
            return (
              <Tooltip title={blockReason(record)}>
                <Tag color="orange">他环境已接管</Tag>
              </Tooltip>
            )
          if (record.platform_binding_status === 'registered')
            return (
              <Tooltip title={blockReason(record)}>
                <Tag color="gold">本平台已接管</Tag>
              </Tooltip>
            )
          if (record.platform_binding_status === 'rolled_back')
            return (
              <Tooltip title={blockReason(record)}>
                <Tag>历史接管已回滚</Tag>
              </Tooltip>
            )
          return (
            <Tooltip title={blockReason(record)}>
              <Tag color="gold">平台应用占用</Tag>
            </Tooltip>
          )
        }
        if (record.already_managed) return <Tag>已有管理标记</Tag>
        if (record.owner_referenced) return <Tag color="warning">被管理</Tag>
        if (!record.matched_template) return <Tag color="error">未匹配模板</Tag>
        if (record.has_hpa || (record.plaintext_sensitive_env?.length ?? 0) > 0)
          return (
            <Tooltip title={blockReason(record)}>
              <Tag color="error">护栏阻断</Tag>
            </Tooltip>
          )
        if (record.platform_cross_env_available)
          return (
            <Tooltip title={crossEnvHint(record)}>
              <Tag color="cyan">可跨环境挂靠</Tag>
            </Tooltip>
          )
        return <Tag color="processing">待接管</Tag>
      },
    },
    {
      title: '护栏',
      width: 164,
      render: (_: unknown, record) => {
        const tags: ReactNode[] = []
        if (record.has_hpa)
          tags.push(
            <Tooltip key="hpa" title="存在指向本 Deployment 的 HPA，接管后副本管理冲突，已禁止接管">
              <Tag color="error">HPA 冲突</Tag>
            </Tooltip>,
          )
        if ((record.plaintext_sensitive_env?.length ?? 0) > 0)
          tags.push(
            <Tooltip
              key="env"
              title={`存在明文敏感环境变量（${record.plaintext_sensitive_env!.join('、')}），已禁止接管，请改为 Secret 引用后重试`}
            >
              <Tag color="error">明文敏感 env</Tag>
            </Tooltip>,
          )
        if ((record.companion_workloads?.length ?? 0) > 0)
          tags.push(
            <Tooltip
              key="companion"
              title={`同应用伴生工作负载（接管后需一并纳入管理）：${record.companion_workloads!.join('、')}`}
            >
              <Tag color="warning">伴生负载</Tag>
            </Tooltip>,
          )
        if ((record.sidecars?.length ?? 0) > 0)
          tags.push(
            <Tooltip
              key="sidecar"
              title={`sidecar 容器（接管后原样保留）：${record.sidecars!.join('、')}`}
            >
              <Tag>sidecar</Tag>
            </Tooltip>,
          )
        if (tags.length === 0) return <span style={{ color: 'var(--ud-text-quaternary, #bfbfbf)' }}>-</span>
        return (
          <Space size={4} wrap>
            {tags}
          </Space>
        )
      },
    },
  ]

  const filtered = useMemo(() => filterResources(deployments, prefs), [deployments, prefs])
  const currentPage = Math.min(prefs.page, Math.max(1, Math.ceil(filtered.length / prefs.pageSize)))
  const showBatchActions = canTakeover && prefs.tab === 'resources' && !!scanQuery.data && validEnv

  return (
    <Space className="takeover-page" direction="vertical" size={14} style={{ width: '100%' }}>
      <PageHeader
        title="存量纳管"
        subtitle="扫描集群存量 Deployment，反推 GitOps 模板并安全纳管（确认同步前零侵入现有负载）"
        extra={
          <Space wrap>
            <Button
              icon={<InfoCircleOutlined />}
              onClick={() => setIntroExpanded((v) => !v)}
            >
              {introExpanded ? '收起接管说明' : '接管说明（不修改现有负载）'}
            </Button>
            {showBatchActions && (
              <>
                <Button
                  disabled={selectedRows.length === 0 || scanQuery.isFetching || scanQuery.isError}
                  onClick={goPreview}
                >
                  预览反推结果{selectedRows.length > 0 ? `（${selectedRows.length}）` : ''}
                </Button>
                <Button
                  type="primary"
                  disabled={selectedRows.length === 0 || scanQuery.isFetching || scanQuery.isError}
                  onClick={() => openExecute(selectedRows.map(resourceKey))}
                >
                  批量接管{selectedRows.length > 0 ? `（${selectedRows.length}）` : ''}
                </Button>
              </>
            )}
          </Space>
        }
      />

      {introExpanded && (
        <GlassCard>
          <div className="takeover-intro-grid">
            <div className="takeover-intro-cell">
              <b>会做什么</b>
              <span>读取命名空间与 Deployment，生成待接管列表与模板匹配结果</span>
            </div>
            <div className="takeover-intro-cell">
              <b>不会改什么</b>
              <span>不重启、不修改现有工作负载；确认前不会写入任何配置</span>
            </div>
            <div className="takeover-intro-cell">
              <b>接管后</b>
              <span>登记 GitOps 绑定，后续发布由平台统一管理与审计</span>
            </div>
          </div>
        </GlassCard>
      )}

      {prefs.tab === 'resources' && scanQuery.data && validEnv && (
        <div className="ud-statline">
          <div className="ud-statline-cell">
            <span className="ud-statline-label">扫描负载总数</span>
            <span className="ud-statline-val">{summaryCounts.total}</span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">可直接纳管</span>
            <span className="ud-statline-val" style={{ color: ui.successText }}>
              {summaryCounts.ready}
            </span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">护栏阻断 / 未匹配</span>
            <span
              className="ud-statline-val"
              style={{ color: summaryCounts.blocked > 0 ? ui.errorText : undefined }}
            >
              {summaryCounts.blocked}
            </span>
          </div>
          <div className="ud-statline-cell">
            <span className="ud-statline-label">已管理 / 平台占用</span>
            <span className="ud-statline-val">{summaryCounts.managed}</span>
          </div>
        </div>
      )}

      <GlassCard>
        <Tabs
          className="ud-records-tabs"
          activeKey={prefs.tab}
          onChange={(tab) => setPrefs((p) => ({ ...p, tab }))}
          items={[
            {
              key: 'resources',
              label: '待接管资源',
              children: (
                <div>
                  <div className="ud-takeover-toolbar">
                    <Space wrap>
                      <Select
                        showSearch
                        optionFilterProp="label"
                        style={{ width: 260 }}
                        placeholder="选择环境"
                        loading={envLoading}
                        value={envId}
                        onChange={(v) => {
                          setPrefs((p) => ({ ...defaults, pageSize: p.pageSize, env: v }))
                          setSelectedNames([])
                          setExecuteTarget(undefined)
                        }}
                        options={(environments ?? []).map((e) => ({ label: e.name, value: e.id }))}
                      />
                      <Button
                        type="primary"
                        icon={<ScanOutlined />}
                        loading={scanQuery.isFetching}
                        disabled={!validEnv}
                        onClick={() => {
                          setSelectedNames([])
                          void scanQuery.refetch()
                        }}
                      >
                        {scanQuery.data ? '刷新扫描' : '扫描'}
                      </Button>
                    </Space>
                    {scanQuery.dataUpdatedAt ? (
                      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                        上次扫描：{new Date(scanQuery.dataUpdatedAt).toLocaleString()}
                      </Typography.Text>
                    ) : null}
                  </div>

                  {scanQuery.isError ? (
                    <Alert
                      style={{ marginBottom: 14 }}
                      type="error"
                      showIcon
                      message="扫描失败"
                      description={extractErrorMessage(scanQuery.error)}
                    />
                  ) : null}

                  {!validEnv ? (
                    <Alert
                      type="info"
                      showIcon
                      message="请选择环境"
                      description="选择后自动扫描；下次进入会恢复上次的环境和筛选条件。"
                    />
                  ) : null}

                  {scanQuery.isPending && validEnv ? (
                    <Skeleton active paragraph={{ rows: 6 }} />
                  ) : null}

                  {scanQuery.data && validEnv ? (
                    <>
                      <Space
                        className="takeover-filters"
                        direction="vertical"
                        size={10}
                        style={{ width: '100%', marginBottom: 14 }}
                      >
                        <Space wrap>
                          <Input.Search
                            aria-label="搜索资源"
                            placeholder="搜索应用名、命名空间或镜像"
                            allowClear
                            value={prefs.q}
                            onChange={(e) => changeFilters({ q: e.target.value })}
                            style={{ width: 280 }}
                          />
                          <Select
                            aria-label="命名空间筛选"
                            placeholder="全部命名空间"
                            allowClear
                            showSearch
                            value={prefs.namespace || undefined}
                            onChange={(v) => changeFilters({ namespace: v ?? '' })}
                            style={{ width: 180 }}
                            options={[...new Set(deployments.map((d) => d.namespace))]
                              .sort()
                              .map((value) => ({ label: value, value }))}
                          />
                          <Select
                            aria-label="状态筛选"
                            placeholder="全部状态"
                            allowClear
                            value={prefs.status || undefined}
                            onChange={(v) => changeFilters({ status: v ?? '' })}
                            style={{ width: 164 }}
                            options={[
                              { value: 'ready', label: '待接管' },
                              { value: 'blocked', label: '护栏阻断' },
                              { value: 'managed', label: '已有管理标记' },
                              { value: 'owned', label: '其他控制器管理' },
                              { value: 'unmatched', label: '未匹配模板' },
                              { value: 'platform', label: '被平台占用' },
                            ]}
                          />
                          <Select
                            aria-label="模板筛选"
                            placeholder="全部模板"
                            allowClear
                            value={prefs.template || undefined}
                            onChange={(v) => changeFilters({ template: v ?? '' })}
                            style={{ width: 180 }}
                            options={[
                              ...new Set(deployments.map((d) => d.matched_template).filter(Boolean)),
                            ]
                              .sort()
                              .map((value) => ({ label: value, value }))}
                          />
                          <Checkbox
                            checked={prefs.hideSystem}
                            onChange={(e) => changeFilters({ hideSystem: e.target.checked })}
                          >
                            隐藏常见系统命名空间
                          </Checkbox>
                          <Button
                            onClick={() =>
                              changeFilters({ ...defaults, env: envId, pageSize: prefs.pageSize })
                            }
                          >
                            重置筛选
                          </Button>
                        </Space>

                        <div className="ud-takeover-selection-bar">
                          <div className="ud-takeover-selection-chips">
                            <span>
                              显示 <b>{filtered.length}</b> / {deployments.length} 条 · 已选择{' '}
                              <b>{selectedRows.length}</b> 项
                            </span>
                            {selectedRows.slice(0, 5).map((row) => {
                              const k = resourceKey(row)
                              return (
                                <span key={k} className="ud-takeover-selection-chip">
                                  {k}
                                  <button
                                    type="button"
                                    aria-label={`取消选择 ${k}`}
                                    onClick={() => removeSelectedKey(k)}
                                  >
                                    ×
                                  </button>
                                </span>
                              )
                            })}
                            {selectedRows.length > 5 && (
                              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                                等 {selectedRows.length} 项（跨筛选保留）
                              </Typography.Text>
                            )}
                          </div>
                          <Button
                            type="link"
                            size="small"
                            disabled={!selectedRows.length}
                            onClick={() => setSelectedNames([])}
                          >
                            清空选择
                          </Button>
                        </div>
                      </Space>

                      {deployments.length === 0 ? (
                        <EmptyState description="当前环境没有可接管的 Deployment" />
                      ) : (
                        <Table<ScannedDeployment>
                          rowKey={resourceKey}
                          size="middle"
                          scroll={{ x: 'max-content' }}
                          loading={scanQuery.isFetching}
                          columns={columns}
                          dataSource={filtered}
                          locale={{ emptyText: '没有符合筛选条件的资源，请调整筛选条件' }}
                          pagination={{
                            current: currentPage,
                            pageSize: prefs.pageSize,
                            showSizeChanger: true,
                            pageSizeOptions: [20, 50, 100],
                            showTotal: (total) => `共 ${total} 条`,
                            onChange: (page, pageSize) =>
                              setPrefs((p) => ({ ...p, page, pageSize })),
                          }}
                          rowSelection={{
                            preserveSelectedRowKeys: true,
                            selectedRowKeys: selectedNames,
                            onChange: setSelectedNames,
                            getCheckboxProps: (record) => ({
                              disabled: !isSelectable(record) || !canTakeover,
                            }),
                          }}
                        />
                      )}
                    </>
                  ) : null}
                </div>
              ),
            },
            {
              key: 'tasks',
              label: '接管任务',
              children: <TakeoverHistory userID={userID} environments={environments ?? []} />,
            },
          ]}
        />
      </GlassCard>

      <TakeoverExecuteModal
        targetNames={executeTarget}
        loading={executeMutation.isPending}
        isError={executeMutation.isError}
        error={executeMutation.error}
        description={EXECUTE_DESCRIPTION}
        onConfirm={(opts) => executeMutation.mutate({ names: executeTarget!, opts })}
        onCancel={() => setExecuteTarget(undefined)}
      />
    </Space>
  )
}
