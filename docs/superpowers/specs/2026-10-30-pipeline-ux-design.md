# 流水线模块体验与设计提升 — 设计文档

日期：2026-10-30
范围：仅前端（后端零改动），流水线模块（编辑器画布、运行观测、端到端流程、视觉统一）
推进方式：底座先行 + 四批次，每批独立可验证、可回滚

## 背景

DAG 流水线功能（编排引擎、画布编辑器、运行视图）已交付并完成评审修复。本设计在其上做体验深耕：
- 项目已有全局设计 token 体系 `src/theme/tokens.ts` 与 `AntdTheme.tsx` 封装，底座批基于其扩展
- 流水线模块现状：`editor/`（PipelineEditor 364 行等 6 组件）、`view/`（PipelineRunView 333 行等 5 组件）、`dagMeta.ts`
- 已有能力：LR 横向布局、undo/redo、dirty 拦截、SSE 实时推送、取消/重试 API、保存 warnings

## 第 1 批：视觉底座（状态 token 与卡片规范）

**目标**：状态色与节点卡片样式收敛为单一来源，供后续三批共用。纯视觉，无行为变化。

- `src/theme/tokens.ts` 新增 `pipelineStatus` 组：`running / success / failed / aborted / pending / skipped / approval` 七态的主色 + 浅背景色（浅色玻璃观感下可读），收敛现有散落的 antd Tag color 与 dagMeta 硬编码 hex；~~提供 light/dark 两套值，跟随 AntdTheme 机制~~ **实现偏差（终审记录）：项目为纯浅色体系（AntdTheme 无 dark 分支），dark 两套值按 YAGNI 砍除；落单套浅色值，五态由 colors 语义色 + hexToRgba 派生**
- `dagMeta.ts` 节点类型色改为引用 token
- `StatusTag.tsx`（全局组件）与 DAG 运行态色统一映射，消除同一状态两套色值
- 节点卡片规范：`CanvasNode / StageNode / RunNode` 统一圆角、内边距、图标徽标尺寸、边框规则（默认灰 → 悬停主色 → 选中加粗），抽共享样式对象

涉及文件约 6 个 + 测试。

## 第 2 批：编辑器画布手感

**目标**：大图可导航、操作可发现、连线更容错。

- 启用 xyflow 内置 `MiniMap`（右下角，节点色映射状态色）与 `Controls` 缩放按钮组；双击画布空白居中该区域
- `snapToGrid` + 16px 网格吸附
- 连线容错：提高 `connectionRadius`；拖线中目标手柄高亮、无效目标红色反馈
- 工具栏加「自动整理」按钮：调既有 dagre 布局重排全图
- 新增 `ShortcutsModal.tsx`：`?` 键或工具栏按钮弹出快捷键速查（撤销/重做、删除、框选、删线、自动整理），替换画布底部一行小字说明

砍掉（YAGNI）：双击空白加节点（已有面板拖拽）、自定义对齐参考线（snapGrid 已覆盖）。

## 第 3 批：运行观测体验

**目标**：失败一眼定位、进度一眼可读、日志顺手可查。

- 新增 `RunTimeline.tsx` 甘特时间线：运行视图顶部状态条下，节点按 `started_at→finished_at` 画横条、按 DAG 层级分行；失败红条、pending 灰条；hover tooltip（节点名/耗时/状态），点击定位画布节点
- 顶部状态条补 `已完成 n/m` 计数与总耗时实时跳动（SSE 驱动）
- 失败联动：点击失败节点（画布或甘特条）打开日志抽屉并滚动到底部错误区；失败节点卡片加「查看日志」快捷角标
- `NodeLogDrawer.tsx` 增强：关键字搜索高亮、自动跟随滚动开关（运行中默认开）、行号

砍掉（YAGNI）：按日志级别染色（后端无结构化级别）、日志导出下载。

## 第 4 批：端到端流程

**目标**：压缩「创建→编排→触发→看结果→重试」链路的步数与迷路感。

- 空态引导：空画布居中 EmptyState（「从左侧面板拖入第一个节点」）；流水线列表空态引导创建
- 保存反馈闭环：保存后 `n 条警告` 聚合为可点击提示，点击逐条定位到对应节点（选中 + 画布居中）
- 页面互通：运行页加「查看编排」入口；编辑页加「查看最近运行」；保存成功 toast 提供「立即触发」快捷动作
- failed/aborted 运行页顶部提示条内嵌「重试」按钮（复用已有 API）

## 测试策略

- 延续 vitest + RTL 组件测试模式；可测纯逻辑（甘特条坐标计算、快捷键清单、警告定位跳转）抽纯函数
- 每批结束跑 `npx vitest run src/components/pipeline` + `npx tsc --noEmit`
- 第 1 批另跑全量前端 vitest（StatusTag 全局收敛回归）

## 约束

- 后端零改动；所有数据字段（started_at/finished_at/status 等）均来自现有 SSE/轮询返回
- 每批交付后独立验收；后续三批依赖第 1 批 token，批次间不反向依赖
