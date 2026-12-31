import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { ReloadOutlined } from '@ant-design/icons'
import { Alert, Button, Descriptions, Drawer, Input, Modal, Select, Skeleton, Space, Table, Tag, Timeline, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { listEnvironments } from '../../api/environments'
import { queryKeys } from '../../api/queryKeys'
import EmptyState from '../../components/EmptyState'
import RelativeTime from '../../components/ui/RelativeTime'
import DiffView from '../../components/takeover/DiffView'
import { fontMono } from '../../theme/tokens'
import type { TakeoverDiffDetail } from '../../types/takeover'
import type { DriftAttributionEntry, DriftAttributionResult, DriftBackfillPreview, DriftFieldDiff, DriftItem } from '../../types/dashboard'

const DRIFT_BACKFILL_ALERT: Record<DriftBackfillPreview['status'], { type: 'success' | 'info' | 'warning' | 'error'; title: string }> = {
  ready: { type: 'success', title: '可以回填：将集群 live 状态双层协同回填至原生 Kustomize 清单（kustomization.yaml + deployment.yaml），ArgoCD 将自动收敛' },
  unmanaged: { type: 'warning', title: '非管辖应用' },
  no_change: { type: 'info', title: 'GitOps 渲染态清单已与集群一致' },
  blocked: { type: 'error', title: '已阻断提交' },
  missing_live: { type: 'warning', title: '集群工作负载不存在' },
}

interface DriftDrawerProps {
  open: boolean
  items: DriftItem[]
  unavailableEnvs: string[]
  canBackfill: boolean
  refreshing?: boolean
  onRefresh?: () => void
  onClose: () => void
  onBackfill: (item: DriftItem) => void
  onAttribution: (item: DriftItem) => void
}

const DRIFT_CATEGORY_TAG: Record<string, { label: string; color: string }> = {
  drift: { label: '配置漂移', color: 'orange' },
  takeover_pending_sync: { label: '接管待首同步', color: 'blue' },
  syncing: { label: '同步中', color: 'processing' },
}

export function DriftDrawer({
  open,
  items,
  unavailableEnvs,
  canBackfill,
  refreshing,
  onRefresh,
  onClose,
  onBackfill,
  onAttribution,
}: DriftDrawerProps) {
  const navigate = useNavigate()
  const [envFilter, setEnvFilter] = useState<string>('all')
  const [categoryFilter, setCategoryFilter] = useState<string>('all')
  const [keyword, setKeyword] = useState('')

  const envOptions = useMemo(() => {
    const envs = Array.from(new Set(items.map((i) => i.environment))).sort()
    return [{ value: 'all', label: `全部环境（${items.length}）` }, ...envs.map((e) => ({
      value: e,
      label: `${e}（${items.filter((i) => i.environment === e).length}）`,
    }))]
  }, [items])

  useEffect(() => {
    if (envFilter !== 'all' && !items.some((i) => i.environment === envFilter)) {
      setEnvFilter('all')
    }
  }, [items, envFilter])

  const filteredItems = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return items.filter((it) => {
      if (envFilter !== 'all' && it.environment !== envFilter) return false
      const cat = it.category || 'drift'
      if (categoryFilter !== 'all' && cat !== categoryFilter) return false
      if (q && !it.application.toLowerCase().includes(q) && !it.environment.toLowerCase().includes(q)) return false
      return true
    })
  }, [items, envFilter, categoryFilter, keyword])

  const columns: ColumnsType<DriftItem> = [
    {
      title: '应用',
      dataIndex: 'application',
      width: '32%',
      ellipsis: true,
      render: (name: string) => (
        <Button
          type="link"
          size="small"
          style={{ padding: 0, height: 'auto', maxWidth: '100%' }}
          onClick={() => {
            onClose()
            navigate(`/applications?q=${encodeURIComponent(name)}`)
          }}
        >
          <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', display: 'inline-block', maxWidth: '100%' }}>
            {name}
          </span>
        </Button>
      ),
    },
    { title: '环境', dataIndex: 'environment', width: 76 },
    {
      title: '状态',
      dataIndex: 'sync_status',
      width: 118,
      render: (v: string, record) => {
        const meta = record.category ? DRIFT_CATEGORY_TAG[record.category] : null
        if (meta) {
          return <Tag color={meta.color}>{meta.label}</Tag>
        }
        return <Tag color="orange">{v === 'OutOfSync' ? 'OutOfSync' : v}</Tag>
      },
    },
    {
      title: '检测时间',
      dataIndex: 'checked_at',
      width: 112,
      render: (v: string) => <RelativeTime value={v} />,
    },
    {
      title: '操作',
      width: 168,
      render: (_, record) =>
        canBackfill ? (
          <Space size={4}>
            <Button size="small" onClick={() => onAttribution(record)}>
              归因
            </Button>
            <Button size="small" type="primary" ghost onClick={() => onBackfill(record)}>
              回填预览
            </Button>
          </Space>
        ) : (
          <Button size="small" onClick={() => onAttribution(record)}>
            归因
          </Button>
        ),
    },
  ]
  return (
    <Drawer
      open={open}
      onClose={onClose}
      width="min(820px, 94vw)"
      title={
        filteredItems.length === items.length
          ? `GitOps 漂移（共 ${items.length} 项）`
          : `GitOps 漂移（已筛选 ${filteredItems.length} / 共 ${items.length} 项）`
      }
      extra={
        onRefresh ? (
          <Button size="small" icon={<ReloadOutlined />} loading={refreshing} onClick={onRefresh}>
            刷新
          </Button>
        ) : null
      }
    >
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        {unavailableEnvs.length > 0 && (
          <Alert
            type="warning"
            showIcon
            message={`以下环境检测不可用：${unavailableEnvs.join('、')}`}
            description="这些环境的同步状态未知，未计入统计。"
          />
        )}
        {items.length > 0 && (
          <Space wrap size={8} style={{ width: '100%' }}>
            <Select
              size="small"
              value={envFilter}
              onChange={setEnvFilter}
              options={envOptions}
              style={{ minWidth: 140 }}
            />
            <Select
              size="small"
              value={categoryFilter}
              onChange={setCategoryFilter}
              style={{ minWidth: 140 }}
              options={[
                { value: 'all', label: '全部分类' },
                { value: 'drift', label: '配置漂移' },
                { value: 'takeover_pending_sync', label: '接管待首同步' },
                { value: 'syncing', label: '同步中' },
              ]}
            />
            <Input.Search
              size="small"
              allowClear
              placeholder="搜索应用名"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
              style={{ width: 200 }}
            />
          </Space>
        )}
        {filteredItems.length === 0 ? (
          <EmptyState description={items.length === 0 ? '当前没有漂移应用' : '当前筛选条件下无匹配项'} />
        ) : (
          <Table<DriftItem>
            rowKey={(r) => `${r.environment}|${r.application}`}
            size="small"
            scroll={{ x: 640 }}
            pagination={filteredItems.length > 15 ? { pageSize: 15, showSizeChanger: false } : false}
            columns={columns}
            dataSource={filteredItems}
          />
        )}
        <span className="ud-panel-note">
          回填方向恒为「以集群为准回填 Git」：双层协同对齐集群 live Deployment 至 envs/&lt;env&gt;/&lt;app&gt;/（保留伴生 Service/Ingress 与注释），并通过 krusty 终态零差异校验；live-only 元数据漂移可在预览中一键加入免管字段。
        </span>
      </Space>
    </Drawer>
  )
}

// ---- 漂移归因弹窗：managedFields 写入者时间线 ----
const DRIFT_MANAGER_META: Record<string, { label: string; color: string }> = {
  argocd: { label: 'ArgoCD 调谐器', color: 'processing' },
  kubectl: { label: 'kubectl', color: 'error' },
  rancher: { label: 'Rancher', color: 'error' },
  system: { label: '系统控制器', color: 'default' },
  other: { label: '其他客户端', color: 'error' },
}

export function DriftAttributionModal({
  open,
  result,
  loading,
  onClose,
}: {
  open: boolean
  result: DriftAttributionResult | null
  loading: boolean
  onClose: () => void
}) {
  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={<Button onClick={onClose}>关闭</Button>}
      width="min(720px, 94vw)"
      title={result ? `漂移归因 · ${result.application}` : '漂移归因'}
    >
      {loading ? (
        <Skeleton active />
      ) : result ? (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          {result.status === 'bypass_suspected' && (
            <Alert
              type={result.suspect?.stale ? 'info' : 'warning'}
              showIcon
              message={result.suspect?.stale ? '仅见历史遗留写入（早于纳管或最近同步）' : '检测到旁路写入'}
              description={
                <>
                  {result.message}
                  {result.suspect && (
                    <div className="ud-panel-note" style={{ marginTop: 4 }}>
                      {result.suspect.stale ? '历史写入记录：' : '最近旁路写入：'}
                      {result.suspect.manager}
                      {result.suspect.time ? ` · ${dayjs(result.suspect.time).format('YYYY-MM-DD HH:mm')}` : ''}
                      {result.suspect.fields?.length ? ` · 改动字段 ${result.suspect.fields.join('、')}` : ''}
                    </div>
                  )}
                </>
              }
            />
          )}
          {result.status === 'argocd_only' && (
            <Alert type="success" showIcon message="未发现旁路写入" description={result.message} />
          )}
          {result.status === 'unknown' && (
            <Alert type="info" showIcon message="无法归因" description={result.message} />
          )}
          <Descriptions
            size="small"
            column={2}
            items={[
              { key: 'ns', label: '命名空间', children: result.namespace || '—' },
              { key: 'app', label: '平台应用', children: result.platform_app || '未登记接管' },
              {
                key: 'owners',
                label: '负责人',
                children: result.owners?.length ? result.owners.join('、') : '—',
              },
            ]}
          />
          <span className="ud-panel-note">写入者时间线（managedFields，最近优先）</span>
          {result.entries.length === 0 ? (
            <span className="ud-panel-note">集群未返回 managedFields，无法展示写入来源</span>
          ) : (
            <Timeline
              items={result.entries.map((e: DriftAttributionEntry) => {
                const meta = DRIFT_MANAGER_META[e.classification] ?? DRIFT_MANAGER_META.other
                return {
                  color:
                    e.classification === 'argocd'
                      ? 'green'
                      : e.classification === 'system' || e.stale
                        ? 'gray'
                        : 'red',
                  children: (
                    <div>
                      <Space size={6} wrap>
                        <Tag color={meta.color}>{meta.label}</Tag>
                        <Typography.Text code style={{ fontSize: 12, fontFamily: fontMono }}>
                          {e.manager}
                        </Typography.Text>
                        {e.stale && <Tag color="default">早于纳管/最近同步</Tag>}
                        <span className="ud-panel-note">
                          {e.operation === 'Apply' ? '服务端 Apply' : '更新'}
                          {e.time ? ` · ${dayjs(e.time).format('YYYY-MM-DD HH:mm')}` : ''}
                        </span>
                      </Space>
                      {e.fields?.length ? (
                        <div className="ud-panel-note">{e.fields.slice(0, 8).join('、')}{e.fields.length > 8 ? ` 等 ${e.fields.length} 个字段` : ''}</div>
                      ) : null}
                    </div>
                  ),
                }
              })}
            />
          )}
        </Space>
      ) : null}
    </Modal>
  )
}

interface DriftBackfillDrawerProps {
  open: boolean
  preview: DriftBackfillPreview | null
  loading: boolean
  committing: boolean
  ignoring?: boolean
  canCommit: boolean
  onClose: () => void
  onCommit: (ignoreFields?: string[]) => void
  onIgnoreFields?: (fields: string[]) => void
}

function isAutoIgnorableLiveOnlyDiff(d: DriftFieldDiff): boolean {
  if (!d.ignorable || (d.target !== null && d.target !== undefined)) {
    return false
  }
  return (
    d.json_pointer.startsWith('/metadata/annotations/') ||
    d.json_pointer.startsWith('/spec/template/metadata/annotations/') ||
    d.json_pointer === '/spec/template/metadata/namespace'
  )
}

export function DriftBackfillDrawer({
  open,
  preview,
  loading,
  committing,
  ignoring,
  canCommit,
  onClose,
  onCommit,
  onIgnoreFields,
}: DriftBackfillDrawerProps) {
  const navigate = useNavigate()
  const [selectedPointers, setSelectedPointers] = useState<string[]>([])

  useEffect(() => {
    const argoDiffs = preview?.argo_diff_details ?? []
    if (preview?.status === 'no_change') {
      // no_change 时默认勾选所有可免管字段，方便一键消除假漂移
      setSelectedPointers(argoDiffs.filter((d) => d.ignorable).map((d) => d.json_pointer))
    } else if (preview?.status === 'ready') {
      // ready 时仅自动预选回填无法覆盖的 live-only 元数据（Rancher/kubectl 注解、Pod 模板 namespace），
      // 业务字段（镜像/环境变量/副本等）已由 values 合并接住，绝不误选免管；支持单次点击「回填+免管」一步清零
      setSelectedPointers(argoDiffs.filter(isAutoIgnorableLiveOnlyDiff).map((d) => d.json_pointer))
    } else {
      setSelectedPointers([])
    }
  }, [preview])

  const { data: environments } = useQuery({
    queryKey: queryKeys.environments.all,
    queryFn: () => listEnvironments(),
    enabled: open && !!preview?.environment,
    staleTime: 5 * 60_000,
    retry: false,
  })
  const resolvedEnvParam =
    preview?.environment_id ??
    (environments ?? []).find((e) => e.name === preview?.environment)?.id ??
    preview?.environment
  const alert = preview ? DRIFT_BACKFILL_ALERT[preview.status] : null
  const renderDetails: TakeoverDiffDetail[] = (preview?.render_details ?? []).map((d) => ({
    path: d.path,
    existing: d.existing,
    rendered: d.rendered,
  }))
  const argoDiffs: DriftFieldDiff[] = preview?.argo_diff_details ?? []
  const argoDiffColumns: ColumnsType<DriftFieldDiff> = [
    {
      title: '漂移字段（JSON Pointer）',
      dataIndex: 'json_pointer',
      width: '38%',
      render: (ptr: string, rec) => (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
          <Typography.Text code style={{ fontSize: 12, fontFamily: fontMono, wordBreak: 'break-all' }}>
            {ptr}
          </Typography.Text>
          {!rec.ignorable && (
            <Typography.Text type="secondary" style={{ fontSize: 11 }}>
              {ptr.startsWith('resource:') ? '附属资源差异（非 Deployment 字段）' : '不可免管（身份/选择器字段）'}
            </Typography.Text>
          )}
        </div>
      ),
    },
    {
      title: '集群现值（Live）',
      dataIndex: 'live',
      width: '31%',
      render: (v: unknown) => (
        <div style={{ maxHeight: 96, overflowY: 'auto' }}>
          <Typography.Text code style={{ fontSize: 12, whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
            {JSON.stringify(v) ?? 'null'}
          </Typography.Text>
        </div>
      ),
    },
    {
      title: 'Git 期望值（Target）',
      dataIndex: 'target',
      width: '31%',
      render: (v: unknown) => (
        <div style={{ maxHeight: 96, overflowY: 'auto' }}>
          <Typography.Text code style={{ fontSize: 12, whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
            {JSON.stringify(v) ?? 'null'}
          </Typography.Text>
        </div>
      ),
    },
  ]

  return (
    <Drawer
      open={open}
      onClose={onClose}
      width="min(900px, 94vw)"
      title={preview ? `回填预览 · ${preview.application}` : '回填预览'}
      footer={
        <Space style={{ justifyContent: 'flex-end', width: '100%' }}>
          <Button onClick={onClose}>关闭</Button>
          {preview?.can_ignore_fields && canCommit && onIgnoreFields && selectedPointers.length > 0 && (
            <Button
              loading={ignoring}
              onClick={() => onIgnoreFields(selectedPointers)}
            >
              {preview.status === 'ready' ? `仅免管勾选字段（${selectedPointers.length}）` : `加入免管字段（${selectedPointers.length}）`}
            </Button>
          )}
          <Button
            type="primary"
            loading={committing}
            disabled={!preview || preview.status !== 'ready' || !canCommit}
            onClick={() => onCommit(preview?.can_ignore_fields ? selectedPointers : undefined)}
          >
            {preview?.status === 'ready' && preview?.can_ignore_fields && selectedPointers.length > 0
              ? `提交回填并免管（${selectedPointers.length}）`
              : '提交回填'}
          </Button>
        </Space>
      }
    >
      {loading && <Skeleton active />}
      {!loading && preview && alert && (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          <Alert type={alert.type} showIcon message={alert.title} description={preview.message} />
          {preview.status === 'no_change' && preview.platform_app_id && (
            <Space>
              <Button
                type="primary"
                ghost
                onClick={() => {
                  onClose()
                  const envQuery = resolvedEnvParam
                    ? `?env=${encodeURIComponent(resolvedEnvParam)}`
                    : ''
                  navigate(`/applications/${preview.platform_app_id}${envQuery}`)
                }}
              >
                {argoDiffs.length === 0
                  ? preview.pending_initial_sync
                    ? '前往应用完成首次同步'
                    : '前往应用查看同步状态'
                  : '前往应用配置免管字段'}
              </Button>
            </Space>
          )}
          {preview.render_severity === 'minor' && preview.status === 'ready' && (
            <Alert
              type="warning"
              showIcon
              message="渲染校验存在轻微差异（仅标签/注解类字段），确认后仍可提交"
            />
          )}
          <Descriptions
            size="small"
            column={2}
            items={[
              { key: 'app', label: '平台应用', children: preview.platform_app ?? '—' },
              { key: 'ns', label: '命名空间', children: preview.namespace ?? '—' },
              { key: 'repo', label: '配置仓库', children: preview.repo_url ?? '—', span: 2 },
              { key: 'branch', label: '分支', children: preview.branch ?? '—' },
              { key: 'path', label: '配置目录 / 路径', children: preview.kustomize_path ?? preview.values_path ?? '—' },
            ]}
          />
          {argoDiffs.length > 0 && (
            <>
              <span className="ud-panel-note">
                ArgoCD 实时漂移字段（Deployment Live vs Git Target，可勾选无害元数据一键加入免管）
              </span>
              <Table<DriftFieldDiff>
                rowKey="json_pointer"
                size="small"
                tableLayout="fixed"
                pagination={false}
                columns={argoDiffColumns}
                dataSource={argoDiffs}
                rowSelection={
                  preview.can_ignore_fields && canCommit && onIgnoreFields
                    ? {
                        selectedRowKeys: selectedPointers,
                        onChange: (keys) => setSelectedPointers(keys.map(String)),
                        getCheckboxProps: (rec) => ({ disabled: !rec.ignorable }),
                      }
                    : undefined
                }
              />
            </>
          )}
          {preview.status === 'ready' && (preview.rendered_diff || preview.diff) && (
            <>
              <span className="ud-panel-note">原生 K8s YAML 双层回填变更（Unified Diff）</span>
              <DiffView diff={preview.rendered_diff || preview.diff || ''} details={[]} />
            </>
          )}
          {renderDetails.length > 0 && (
            <>
              <span className="ud-panel-note">
                {preview.status === 'blocked' ? '渲染一致性差异（阻断原因）' : '渲染校验差异明细'}
              </span>
              <DiffView diff="" details={renderDetails} />
            </>
          )}
        </Space>
      )}
    </Drawer>
  )
}

// ============================================================
// 空平台引导 —— 三步上手清单（无应用时的仪表盘骨架）
// ============================================================
