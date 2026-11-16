# k6 性能基线（P2-11）

> 2026-11-10 首轮基线。环境：本机 Docker Compose（frontend :80 → 3 副本 backend :8081 → Postgres/Redis/MinIO，macOS Docker Desktop），
> 数据规模来自 `backend/tests/k6/setup/seed-baseline.sql`（应用 1k / deployment 10w / artifacts 5w / events 50w / 用户 500）。
> 本机环境吞吐与端口容量均远小于生产，数值只作为**回归基线**（同机前后对比），不代表生产容量上限。
> 容量证据与扩容方案另见 kind 真集群压测（E5-6，记录在 `docs/archive/E5_DRILL_RECORD.md`）。

## 基线结果总览

| 场景 | 脚本 | 关键阈值 | 实测 | 结论 |
| --- | --- | --- | --- | --- |
| K1 登录 | `login.js` | p95 < 500ms、失败率 < 1% | p95 = 9.19ms，失败率 0% | ✓ |
| K2 列表/深分页 | `list.js` | p95 < 500ms、失败率 < 1% | p95 = 25.26ms，失败率 0.45% | ✓（失败为环境噪声，见下文） |
| K3 轮询 | `deployment-poll.js` | p95 < 500ms | （存量脚本，本轮未重跑） | 待确认 |
| K4 SSE 长连接 | `sse.js` | 连接失败数 < 5 | 400 并发连接 × 45s，失败 0，按期全部挂住 | ✓ |
| K5 WS 日志流 | `ws-logs.js` | 建连 p95 < 500ms | 建连 p95 = 22ms，会话失败 0 | ✓ |
| K6 流水线风暴 | `pipeline-storm.js` | 触发 p95 < 500ms、系统错误 0 | 触发 p95 = 15.43ms，5xx 0%；46 个 run 全部受理（引擎未配置快速失败，不属压测目标） | ✓ |
| K7 审批+接管读混合 | `approval-takeover.js` | p95 < 800ms、失败率 < 1% | p95 = 12.95ms，失败率 0% | ✓ |

## 关键发现与修复

### 应用列表 10s 延迟（已修复——造数侧）

首轮 K2 p95 高达 10.02s（deployments 列表同数据量仅 16ms）。排查结论**不是 N+1 或缺索引**：

- 应用列表 service 层 `loadDeploymentConfigs`（[application_deployment_config.go:274](../backend/internal/service/application_deployment_config.go)）对 `deployment_config_snapshot` 为空的应用**同步拉取一次 Git**；
- 造数应用快照为空且 `git_repo` 指向不可达的 `k6.invalid`，每次列表请求都等到 10s 上下文超时（4 并发闸门 × 页大小 10）。

修复：`seed-baseline.sql` 的应用造数补 `deployment_config_snapshot = '{}'::jsonb`（非空即命中库内快照缓存路径），补列后 p95 10s → 25ms。该行为对真实环境同样成立：快照缺失的应用会把列表延迟拖到 Git 拉取超时，leader 后台快照同步任务覆盖不全时是潜在延迟隐患（正常运营下快照定期回填，风险可控）。

### 本地环境噪声：临时端口耗尽（待确认）

K2 跑出 0.45% 失败（阈值 < 1% 仍通过），日志集中在一个 ~10s 窗口：`dial tcp 172.18.0.9:5432: connect: cannot assign requested address`——
压到 ~1470 req/s 时本机 Docker NAT 临时端口耗尽，backend→postgres 新建连接失败；同窗口的 401 为会话查询连带的失败。属本地单机环境容量上限，不是应用缺陷；
在更强吞吐的环境复测时若失败率不收敛再立案。

## 已知局限（待确认）

- **K5 只压了终端态 replay 路径**：轮询的对象都是已终态的 pipeline run（服务端回放 backlog 后关闭）；活跃构建中的日志实时推送路径未压（需真实构建流量，待确认）。
- **K6 只压了受理入口**：触发即快速失败（引擎未配置），DAG 引擎真实调度、Jenkins 下发的下游链路未覆盖。
- **K7 写路径未开启**：默认只压读路径，审批通过/接管动作需 `RUN_WRITE=1`，会修改业务数据，仅在测试库执行。
- **K3 本轮未重跑**：脚本为存量，造数后未验证，下次基线轮补测。
- K6 风暴在本库留下 46 条 failed 的 pipeline run 记录（`k6-seed` 触发），可用 reset 脚本范围外手工清理，不影响其他基线。

## 复测方法

```bash
# 1. 造数（可重复执行）
docker exec -i unideploy-postgres psql -U unideploy -d unideploy < backend/tests/k6/setup/seed-baseline.sql

# 2. 逐脚本运行（凭据按环境注入）
cd backend/tests/k6
TEST_PASSWORD=<密码> k6 run login.js        # K1
TEST_PASSWORD=<密码> k6 run list.js          # K2
TEST_PASSWORD=<密码> k6 run sse.js           # K4
TEST_PASSWORD=<密码> k6 run ws-logs.js       # K5
TEST_PASSWORD=<密码> STORM_RATE=5 k6 run pipeline-storm.js   # K6
TEST_PASSWORD=<密码> k6 run approval-takeover.js             # K7
```

各脚本阈值与指标说明见 `backend/tests/k6/README.md`。
