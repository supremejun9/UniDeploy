import { Fragment } from 'react'
import { CheckCircleOutlined, InfoCircleOutlined } from '@ant-design/icons'
import { Alert, Skeleton, Tooltip } from 'antd'
import { formatDuration } from '../../utils/format'
import EmptyState from '../../components/EmptyState'
import RelativeTime from '../../components/ui/RelativeTime'
import StatusPill from '../../components/ui/StatusPill'
import { ACTIVITY_STATUS_META } from '../../components/ui/statusMeta'
import type { DashboardActivity, DashboardOverview, DoraSummary, HeatCell, HeatmapResult } from '../../types/dashboard'
import { avatarBucket } from './utils'

const FAILURE_RATE_ALERT = 0.15

const LEAD_MIN_SAMPLE = 5

const CFR_MIN_SAMPLE = 10

const DOW_LABELS = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'] // 列序：周一为首
// 后端分桶为 UTC（bucket 0-5 = UTC 00-04/04-08/…）；展示一律换算本地时区，跨午夜同步平移星期
const hh = (h: number) => String(((Math.trunc(h) % 24) + 24) % 24).padStart(2, '0')

interface LocalBucketMeta {
  utcBucket: number
  localStart: number
  dayShift: number
  label: string
}

function buildLocalBuckets(offHours = -new Date().getTimezoneOffset() / 60): LocalBucketMeta[] {
  return [0, 1, 2, 3, 4, 5]
    .map((utcBucket) => {
      const rawStart = utcBucket * 4 + offHours
      const dayShift = Math.floor(rawStart / 24)
      const localStart = ((rawStart % 24) + 24) % 24
      return {
        utcBucket,
        localStart,
        dayShift,
        label: `${hh(localStart)}–${hh(localStart + 4)}`,
      }
    })
    .sort((a, b) => a.localStart - b.localStart)
}

function mapUtcCellToLocal(
  cell: Pick<HeatCell, 'dow' | 'bucket'>,
  buckets: LocalBucketMeta[],
): { row: number; col: number; label: string } {
  const row = Math.max(
    0,
    buckets.findIndex((b) => b.utcBucket === cell.bucket),
  )
  const meta = buckets[row]
  const localDow = (((cell.dow + meta.dayShift) % 7) + 7) % 7
  const col = (localDow + 6) % 7
  return { row, col, label: meta.label }
}

export function HeatExtra({ heat }: { heat?: HeatmapResult }) {
  if (!heat || heat.cells.length === 0) return <span className="ud-panel-note">近 14 天</span>
  const total = heat.cells.reduce((a, c) => a + c.count, 0)
  const top = heat.cells.reduce((a, b) => (b.count > a.count ? b : a))
  const buckets = buildLocalBuckets()
  const { col, label } = mapUtcCellToLocal(top, buckets)
  const share = total > 0 ? Math.round((top.count / total) * 100) : 0
  return (
    <span className="ud-heat-extra">
      <span className="ud-panel-note">近 14 天 ·</span>
      <span className="ud-heat-peak-pill">
        最集中 {DOW_LABELS[col]} {label}
        {share > 0 ? ` (${share}%)` : ''}
      </span>
    </span>
  )
}

export function HeatPanel({ query }: { query: { data?: HeatmapResult; isLoading: boolean; isError: boolean } }) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  const heat = query.data
  if (query.isError || !heat) {
    return <EmptyState description="发布时段数据加载失败，稍后自动重试" />
  }
  const buckets = buildLocalBuckets()
  const grid = new Map<string, number>()
  let total = 0
  for (const c of heat.cells as HeatCell[]) {
    const { row, col } = mapUtcCellToLocal(c, buckets)
    const key = `${row}-${col}`
    grid.set(key, (grid.get(key) ?? 0) + c.count)
    total += c.count
  }
  const max = Math.max(...grid.values(), 0)
  const level = (v: number) => {
    if (v <= 0) return 0
    const r = v / Math.max(max, 1)
    if (r > 0.75) return 4
    if (r > 0.5) return 3
    if (r > 0.25) return 2
    return 1
  }
  return (
    <div className="ud-heat" role="img" aria-label="近 14 天发布时段热力图">
      <div className="ud-heat-grid">
        <div className="ud-heat-corner" />
        {DOW_LABELS.map((d) => (
          <span key={d} className="ud-heat-col-lb">
            {d}
          </span>
        ))}
        {buckets.map((meta, row) => (
          <Fragment key={meta.label}>
            <span className="ud-heat-row-lb">{meta.label}</span>
            {DOW_LABELS.map((d, col) => {
              const v = grid.get(`${row}-${col}`) ?? 0
              const lv = level(v)
              const share = total > 0 && v > 0 ? ` (${Math.round((v / total) * 100)}%)` : ''
              return (
                <Tooltip key={d} title={`${DOW_LABELS[col]} ${meta.label} · ${v} 次${share}`}>
                  <span className={`ud-heat-cell is-l${lv}`}>
                    {v > 0 ? <span className="ud-heat-val">{v}</span> : null}
                  </span>
                </Tooltip>
              )
            })}
          </Fragment>
        ))}
      </div>
      <div className="ud-heat-foot">
        <span>
          {total > 0
            ? `近 ${heat.days} 天 ${total} 次部署 · 单桶最高 ${max} 次`
            : `近 ${heat.days} 天暂无部署`}
        </span>
        <span className="ud-heat-scale" aria-hidden="true">
          少
          <i className="is-l0" />
          <i className="is-l1" />
          <i className="is-l2" />
          <i className="is-l3" />
          <i className="is-l4" />
          多
        </span>
      </div>
    </div>
  )
}

// ============================================================
// 交付效能：DORA 4 盒（部署频率/前置时间/变更失败率/平均部署耗时）
// ============================================================
function doraGrade(
  kind: 'freq' | 'lead' | 'cfr' | 'mttr',
  value: number,
  sample?: number,
): { label: string; cls: string } | null {
  if (kind === 'cfr' && (sample ?? 0) < CFR_MIN_SAMPLE) return null
  if (kind === 'lead' && (sample ?? 0) < LEAD_MIN_SAMPLE) return null
  switch (kind) {
    case 'freq':
      // 精英 ≥1 次/天；良好 ≥1 次/周；其余按月级
      if (value >= 1) return { label: '精英', cls: 'elite' }
      if (value >= 1 / 7) return { label: '高效', cls: 'high' }
      if (value >= 1 / 30) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    case 'lead': {
      const h = value / 3600
      if (h < 1) return { label: '精英', cls: 'elite' }
      if (h < 24) return { label: '高效', cls: 'high' }
      if (h < 168) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    }
    case 'cfr':
      if (value <= 0.05) return { label: '精英', cls: 'elite' }
      if (value <= 0.1) return { label: '高效', cls: 'high' }
      if (value <= 0.2) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    case 'mttr': {
      const h = value / 3600
      if (h < 1) return { label: '精英', cls: 'elite' }
      if (h < 24) return { label: '高效', cls: 'high' }
      if (h < 168) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    }
  }
}

// 平均部署耗时无 DORA 标准档位，按平台口径划分展示档
function durationGrade(seconds: number): { label: string; cls: string } {
  if (seconds < 180) return { label: '精英', cls: 'elite' }
  if (seconds < 600) return { label: '高效', cls: 'high' }
  if (seconds < 1800) return { label: '中等', cls: 'medium' }
  return { label: '待改进', cls: 'low' }
}

export function DoraCard({
  dora,
  overview,
  isError,
}: {
  dora?: DoraSummary
  overview?: DashboardOverview
  isError?: boolean
}) {
  if (isError && !dora) {
    return (
      <Alert
        type="error"
        showIcon
        message="交付效能数据加载失败"
        description="请检查后端连接，稍后自动重试。"
      />
    )
  }
  if (!dora) return <Skeleton active paragraph={{ rows: 4 }} />
  // 样本量 = 变更总数（部署+失败），先算样本再传给 doraGrade 避免 CFR 评级恒空
  const cfrSample = (dora.daily ?? []).reduce((a, d) => a + d.deployments + d.failures, 0)
  const freq = doraGrade('freq', dora.deployment_frequency)
  const lead =
    dora.lead_time_seconds != null
      ? doraGrade('lead', dora.lead_time_seconds, cfrSample)
      : null
  const cfrGraded =
    dora.change_failure_rate != null
      ? doraGrade('cfr', dora.change_failure_rate, cfrSample)
      : null
  const avgDur = overview?.avg_deployment_duration ?? null

  const freqVal = dora.deployment_frequency
  const leadVal = dora.lead_time_seconds
  const cfrVal = cfrSample >= CFR_MIN_SAMPLE ? dora.change_failure_rate : null

  const cells = [
    {
      label: '部署频率',
      // 展示口径与目标行一致（次/周）；评级仍按 次/天 阈值计算
      value: freqVal != null ? (freqVal * 7).toFixed(1) : '—',
      unit: '次/周',
      grade: freq,
      target: '目标 ≥ 2 次/周',
      met: freqVal != null ? freqVal >= 2 / 7 : null,
      pct: freqVal != null ? Math.min(100, Math.max(12, Math.round(((freqVal * 7) / 4) * 100))) : 0,
    },
    {
      label: '变更前置时间',
      value: leadVal != null ? formatDuration(leadVal) : '—',
      unit: '',
      grade: lead,
      target: '目标 < 1 天',
      met: leadVal != null ? leadVal < 86400 : null,
      pct: leadVal != null ? Math.min(100, Math.max(15, Math.round(100 - Math.min(leadVal, 172800) / 172800 * 85))) : 0,
    },
    {
      label: '变更失败率',
      value: cfrVal != null ? `${(cfrVal * 100).toFixed(1)}` : '—',
      unit: '%',
      grade: cfrGraded,
      target: '目标 ≤ 15%',
      alert: cfrVal != null && cfrVal > FAILURE_RATE_ALERT,
      met: cfrVal != null ? cfrVal <= FAILURE_RATE_ALERT : null,
      pct: cfrVal != null ? Math.min(100, Math.max(14, Math.round((1 - Math.min(cfrVal, 1)) * 100))) : 0,
    },
    {
      label: '平均部署耗时',
      value: avgDur != null ? formatDuration(avgDur) : '—',
      unit: '',
      grade: avgDur != null ? durationGrade(avgDur) : null,
      target: '目标 < 10 分钟',
      met: avgDur != null ? avgDur < 600 : null,
      pct: avgDur != null ? Math.min(100, Math.max(15, Math.round(100 - Math.min(avgDur, 1800) / 1800 * 85))) : 0,
    },
  ]
  const onTarget =
    dora.deployment_frequency != null && dora.deployment_frequency >= 2 / 7
  return (
    <div className="ud-doragrid">
      {cells.map((c) => (
        <div key={c.label} className={`ud-doragrid-cell${c.alert ? ' is-alert' : ''}`}>
          <span className="ud-doragrid-top">
            <span className="ud-doragrid-lb">{c.label}</span>
            {c.grade && <span className={`ud-dora-grade ud-dora-grade-${c.grade.cls}`}>{c.grade.label}</span>}
          </span>
          <span className="ud-doragrid-valrow">
            <b className="ud-doragrid-val">{c.value}</b>
            {c.unit && c.value !== '—' && <em className="ud-doragrid-unit">{c.unit}</em>}
          </span>
          <span className="ud-doragrid-target">{c.target}</span>
          {c.met != null && (
            <span className="ud-doragrid-meter">
              <span className="ud-doragrid-track">
                <i
                  className={`is-${c.met ? (c.grade?.cls === 'elite' ? 'ok' : 'high') : 'bad'}`}
                  style={{ width: `${c.pct}%` }}
                />
              </span>
              <em className={c.met ? 'is-ok' : 'is-bad'}>{c.met ? '✓ 达标' : '! 待提升'}</em>
            </span>
          )}
        </div>
      ))}
      <div className="ud-doragrid-foot">
        {onTarget ? <CheckCircleOutlined className="is-ok" /> : <InfoCircleOutlined />}
        <span>部署频率目标 ≥ 2 次/周 · <b className={onTarget ? 'is-ok' : ''}>{onTarget ? '已达标' : '未达标'}</b></span>
      </div>
    </div>
  )
}

// ============================================================
// 最近活动：展示最新 8 条部署与构建活动
// ============================================================
export type ActivityFilter = 'all' | 'deployment' | 'build' | 'failed'

export function RecentTable({
  items,
  loading,
  filter = 'all',
  onNavigate,
  compact = false,
}: {
  items?: DashboardActivity[]
  loading: boolean
  filter?: ActivityFilter
  onNavigate: (to: string) => void
  compact?: boolean
}) {
  if (loading && !items) return <Skeleton active paragraph={{ rows: 4 }} />
  const base = (items ?? []).slice(0, 8)
  if (base.length === 0) {
    return <EmptyState description="发起一次构建或部署后此处展示最近活动" />
  }
  const recent =
    filter === 'all'
      ? base
      : filter === 'failed'
        ? base.filter((a) => a.status === 'failed' || a.status === 'error')
        : base.filter((a) => a.type === filter)
  if (recent.length === 0) {
    return <EmptyState description="当前筛选条件下暂无活动记录" />
  }
  return (
    <div className="ud-recent" style={{ overflowX: 'auto' }}>
      <table className={`ud-recent-table${compact ? ' is-compact' : ''}`}>
        <thead>
          <tr>
            <th>应用</th>
            <th>类型</th>
            <th>环境</th>
            {!compact && <th>流水线</th>}
            <th>状态</th>
            <th>镜像 / 构建号</th>
            {!compact && <th>耗时</th>}
            <th>操作人</th>
            <th className="ud-recent-time-h">时间</th>
          </tr>
        </thead>
        <tbody>
          {recent.map((a) => {
            const meta = ACTIVITY_STATUS_META[a.status as keyof typeof ACTIVITY_STATUS_META]
            const refText =
              a.type === 'build'
                ? a.build_number
                  ? `#${a.build_number}`
                  : a.image_tag ?? '—'
                : a.image_tag ?? '—'
            const isFailed = a.status === 'failed' || a.status === 'error'
            return (
              <tr
                key={`${a.type}-${a.id}`}
                className={`ud-recent-row${isFailed ? ' is-failed' : ''}`}
                onClick={() => a.detail_url && onNavigate(a.detail_url)}
              >
                <td>
                  <Tooltip title={a.application_name}>
                    <span className="ud-recent-app">
                      <i className={`ud-recent-avatar is-av-${avatarBucket(a.application_name)}`} aria-hidden="true">
                        {a.application_name.slice(0, 2)}
                      </i>
                      <span className="ud-recent-app-name">{a.application_name}</span>
                    </span>
                  </Tooltip>
                </td>
                <td>
                  <StatusPill tone={a.type === 'build' ? 'running' : 'neutral'} dot={false}>
                    {a.type === 'build' ? '构建' : '部署'}
                  </StatusPill>
                </td>
                <td>{a.environment ?? '—'}</td>
                {!compact && (
                  <td className="ud-recent-mono">
                    {a.pipeline_name ? (
                      <Tooltip title={a.pipeline_name}>
                        <span>{a.pipeline_name}</span>
                      </Tooltip>
                    ) : (
                      '—'
                    )}
                  </td>
                )}
                <td>
                  <StatusPill tone={meta?.tone}>{meta?.text ?? a.status}</StatusPill>
                </td>
                <td>
                  {refText === '—' ? (
                    <span className="ud-panel-note">—</span>
                  ) : (
                    <Tooltip title={refText}>
                      <code className="ud-recent-ref">{refText}</code>
                    </Tooltip>
                  )}
                </td>
                {!compact && (
                  <td className="ud-recent-num">
                    {a.duration_seconds != null ? formatDuration(a.duration_seconds) : '—'}
                  </td>
                )}
                <td>{a.operator ?? '—'}</td>
                <td className="ud-recent-num ud-recent-time">
                  <RelativeTime value={a.created_at} />
                  {a.detail_url ? <span className="ud-recent-go" aria-hidden="true">详情 →</span> : null}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}
