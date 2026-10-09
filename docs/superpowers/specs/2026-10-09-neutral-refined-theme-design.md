# 克制中性浅色主题重设计（Linear/Vercel 语系）

日期：2026-10-09　状态：已批准

## 背景与目标

原「浅色玻璃」体系（亮靛蓝 → violet → cyan 彩渐变 + 彩色光斑 + 毛玻璃卡）经三轮微调仍被评价为「不够高端大气」。对标 Linear/Vercel/Stripe 的克制中性语言重设计全站配色：单色族、中性基底、实色卡片、降饱和状态色。

## 设计决策

| 维度 | 旧值 | 新值 |
|---|---|---|
| primary | #6366F1 | #4F46E5（indigo-600） |
| primarySecondary | #8B5CF6（violet） | #4338CA（indigo-700，同族） |
| accent | #22D3EE（cyan） | #312E81（indigo-900，仅深端） |
| 基底 | 三段彩渐变 + 4 光斑 | 纵向微渐变 #FBFBFC→#F5F5F6，光斑全删 |
| 卡片 | rgba 白 .65 + blur 12 + indigo 阴影 | #FFF + 1px #E4E4E7 + 中性阴影 rgba(0,0,0,.04/.08) |
| 文字 | slate #0F172A/#475569/#94A3B8 | zinc #18181B/#52525B/#A1A1AA |
| 状态 | #10B981/#F59E0B/#EF4444 | #16A34A/#D97706/#DC2626（600 档）；running=#4F46E5；neutral=#71717A |
| 圆角 | 14/10 | 12/8 |
| antd 容器底 | rgba(255,255,255,.85) | #FFFFFF |

克制感来源：全站仅 indigo 色族 + zinc 中性 + 降饱和状态色；无彩色渐变、无光斑、无模糊、阴影中性化。

## 改动范围

- `theme/tokens.ts`：colors/gradients/alpha/shadows/radius/glass 全量换值；glass 删 blur 字段
- `theme/motion.css`：:root 变量、.ud-page-bg 纯净基底、删 ::before 光斑与 breathe keyframes、.ud-glass 去模糊
- `components/ui/GlassCard.tsx`：去 backdrop-filter
- `index.css`：body 底色 #FBFBFC
- antd/echarts 主题经 token 引用自动联动
- 不动：布局、间距、动效编排、业务逻辑

## 测试同步

- `tokens.test.ts`：hex 断言换新值
- `tokens-css.test.ts`：.ud-page-bg 护栏改为比对 tokens.page
- `AntdTheme.test.tsx`：primary 断言 #4f46e5

## 验收

`npm run lint && npm test && npm run build` 全绿；真实页面刷新目验。
