import { ClockCircleOutlined, DeploymentUnitOutlined, FileTextOutlined, LinkOutlined, RadarChartOutlined } from '@ant-design/icons'
import { Alert, Button } from 'antd'
import { useNavigate } from 'react-router-dom'
import { metaOfNode, NODE_STATUS_STYLE } from '../dagMeta'
import { stageNameOfConfig } from '../editor/stageModel'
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

export default function RunInspector({ node, upstream, downstream, triggeredBy, onSelect, onOpenLog, onApprovalChanged }: {
  node: PipelineRunNodeView | undefined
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
            <Alert type="error" showIcon data-testid="run-node-diagnosis" message={detail.summary} description={
              <div className="ud-dag-diagnosis-text">
                {detail.evidence && <p>{detail.evidence}</p>}
                {detail.suggestion && <p><strong>建议：</strong>{detail.suggestion}</p>}
              </div>
            } />
          ) : <p className="ud-dag-node-note" data-testid="run-node-diagnosis">{statusHint[node.status]}</p>}
          <dl className="ud-dag-facts">
            <div><dt>执行耗时</dt><dd><ClockCircleOutlined aria-hidden="true" /> {node.duration_seconds == null ? '—' : `${node.duration_seconds} 秒`}</dd></div>
            <div><dt>所在阶段</dt><dd>{stageNameOfConfig(node.config_snapshot)}</dd></div>
            <div><dt>上游依赖</dt><dd>{dependencyCell(upstream)}</dd></div>
            <div><dt>直接下游</dt><dd>{dependencyCell(downstream)}</dd></div>
            {detail?.stage && <div><dt>失败阶段</dt><dd>{detail.stage}</dd></div>}
            {detail?.category && <div><dt>失败类别</dt><dd>{detail.category}</dd></div>}
          </dl>
          {node.node_type === 'approval' && node.status !== 'skipped' && node.status !== 'pending' && (
            <ApprovalPanel key={node.id} runId={node.run_id} nodeRunId={node.id}
              awaiting={node.status === 'running'} triggeredBy={triggeredBy} onChanged={onApprovalChanged} />
          )}
          {(node.node_type === 'argocd_deploy' || node.node_type === 'ssh_deploy') && node.external_ref && (
            <Button block icon={<DeploymentUnitOutlined />}
              data-testid="run-open-deployment"
              onClick={() => navigate(`/deployments/${node.external_ref}`)}>
              查看部署单
            </Button>
          )}
          <Button block icon={<FileTextOutlined />} data-testid="run-open-node-log" disabled={node.status === 'skipped'} onClick={() => onOpenLog(node.id)}>
            查看节点日志
          </Button>
        </div>
      )}
    </aside>
  )
}
