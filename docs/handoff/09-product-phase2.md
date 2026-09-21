# 任务包 09：P1 产品能力（R21+R22+R27+R31）

## 目标

四个 P1 产品项：个人 API Token、多级审批、平台事件总线、SSE 状态推送。

## 前置

任务包 07 完成（poller/CI 就绪）。R22 的审批链模型需先与人对齐下述默认设计再动工。

## 任务

### R27 事件总线（先做，R21/R22/R31 都依赖）

1. 泛化 outbox：新迁移 `002X_platform_events.sql` 建表 `platform_events(id, topic, aggregate_type, aggregate_id, payload JSONB, created_at)`；outbox 表保留给通知（通知变为订阅者之一）。
2. 新建 `backend/internal/eventbus/`：`Publish(ctx, topic, aggregateID, payload)`（与业务同事务写入 platform_events，参照 `outbox_repository.go` 的 ClaimPending SKIP LOCKED 模式实现分发循环）+ `Subscriber` 接口；内置 subscriber：通知（现有 notification 逻辑改挂）、审计增强（可选）、webhook 出站。
3. 出站 Webhook：`system_settings` 加配置（URL 列表+secret，HMAC-SHA256 签名头 `X-UniDeploy-Signature`，超时 5s，失败进 outbox 退避重试）。
4. 首批 topic：`deployment.created/succeeded/failed/rolled_back`、`approval.requested/approved/rejected/expired`、`pipeline.succeeded/failed`。在既有 service 的对应写路径调用 Publish（deployment_service 终态收敛处、approval_repository 事务内、pipeline finishRun）。
5. 指标：分发积压/失败复用 outbox 指标模式。

### R21 个人 API Token

1. 迁移：`api_tokens(id, user_id, name, token_hash, prefix, scopes JSONB, last_used_at, expires_at, created_at, deleted_at)`。
2. token 生成：`unid_` + 32 字节 random hex，仅创建响应返回一次；库存 SHA256；认证中间件支持 `Authorization: Bearer unid_...` 走 token 查表路径（绕过 JWT 的 token_version，但保留用户禁用检查）；scope 初始仅 `read`（全部 GET）与 `deploy`（POST /deployments、rollback、approval）两档。
3. 接口：`/api/v1/tokens` CRUD（登录用户管理自己的 token，无需新权限点）；限流中间件对 token 请求放宽（token 有 scope 限制，爆破无意义）。
4. 审计：token 创建/删除/使用（首次使用记一次即可防刷量）入审计库。
5. 前端：个人中心（现有改密入口处）加"API Token"卡片；`docs/` 加 API 调用示例（curl 查询部署状态）。

### R22 多级审批（默认设计，动工前确认）

1. 迁移：`approval_steps(id, approval_id, step_order, approver_user_ids JSONB, approver_roles JSONB, status, decided_by, decided_at, comment)`；`environments` 加 `approval_steps_config JSONB`（数组：[{order, roles/userIds, mode: any|all}]）；保留 `deployment_approvals` 作头表。
2. 流转：审批创建时按环境配置展开步骤链；当前步骤 any 模式一人通过即进下一步，all 模式全通过才进下一步；任一步 reject 即整体 rejected；过期逻辑不变（头表 expires_at 全链过期）。无配置的环境走现单级路径（向后兼容，旧数据不迁移）。
3. 通知：每步开始通知该步审批人（走 R27 事件总线 `approval.step_requested`）。
4. 前端：PendingApprovals 按步骤显示进度条（1/3 已通过样式）；环境设置页加审批链配置编辑器。
5. 集成测试：三级链 any/all 模式、中途 reject、链中过期、与并发 approve 的竞态（复用 approval_race_test 思路）。

### R31 SSE 状态推送

1. 后端：`GET /api/v1/events/stream`（text/event-stream，登录态，走既有 AuthWS 同款鉴权或 Cookie 均可）；订阅事件总线的 deployment/pipeline topic，按用户可见应用过滤（依赖任务包 01 归属模型）；心跳 15s；写超时与 ctx 取消清理；`unideploy_sse_clients` gauge。
2. 事件格式：`event: deployment.updated\ndata: {"id":"...","status":"success"}\n\n`。
3. 前端：新建 `frontend/src/api/sse.ts`（EventSource 封装+自动重连+页面隐藏不重连）；替换 9 处轮询为"SSE 推送 + 兜底 60s 轮询"：Dashboard.tsx:81、PipelinePanel.tsx:479、PodLogsDrawer.tsx:59、DeploymentConsole.tsx:128、PendingApprovals.tsx:217、DeploymentDetail.tsx:42/54/61、PodsPanel.tsx:54（行号为准，先重新定位）。Pod 日志类（PodLogsDrawer）保留拉取但随 SSE 触发刷新。
4. e2e：smoke.spec.ts 加一条"部署状态经 SSE 更新"用例（假后端推送）。

## 禁区

- 事件 payload 不含任何密钥字段。
- R22 不做会签加签/转办/撤回（明确砍掉）。
- SSE 不做跨副本广播（单 leader 发布+Redis Pub/Sub 留到任务包 08 落地后按需加，本包在多副本下的行为注释声明为"客户端可能收不到其他副本的推送，靠兜底轮询补偿"）。

## 验收标准

- 事件总线集成测试：部署成功→platform_events 有记录→webhook 订阅者收到带正确 HMAC 签名的 POST（httptest 接收）；
- token 集成测试：read scope 调 POST /deployments 得 403；禁用用户 token 即时 401；
- 审批链集成测试全过且旧单级审批既有测试不回归；
- 前端部署后 DeploymentConsole 无 2s/5s 轮询请求（网络面板断言或 vitest mock 断言），SSE 断线自动重连；
- `go test -race ./...` + 全部集成测试 + 前端 lint/vitest/build 全绿。
