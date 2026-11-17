# 个人 API Token 调用示例（R21）

个人 API Token 用于在 CI 脚本、命令行等非交互场景调用平台 API，替代登录会话。
明文 Token 仅在创建成功时返回一次，平台只保存 SHA256 哈希；遗失后只能删除重建。

## 认证方式

所有请求携带 HTTP 头：

```
Authorization: Bearer unid_<64位hex>
```

Token 以 `unid_` 前缀识别，与 JWT 登录凭证互不影响；改密不影响已签发的 API Token（独立吊销语义：删除即失效）。

## 管理自己的 Token

管理接口同样用登录会话（浏览器 Cookie）调用；也可以用 `read` scope 的 API Token 查询列表。

### 1. 创建 Token

```bash
curl -X POST 'https://<your-host>/api/v1/tokens' \
  -H 'Content-Type: application/json' \
  --cookie 'unideploy_token=<你的会话Cookie>' \
  -d '{
    "name": "CI 流水线",
    "scopes": ["read", "deploy"]
  }'
```

请求字段：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `name` | string | 必填，最长 100 字符 |
| `scopes` | string[] | 必填，`read` / `deploy` 至少一个，自动去重 |
| `expires_at` | string | 可选，RFC3339（如 `2026-12-31T00:00:00Z`），缺省=永不过期 |

响应（201）：**`data.secret` 仅此一次返回，请立即保存**。

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "token": {
      "id": "9f1c...",
      "name": "CI 流水线",
      "prefix": "unid_abcdef12",
      "scopes": ["read", "deploy"],
      "last_used_at": null,
      "expires_at": null,
      "created_at": "2026-09-20T12:00:00Z",
      "updated_at": "2026-09-20T12:00:00Z"
    },
    "secret": "unid_3fa9c2...共64位hex"
  },
  "timestamp": "2026-09-20T12:00:00Z"
}
```

### 2. 查询列表

```bash
curl 'https://<your-host>/api/v1/tokens' \
  --cookie 'unideploy_token=<你的会话Cookie>'
```

返回当前用户自己的 Token 列表（`data` 为数组），不含明文与哈希，仅含
`id` / `name` / `prefix` / `scopes` / `last_used_at` / `expires_at` / `created_at` / `updated_at`。

### 3. 删除 Token（吊销）

```bash
curl -X DELETE 'https://<your-host>/api/v1/tokens/<token_id>' \
  --cookie 'unideploy_token=<你的会话Cookie>'
```

删除即吊销：**该 Token 之后的所有调用立即返回 401**。

## scope 权限边界

| scope | 允许的操作 |
| --- | --- |
| `read` | 业务只读 GET 接口（查询应用、环境、部署状态、制品、流水线等）。**管理面/合规面 GET 除外**（见下） |
| `deploy` | `POST /api/v1/deployments`（发起部署）、`POST /api/v1/deployments/{id}/rollback`（回滚）、`POST /api/v1/deployments/{id}/approval/approve`、`POST /api/v1/deployments/{id}/approval/reject`（审批） |

约束：

- 其余写操作（PUT/DELETE 及其他 POST）对 API Token 一律 **403**（最小权限默认拒绝），包括 Token 管理接口本身。
- **管理面/合规面 GET 对 API Token 一律 403**（P0-B 5.1 收敛）：`/users`、`/roles`、`/settings`、`/audit-logs`、`/credentials`、`/tokens`——API Token 面向自动化集成，用户/审计/凭证/系统设置属管理面，请经浏览器登录会话操作。
- scope 是角色权限之外的第二道门：Token 使用者的账号角色权限仍正常生效（角色无权限的操作依然拒绝）。

## 过期与吊销行为

- **过期**：到达 `expires_at` 后认证直接失败，返回 401。
- **吊销**：删除 Token 即失效，之后调用返回 401；失效原因不区分（无效/过期/吊销统一报 "Token 无效或已过期"，防枚举）。
- **用户状态**：账号被禁用或删除后，其所有 API Token 即时失效。
- 每次成功调用会异步更新 `last_used_at`（首次使用写审计日志）。

## 用 Token 调用平台 API

### 查询部署状态（需要 `read` scope）

```bash
# 部署列表（可带 status 等过滤参数）
curl 'https://<your-host>/api/v1/deployments?status=running&page=1&page_size=20' \
  -H 'Authorization: Bearer unid_<你的Token>'

# 单条部署详情
curl 'https://<your-host>/api/v1/deployments/<deployment_id>' \
  -H 'Authorization: Bearer unid_<你的Token>'
```

### 发起部署（需要 `deploy` scope）

```bash
curl -X POST 'https://<your-host>/api/v1/deployments' \
  -H 'Authorization: Bearer unid_<你的Token>' \
  -H 'Content-Type: application/json' \
  -d '{
    "application_id": "app-uuid",
    "environment_id": "env-uuid",
    "image_tag": "v1.2.3",
    "description": "CI 自动发版"
  }'
```

### 回滚（需要 `deploy` scope）

```bash
curl -X POST 'https://<your-host>/api/v1/deployments/<deployment_id>/rollback' \
  -H 'Authorization: Bearer unid_<你的Token>' \
  -H 'Content-Type: application/json' \
  -d '{ "reason": "线上异常回滚" }'
```

### scope 不足示例

只有 `read` scope 的 Token 发起部署会返回 403：

```json
{
  "code": 40301,
  "message": "当前 Token scope 不足以执行该操作"
}
```

### Token 失效示例

```json
{
  "code": 40101,
  "message": "Token 无效或已过期"
}
```
