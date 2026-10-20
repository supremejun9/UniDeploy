import { Typography } from 'antd'
import { terminal } from '../../theme/tokens'

interface YamlBlockProps {
  /** 展示的 YAML 文本 */
  value: string
  maxHeight?: number
}

/** 轻量 YAML 展示块：等宽字体 + 深色代码底，无编辑能力 */
export default function YamlBlock({ value, maxHeight = 420 }: YamlBlockProps) {
  return (
    <Typography.Paragraph
      style={{ marginBottom: 0 }}
      copyable={{ text: value, tooltips: ['复制', '已复制'] }}
    >
      <pre
        style={{
          margin: 0,
          padding: '8px 12px',
          maxHeight,
          overflow: 'auto',
          borderRadius: 6,
          background: terminal.background,
          color: terminal.foreground,
          fontSize: 12,
          lineHeight: 1.6,
          fontFamily:
            "'SFMono-Regular', Consolas, 'Liberation Mono', Menlo, monospace",
        }}
      >
        {value}
      </pre>
    </Typography.Paragraph>
  )
}
