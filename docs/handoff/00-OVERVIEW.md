# UniDeploy 改造总纲（AI 会话交接文档）

## 项目背景

UniDeploy 是统一云原生交付平台（Jenkins+ArgoCD 之上的自服务门户），面向 20-50 人团队。
- 后端：Go 1.21 + Gin + GORM + PostgreSQL 15，入口 `backend/cmd/server/main.go`
- 前端：React 18 + TS + AntD 5 + Zustand + TanStack Query，`frontend/`
- 集成：Jenkins / ArgoCD / K8s（client-go）/ Harbor / DockerHub / 华为云 SWR / 钉钉 / 飞书 / 企微 / LDAP

本目录的 01~09 号文件是互相关联但可独立执行的任务包，每个任务包交给一个独立 AI 会话完成。

## 全局约束（每个会话必须遵守）

1. 分层：handler → service → repository，禁止跨层直连 DB；新代码 service 层不得 import gorm 判断 `ErrRecordNotFound`，错误语义由 repository 翻译。
2. 数据库变更：只加迁移文件，编号从 `backend/migrations/0020_*.sql` 递增；必须通过 `tests/integration/migration_drift_test.go`（GORM AutoMigrate 与 SQL 迁移不得漂移）。
3. 错误与响应：service 返回 `pkg/errx.AppError`，handler 用 `pkg/response` 输出；错误信息客户端脱敏。
4. 日志：统一 `pkg/logger`，goroutine 内用 `logger.WithCtx(ctx)`；新后台任务必须注入 request_id/deployment_id 级业务字段。
5. 安全基线：密钥不落盘不入日志；webhook 校验用常量时间比较；对外输入一律校验。
6. 依赖：不引入任何未在任务包中明确列出的第三方依赖。
7. 注释用中文；不改无关代码；不做超出任务包范围的"顺手优化"。
8. 每个任务包完成后必须跑验证命令并全部通过：

```bash
# 后端
cd backend && go build ./... && go vet ./... && go test -race ./internal/...
cd backend && go test ./tests/integration -timeout 300s   # 需本地 PostgreSQL，连不上会 os.Exit(1)
# 前端（涉及前端时）
cd frontend && npm run lint && npm test -- --run && npm run build
```

## 任务包索引与依赖

| 包 | 文件 | 内容 | 前置 | 工作量 |
| :--- | :--- | :--- | :--- | :---: |
| 01 | 01-permission-model.md | R01 应用成员归属模型，修复横向越权 | 无 | 5d |
| 02 | 02-state-machine-rollback.md | R05+R09 状态机集中与回滚改序 | 建议 01 之后 | 3d |
| 03 | 03-secrets-deps.md | R02+R16+R17 密钥迁移脚本/lock 文件/SSRF 补丁 | 无 | 4d |
| 04 | 04-deploy-hardening.md | R03+R04+R18 告警闭环/备份/SSL/容器基线 | 无 | 3d |
| 05 | 05-audit-retention.md | R06+R07 审计补全+保留策略 | 01（登录路由不变，可并行） | 5d |
| 06 | 06-observability-dora.md | R13+R28+R29 指标补全+DORA 页+漂移检测 | 无 | 6d |
| 07 | 07-refactor-ci.md | R10+R14+R12+R26 poller 抽包/分页/CI 门禁/CI 自举 | 02 之后 | 6d |
| 08 | 08-multi-replica.md | R08 多副本：Redis 票据+leader election | 03、07 之后 | 4d |
| 09 | 09-product-phase2.md | R21+R22+R27+R31 API Token/多级审批/事件总线/SSE | 07 之后；R22 需产品确认审批链模型 | 14d |

阶段 3 backlog（暂不展开任务书，按需立项）：R19 singleflight、R20 退出超时、R23 冻结期、R24 金丝雀(Rollouts)、R25 通知订阅+制品关联、R30 trivy 制品门禁、R32 Storage 接口化、R33 kubeconfig 收窄、R34 策略规则表、R35 制品晋级(digest)、R36 GitOps 写 Git 模式、R37 一键多环境、R38 变更单、R39 应用模板。

明确不做：Review Apps/MR 预览环境、内置 Feature Flag、多租户。

## 会话开场白模板

> 读取 docs/handoff/00-OVERVIEW.md 和 docs/handoff/0X-<名称>.md，按任务包执行。遵守总纲全局约束，完成后运行任务包内的验证命令并报告结果。
