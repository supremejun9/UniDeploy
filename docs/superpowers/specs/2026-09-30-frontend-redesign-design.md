# UniDeploy 前端全量视觉升级设计（B · 浅色玻璃）

日期：2026-09-30
状态：已确认（用户逐节确认）

## 1. 背景与目标

当前前端为 antd 5 默认蓝白主题（ConfigProvider 仅配置 zhCN locale，零 token 定制），全局仅 3 个零散 CSS 文件，视觉无辨识度。

目标：在保留全部业务功能、路由结构、权限逻辑、API 层的前提下，对前端 13+ 页面做全量逐页视觉重设计，风格为「浅色玻璃」（Light Glassmorphism，Linear/Stripe 气质）：淡蓝紫渐变基底 + 毛玻璃卡片 + indigo/violet 渐变主色 + 柔光阴影 + 全量富动效。

## 2. 已确认的关键决策

| 决策项 | 结论 |
|---|---|
| 风格方向 | B · 浅色玻璃（三选一对比后用户选定） |
| 改造范围 | 全量逐页重设计（非仅换肤） |
| 技术路线 | antd 5 token 深度定制 + 自定义壳组件（否决 Tailwind/shadcn 重写） |
| 主题模式 | 仅浅色，不做暗色切换 |
| 登录页构图 | 方案一 · 左右分栏（左品牌叙事 + 右玻璃表单卡） |
| 动效程度 | 全量富动效（含仪表盘数据动效） |
| 动效实现 | CSS keyframes + 自研轻量 hooks，不引入 framer-motion |

## 3. 设计体系（Design Tokens）

### 3.1 色彩

- 主色：`#6366F1`（indigo）→ `#8B5CF6`（violet）渐变。用于主按钮、激活态、品牌元素。
- 点缀色：`#22D3EE`（cyan），仅作为渐变第二色与链接 hover，不单独成块。
- 页面基底：`linear-gradient(135deg, #EEF2FF 0%, #E0F2FE 55%, #F5F3FF 100%)`，叠加 2~3 个固定光斑（indigo/cyan/fuchsia，8~14% 透明度）。全站统一一张背景皮肤。
- 文字：主 `#0F172A` / 次 `#475569` / 弱 `#94A3B8`。
- 状态语义色（统一 pill 形态：12% 透明度底 + 深色字 + 可选 1px 同色描边）：
  - 成功 `#10B981`、进行中 `#6366F1`、警告 `#F59E0B`、失败 `#EF4444`
  - 中性/已取消 `#64748B`（灰，用于已取消、已停用等无风险终态）。

### 3.2 玻璃卡片（全站容器规范）

- 背景 `rgba(255,255,255,.65)` + `backdrop-blur(12px)`
- 描边 `1px solid rgba(255,255,255,.85)`
- 投影 `0 8px 32px rgba(79,70,229,.08)`
- 圆角 14px（antd Card/Modal/Drawer 通过 token 对齐）

antd 的 Card、Table、Modal、Drawer、Form 控件全部通过 ConfigProvider token + 收敛在 `theme/` 内的全局 className 覆盖为该形态；业务代码不感知。

### 3.3 字体

- 界面：系统栈（`-apple-system, 'PingFang SC', 'Inter', sans-serif`）。
- 数字与标识（部署 ID、版本号、耗时、镜像 tag、统计数值）：等宽字体栈 `'JetBrains Mono', 'SF Mono', Consolas, monospace` + `font-variant-numeric: tabular-nums`。数据密集工具专业感的主要来源。

### 3.4 动效规范

- 缓动曲线统一 `cubic-bezier(0.22, 1, 0.36, 1)`。
- 时长 token：fast 150ms / base 250ms / slow 400ms。
- 基础层：页面切换淡入 + 上移 8px；卡片 hover 浮起 2px + 阴影加深；按钮涟漪（antd 内置）。
- 富动效层：
  - 仪表盘统计数字滚动增长（useCountUp）；
  - 图表与列表入场 stagger 编排（每项延迟 60ms，IntersectionObserver 触发）；
  - 部署「进行中」状态 pill 流光；进度条流光；
  - 背景光斑呼吸动效（仅登录页与仪表盘）。
- 全部动效响应 `prefers-reduced-motion: reduce` 自动降级为无动画（媒体查询 + hooks 内 matchMedia 双保险）。

## 4. 布局壳

- **Sider**：玻璃化（半透白 + blur + 右侧 1px 细描边）；顶部品牌区为渐变圆角方块「U」+ UniDeploy 字标（与登录页同款）；菜单激活态为 indigo 10% 圆角底 + 图标文字着色 + 左缘 3px 渐变指示条；保留现有 breakpoint 自动收起，新增宽屏手动折叠（64px 图标栏），折叠偏好存 localStorage。
- **Header**：玻璃细条；左侧显示当前页面标题（跟随路由）；右侧维持现有用户下拉（修改密码 / API Token / 退出），头像加 1px 渐变描边；不新增功能入口。
- **内容区**：统一 PageHeader 模式（标题 + 一句副标题 + 右侧主操作渐变按钮）；表格页统一玻璃卡包裹 + 表头浅色底 + 行 hover 浮色 + 分页器右下。
- **登录页**：左右分栏——左侧品牌叙事（slogan「让每一次发布优雅且可控」、特性 chips：灰度发布/一键回滚/DORA、光斑呼吸动效、版权行），右侧玻璃表单卡（账号密码 + 企业 SSO/Keycloak 入口）；移动端退化为单栏居中卡。

## 5. 页面清单与分期

| 期 | 内容 | 说明 |
|---|---|---|
| P0 | 设计体系基座 + 布局壳 + 通用壳组件 | tokens.ts / AntdTheme.tsx / motion.css / hooks.ts；GlassCard、PageHeader、StatusPill、StatCard、GradientButton；Sider/Header 改造。其余各期的地基 |
| P1 | 登录页 + 404 页 | 独立页面，第一印象 |
| P2 | 仪表盘 | 富动效主场：数字滚动、图表入场编排、状态流光、光斑呼吸 |
| P3 | 部署控制台 + 部署历史 + 待审批 | 核心业务流，状态语义色重头戏 |
| P4 | 应用管理 + 环境管理 | 列表 CRUD 形态 |
| P5 | 构建记录 + 制品管理 + 流水线控制台 | 流水线侧三页 |
| P6 | 系统设置（含接管 tab） | 多 tab 单页 |
| P7 | 收尾 | 响应式核查、prefers-reduced-motion 验证、旧样式收编与清理 |

每期完成后即可在真实页面验收，随时可中断。

## 6. 工程结构

新增目录（不改动现有业务代码结构）：

```
frontend/src/
  theme/
    tokens.ts        # 色板/圆角/阴影/动效时长唯一取色处
    AntdTheme.tsx    # ConfigProvider 封装（全局 token + 组件级 token）
    motion.css       # keyframes + 玻璃/渐变工具类
    hooks.ts         # useReveal / useCountUp（页面切换淡入由 motion.css 的 .ud-page-enter + 路由 key 实现，无需独立 hook）
  components/ui/
    GlassCard.tsx  PageHeader.tsx  StatusPill.tsx
    StatCard.tsx   GradientButton.tsx
```

- antd 定制策略：能用 token 的全走 token（主色、圆角、控件高度、Table 头部、Menu 激活态）；深度样式（玻璃 Card、pill 徽标、流光）用全局 className 覆盖，选择器全部收敛在 `theme/` 内。
- 现有 3 个散落 CSS（`index.css`、`pods-panel.css`、`takeover.css`）在对应期收编进 token 体系；P7 清理存量内联 style 中与主题冲突的颜色硬编码（只动视觉，不动逻辑）。

## 7. 兼容性与风险

- **零改动边界**：业务逻辑、API 层（`src/api/`）、路由结构（`src/router/`）、权限判断（`src/auth/`）、状态管理（`src/stores/`）不改动。
- **测试影响**：现有 vitest 组件测试断言逻辑与文本，antd 换肤不破坏；`components/ui/` 新增组件带 vitest 测试。每期门禁：`npm run lint && npm test && npm run build` 全绿。
- **性能**：backdrop-blur 在低端设备有合成开销，玻璃层仅用于卡片与壳，不给表格行/列表项加 blur；动效只用 transform/opacity（合成层属性），不触发重排。
- **包体积**：不新增运行时依赖（无 framer-motion），动效自研 hooks + CSS。

## 8. 验收方式

1. 每期：门禁命令全绿 + 用户在 `npm run dev` 真实页面过目确认。
2. 浏览器 mockup 仅用于方向决策（已在设计阶段完成），逐页效果直接看真实实现，不满意当场调整。
3. P7 全量验证：主流分辨率（1280/1440/1920 宽屏、768 平板）布局核查；`prefers-reduced-motion` 降级路径验证；localStorage 折叠偏好持久化验证。
