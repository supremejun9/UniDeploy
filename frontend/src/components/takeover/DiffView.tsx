import type { CSSProperties } from 'react'
import { Table, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import type { TakeoverDiffDetail } from '../../types/takeover'
import { fontMono } from '../../theme/tokens'

interface DiffViewProps {
  /** unified diff 文本 */
  diff: string
  /** 结构化差异明细 */
  details: TakeoverDiffDetail[]
}

interface DiffLine {
  key: number
  type: 'add' | 'del' | 'hunk' | 'meta'
  text: string
}

/** 解析 unified diff 文本为带类型的行 */
function parseDiff(diff: string): DiffLine[] {
  return diff.split('\n').map((text, i) => {
    let type: DiffLine['type'] = 'meta'
    if (text.startsWith('+++') || text.startsWith('---')) {
      type = 'meta'
    } else if (text.startsWith('@@')) {
      type = 'hunk'
    } else if (text.startsWith('+')) {
      type = 'add'
    } else if (text.startsWith('-')) {
      type = 'del'
    }
    return { key: i, type, text }
  })
}

const lineStyle: Record<DiffLine['type'], CSSProperties> = {
  add: { background: 'color-mix(in srgb, var(--ud-success) 12%, transparent)', color: 'var(--ud-success-text)' },
  del: { background: 'color-mix(in srgb, var(--ud-error) 12%, transparent)', color: 'var(--ud-danger-text, var(--ud-error))' },
  hunk: { background: 'color-mix(in srgb, var(--ud-running) 10%, transparent)', color: 'var(--ud-primary-text)' },
  meta: { color: 'var(--ud-text-tertiary)' },
}

/** 轻量 diff 展示：unified diff 行级高亮 + 结构化差异明细表 */
export default function DiffView({ diff, details }: DiffViewProps) {
  const columns: ColumnsType<TakeoverDiffDetail> = [
    { title: '字段路径', dataIndex: 'path', width: '34%' },
    {
      title: '集群现值',
      dataIndex: 'existing',
      width: '33%',
      render: (v: unknown) => (
        <Typography.Text code style={{ fontSize: 12, whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
          {JSON.stringify(v) ?? 'null'}
        </Typography.Text>
      ),
    },
    {
      title: '期望渲染清单',
      dataIndex: 'rendered',
      width: '33%',
      render: (v: unknown) => (
        <Typography.Text code style={{ fontSize: 12, whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
          {JSON.stringify(v) ?? 'null'}
        </Typography.Text>
      ),
    },
  ]

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      {diff ? (
        <pre
          style={{
            margin: 0,
            padding: '8px 12px',
            maxHeight: 320,
            overflow: 'auto',
            borderRadius: 6,
            border: '1px solid var(--ud-glass-border)',
            fontSize: 12,
            lineHeight: 1.6,
            fontFamily: fontMono,
          }}
        >
          {parseDiff(diff).map((line) => (
            <div key={line.key} style={{ ...lineStyle[line.type], whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
              {line.text || ' '}
            </div>
          ))}
        </pre>
      ) : null}
      {details.length > 0 ? (
        <Table<TakeoverDiffDetail>
          rowKey={(r) => r.path}
          size="small"
          pagination={false}
          columns={columns}
          dataSource={details}
        />
      ) : null}
    </div>
  )
}
