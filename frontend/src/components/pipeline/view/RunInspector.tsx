import { ClockCircleOutlined, DeploymentUnitOutlined, ExclamationCircleFilled, FileTextOutlined, LinkOutlined, RadarChartOutlined } from '@ant-design/icons'
import { Button } from 'antd'
import { useNavigate } from 'react-router-dom'
import { metaOfNode, NODE_STATUS_STYLE } from '../dagMeta'
import { translateFailureCategory } from '../../ui/statusMeta'
import { formatDuration } from '../../../utils/format'
import ApprovalPanel from './ApprovalPanel'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'

const statusHint: Record<PipelineNodeRunStatus, string> = {
  pending: '节点尚未开始执行。',
  running: '节点正在执行，状态会实时更新。',
  success: '节点已执行完成。',
  failed: '平台未记录结构化失败原因，可查看节点日志。',
  skipped: '本次运行未执行该节点。',
  aborted: '本次运行中，该节点已中止。',
}

/** 过滤后端默认兜底套话，避免在紧凑诊断卡里占 2 行废话 */
const GENERIC_SUGGESTION_RE = /^查看该节点的完整日志定位根因/

/** 根据失败摘要推断面向新人的可执行排障提示 */
function smartActionHint(summary?: string | null): string | null {
  if (!summary) return null
  const text = summary.toLowerCase()
  if (text.includes('401') || text.includes('unauthorized') || text.includes('鉴权') || text.includes('denied')) {
    return '疑似仓库/凭证鉴权失败：请检查镜像仓库凭据是否过期或缺少推送权限（系统设置 → 凭据管理）。'
  }
  if (text.includes('timeout') || text.includes('超时') || text.includes('deadline')) {
    return '节点执行超时：可点击右上角「查看编排」，在对应节点高级参数中适当调大超时时间。'
  }
  if (text.includes('oom') || text.includes('137')) {
    return '疑似内存溢出（Exit 137 / OOMKilled）：请检查构建内存占用或拆分编译参数。'
  }
  return null
}

export default function RunInspector({ node, stepNumber, upstream, downstream, triggeredBy, onSelect, onOpenLog, onApprovalChanged }: {
  node: PipelineRunNodeView | undefined
  stepNumber?: number | null
  upstream: PipelineRunNodeView[]
  downstream: PipelineRunNodeView[]
  triggeredBy?: string
  onSelect: (id: string) => void
  onOpenLog: (id: string) => void
  onApprovalChanged: () => void
}) {
  const navigate = useNavigate()
  const meta = node ? metaOfNode(node.node_type, node.config_snapshot) : null
  const Icon = meta?.icon
  const detail = node?.status === 'failed' ? node.failure_detail : null
  const actionableSuggestion =
    detail?.suggestion && !GENERIC_SUGGESTION_RE.test(detail.suggestion.trim())
      ? detail.suggestion
      : smartActionHint(detail?.summary)
  const dependencyCell = (items: PipelineRunNodeView[]) => (
    items.length ? (
      <span className="ud-dag-dep-chips">
        {items.map((item) => (
          <Button key={item.id} size="small" icon={<LinkOutlined />} onClick={() => onSelect(item.id)}>
            {item.node_name}
          </Button>
        ))}
      </span>
    ) : <span className="ud-dag-muted">无</span>
  )

  return (
    <aside aria-label="节点详情" data-testid="run-inspector">
      <div className="ud-dag-panel-head">
        <h2><RadarChartOutlined aria-hidden="true" /> 节点详情</h2>
        <span className="ud-dag-panel-hint">运行快照</span>
      </div>
      {!node || !meta || !Icon ? (
        <div className="ud-dag-empty">从任务列表、依赖画布或执行时间线选择节点，查看诊断摘要。</div>
      ) : (
        <div className="ud-dag-inspector-body">
          <div className="ud-dag-node-heading">
            <span className="ud-palette-icon" style={{ color: meta.color, background: `${meta.color}1A` }} aria-hidden="true"><Icon /></span>
            <div><h3>{node.node_name}</h3><span>{meta.label}</span></div>
            <span className="ud-dag-status" data-status={node.status}>{NODE_STATUS_STYLE[node.status]?.text ?? node.status}</span>
          </div>
          <div className="ud-dag-inspector-label">诊断摘要</div>
          {detail ? (
            <div className="ud-run-diag-card" role="alert" data-testid="run-node-diagnosis">
              <div className="ud-run-diag-head">
                <ExclamationCircleFilled aria-hidden="true" />
                <span>{detail.summary}</span>
              </div>
              {detail.evidence && <p className="ud-run-diag-line">{detail.evidence}</p>}
              {actionableSuggestion && (
                <p className="ud-run-diag-line"><strong>建议：</strong>{actionableSuggestion}</p>
              )}
            </div>
          ) : <p className="ud-dag-node-note" data-testid="run-node-diagnosis">{statusHint[node.status]}</p>}
          <dl className="ud-dag-facts">
            <div><dt>执行耗时</dt><dd><ClockCircleOutlined aria-hidden="true" /> {node.duration_seconds == null ? '—' : formatDuration(node.duration_seconds)}</dd></div>
            {stepNumber ? <div><dt>执行步骤</dt><dd>步骤 {stepNumber}</dd></div> : null}
            <div><dt>上游依赖</dt><dd>{dependencyCell(upstream)}</dd></div>
            <div><dt>直接下游</dt><dd>{dependencyCell(downstream)}</dd></div>
            {detail?.category && <div><dt>失败类别</dt><dd>{translateFailureCategory(detail.category)}</dd></div>}
          </dl>
          {node.node_type === 'approval' && node.status !== 'skipped' && node.status !== 'pending' && (
            <ApprovalPanel key={node.id} runId={node.run_id} nodeRunId={node.id}
              awaiting={node.status === 'running'} triggeredBy={triggeredBy} onChanged={onApprovalChanged} />
          )}
          <div className="ud-run-inspect-actions">
            {(node.node_type === 'argocd_deploy' || node.node_type === 'ssh_deploy') && node.external_ref && (
              <Button block icon={<DeploymentUnitOutlined />}
                data-testid="run-open-deployment"
                onClick={() => navigate(`/deployments/${node.external_ref}`)}>
                查看部署单
              </Button>
            )}
            <Button
              block
              type={node.status === 'failed' ? 'primary' : 'default'}
              danger={node.status === 'failed'}
              icon={<FileTextOutlined />}
              data-testid="run-open-node-log"
              disabled={node.status === 'skipped'}
              onClick={() => onOpenLog(node.id)}
            >
              {node.status === 'failed' ? '查看失败日志' : '查看节点日志'}
            </Button>
          </div>
        </div>
      )}
    </aside>
  )
}
