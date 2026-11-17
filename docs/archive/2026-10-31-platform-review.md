# 平台架构评审结论与决策记录（2026-10-31）

来源：后端架构 / 前端架构 / 部署运维三路全面扫描 + 深度参与者的交叉核对。
评审发现的问题按以下决策执行；本文件记录处置状态与不做项的理由，作为后续演进的基线。

## 已修复（commit 索引）

| 评估项 | 决策 | Commit |
|---|---|---|
| 制品存储目录 permission denied（Dockerfile 非 root / 无卷） | 修复：镜像预建属主 + compose 宿主目录 + k8s PVC | `8139c47f` |
| `.env.deploy-templates` 真实 GitLab PAT | 工作副本已置 placeholder；token 需运维在 GitLab 撤销重生成（外部操作） | 同上 |
| 流水线节点 password/private_key 明文落库 | 修复：JSONB 两键 AES-GCM 落库加密、executor 读取明文、reencrypt 纳入、历史明文惰性补密 | `d0df24ab` |
| K8s 生产迁移无执行器 | 修复：自研迁移执行器（版本表 + advisory lock + embed），`DB_MIGRATE_ENABLED` 启用 | `2ea2f15f` |
| platform_events/runs/部署记录无限增长 | 修复：retention 三类分批清理，保留期可配（0 关闭） | `2dc9342f` |
| SSE 未登录 401 循环 | 修复：登录态守卫 + 指数退避 + 登出断开 | `5e5ee6e0` |
| 审计路由表漂移 | 修复：补 takeover/webhook/编排等 45 处，删死条目 | `4b31d28c` |
| DAG 重放脱离 leader 生命周期（failover 双发） | 修复：重放绑定 leader 任期 ctx 并纳入失主排空，取消落 aborted | `51c318e9` |
| eventbus 串行订阅慢拖整批 | 修复：订阅者并行分发、逐条确认、panic 隔离 | `0e8440b9` |
| 多副本本地制品存储不一致 | 修复：S3 后端（MinIO 独立桶自动创建），`ARTIFACT_STORAGE_BACKEND=s3` 切换 | `eb4aaeb4` |
| 契约漂移无校验 | 修复：轻量门禁（model json tag ↔ 前端 types 键集合 + 权限键表比对），CI 自动执行 | `b87b5be9` |

## 决策：不做项及理由

### service 拆包（74 文件 18623 行 → 领域子包）：不做

- Go 单包内可见性使「拆包」没有编译隔离收益，只有心智收益；文件名已按领域清晰分区
- 搬迁成本：大量跨文件非导出标识符需导出/重构、testsupport 固件纠缠、git 历史断裂、与未来所有业务改动持续冲突
- 团队规模下收益接近零；若未来 service 跨 3 万行或出现真实编译耦合再评估

### 契约完整 codegen（swaggo → OpenAPI → openapi-typescript）：不做，以轻量门禁替代

- 前置是把几十个路由的 swaggo 注释补全成完整 spec（部分路由注释不全，直接生成会缺漏误报）
- 轻量门禁（`tests/integration/contract_drift_test.go`）已覆盖主要风险：字段漂移与权限键漂移在 CI 直接红
- 触发重评估的条件：类型漂移在门禁之外反复出现、或需要对外发布 API 文档

## 遗留 Minor（不阻塞，择机打磨）

- `openLastRun` 无记录提示分支已补测试；`extractNodeFromWarning` 已有直接单测（随 UX 打磨批次落地）
- `PipelineEditor.tsx`/`RunTimeline.tsx` 各 1 个既有 `react-refresh/only-export-components` warning（纯函数与组件同文件导出，功能无损）
- compose 形态：弱密码兜底（`${DB_PASSWORD:-change-me}`）、Redis AOF 无持久卷、无备份路径、无资源限制/日志轮转——compose 定位为本地/演示形态，生产走 K8s（备份/限制/告警已闭环）；若 compose 要长期跑生产再立项
- prometheus-compose 多副本静态抓取指标串扰（同上定位）
- `NodeLogDrawer.test` WebSocket stub 已改 beforeEach 注入 + afterEach unstub
- jsdom 不可观测的人工验证项：画布 MiniMap/双击居中动画、甘特条视觉、警告定位 fitView 效果

## 复检触发条件

- 出现新的跨副本一致性缺陷 → 重审 leader/election 与任务分发
- service 包增长显著或出现跨领域编译耦合 → 重开拆包评估
- 前后端任一侧做大规模字段重构 → 先跑 contract 门禁确认映射表覆盖
