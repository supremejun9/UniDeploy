// ANSI 转义解析：Jenkins/构建日志常用 SGR 颜色码 → 深底配色 span（one-dark 系，与终端 token 同语境）
/* eslint-disable no-control-regex -- 本文件唯一职责就是解析控制字符转义序列 */

export interface AnsiSpan {
  text: string
  color?: string
  bold?: boolean
}

// 标准 8 色 + 亮色 90-97；one-dark 系取值保证深底可读
const ANSI_FG: Record<number, string> = {
  30: '#5c6370',
  31: '#e06c75',
  32: '#98c379',
  33: '#e5c07b',
  34: '#61afef',
  35: '#c678dd',
  36: '#56b6c2',
  37: '#abb2bf',
  90: '#7f8695',
  91: '#e5727b',
  92: '#a5c887',
  93: '#efd090',
  94: '#7dbef5',
  95: '#d593e6',
  96: '#6fc9d6',
  97: '#e6e6e6',
}

/** 匹配 SGR 序列（捕获组 1 为参数）与其余 CSI/OSC 序列（剥离） */
const ANSI_RE = /\x1b\[([0-9;]*)m|\x1b\[[0-9;?]*[A-LN-Za-z]|\x1b\][^\x07]*(?:\x07|\x1b\\)/g

/** 单行 ANSI → 有色文本段列表；无转义时返回单段原文 */
export function parseAnsiLine(line: string): AnsiSpan[] {
  const spans: AnsiSpan[] = []
  let color: string | undefined
  let bold = false
  let last = 0
  const push = (text: string) => {
    if (!text) return
    spans.push({
      text,
      ...(color ? { color } : {}),
      ...(bold ? { bold: true } : {}),
    })
  }
  for (const m of line.matchAll(ANSI_RE)) {
    const start = m.index ?? 0
    // SGR 序列截断文本段并更新样式状态；其余序列剥离但同样断开文本段，避免序列残留在文本中
    if (m[1] === undefined) {
      push(line.slice(last, start))
      last = start + m[0].length
      continue
    }
    push(line.slice(last, start))
    for (const raw of m[1].split(';')) {
      const code = raw === '' ? 0 : Number(raw)
      if (code === 0) {
        color = undefined
        bold = false
      } else if (code === 1) {
        bold = true
      } else if (code === 22) {
        bold = false
      } else if (code === 39) {
        color = undefined
      } else if (ANSI_FG[code]) {
        color = ANSI_FG[code]
      }
    }
    last = start + m[0].length
  }
  push(line.slice(last))
  // 相邻同款 span 合并：非 SGR 序列剥离后不产生多余分段
  const merged: AnsiSpan[] = []
  for (const s of spans) {
    const prev = merged[merged.length - 1]
    if (prev && prev.color === s.color && !!prev.bold === !!s.bold) prev.text += s.text
    else merged.push({ ...s })
  }
  return merged
}

const parseCache = new Map<string, AnsiSpan[]>()
const PARSE_CACHE_MAX = 20000

/** 带缓存的行解析：日志行内容不可变，同串命中缓存；超限整体清空防膨胀 */
export function parseAnsiLineCached(line: string): AnsiSpan[] {
  const hit = parseCache.get(line)
  if (hit) return hit
  const parsed = parseAnsiLine(line)
  if (parseCache.size >= PARSE_CACHE_MAX) parseCache.clear()
  parseCache.set(line, parsed)
  return parsed
}
