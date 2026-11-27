# UniDeploy 前端设计规范（DESIGN）

> 单一事实源是代码：语义色与令牌见 [src/theme/tokens.ts](src/theme/tokens.ts)，CSS 变量与暗色适配见 [src/index.css](src/index.css) 与 [src/theme/motion.css](src/theme/motion.css)。本文是导航与约定说明，**改值一律改 tokens.ts，不散落硬编码**。

## 1. 设计基调

**clean cloud-native**：纯白页面底、实色白卡 + slate 细边撑边界（不用重毛玻璃）、600 档 Tailwind 语义色降饱和、文本三档（slate-900/600/500）。阴影只用 slate 双层（近距 shadow-sm + 远距软阴影），不染品牌色。

## 2. 语义色（colors，[tokens.ts:23-38](src/theme/tokens.ts#L23)）

| 语义 | 值 | 用途 |
|---|---|---|
| `primary` | `#2563EB`（blue-600） | 主操作、链接、running |
| `success` | `#059669`（emerald-600） | 成功态 |
| `warning` | `#D97706`（amber-600） | 警告 / aborted |
| `error` | `#E11D48`（rose-600） | 失败态；加深边框用 `rose.700 #BE123C` |
| `neutral` | slate-500 | 中性状态 |
| 文本三档 | slate-900 / 600 / 500 | 标题 / 正文 / 辅助（白底对比度均 ≥ 4.5:1） |

灰阶一律引用 `slate` 常量（Tailwind 原值），禁止手写 `#666` 类硬编码。

## 3. 流水线七态与节点色（[tokens.ts:103-126](src/theme/tokens.ts#L103)）

- **节点类型色**：shell 蓝 `#2563EB` · git_clone 青 `#0891B2` · buildkit 紫 `#7C3AED` · argocd 绿 `#16A34A` · ssh 青绿 `#0D9488` · notify 橙 `#D97706` · approval 紫红 `#9333EA`。
- **运行七态**（color + softBg 8% 透明底）：pending 灰 / running 蓝 / success 绿 / failed 红 / skipped 浅灰（slate-400，与 pending 区分）/ aborted 橙 / approval 紫（预留挂起高亮）。
- 画布节点、甘特时间线、状态条全部消费这两组令牌，不直接写字色。

## 4. CSS 变量与暗黑主题

- DOM 内联样式引用 `ui.*` 里的 **CSS 变量**（`var(--ud-text-primary)` 等，[tokens.ts:129-139](src/theme/tokens.ts#L129)）；antd ConfigProvider / echarts 等非 DOM 场景直接用 hex 常量，由 dark algorithm 自行派生。
- 暗色机制：`data-theme='dark'` 时 `--ud-mix-base` 互换（浅色纯白 / 暗色深板岩），所有 `color-mix(... var(--ud-mix-base))` 的 tint 背景（斑马纹、pill 底、卡片渐层）零改动自动适配（[tokens.ts:127-128](src/theme/tokens.ts#L127)）。
- 硬约定：登录页保持浅色（按设计）；新增页面逐页过一遍暗色对比。

## 5. 组件约定（src/components/ui/）

| 组件 | 用途 |
|---|---|
| `PageHeader` | 页面标题 + 副标题 + 右侧操作区的标准页头 |
| `GlassCard` | 实色白卡容器（slate-200/80 细边），页面主体区块统一用它 |
| `StatusPill` | 状态胶囊（消费语义色令牌） |
| `PrimaryButton` | 品牌主色主按钮（页面唯一主 CTA，勿多处堆叠） |
| `DisabledWithReason` | 禁用态包裹器：禁用 + Tooltip 说明原因（权限/依赖缺失场景必用） |
| `RelativeTime` | 相对时间显示（统一刷新节奏） |
| `StatCard` | 仪表盘统计卡 |
| `Reveal` | 进场动效容器 |

页面结构约定：`PageHeader` → 内容区（GlassCard 分块）→ 列表/表格（antd Table + tokens 语义色）；编辑器类页面用 `ud-editor-*` 类族（[index.css:85-150](src/index.css#L85)）。

## 6. 日志与弹窗

- **日志弹窗统一走 `BuildLogModal`**（部署、构建、DAG 节点日志共用一套交互/样式）；改日志样式只动这一个组件。`PodLogsDrawer` 有意保留在 Pod 域，不并入。

## 7. 命名与文件组织

- 组件文件 PascalCase；hooks `use*.ts`；工具/令牌 kebab 或小写。
- 测试与组件同目录：`<Component>.test.tsx`（Vitest + Testing Library）。
- 路由懒加载 + vendor 分包（vite.config）；新页面注册进 `src/router`。

## 8. 测试已知坑（新写测试必读）

- Vitest 必须在 `frontend/` 目录下运行（`npm test`）。
- jsdom 无 matchMedia：stub 时**必须放行 `lg` 断点**（AntD Grid 响应式列依赖），否则表格列渲染测试误空。
- antd Modal `destroyOnClose` 已弃用（→ `destroyOnHidden`）；新代码用后者。
- React Router v7 future flag 警告属预期噪音（v7 升级时 opt-in `v7_startTransition` / `v7_relativeSplatPath`）。
- `tsc -b` 有缓存漏报史，存疑时 `npx tsc -b --force`。

## 9. 覆盖率门禁

`vite.config` 启用 coverage-v8，阈值 statements/branches/functions/lines ≥ 40%（起步值，只升不降）；CI 与 `npm test -- --coverage` 生效。ErrorBoundary / 路由守卫 / 关键交互组件必须有测试。
