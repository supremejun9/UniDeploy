# 任务包 01：应用成员归属模型（R01，修复横向越权 Blocker）

## 目标

当前权限是全局功能级 RBAC（24 个权限点，`backend/internal/model/role.go:75-82`），任何 developer 可查看/部署/回滚/开终端操作任意他人的应用。本任务引入"应用成员"归属模型，实现资源级隔离。

## 现状证据（只读参考，不要照抄行号，先重新定位）

- 路由仅校验全局权限键：`backend/internal/router/router.go:182-192,259-282`
- `appScopedEnv` 只校验 namespace==应用名，不校验用户归属：`backend/internal/service/pod_service.go:195-207`
- 应用 List 全量返回：`backend/internal/service/application_service.go:161-163`

## 任务

1. 新迁移 `backend/migrations/0020_application_members.sql`：建表 `application_members(id, application_id, user_id, role, created_at, updated_at, deleted_at)`，唯一索引 `(application_id, user_id)`；`role` 仅 `owner/member` 两值；应用创建者自动写 owner。
2. 新模型与 repository：`application_member.go` + `application_member_repository.go`（含 `IsMember(appID, userID)`、`ListByUser`、`Add/Remove`，全部过滤软删）。
3. 权限判定增强：
   - `admin`（内置）绕过归属检查；
   - `applications:view`：非 admin 只能看到自己参与的应用（List 加 JOIN 过滤，Get/Update/Delete/镜像/流水线/Pod 系列接口先查归属，无归属返回 404 不泄露存在性）；
   - `deployments:create/rollback`、pod 日志/exec：同上要求归属；
   - LDAP/OAuth 自动开通的用户默认不是任何应用成员。
4. 前端：应用列表只显示有归属的应用（admin 显示全部）；应用详情加"成员管理"卡片（仅 owner 与 admin 可增删成员）；`frontend/src/auth/permissions.ts` 权限点不变。
5. 权限缓存兼容：`permission_service.go` 的 60s 缓存不含归属判断，归属查询不得引入应用级缓存导致成员变更延迟超过 60s（直接查库即可，数据量小）。

## 禁区

- 不改 roles/permissions 表结构与 24 个权限点定义。
- 不引入 Casbin/OPA。
- 全局 Pod 接口（`/pods/:ns/:name/*`）行为不变（那由 pods:logs/exec 权限管控）。

## 验收标准

新增 `backend/tests/integration/application_member_test.go`：
- developer A 无法 Get/List 出 developer B 的应用（404），创建者可操作自己的应用；
- 非成员调用 `/applications/:id/pods/:ns/:name/logs`、pipeline、deployments 返回 404；
- admin 全通；
- 成员变更即时生效（下一请求生效，无 60s 延迟）。
既有全部集成测试保持通过（注意：既有测试创建应用后操作它，需确认创建者自动成为 owner 后仍通过）。
