# k6 压测脚本

针对 UniDeploy 后端 HTTP 接口的性能压测脚本，基于 [k6](https://k6.io/)。

## 前置条件

安装 k6：`brew install k6`（macOS）或参考[官方安装文档](https://k6.io/docs/get-started/installation/)。

## 脚本说明

| 脚本 | 目标接口 | 说明 |
| --- | --- | --- |
| `login.js` | `POST /api/v1/login` | 登录接口，ramping-vus 渐进加压 1→20→0，约 2 分钟 |
| `list.js` | `GET /api/v1/applications`、`GET /api/v1/deployments` | 带认证的应用/部署列表，setup 登录一次取 Set-Cookie 会话凭证 |
| `deployment-poll.js` | `GET /api/v1/deployments/:id/status` | 部署状态轮询，VU 循环内 sleep 1s 模拟前端节奏，时长 3 分钟 |

三个脚本的性能阈值统一为：p95 延迟 < 500ms、HTTP 失败率 < 1%。

## 环境变量

| 变量 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `BASE_URL` | 否 | `http://localhost:8080` | 后端地址，指向测试环境时改为对应域名/内网 IP |
| `TEST_USERNAME` | 否 | `admin` | 压测登录账号（需已存在且密码正确） |
| `TEST_PASSWORD` | 否 | `admin123` | 压测登录密码 |
| `POLL_DEPLOYMENT_ID` | 否 | 自动取部署列表第一条 | `deployment-poll.js` 轮询的部署 ID（UUID） |
| `POLL_VUS` | 否 | `5` | `deployment-poll.js` 并发虚拟用户数 |

## 运行方式

```bash
cd backend/tests/k6

# 登录压测
BASE_URL=http://test.example.com TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run login.js

# 列表接口压测
BASE_URL=http://test.example.com TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run list.js

# 部署状态轮询压测（3 分钟）
BASE_URL=http://test.example.com TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run deployment-poll.js
```

结果关注 `http_req_duration` 的 `p(95)`、`http_req_failed` 的 `rate`，以及 `THRESHOLDS` 一栏是否全部通过（`✓`）。

## 注意事项

- **不要对生产环境压测**。压测会显著增加后端与数据库负载，请在独立测试环境执行，并提前告知相关同事。
- `login.js` 压测的登录接口带有账号+IP 维度暴力破解防护限流：压测产生的失败登录会触发 429（计入失败率），压测前需评估服务端限流配置，或接受该场景下失败率阈值失真。
- 测试账号应使用真实存在的账号，否则登录全部失败导致阈值必炸。
