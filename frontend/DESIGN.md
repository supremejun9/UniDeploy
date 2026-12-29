# UniDeploy 前端设计规范（DESIGN）

> 单一事实源是代码：语义色与令牌见 [src/theme/tokens.ts](src/theme/tokens.ts)（经 `npm run gen:cssvars` 自动生成 [src/theme/tokens.generated.css](src/theme/tokens.generated.css)），CSS 变量与暗色适配见 [src/index.css](src/index.css)、[src/theme/motion.css](src/theme/motion.css) 与 [src/theme/dashboard.css](src/theme/dashboard.css)。本文是导航与约定说明，**改值一律改 tokens.ts 并重新生成 CSS 变量，严禁散落硬编码 hex**。

## 1. 设计基调与排版规范

- **Clean Cloud-Native**：浅色 `#FFFFFF` / 暗色 `#141414`–`#1F1F1F` 中性实色卡片 + 细边框撑边界（禁用多余 `backdrop-filter` 模糊遮罩），600 档语义色降饱和，文本三档对比度均满足 WCAG AA（≥ 4.5:1）。
- **等宽字体与数字对齐**：代码、Commit SHA、镜像 Tag、Kustomize YAML、终端与日志统一显式绑定 `fontMono`（`var(--ud-font-mono)`，避免 `<pre>` / Xterm 回退系统 `Courier`）；所有 KPI 数字、DORA 指标、耗时、时间戳、配额进度与数据表格数字列开启 `font-variant-numeric: tabular-nums`。
- **中文字号下限**：中文（CJK）界面文案、分组标题与状态徽标最小字号 `>= 12px` 且 `letter-spacing: 0`（严禁对中文使用 `10px–11px` + 正字距）。

## 2. 语义色与对比度令牌（[tokens.ts](src/theme/tokens.ts)）

| 语义 | 值 / CSS 变量 | 用途 |
|---|---|---|
| `primary` | `#2563EB` / `var(--ud-primary)` | 主操作、链接、running |
| `success` | `#059669` / `var(--ud-success-text)` | 成功态；前景文字用 `--ud-success-text` |
| `warning` | `#D97706` / `var(--ud-warning-text)` | 警告底色用 `--ud-warning`；**前景文字统一用 `ui.warningText` (`var(--ud-warning-text)`：浅色 `#B45309` / 暗色 `#FCD34D`) 确保 WCAG AA 对比度** |
| `error` | `#E11D48` / `var(--ud-danger-text)` | 失败态与高危操作 |
| `surfaceElevated` | `var(--ud-surface-elevated)` | 浮层卡片、拓扑节点卡、弹层面板背景（浅色 `#FFFFFF` / 暗色 `#1F1F1F`） |
| 文本三档 | `--ud-text-primary` / `--ud-text-secondary` / `--ud-text-tertiary` | 标题 / 正文 / 辅助（浅暗双主题对比度均 ≥ 4.5:1） |

灰阶与状态色一律引用 `colors.*` / `ui.*` / `slate` 令牌，禁止在业务组件手写 `#52c41a`、`#ff4d4f`、`#1677ff`、`#fa8c16` 等 AntD 默认硬编码色值。

## 3. 流水线七态与节点色（[tokens.ts](src/theme/tokens.ts)）

- **节点类型色**：shell 蓝 `#2563EB` · git_clone 青 `#0891B2` · buildkit 紫 `#7C3AED` · argocd 绿 `#16A34A` · ssh 青绿 `#0D9488` · notify 橙 `#D97706` · approval 紫红 `#9333EA`。
- **运行七态**（color + softBg 8% 透明底）：pending 灰 / running 蓝 / success 绿 / failed 红 / skipped 浅灰（与 pending 区分）/ aborted 橙 / approval 紫。
- 自研轻量拓扑编排画布（`TopologicalFlowCanvas`）与运行泳道画布（`RunLaneCanvas`）零第三方流程图库依赖，统一消费设计令牌与 `--ud-surface-elevated`。

## 4. CSS 变量与暗黑主题

- DOM 内联样式引用 `ui.*` 里的 **CSS 变量**（`var(--ud-text-primary)`、`var(--ud-surface-elevated)`、`var(--ud-warning-text)` 等）；AntD `ConfigProvider` / ECharts 等非 DOM 场景消费 `tokens.ts` 常量并随主题算法切换。
- 暗色机制：`data-theme='dark'` 时 `--ud-mix-base` 互换（浅色纯白 / 暗色深灰），所有 `color-mix(... var(--ud-mix-base))` tint 背景自动适配。
- 全站（含登录页、主工作台、全屏 DAG 编辑器与 DAG 运行详情页）均支持浅色 / 暗色 / 跟随系统切换。

## 5. 组件约定（`src/components/ui/`）

| 组件 | 用途 |
|---|---|
| `PageHeader` | 页面标题 + 副标题 + 右侧操作区的标准页头 |
| `GlassCard` | 标准卡片容器（细边 + 轻量阴影），页面主体区块统一用它 |
| `StatusPill` | 状态胶囊（消费语义色令牌，warning 态走 `--ud-warning-text`） |
| `PrimaryButton` | 品牌主色主按钮（每屏保持唯一主 CTA，勿多处堆叠） |
| `DisabledWithReason` | 禁用态包裹器：禁用 + Tooltip 说明原因（权限/门禁拦截场景必用） |
| `RelativeTime` | 相对时间显示（统一刷新节奏） |
| `StatCard` | 仪表盘统计卡 |
| `Reveal` | 进场动效容器 |

响应式约定：`1280px`–`1440px` 视口下侧边栏自适应紧凑宽度（`196px`），高密表格显式配置 `scroll={{ x: ... }}` 与列 `minWidth` / `ellipsis` + `Tooltip`，杜绝操作列挤压或孤行折行。

## 6. 日志、终端与代码编辑器

- **日志查看器（`LogViewer` / `BuildLogModal` / `PodLogsModal`）**：背景统一对齐 `terminal.background`（`#0D1117`），行号槽与 `<pre>` 无色差接缝，行号色值 `rgba(201, 209, 217, 0.58)`，关闭自动换行时支持横向平滑滚动，`PodLogsModal` 支持 `Esc` 快捷关闭。
- **Web 终端（`PodTerminalModal`）**：`new Terminal({ fontFamily: fontMono, ... })` 显式传入等宽字体栈。
- **Kustomize YAML 面板（`DeploymentTemplatePanel`）**：行号槽与 `TextArea` 统一 `14px` 上下内边距与 `20px` 固定行高，`white-space: pre` + 同步滚动容器保证长文件 1:1 行号对齐。

## 7. 命名与文件组织

- 组件文件 PascalCase；hooks `use*.ts`；工具函数收敛于 `src/utils/format.ts` 等共享模块（禁止跨组件重复定义 `formatSize` / `formatDuration`）。
- 测试与组件同目录：`<Component>.test.tsx`（Vitest + Testing Library）。
- 路由懒加载定义于 [src/App.tsx](src/App.tsx)，构建分包策略见 [vite.config.ts](vite.config.ts)（`react` / `antd` / `antd-rc` / `antd-icons` / `echarts` / `xterm` / `vendor`）。

## 8. 测试已知坑（新写测试必读）

- Vitest 必须在 `frontend/` 目录下运行（`npm test`）。
- jsdom 无 matchMedia：stub 时**必须放行 `lg` 断点**（AntD Grid 响应式列依赖），否则表格列渲染测试误空。
- AntD Modal `destroyOnClose` 已弃用，统一使用 `destroyOnHidden`。
- `tsc -b` 有增量缓存漏报史，校验时使用 `npx tsc -b --noEmit`（存疑时加 `--force`）。

## 9. 覆盖率门禁

`vite.config.ts` 启用 `coverage-v8`，当前强制门禁阈值：**statements ≥ 70% / branches ≥ 75% / functions ≥ 55% / lines ≥ 70%**（只升不降）；CI 与 `npm test -- --coverage` 自动校验。
