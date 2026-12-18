import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Alert, Button, Descriptions, Drawer, Modal, Skeleton, Space, Table, Tag, Timeline } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import { listEnvironments } from '../../api/environments'
import EmptyState from '../../components/EmptyState'
import RelativeTime from '../../components/ui/RelativeTime'
import DiffView from '../../components/takeover/DiffView'
import type { TakeoverDiffDetail } from '../../types/takeover'
import type { DriftAttributionEntry, DriftAttributionResult, DriftBackfillPreview, DriftItem } from '../../types/dashboard'

const DRIFT_BACKFILL_ALERT: Record<DriftBackfillPreview['status'], { type: 'success' | 'info' | 'warning' | 'error'; title: string }> = {
  ready: { type: 'success', title: '可以回填：把集群 live 状态反推回 Git values，ArgoCD 将自动收敛' },
  unmanaged: { type: 'warning', title: '非管辖应用' },
  no_change: { type: 'info', title: 'values 已与集群一致' },
  blocked: { type: 'error', title: '已阻断提交' },
  missing_live: { type: 'warning', title: '集群工作负载不存在' },
}

interface DriftDrawerProps {
  open: boolean
  items: DriftItem[]
  unavailableEnvs: string[]
  canBackfill: boolean
  onClose: () => void
  onBackfill: (item: DriftItem) => void
  onAttribution: (item: DriftItem) => void
}

export function DriftDrawer({ open, items, unavailableEnvs, canBackfill, onClose, onBackfill, onAttribution }: DriftDrawerProps) {
  const navigate = useNavigate()
  const columns: ColumnsType<DriftItem> = [
    {
      title: '应用',
      dataIndex: 'application',
      width: '34%',
      render: (name: string) => (
        <Button
          type="link"
          size="small"
          style={{ padding: 0, height: 'auto' }}
          onClick={() => {
            onClose()
            navigate(`/applications?q=${encodeURIComponent(name)}`)
          }}
        >
          {name}
        </Button>
      ),
    },
    { title: '环境', dataIndex: 'environment', width: 80 },
    {
      title: '状态',
      dataIndex: 'sync_status',
      width: 100,
      render: (v: string) => <Tag color="orange">{v === 'OutOfSync' ? 'OutOfSync' : v}</Tag>,
    },
    {
      title: '检测时间',
      dataIndex: 'checked_at',
      width: 120,
      render: (v: string) => <RelativeTime value={v} />,
    },
    {
      title: '操作',
      width: 170,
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
    <Drawer open={open} onClose={onClose} width={760} title="GitOps 漂移">
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        {unavailableEnvs.length > 0 && (
          <Alert
            type="warning"
            showIcon
            message={`以下环境检测不可用：${unavailableEnvs.join('、')}`}
            description="这些环境的同步状态未知，未计入统计。"
          />
        )}
        {items.length === 0 ? (
          <EmptyState description="当前没有漂移应用" />
        ) : (
          <Table<DriftItem>
            rowKey={(r) => `${r.environment}|${r.application}`}
            size="small"
            pagination={false}
            columns={columns}
            dataSource={items}
          />
        )}
        <span className="ud-panel-note">
          回填方向恒为「以集群为准回填 Git」：只把 live 状态写回 values，绝不反向 sync，避免版本回滚、缩副本或删除负载。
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
      width={720}
      title={result ? `漂移归因 · ${result.application}` : '漂移归因'}
    >
      {loading ? (
        <Skeleton active />
      ) : result ? (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          {result.status === 'bypass_suspected' && (
            <Alert
              type="warning"
              showIcon
              message="检测到旁路写入"
              description={
                <>
                  {result.message}
                  {result.suspect && (
                    <div className="ud-panel-note" style={{ marginTop: 4 }}>
                      最近旁路写入：{result.suspect.manager}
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
                  color: e.classification === 'argocd' ? 'green' : e.classification === 'system' ? 'gray' : 'red',
                  children: (
                    <div>
                      <Space size={6} wrap>
                        <Tag color={meta.color}>{meta.label}</Tag>
                        <code>{e.manager}</code>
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
  canCommit: boolean
  onClose: () => void
  onCommit: () => void
}

export function DriftBackfillDrawer({ open, preview, loading, committing, canCommit, onClose, onCommit }: DriftBackfillDrawerProps) {
  const navigate = useNavigate()
  const { data: environments } = useQuery({
    queryKey: ['environments'],
    queryFn: () => listEnvironments(),
    enabled: open && !!preview?.environment,
    staleTime: 5 * 60_000,
    retry: false,
  })
  const resolvedEnvParam =
    (environments ?? []).find((e) => e.name === preview?.environment)?.id ?? preview?.environment
  const alert = preview ? DRIFT_BACKFILL_ALERT[preview.status] : null
  const renderDetails: TakeoverDiffDetail[] = (preview?.render_details ?? []).map((d) => ({
    path: d.path,
    existing: d.existing,
    rendered: d.rendered,
  }))
  return (
    <Drawer
      open={open}
      onClose={onClose}
      width={880}
      title={preview ? `回填预览 · ${preview.application}` : '回填预览'}
      footer={
        <Space style={{ justifyContent: 'flex-end', width: '100%' }}>
          <Button onClick={onClose}>关闭</Button>
          <Button
            type="primary"
            loading={committing}
            disabled={!preview || preview.status !== 'ready' || !canCommit}
            onClick={onCommit}
          >
            提交回填
          </Button>
        </Space>
      }
    >
      {loading && <Skeleton active />}
      {!loading && preview && alert && (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          <Alert type={alert.type} showIcon message={alert.title} description={preview.message} />
          {preview.status === 'no_change' && preview.platform_app_id && (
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
              前往配置免管字段
            </Button>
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
              { key: 'path', label: 'values 路径', children: preview.values_path ?? '—' },
            ]}
          />
          {preview.status === 'ready' && preview.diff && (
            <>
              <span className="ud-panel-note">values 变更（Git 当前 → 集群反推目标）</span>
              <DiffView diff={preview.diff} details={[]} />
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
