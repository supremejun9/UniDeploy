import { type ReactNode, useState } from 'react'
import { CheckOutlined, CopyOutlined } from '@ant-design/icons'
import { message } from 'antd'

export type CodeLang = 'bash' | 'yaml' | 'json' | 'python' | 'http' | 'diff' | 'dockerfile'

export interface CodeTabItem {
  key: string
  label: string
  lang: CodeLang
  title?: string
  code: string
}

interface CodeBlockProps {
  code?: string
  lang?: CodeLang
  title?: string
  tabs?: CodeTabItem[]
  showLineNumbers?: boolean
  compact?: boolean
}

const BASH_CMDS = new Set([
  'git',
  'kubectl',
  'argocd',
  'curl',
  'cp',
  'vim',
  'docker',
  'helm',
  'cd',
  'export',
  'sudo',
  'bash',
  'ssh',
  'scp',
  'npm',
  'go',
  'cat',
  'echo',
])

const PY_KEYWORDS = new Set([
  'import',
  'from',
  'def',
  'return',
  'if',
  'else',
  'elif',
  'for',
  'in',
  'not',
  'and',
  'or',
  'True',
  'False',
  'None',
  'as',
  'with',
])

function highlightInlineTokens(text: string, lang: CodeLang): ReactNode[] {
  if (lang === 'dockerfile') {
    if (/^\s*#/.test(text)) {
      return [
        <span key="cm" className="ud-tok-comment">
          {text}
        </span>,
      ]
    }
    const inst = text.match(
      /^(\s*)(FROM|ARG|ENV|WORKDIR|COPY|ADD|RUN|EXPOSE|USER|ENTRYPOINT|CMD|LABEL|VOLUME|HEALTHCHECK|SHELL)(\s+)(.*)$/i,
    )
    if (inst) {
      const [, indent, kw, sp, rest] = inst
      return [
        <span key="i">{indent}</span>,
        <span key="k" className="ud-tok-kw">
          {kw}
        </span>,
        <span key="s">{sp}</span>,
        <span key="r" className="ud-tok-val">
          {rest}
        </span>,
      ]
    }
    return [text]
  }

  if (lang === 'yaml') {
    const commentIdx = text.indexOf(' #')
    const main = commentIdx >= 0 ? text.slice(0, commentIdx) : text
    const comment = commentIdx >= 0 ? text.slice(commentIdx) : ''
    const kv = main.match(/^(\s*-?\s*)([A-Za-z0-9_.-]+)(:)(.*)$/)
    if (kv) {
      const [, indent, key, colon, rest] = kv
      return [
        <span key="i">{indent}</span>,
        <span key="k" className="ud-tok-key">
          {key}
        </span>,
        <span key="c" className="ud-tok-punct">
          {colon}
        </span>,
        rest ? (
          <span
            key="v"
            className={
              /^\s*["']/.test(rest)
                ? 'ud-tok-str'
                : /^\s*(true|false|\d+)\s*$/i.test(rest)
                  ? 'ud-tok-num'
                  : 'ud-tok-val'
            }
          >
            {rest}
          </span>
        ) : null,
        comment ? (
          <span key="cm" className="ud-tok-comment">
            {comment}
          </span>
        ) : null,
      ]
    }
    if (/^\s*#/.test(text)) {
      return [
        <span key="cm" className="ud-tok-comment">
          {text}
        </span>,
      ]
    }
    return [text]
  }

  if (lang === 'json') {
    const parts: ReactNode[] = []
    const regex = /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null|-?\d+(?:\.\d+)?)\b/g
    let last = 0
    let match: RegExpExecArray | null
    let idx = 0
    while ((match = regex.exec(text)) !== null) {
      if (match.index > last) parts.push(text.slice(last, match.index))
      if (match[1]) {
        parts.push(
          <span key={`t-${idx++}`} className={match[2] ? 'ud-tok-key' : 'ud-tok-str'}>
            {match[1]}
          </span>,
        )
        if (match[2]) {
          parts.push(
            <span key={`p-${idx++}`} className="ud-tok-punct">
              {match[2]}
            </span>,
          )
        }
      } else if (match[3]) {
        parts.push(
          <span key={`n-${idx++}`} className="ud-tok-num">
            {match[3]}
          </span>,
        )
      }
      last = regex.lastIndex
    }
    if (last < text.length) parts.push(text.slice(last))
    return parts
  }

  if (lang === 'python') {
    if (/^\s*#/.test(text)) {
      return [
        <span key="cm" className="ud-tok-comment">
          {text}
        </span>,
      ]
    }
    const parts: ReactNode[] = []
    const regex = /("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|\b([A-Za-z_][A-Za-z0-9_]*)\b|(#.*)$/g
    let last = 0
    let match: RegExpExecArray | null
    let idx = 0
    while ((match = regex.exec(text)) !== null) {
      if (match.index > last) parts.push(text.slice(last, match.index))
      if (match[1]) {
        parts.push(
          <span key={`s-${idx++}`} className="ud-tok-str">
            {match[1]}
          </span>,
        )
      } else if (match[2]) {
        parts.push(
          <span
            key={`k-${idx++}`}
            className={PY_KEYWORDS.has(match[2]) ? 'ud-tok-kw' : 'ud-tok-val'}
          >
            {match[2]}
          </span>,
        )
      } else if (match[3]) {
        parts.push(
          <span key={`c-${idx++}`} className="ud-tok-comment">
            {match[3]}
          </span>,
        )
      }
      last = regex.lastIndex
    }
    if (last < text.length) parts.push(text.slice(last))
    return parts
  }

  // bash / http
  if (/^\s*#/.test(text)) {
    return [
      <span key="cm" className="ud-tok-comment">
        {text}
      </span>,
    ]
  }
  const parts: ReactNode[] = []
  const regex =
    /("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|(\s--?[A-Za-z0-9_-]+)|(\b(?:https?:\/\/\S+)|\.\/\S+)|(\b[A-Za-z_][A-Za-z0-9_-]*\b)/g
  let last = 0
  let match: RegExpExecArray | null
  let idx = 0
  let seenCmd = false
  while ((match = regex.exec(text)) !== null) {
    if (match.index > last) parts.push(text.slice(last, match.index))
    if (match[1]) {
      parts.push(
        <span key={`s-${idx++}`} className="ud-tok-str">
          {match[1]}
        </span>,
      )
    } else if (match[2]) {
      parts.push(
        <span key={`f-${idx++}`} className="ud-tok-flag">
          {match[2]}
        </span>,
      )
    } else if (match[3]) {
      parts.push(
        <span key={`u-${idx++}`} className="ud-tok-key">
          {match[3]}
        </span>,
      )
    } else if (match[4]) {
      const isCmd = !seenCmd && BASH_CMDS.has(match[4])
      if (isCmd) seenCmd = true
      parts.push(
        <span key={`w-${idx++}`} className={isCmd ? 'ud-tok-kw' : undefined}>
          {match[4]}
        </span>,
      )
    }
    last = regex.lastIndex
  }
  if (last < text.length) parts.push(text.slice(last))
  return parts
}

export default function CodeBlock({
  code = '',
  lang = 'bash',
  title,
  tabs,
  showLineNumbers = false,
  compact = false,
}: CodeBlockProps) {
  const [activeKey, setActiveKey] = useState(tabs?.[0]?.key ?? '')
  const [copied, setCopied] = useState(false)

  const currentTab = tabs?.find((t) => t.key === activeKey) ?? tabs?.[0]
  const displayCode = currentTab ? currentTab.code : code
  const displayLang = currentTab ? currentTab.lang : lang
  const displayTitle = currentTab ? currentTab.title : title

  const lines = displayCode.replace(/\n$/, '').split('\n')

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(displayCode)
      setCopied(true)
      message.success('已复制到剪贴板')
      window.setTimeout(() => setCopied(false), 1800)
    } catch {
      message.info('请手动选中复制')
    }
  }

  return (
    <div className={`ud-codewin${compact ? ' is-compact' : ''}`}>
      <div className="ud-codewin-head">
        {tabs && tabs.length > 0 ? (
          <div className="ud-codewin-tabs" role="tablist">
            {tabs.map((tab) => {
              const active = tab.key === (currentTab?.key ?? '')
              return (
                <button
                  key={tab.key}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  className={`ud-codewin-tab${active ? ' is-active' : ''}`}
                  onClick={() => setActiveKey(tab.key)}
                >
                  {tab.label}
                </button>
              )
            })}
          </div>
        ) : (
          <div className="ud-codewin-title">
            <span className="ud-codewin-lang">{displayLang}</span>
            {displayTitle && <span className="ud-codewin-file">{displayTitle}</span>}
          </div>
        )}

        <button
          type="button"
          className={`ud-codewin-copy${copied ? ' is-copied' : ''}`}
          onClick={handleCopy}
          aria-label="复制代码"
        >
          {copied ? <CheckOutlined /> : <CopyOutlined />}
          <span>{copied ? '已复制' : '复制'}</span>
        </button>
      </div>

      <pre className="ud-codewin-body">
        <code>
          {lines.map((line, idx) => {
            let lineClass = 'ud-codewin-line'
            if (displayLang === 'diff') {
              if (line.startsWith('+') && !line.startsWith('+++')) lineClass += ' is-add'
              else if (line.startsWith('-') && !line.startsWith('---')) lineClass += ' is-del'
              else if (line.startsWith('@@')) lineClass += ' is-hunk'
            }
            return (
              <span key={idx} className={lineClass}>
                {showLineNumbers && (
                  <span className="ud-codewin-ln" aria-hidden="true">
                    {idx + 1}
                  </span>
                )}
                <span className="ud-codewin-txt">
                  {displayLang === 'diff'
                    ? line || ' '
                    : highlightInlineTokens(line || ' ', displayLang)}
                </span>
              </span>
            )
          })}
        </code>
      </pre>
    </div>
  )
}
