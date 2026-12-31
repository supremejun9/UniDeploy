import { useState } from 'react'
import {
  ClockCircleOutlined,
  DeploymentUnitOutlined,
  DownloadOutlined,
  ExclamationCircleFilled,
  ExportOutlined,
  FileTextOutlined,
  LinkOutlined,
  RadarChartOutlined,
  SafetyCertificateOutlined,
} from '@ant-design/icons'
import { Button, Tag, message } from 'antd'
import { useNavigate } from 'react-router-dom'
import { downloadNodeSarif } from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import { metaOfNode, NODE_STATUS_STYLE } from '../dagMeta'
import { translateFailureCategory, translateSonarQualityGate } from '../../ui/statusMeta'
import { formatDuration } from '../../../utils/format'
import ApprovalPanel from './ApprovalPanel'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'

const statusHint: Record<PipelineNodeRunStatus, string> = {
  pending: '节点尚未开始执行。',
  running: '节点正在执行，状态会实时更新。',
  success: '节点已执行完成。',
  warning: '节点已完成，检出旁路安全或代码质量风险（告警放行，不阻断部署）。',
  failed: '平台未记录结构化失败原因，可查看节点日志。',
  skipped: '本次运行未执行该节点。',
  aborted: '本次运行中，该节点已中止。',
}

interface ParsedSarifSummary {
  total: number
  error: number
  warning: number
  note: number
  findings?: Array<{
    rule_id: string
    level: string
    title: string
    location?: string
  }>
}

function parseSarifSummary(raw: unknown): ParsedSarifSummary | null {
  if (typeof raw !== 'string' || !raw.trim()) return null
  try {
    const parsed = JSON.parse(raw) as Partial<ParsedSarifSummary>
    if (typeof parsed.total === 'number') {
      return {
        total: parsed.total,
        error: Number(parsed.error ?? 0),
        warning: Number(parsed.warning ?? 0),
        note: Number(parsed.note ?? 0),
        findings: Array.isArray(parsed.findings) ? parsed.findings : [],
      }
    }
  } catch {
    // ignore malformed json
  }
  return null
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
  const [downloadingSarif, setDownloadingSarif] = useState(false)
  const meta = node ? metaOfNode(node.node_type, node.config_snapshot) : null
  const Icon = meta?.icon
  const detail = node?.status === 'failed' ? node.failure_detail : null
  const outputs = node?.outputs ?? {}
  const skipReason = typeof outputs.__skip_reason === 'string' ? outputs.__skip_reason : ''
  const warningReason = typeof outputs.__warning_reason === 'string' ? outputs.__warning_reason : ''
  const sarifKey = typeof outputs.SARIF_ARTIFACT_KEY === 'string' ? outputs.SARIF_ARTIFACT_KEY : ''
  const sarifSummary = parseSarifSummary(outputs.ISSUE_SUMMARY_JSON)
  const codeqlIssueCount =
    typeof outputs.CODEQL_ISSUE_COUNT === 'string' && outputs.CODEQL_ISSUE_COUNT !== ''
      ? Number(outputs.CODEQL_ISSUE_COUNT)
      : sarifSummary?.total ?? null
  const sonarUrl = typeof outputs.SONAR_DASHBOARD_URL === 'string' ? outputs.SONAR_DASHBOARD_URL : ''
  const sonarKey = typeof outputs.SONAR_PROJECT_KEY === 'string' ? outputs.SONAR_PROJECT_KEY : ''
  const sonarGate = typeof outputs.SONAR_QUALITY_GATE === 'string' ? outputs.SONAR_QUALITY_GATE : ''
  const murphyUrl = typeof outputs.MURPHYSEC_REPORT_URL === 'string' ? outputs.MURPHYSEC_REPORT_URL : ''
  const monkeyUrl = typeof outputs.MONKEYCODE_REPORT_URL === 'string' ? outputs.MONKEYCODE_REPORT_URL : ''
  const monkeyTaskId = typeof outputs.MONKEYCODE_TASK_ID === 'string' ? outputs.MONKEYCODE_TASK_ID : ''
  const hasSecurityReport = Boolean(
    sarifKey || codeqlIssueCount !== null || sonarUrl || murphyUrl || monkeyUrl || monkeyTaskId,
  )

  const handleDownloadSarif = async () => {
    if (!node) return
    setDownloadingSarif(true)
    try {
      const blob = await downloadNodeSarif(node.id)
      const url = window.URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `${node.node_name}-${node.id.slice(0, 8)}.sarif`
      document.body.appendChild(a)
      a.click()
      a.remove()
      window.URL.revokeObjectURL(url)
      message.success('SARIF 2.1.0 扫描报告已开始下载')
    } catch (err) {
      message.error(`下载 SARIF 报告失败：${extractErrorMessage(err)}`)
    } finally {
      setDownloadingSarif(false)
    }
  }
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
          ) : node.status === 'warning' && warningReason ? (
            <div className="ud-run-diag-card is-warning" role="status" data-testid="run-node-diagnosis">
              <div className="ud-run-diag-head">
                <ExclamationCircleFilled aria-hidden="true" />
                <span>{warningReason}</span>
              </div>
              <p className="ud-run-diag-line">旁路策略已自动告警放行（不阻断部署），可点击下方「查看节点日志」排查完整输出。</p>
            </div>
          ) : (
            <p className="ud-dag-node-note" data-testid="run-node-diagnosis">
              {node.status === 'skipped' && skipReason ? `条件直通跳过：${skipReason}` : statusHint[node.status]}
            </p>
          )}
          {hasSecurityReport && (
            <div className="ud-sec-report-card" data-testid="run-security-report">
              <div className="ud-sec-report-head">
                <SafetyCertificateOutlined aria-hidden="true" />
                <span>安全与质量扫描产出</span>
              </div>
              {codeqlIssueCount !== null && (
                <div className="ud-sec-report-pills">
                  <Tag color={codeqlIssueCount > 0 ? 'warning' : 'success'}>
                    CodeQL 检出 {codeqlIssueCount} 项
                  </Tag>
                  {sarifSummary && sarifSummary.error > 0 && (
                    <Tag color="error">高危/错误 ×{sarifSummary.error}</Tag>
                  )}
                  {sarifSummary && sarifSummary.warning > 0 && (
                    <Tag color="warning">告警 ×{sarifSummary.warning}</Tag>
                  )}
                  {sarifSummary && sarifSummary.note > 0 && (
                    <Tag>提示 ×{sarifSummary.note}</Tag>
                  )}
                </div>
              )}
              {sonarKey && (
                <div className="ud-sec-report-meta">
                  <span>Sonar 标识：<code>{sonarKey}</code></span>
                  {sonarGate && (
                    <Tag
                      color={
                        sonarGate === 'OK'
                          ? 'success'
                          : sonarGate === 'ERROR'
                            ? 'error'
                            : sonarGate === 'NOT_WAITED' || sonarGate === 'NONE' || sonarGate === 'UNCONFIGURED'
                              ? 'default'
                              : 'warning'
                      }
                      style={{ marginInlineStart: 6 }}
                    >
                      门禁：{translateSonarQualityGate(sonarGate)}
                    </Tag>
                  )}
                </div>
              )}
              {monkeyTaskId && (
                <div className="ud-sec-report-meta">
                  MonkeyCode 任务 ID：<code>{monkeyTaskId.slice(0, 16)}</code>
                </div>
              )}
              {sarifSummary?.findings && sarifSummary.findings.length > 0 && (
                <ul className="ud-sec-findings-list">
                  {sarifSummary.findings.slice(0, 5).map((f, idx) => (
                    <li key={`${f.rule_id}-${idx}`}>
                      <strong>{f.title}</strong>
                      {f.location && <span className="ud-mono">{f.location}</span>}
                    </li>
                  ))}
                </ul>
              )}
              <div className="ud-sec-report-links">
                {sarifKey && (
                  <Button
                    size="small"
                    type="primary"
                    ghost
                    icon={<DownloadOutlined />}
                    loading={downloadingSarif}
                    onClick={() => void handleDownloadSarif()}
                  >
                    下载 SARIF 报告
                  </Button>
                )}
                {sonarUrl && (
                  <Button
                    size="small"
                    icon={<ExportOutlined />}
                    href={sonarUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    SonarQube 看板
                  </Button>
                )}
                {murphyUrl && (
                  <Button
                    size="small"
                    icon={<ExportOutlined />}
                    href={murphyUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    墨菲安全报告
                  </Button>
                )}
                {monkeyUrl && (
                  <Button
                    size="small"
                    icon={<ExportOutlined />}
                    href={monkeyUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    MonkeyCode AI 审计
                  </Button>
                )}
              </div>
            </div>
          )}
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
