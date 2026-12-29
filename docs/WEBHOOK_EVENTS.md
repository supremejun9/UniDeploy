# 出站 Webhook / 事件契约

> 面向订阅平台事件的外部应用方与集成开发。覆盖：事件类型与 payload、出站 Webhook 投递协议（HMAC 签名）、重试与重放语义、SSE 流格式。对应代码：`backend/internal/eventbus/`、`backend/internal/model/platform_event.go`、`backend/internal/service/pipeline_service.go`。个人 API Token 调 REST API 见 [api-token-example.md](api-token-example.md)。

## 1. 事件总线模型

- 业务写路径在**自身事务内**发布事件到 `platform_events` 表；分发循环（SKIP LOCKED，多副本安全）领取后投递给订阅者（[eventbus.go:1](../backend/internal/eventbus/eventbus.go#L1)）。
- 事件 payload **不含任何密钥字段**（kubeconfig/Token/密码等不外发）。
- 分发语义为 **at-least-once**：订阅方必须按事件 `id` 做幂等（慢订阅确认超 5 分钟会被停滞回收重新领取，[dispatcher.go:35-37](../backend/internal/eventbus/dispatcher.go#L35)）。
- 每条事件对所有订阅者并行投递，单订阅者内保序；订阅者之间互不拖慢（[dispatcher.go:33-34](../backend/internal/eventbus/dispatcher.go#L33)）。

## 2. 事件类型清单（topic）

定义于 [platform_event.go:10-38](../backend/internal/model/platform_event.go#L10)：

| Topic | 触发时机 | aggregate_type | 关键 payload 字段 |
|---|---|---|---|
| `deployment.created` | 部署受理（含回滚记录） | `deployment` | 见 §2.1 |
| `deployment.started` | 部署进入实际执行（`started_at` 落库，开始向 GitOps/ArgoCD 下发） | `deployment` | 同上（status=running） |
| `deployment.succeeded` | 目标镜像 live 收敛成功 | `deployment` | 同上（status=success） |
| `deployment.failed` | Degraded / pollTimeout / 孤儿收敛失败 | `deployment` | 同上（status=failed） |
| `deployment.rolled_back` | 回滚记录受理 | `deployment` | 同上（含 `rollback_from`） |
| `deployment.synced` | 手动触发同步（重发 ArgoCD sync，独立主题用于多副本下唤醒 leader 轮询，绕开 `created` 一次性去重） | `deployment` | 同上 |
| `approval.requested` | 部署审批单或 DAG 审批节点创建（与受理同事务，S4 统一推送到「待审批」中心与侧栏角标） | `approval` | 审批单信息 |
| `approval.approved` / `approval.rejected` / `approval.expired` | 审批结果（含部署审批与 DAG 审批节点） | `approval` | 审批单信息 |
| `approval.step_requested` | 多级审批链每步开始，通知该步审批人 | `approval` | 审批单信息 |
| `pipeline.succeeded` / `pipeline.failed` / `pipeline.aborted` | 构建运行终态；DAG 每次执行的终态与事件同事务提交，取消发 `pipeline.aborted`。同一运行手动重试后仍会产生新事件，消费方按事件 ID 去重。 | `pipeline` | `run_id` / `application_id` / `status` |
| `pipeline.node_status` | DAG 节点状态变更（落表广播，画布离线补偿） | `pipeline` | `run_id` / `node_run_id` / `status` / `application_id`（[pipeline_sink.go:23-45](../backend/internal/eventbus/pipeline_sink.go#L23)） |
| `pipeline.node_log` | DAG 节点日志增量——**仅 SSE 直推，不落表、不进 Webhook**（高频低价值） | — | `run_id` / `node_run_id` / `content` / `application_id`（[pipeline_sink.go:48-65](../backend/internal/eventbus/pipeline_sink.go#L48)） |
| `takeover.graduated` | 历史 v1 兼容事件主题（v2.0 存量导入直接采用原生 `envs/<env>/<app>/` Kustomize 结构，无需毕业转换，正常不再触发） | `takeover` | `application_id` / `application_name` / `environment_id` / `namespace` / `argocd_application` / `graduated_at` |
| `takeover.graduation_blocked` | 历史 v1 兼容事件主题（同上，仅保留协议枚举向后兼容） | `deployment` | `deployment_id` / `application_id` / `environment_id` / `image_tag` / `reason` |

### 2.1 部署事件 payload 结构

统一由 `publishDeploymentEvent` 构造（[deployment_service.go:286](../backend/internal/service/deployment_service.go#L286)）：

```json
{
  "deployment_id":   "<uuid>",
  "application_id":  "<uuid>",
  "environment_id":  "<uuid>",
  "application_name": "demo",
  "environment_name": "prod",
  "image_tag":       "v1.2.3",
  "operator":        "<用户名>",
  "status":          "running | success | failed | pending_approval | ...",
  "namespace":       "<目标 ns>",
  "rollback_from":   "<uuid，仅回滚记录携带>"
}
```

## 3. 出站 Webhook 协议

### 3.1 订阅配置

- 配置入口：系统设置 → Webhook（system_settings key `platform_webhooks`），结构 [system_setting.go:46-51](../backend/internal/model/system_setting.go#L46)：

```json
{ "enabled": true, "urls": ["https://your.app/hook"], "secret": "<AES-GCM 加密落库>" }
```

- secret 加密落库、接口不回显（只回 `secret_set` 标记）；**每次投递前实时读库**，配置变更即时生效（[webhook.go:47-55](../backend/internal/eventbus/webhook.go#L47)）。
- 目标 URL 经 `netguard` 三段校验：默认拒绝内网、回环、云元数据、CGNAT、DNS rebinding（[webhook.go:92-95](../backend/internal/eventbus/webhook.go#L92)）；**确需投递到内网接收端时**，由平台管理员在后端环境变量配置 `OUTBOUND_WEBHOOK_ALLOWLIST`（逗号分隔 CIDR/IP/精确主机名，如 `10.20.0.0/16,hook.corp.example.com`）按最小范围白名单放行（链路本地与云元数据仍恒拒绝）。

### 3.2 请求格式与签名

每次事件 POST 一个 JSON（Content-Type: application/json，[webhook.go:100-101](../backend/internal/eventbus/webhook.go#L100)）：

```json
{
  "id": "<事件 uuid>",
  "topic": "deployment.succeeded",
  "aggregate_type": "deployment",
  "aggregate_id": "<uuid>",
  "payload": { ...见 §2.1 },
  "timestamp": "2026-11-16T08:00:00Z"
}
```

- 签名头：`X-UniDeploy-Signature: sha256=<hex>`（[webhook.go:22-24,101,113-120](../backend/internal/eventbus/webhook.go#L101)）。
- 算法：`hex(HMAC-SHA256(secret, 原始请求体))`——签名只覆盖 body，**不含时间戳与头**；未配置 secret 时不带签名头（接受方应校验签名存在性）。
- 超时 5s；非 2xx 响应视为失败（[webhook.go:22,107-109](../backend/internal/eventbus/webhook.go#L107)）。

### 3.3 订阅方验签示例（Python）

```python
import hmac, hashlib

def verify(secret: str, body: bytes, header: str) -> bool:
    if not header.startswith("sha256="):
        return False
    expect = hmac.new(secret.encode(), body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expect, header.removeprefix("sha256="))
```

### 3.4 重试语义

- 失败退避：1m → 5m → 15m → 30m，最多 **5 次**尝试后置终态 `failed` 不再重试（[platform_event_repository.go:195-219](../backend/internal/repository/platform_event_repository.go#L195)）。
- 终态 failed 与积压有指标与告警：`unideploy_platform_events_pending` / `..._oldest_pending_age_seconds` / `..._dispatch_failures_total`，规则见 `deploy/prometheus/alerts.yml`。
- 任一 URL 失败只重试整条事件（多 URL 列表为尽力而为；首个错误返回触发退避，[webhook.go:71-79](../backend/internal/eventbus/webhook.go#L71)）。

### 3.5 幂等与去重（订阅方义务）

- 事件 `id` 为唯一键：订阅方按 `id` 去重（Redis/DB 存最近 N 条即可）。
- 入站方向的**重放防护**是平台自身收 Webhook 时的语义（`ReplayGuard`：按 `X-GitHub-Delivery` / `X-Gitlab-Event-UUID` / `X-UniDeploy-Delivery` 投递 ID 24h TTL 一次性消费）——那是平台作为接收方，与出站投递无关，不要混淆。

## 4. SSE 实时流

- 端点：`GET /api/v1/events/stream`；浏览器 EventSource 不能带自定义头，认证走 60s 一次性票据 `GET /api/v1/ws-ticket` 换取 ticket 查询参数（[sse_handler.go:130](../backend/internal/handler/sse_handler.go#L130)）；票据一次性消费、过期即 401。
- 按应用可见性过滤（RBAC 应用成员归属）；**S4 统一审批实时推送**：部署审批与 DAG 审批节点的 `approval.*` 事件均通过同一 SSE 流推送，前端据此秒级刷新左侧「待审批」角标与待审批列表。事件格式：`id: <事件ID>` + `event: <topic>` + `data: <json>`（[sse_handler.go:227](../backend/internal/handler/sse_handler.go#L227)）。
- 断线重连携带 `Last-Event-ID`（或 query 参数）可重放窗口内事件（[sse_handler.go:190](../backend/internal/handler/sse_handler.go#L190)）；`pipeline.node_log` 直推不落表，断线窗口内的日志增量**不补发**（历史回看走 `GET /pipeline-runs/:id/logs` 的 log_snapshot）。
- 客户端消费过慢时事件被丢弃（指标 `unideploy_sse_events_dropped_total`），由前端兜底轮询补偿——自研 SSE 客户端应做同样兜底。

## 5. 通知渠道（钉钉/飞书/企业微信）

业务事件与后台巡检经 `notification_bridge` / 巡检服务写入 `notification_outbox` 表（`0085` 已将聚合键列 `deployment_id` 拓宽为 `VARCHAR(255)`），支持投递带 `external_url` 深链按钮的钉钉/飞书/企业微信卡片消息（覆盖 `approval_request`、`approval_result`、`deployment_status`、`pipeline_approval_request`、`drift_bypass` 旁路漂移归因、`post_deploy_watch` 发版后 5 分钟稳定观察窗异常重启/OOM 告警、`credential_expiry` 基础设施凭证 7 天到期预警）。这是"平台→人"通道，语义与出站 Webhook 独立；配置与一键测试发送见「系统设置 → 通知」。

## 6. 快速自检清单（接入应用方）

1. 在系统设置配置 Webhook URL 与 secret（先配一个测试接收端；内网地址先确认已加入 `OUTBOUND_WEBHOOK_ALLOWLIST`）。
2. 触发一次免审批部署 → 依次收到 `deployment.created` → `deployment.started` → `deployment.succeeded`（或 `deployment.failed`）三条事件，验签全部通过；如触发手动同步另收到 `deployment.synced`。
3. 订阅端实现：验签 + 按 `id` 幂等 + 非 2xx/超时容忍重试（退避最长 30m×5）。
4. 需要实时 UI 级日志流或审批角标更新的用 SSE；只要终态自动化的用 Webhook 即可。
