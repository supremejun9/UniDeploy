# 接管应用登记（第一阶段）

接管成功后自动登记到应用管理。登记失败保留接管成功状态，在任务明细显示登记错误，不重新执行集群接管。

## office-bpm 等历史成功任务

1. 构建并更新前后端。后端启用 DB_AUTO_MIGRATE 时会创建新字段；关闭时先执行 backend/migrations/0027_takeover_registration.sql。
2. 管理员打开已成功的接管任务详情。
3. 在 office-bpm 行点击“登记到应用管理”。已登记时只显示“查看应用”；未登记时显示“登记到应用管理”。
4. 跳转应用详情，检查 ArgoCD 应用 office-bpm-zh、项目 zh、命名空间 kr-local 及 GitOps 仓库路径。

接口：POST /api/v1/takeover/items/{itemID}/register，仅管理员且具备 applications:create 权限可调用。

补登记只 GET 现有 ArgoCD Application 并写平台数据库，不创建、同步或修改集群资源。验证纳管标签、源 Deployment、命名空间及 Chart/values 来源后，持久化绑定快照。

登记事务创建应用、原接管任务发起人的 owner 归属（用户仍存在时）并关联任务明细；重复调用复用相同绑定。同名普通应用或不同绑定返回冲突，不覆盖。软删除记录保持删除，使用新 ID 登记，不恢复旧成员关系。

## 范围与限制

- 本阶段每条应用记录只支持一个接管绑定。同名不同环境需人工处理，不能自动覆盖。
- GitOps 仓库与源码仓库分开存储；不会推断源码仓库、镜像仓库或伪造部署基线记录。
- 接管应用暂不支持普通应用编辑、部署或构建，前后端都限制相关入口。values 编辑已在下述第二阶段实现；镜像发布、部署基线/回滚仍需另行适配。
- 登记只证明现有 ArgoCD 对象与任务匹配，不代表应用永远 Healthy；详情中的绑定是登记快照。
- 接管回滚后保留平台登记并标记 rolled_back，不转为普通应用。
- 本次代码实现不自动执行历史数据补登记，也不重启服务。


## 后续实现记录（2026-09-24）

### 接管工作台与任务详情

- 环境、搜索、筛选、分页及页签按用户保存；唯一环境自动选择，近期扫描结果缓存并显示更新时间。
- 增加名称/镜像搜索、命名空间/状态/模板筛选、系统命名空间开关及历史任务入口。详见 [接管工作台](takeover-workbench.md)。
- 使用 namespace/name 选择资源；后端兼容唯一的旧名称，拒绝歧义及同批次跨命名空间的同名接管，避免 GitOps 文件路径冲突。
- 任务详情调整为标题/状态/操作、结果及元数据、等宽统计、应用明细四部分；不展示重复的应用名和环境副标题。
- 已登记行只显示“查看应用”，未登记的成功项向管理员显示“登记到应用管理”；不再显示“核对登记”。

### 接管与手动同步

接管时将应用的 Chart.yaml、values.yaml、meta.yaml 写入模板仓，并创建关闭 automated 同步的 ArgoCD Application。此时任务明细显示“已接管，未同步”，不调用 ArgoCD Sync。旧版已成功的任务继续显示已同步，不会补发 Sync。

具备 `deployments:create` 权限的用户可在任务详情逐项点击“同步”。确认框说明可能修改集群资源；确认后，后端复核 Application 绑定和仓库三件套，再调用一次 ArgoCD Sync。执行中显示“已接管，同步中”；本次操作成功且 Application 显示 Synced 后显示“已接管，已同步”。失败时保留接管状态，显示同步错误并允许重试。要求部署审批的环境暂不开放直接同步。

接口：POST `/api/v1/takeover/items/{itemID}/sync`。生产数据库关闭自动迁移时，发布后端前先执行 `backend/migrations/0028_takeover_manual_sync.sql`。前后端均需更新；不会自动重启服务，也不会对现有应用触发 Sync。

### 第二阶段：部署模板与 values 编辑

入口：应用管理 → office-bpm → 部署模板 → 编辑 values → 同步 GitLab。

已实现读取绑定仓库的原始 values、在线编辑、修改前后对照、提交说明和 GitLab commit 回执。保留原文与注释，不重新反推、不重建 Deployment，也不主动调用 ArgoCD Sync。ArgoCD 已开启自动同步时，提交仍可能触发部署。

权限、校验、失败恢复和 API 详见 [应用部署模板编辑](application-template-values.md)。目前仅支持 registered 接管绑定；未绑定/已回滚应用不开放编辑。要求部署审批的环境只读。

主要代码位置：

| 层次 | 文件与职责 |
| --- | --- |
| 前端入口 | frontend/src/pages/applications/ApplicationDetail.tsx：新增部署模板页签，更新接管提示 |
| 编辑组件 | frontend/src/pages/applications/DeploymentTemplatePanel.tsx：加载、编辑、确认、错误保留、提交结果 |
| 前端 API | frontend/src/api/applications.ts：values 读取和提交接口 |
| 后端接口 | backend/internal/handler/application_values.go：应用归属、管理权限、请求体限制 |
| 后端业务 | backend/internal/service/application_values.go：绑定解析、仓库凭据匹配、审批约束、YAML/Helm 校验、并发保护 |
| GitLab 客户端 | backend/internal/gitlab/client.go：读取 last_commit_id、分支查询、带文件版本的提交 |
| 接线 | backend/internal/router/router.go、backend/internal/service/application_service.go、backend/cmd/server/main.go：路由与仓库依赖注入 |

新增 GET/PUT /api/v1/applications/:id/template-values。PUT 接收 content、last_commit_id、message，返回 commit_id；仓库、分支和文件路径均由后端绑定决定。

### 验证与发布

- 部署模板组件 3 项测试通过：携带版本提交、失败保留输入、普通成员只读。
- 后端 service、gitlab 测试通过，handler/router/server 编译通过；新增 YAML 校验及提交内容/版本请求测试。
- 前端构建及新增组件 ESLint 检查通过。未向真实 GitLab 提交测试修改，未验证线上端到端提交流程。
- 本轮 values 功能不新增数据库字段；首次部署应用登记功能仍需前述 0027 迁移。
- 需发布新版前后端。没有重启服务，也没有更改现有 ArgoCD Application。

### 尚未实现的相关功能

- 同步审批流与 ArgoCD 健康状态的独立展示。
- 原始 YAML 保留接管模式、所有关联资源的完整差异校验。
- 在线编辑 Chart、持久化草稿、MR 提交模式及本入口的部署审批流。
- 源码仓库关联与接管应用的普通构建/部署流程。
