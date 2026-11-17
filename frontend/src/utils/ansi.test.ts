import { describe, expect, it } from 'vitest'
import { parseAnsiLine, parseAnsiLineCached } from './ansi'

describe('parseAnsiLine', () => {
  it('纯文本无转义：单 span 无色', () => {
    expect(parseAnsiLine('hello world')).toEqual([{ text: 'hello world' }])
  })

  it('前景色与重置：\\x1b[32m…\\x1b[0m 拆为有色与无色两段', () => {
    const spans = parseAnsiLine('\x1b[32mOK\x1b[0m done')
    expect(spans).toEqual([
      { text: 'OK', color: '#98c379' },
      { text: ' done' },
    ])
  })

  it('加粗走 fontWeight 标记，22 取消', () => {
    const spans = parseAnsiLine('\x1b[1mstrong\x1b[22m normal')
    expect(spans).toEqual([
      { text: 'strong', bold: true },
      { text: ' normal' },
    ])
  })

  it('颜色码跨段保持：[31m红 [1m仍是红', () => {
    const spans = parseAnsiLine('\x1b[31merr \x1b[1mloud')
    expect(spans).toEqual([
      { text: 'err ', color: '#e06c75' },
      { text: 'loud', color: '#e06c75', bold: true },
    ])
  })

  it('非 SGR 序列（光标移动等）剥离不产出文本', () => {
    expect(parseAnsiLine('a\x1b[1Gb\x1b[2Kc')).toEqual([{ text: 'abc' }])
  })

  it('亮色 90-97 解析', () => {
    expect(parseAnsiLine('\x1b[92mgreen\x1b[0m')).toEqual([
      { text: 'green', color: '#a5c887' },
    ])
  })

  it('39 恢复默认色，0 全重置', () => {
    const spans = parseAnsiLine('\x1b[31mred\x1b[39mplain\x1b[1mx\x1b[0my')
    expect(spans).toEqual([
      { text: 'red', color: '#e06c75' },
      { text: 'plain' },
      { text: 'x', bold: true },
      { text: 'y' },
    ])
  })
})

describe('parseAnsiLineCached', () => {
  it('同输入二次调用返回同一引用（缓存命中）', () => {
    const a = parseAnsiLineCached('\x1b[32mcached-ok\x1b[0m')
    const b = parseAnsiLineCached('\x1b[32mcached-ok\x1b[0m')
    expect(b).toBe(a)
  })

  it('缓存超 2 万条整体清空后重算', () => {
    const first = parseAnsiLineCached('cache-evict-probe')
    for (let i = 0; i < 20000; i++) parseAnsiLineCached(`evict-row-${i}`)
    const second = parseAnsiLineCached('cache-evict-probe')
    expect(second).not.toBe(first)
    expect(second).toEqual(first)
  })
})
