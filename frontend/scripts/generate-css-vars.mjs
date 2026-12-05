#!/usr/bin/env node
// 从 src/theme/tokens.ts 的 cssVars 生成 src/theme/tokens.generated.css。
// 用 TypeScript 编译器把 tokens.ts 转译为 ESM 后以 data URL 导入，无需额外的运行器依赖。
import { createRequire } from 'node:module'
import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const require = createRequire(import.meta.url)
const ts = require('typescript')

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const entry = resolve(root, 'src/theme/tokens.ts')
const outfile = resolve(root, 'src/theme/tokens.generated.css')

const source = readFileSync(entry, 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: {
    module: ts.ModuleKind.ESNext,
    target: ts.ScriptTarget.ES2020,
  },
  fileName: entry,
})

const mod = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
const { cssVars } = mod
if (!cssVars?.base || !cssVars?.dark) {
  throw new Error('[gen:cssvars] tokens.ts 未导出 { base, dark } 结构的 cssVars')
}

function block(selector, vars) {
  const lines = Object.entries(vars).map(([key, value]) => `  ${key}: ${value};`)
  return `${selector} {\n${lines.join('\n')}\n}\n`
}

const header = [
  '/* 本文件由 scripts/generate-css-vars.mjs 自动生成，请勿手动编辑。',
  ' * 源：src/theme/tokens.ts 的 cssVars；运行 `npm run gen:cssvars` 重新生成。 */',
  '',
].join('\n')

const css = `${header}\n${block(':root', cssVars.base)}\n${block(":root[data-theme='dark']", cssVars.dark)}`
writeFileSync(outfile, css, 'utf8')

const count = Object.keys(cssVars.base).length + Object.keys(cssVars.dark).length
console.log(`[gen:cssvars] 已生成 ${outfile}（${count} 个变量声明）`)
