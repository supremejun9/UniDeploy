import { CodeOutlined } from '@ant-design/icons'
import { Dropdown } from 'antd'
import type { MenuProps } from 'antd'
import type { UpstreamVarItem } from './upstreamVariables'
import { fontMono } from '../../../theme/tokens'

interface VariableInsertButtonProps {
  vars?: UpstreamVarItem[]
  onInsert: (token: string) => void
  testId?: string
}

/**
 * 属性字段内联「插入变量」胶囊按钮：只列出上游真实可达变量与内置参数，
 * 点击即插入 `${VAR}`，避免新人手敲变量名拼错。
 */
export default function VariableInsertButton({ vars = [], onInsert, testId }: VariableInsertButtonProps) {
  if (vars.length === 0) return null

  const upstream = vars.filter((v) => v.group === 'upstream')
  const globals = vars.filter((v) => v.group === 'global')

  const toItem = (v: UpstreamVarItem) => ({
    key: v.key,
    label: (
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12, minWidth: 210 }}>
        <span style={{ fontFamily: fontMono, fontSize: 12, fontWeight: 600 }}>{`\${${v.key}}`}</span>
        <span style={{ fontSize: 12, color: 'var(--ud-text-tertiary)' }}>
          {v.label} · {v.source}
        </span>
      </div>
    ),
    onClick: () => onInsert(`\${${v.key}}`),
  })

  const items: NonNullable<MenuProps['items']> = [
    ...(upstream.length > 0
      ? [{ type: 'group' as const, key: 'upstream', label: '上游节点产出（可直接引用）', children: upstream.map(toItem) }]
      : []),
    ...(globals.length > 0
      ? [{ type: 'group' as const, key: 'global', label: '触发参数与系统内置', children: globals.map(toItem) }]
      : []),
  ]

  return (
    <Dropdown trigger={['click']} menu={{ items }} placement="bottomRight">
      <button
        type="button"
        data-testid={testId ?? 'insert-var-btn'}
        onClick={(e) => e.stopPropagation()}
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: 4,
          padding: '1px 7px',
          borderRadius: 999,
          border: '1px solid var(--ud-border)',
          background: 'var(--ud-bg-faint)',
          color: 'var(--ud-primary)',
          fontSize: 12,
          fontWeight: 500,
          cursor: 'pointer',
          lineHeight: '18px',
        }}
      >
        <CodeOutlined aria-hidden="true" style={{ fontSize: 12 }} />
        插入变量
      </button>
    </Dropdown>
  )
}
