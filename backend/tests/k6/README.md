# k6 压测脚本

针对 UniDeploy 后端 HTTP 接口的性能压测脚本，基于 [k6](https://k6.io/)。

## 前置条件

安装 k6：`brew install k6`（macOS）或参考[官方安装文档](https://k6.io/docs/get-started/installation/)。

## 脚本说明

| 脚本 | 场景 | 目标接口 | 说明 |
| --- | --- | --- | --- |
| `login.js` | K1 | `POST /api/v1/login` | 登录接口，ramping-vus 渐进加压 1→20→0，约 2 分钟 |
| `list.js` | K2 | `GET /api/v1/applications`、`GET /api/v1/deployments` | 带认证的应用/部署列表（含深分页场景），setup 登录一次取 Set-Cookie 会话凭证 |
| `deployment-poll.js` | K3 | `GET /api/v1/deployments/:id/status` | 部署状态轮询，VU 循环内 sleep 1s 模拟前端节奏，时长 3 分钟 |
| `sse.js` | K4 | `GET /api/v1/events/stream` | 高并发 SSE 长连接（R31 事件推送）：每迭代领 ws-ticket 建连后挂住到客户端超时，200 连接 45s |
| `ws-logs.js` | K5 | `GET /api/v1/pipeline-runs/:id/logs/ws` | WS 日志流（xterm 实时日志）：ticket 建连收 backlog 后服务端关闭；失败=未建连或零消息即断 |
| `pipeline-storm.js` | K6 | `POST /api/v1/pipelines/:id/build` | 流水线触发风暴：constant-arrival-rate 恒定到达率，统计受理成功/受理失败/系统错误计数 |
| `approval-takeover.js` | K7 | `GET /api/v1/deployments?status=pending_approval`、`GET /api/v1/takeover/tasks` | 审批待办+接管任务读混合峰；写路径需 `RUN_WRITE=1` 显式开启 |

通用性能阈值统一为：p95 延迟 < 500ms（K7 为 800ms）、HTTP 失败率 < 1%；SSE/WS 等长连接场景因客户端超时天然计入失败，改用自定义指标（连接失败数、建连耗时、挂住时长）判定。

## 数据基线（P2-11 造数）

`setup/seed-baseline.sql` 一次性灌入各场景所需的数据规模（全部 `k6_` 前缀标记，可重复执行，`reset-baseline.sql` 整体清除）：

| 规模 | 服务场景 |
| --- | --- |
| 用户 500（`k6_u0001`，密码 `K6Pass@123456`） | K1 账号维度限流 |
| 应用 1k（`k6-app-%`，带部署配置快照） | K2 列表/深分页 |
| deployment 记录 10w（全部终态 success） | K2 深分页 + K3 轮询 |
| artifacts 5w | 制品列表 |
| platform_events 50w（全部 dispatched） | 事件查询 |

**关键约定**：造数行全部处于终态（deployment=success、event=dispatched），避免触发后台 poller/分发循环污染压测；应用必须带 `deployment_config_snapshot`（非空即可）——列表接口对快照缺失的应用会同步拉取 Git，不可达仓库会拖到 10s 超时直接污染列表延迟。

用法（compose 形态）：

```bash
docker exec -i unideploy-postgres psql -U unideploy -d unideploy < backend/tests/k6/setup/seed-baseline.sql
docker exec -i unideploy-postgres psql -U unideploy -d unideploy < backend/tests/k6/setup/reset-baseline.sql
```

## 环境变量

| 变量 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `BASE_URL` | 否 | `http://localhost:8080` | 后端地址，指向测试环境时改为对应域名/内网 IP |
| `TEST_USERNAME` | 否 | `admin` | 压测登录账号（需已存在且密码正确） |
| `TEST_PASSWORD` | 否 | `admin123` | 压测登录密码 |
| `POLL_DEPLOYMENT_ID` | 否 | 自动取部署列表第一条 | `deployment-poll.js` 轮询的部署 ID（UUID） |
| `POLL_VUS` | 否 | `5` | `deployment-poll.js` 并发虚拟用户数 |
| `STORM_RATE` | 否 | `5` | `pipeline-storm.js` 每秒触发数（constant-arrival-rate） |
| `RUN_WRITE` | 否 | 关闭 | `approval-takeover.js` 是否执行写路径（审批/接管动作） |

## 运行方式

```bash
cd backend/tests/k6

# 登录压测
BASE_URL=http://test.example.com TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run login.js

# 列表接口压测
BASE_URL=http://test.example.com TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run list.js

# 部署状态轮询压测（3 分钟）
BASE_URL=http://test.example.com TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run deployment-poll.js

# SSE 长连接（200 连接挂 45s）
TEST_PASSWORD=<密码> k6 run sse.js

# WS 日志流
TEST_PASSWORD=<密码> k6 run ws-logs.js

# 流水线触发风暴
TEST_PASSWORD=<密码> STORM_RATE=5 k6 run pipeline-storm.js

# 审批+接管读混合
TEST_PASSWORD=<密码> k6 run approval-takeover.js
```

结果关注 `http_req_duration` 的 `p(95)`、`http_req_failed` 的 `rate`，以及 `THRESHOLDS` 一栏是否全部通过（`✓`）。基线数值见 `docs/K6_BASELINE.md`。

## 注意事项

- **不要对生产环境压测**。压测会显著增加后端与数据库负载，请在独立测试环境执行，并提前告知相关同事。
- `login.js` 压测的登录接口带有账号+IP 维度暴力破解防护限流：压测产生的失败登录会触发 429（计入失败率），压测前需评估服务端限流配置，或接受该场景下失败率阈值失真。
- 测试账号应使用真实存在的账号，否则登录全部失败导致阈值必炸。
