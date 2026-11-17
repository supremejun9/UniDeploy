# 平台自身升级 Runbook

> 面向运维：把 UniDeploy 平台从版本 A 升到版本 B 的标准流程与回滚方法。安装首次部署见 [DEPLOYMENT.md](DEPLOYMENT.md)；数据库迁移器语义细节见 DEPLOYMENT.md「数据库迁移」。UAT 阶段每次升级仍按本 Runbook 执行并留痕（操作者/版本/时间/结果）。

## 0. 关键事实（决定流程形态）

- 迁移 SQL **内嵌在二进制/镜像里**，与代码版本严格配套——「回滚镜像」必须回滚到当时配套的旧镜像，旧镜像不会执行新迁移，但**迁移是前向的**：已经应用到 0055 的库不能被旧版本"降级"。
- 迁移幂等、单事务原子（CONCURRENTLY 索引除外）；多副本由 advisory lock 串行；迁移失败进程 Fatal，K8s 重启重试。
- 版本回滚 = **恢复升级前备份 + 回滚镜像**（或接受新迁移保留、仅回滚应用镜像——仅当新迁移对旧代码无害时，须逐版本判断）。
- 配置强校验：升级引入的新必填配置（如新增 `METRICS_TOKEN` 类）会让 release 直接拒启——**先看 CHANGELOG「安全/新增」节确认新增必填项，再动镜像**。

## 1. 升级前置检查（D-1 天）

| # | 检查 | 通过标准 |
|---|---|---|
| 1 | 目标版本在 UAT 环境先升级并跑冒烟（登录→环境→Git→构建→部署→回滚→审计） | 全部通过 |
| 2 | 读 CHANGELOG Unreleased：新增必填配置 / 迁移清单 / 行为变更 | 已列入本次变更项 |
| 3 | 新迁移评审：`git diff <旧版本>..<新版本> -- backend/migrations/`，确认幂等、无破坏性 DDL、无数据回填意外 | 评审留痕 |
| 4 | 当前库版本确认：`SELECT max(version) FROM schema_migrations;` 与目标版本迁移号差值 | 记录 |
| 5 | CI 全绿（backend/frontend/e2e/config-scan） | build-images 产出目标 tag 镜像 |

## 2. 备份（升级窗口第一步，必做）

```bash
# compose：手动触发三脚本（backup → verify → restore 验证到隔离库）
# k8s：等待/触发 backup CronJob 一轮，确认 last_remote_success 刷新
```

- 备份验证到"恢复进隔离库且行数一致"（[RESTORE_DRILL.md](RESTORE_DRILL.md) 口径）才算有效备份点；只有 dump 文件不算。
- 记录恢复点（dump 文件名 / S3 对象 / sha256）。

## 3. 升级执行（按形态）

### 3.1 Docker Compose

```bash
cd /opt/unideploy/app && git fetch && git checkout <目标 tag/commit>
cd deploy && docker compose up -d --build
docker compose logs -f unideploy-backend   # 观察：迁移 applied=N skipped=M → 服务就绪
```

### 3.2 原生 systemd

```bash
cd /opt/unideploy/app && git checkout <目标 tag/commit>
cd backend && CGO_ENABLED=0 go build -ldflags="-s -w" -o /opt/unideploy/unideploy ./cmd/server
sudo systemctl restart unideploy && journalctl -u unideploy -f   # 同样观察迁移日志
cd ../frontend && npm ci && npm run build && sudo cp -r dist/* /var/www/unideploy/
```

### 3.3 K8s（CI 镜像，禁手工 build）

```bash
# 镜像 tag = commit SHA；改 overlay 镜像 tag 后
kubectl -n unideploy rollout status deploy/unideploy-backend --timeout=660s
kubectl -n unideploy logs deploy/unideploy-backend | grep -E 'applied=|migrat'
```

滚动更新时：旧副本继续服务，新副本先跑迁移（advisory lock 串行，后到者等待）；迁移失败旧副本仍在服务，仅新副本 CrashLoop——此时**不要**缩容旧副本，直接走 §4 回滚。

## 4. 回滚

| 场景 | 动作 |
|---|---|
| 新副本迁移失败、旧副本未重启 | 回滚镜像 tag / compose 重新 up 旧版本；迁移未成功无副作用 |
| 服务升级后功能异常，新迁移**已应用** | 首选：恢复升级前备份到隔离库验证 → 停服 → 恢复备份 → 回滚镜像 → 起服。数据丢失窗口 = 备份点到回滚时刻，事先评估 |
| 新迁移对旧代码无害（纯加列/索引类，逐版本判断） | 仅回滚应用镜像、保留新 schema；在 CHANGELOG 标注「库版本领先应用版本」 |

**禁止**：手工 DROP/改写 `schema_migrations` 制造"降级"；对已应用新迁移的库直接上旧镜像并期待其处理新列（GORM 模型漂移测试会拦，但运行时行为不可预期）。

## 5. 升级后验证（冒烟清单）

1. `curl /healthz` 与前端首页 200；
2. 迁移日志 `applied=N skipped=54` 与预期一致；二次重启 `applied=0 skipped=54`；
3. 登录 → 环境 test-connection → 构建一次 → 部署一次（目标镜像收敛）→ 回滚一次；
4. SSE/事件：部署页实时状态刷新；Webhook 订阅端收到 `deployment.succeeded`（验签）；
5. 监控：`/metrics` 200（有 METRICS_TOKEN）、Grafana 面板有新数据点、无新告警 firing；
6. 备份 CronJob 下一轮正常 Complete。

## 6. 留痕模板

```
日期/操作者：
升级版本：A (<sha>) → B (<sha>)
新增必填配置：
迁移范围：0052..0055（applied=N）
备份点：<对象/sha256>
冒烟结果：
回滚预案是否 rehearse：
```

UAT 阶段可简化为 §1.1/§2/§3/§5/§6 五步；生产阶段的正式变更窗口另按 [PRODUCTION_READINESS_PLAN.md](PRODUCTION_READINESS_PLAN.md) E7 执行。
