# UniDeploy 全面测试与质量评测报告

> 评测日期：2026-11-10 ｜ 评测分支：xueyanjun ｜ 评测人：AI 测试架构师/安全评测/SRE 评测

## 目录

- [第1章 评测范围与方法](#第1章-评测范围与方法)
- [第2章 评分卡](#第2章-评分卡)
- [第3章 测试缺口矩阵](#第3章-测试缺口矩阵)
- [第4章 P0/P1/P2 风险清单](#第4章-p0p1p2-风险清单)
- [第5章 关键用户旅程清单](#第5章-关键用户旅程清单)
- [第6章 安全测试用例](#第6章-安全测试用例)
- [第7章 性能测试方案](#第7章-性能测试方案)
- [第8章 可执行测试计划](#第8章-可执行测试计划)
- [第9章 30/60/90 天改进路线图](#第9章-306090-天改进路线图)
- [第10章 结论与证据索引](#第10章-结论与证据索引)

---

## 第1章 评测范围与方法

### 1.1 评测对象

| 层 | 路径 | 规模证据 |
|---|---|---|
| 后端 Go | `backend/`（cmd×2、internal×31、pkg×8、migrations 0001~0048） | 非测试 .go 220 个 / 52,655 行；测试 170 个 / 36,351 行（实测 wc） |
| 前端 React+TS | `frontend/src`（api/components/pages/router/stores/theme/types/utils） | 单测文件 70 个（实测 find）；e2e 仅 `frontend/e2e/smoke.spec.ts`（108 行/5 用例） |
| 集成/压测 | `backend/tests/{integration,e2e,k6}` | integration 58 个文件、e2e 1 个、k6 3 个脚本 |
| 部署 | `deploy/{docker-compose.yml,k8s/,prometheus/,alertmanager/,overlays/}` | k8s 含 backup-cronjob、restore-job、PDB、overlays dev/prod |
| CI | `.github/workflows/ci.yml`（163 行，4 job） | backend/frontend/config-scan/build-images |
| 文档 | `docs/*.md`、`CHANGELOG.md` | ARCHITECTURE 152 行、DEPLOYMENT 565 行、PLATFORM_SNAPSHOT 809 行 |

### 1.2 排除项

| 排除 | 理由 |
|---|---|
| `frontend/node_modules/**` | 第三方依赖产物 |
| `frontend/coverage/**` | 历史生成物，以源码内 `.test.ts(x)` 为准 |
| `frontend/dist/**` | 构建产物 |
| `backend/` 编译产物、vendor | 非源码 |

### 1.3 评测方法

| 方法 | 说明 |
|---|---|
| 静态盘点 | 实测统计测试文件分布（find/wc），逐目录比对源文件 vs 测试文件 |
| 深度代码调研 | 4 路并行专项取证：安全（auth/凭据/注入/webhook/SSRF/审计）、前端（e2e/api/路由/组件）、部署运维（CI/compose/k8s/prometheus/备份）、后端覆盖（handler/service/middleware/repository/failpath） |
| 测试语义审查 | 逐个审阅 integration 关键测试的断言内容（race/failpath/contract/drift/indexes），非只数文件 |
| 运行验证 | 本次以静态证据为主，未重跑全量测试套件（基线：2026-11-10 tsc/492 用例/后端/eslint 全绿，见项目记忆与 ci.yml） |

### 1.4 证据规范

- 所有结论标注文件路径（必要处含行号）；未经运行或代码证实的标注"**待确认**"。
- 用户提示中提及但本次调研**未发现**的文件（如 `race_on_test.go`、`race_off_test.go`、`deployment_takeover_safe_test.go`）一律标"未发现/待确认"，不臆断存在。

**本章证据**：`backend/tests/integration/`（58 文件清单）、`frontend/e2e/smoke.spec.ts`、`.github/workflows/ci.yml`、`backend/migrations/`（0001~0048）、wc/find 实测输出。

## 第2章 评分卡

| 维度 | 名称 | 得分 | 评级 | 一句话结论 |
|---|---|---|---|---|
| A | 测试策略与金字塔 | 4.0 | 良好 | 集成测试层异常厚重（58 个含 race/failpath/contract 门禁），但 E2E 仅 5 条冒烟且不进 CI，性能测试仅 3 个 k6 脚本，金字塔呈"中重两头轻" |
| B | 后端质量与测试覆盖 | 3.5 | 良好 | 测试:代码≈0.69:1 且集成测试设计精良，但覆盖呈哑铃型——handler 25/27、repository 23/26、middleware 4 个安全关键件无单测 |
| C | 前端质量与测试覆盖 | 3.5 | 良好 | 70 个单测覆盖多数关键页面与 api/sse 层，但 PipelineConsole 页、ErrorBoundary、ProtectedRoute 无测试，coverage 无配置与阈值，Playwright 不进 CI |
| D | 安全 | 4.0 | 良好 | 设计水准高（AES-GCM、恒时比较、SSRF guard、全参数化、路径穿越防护、多层脱敏、无 os/exec），缺口集中在 webhook 重放、审计盲区、多副本静默降级 |
| E | 性能与容量 | 3.0 | 一般 | k6 三脚本阈值合理（p95<500ms），索引有 EXPLAIN 断言测试，但场景缺流水线/审批/制品上传，无容量基线数据，结论不可复现 |
| F | 可靠性与故障注入 | 4.0 | 良好 | failpath 注入、恢复/竞态/幂等测试齐全，多副本有验证手册与 leader failover 测试；短板是 Redis 单点降级路径与 SIGTERM 不主动摘流 |
| G | 可观测性 | 3.5 | 良好 | 24 个业务指标+HTTP 指标+结构化日志+request_id+12 条告警，链路完整；缺 Grafana 可视化、SLI/SLO 未定义、/metrics 默认无鉴权 |
| H | 部署与运维 | 3.5 | 良好 | k8s manifests 完善（PDB/backup/restore/RBAC/kustomize overlays），CI 有 kubeconform/promtool；缺镜像扫描、PVC RWO 与 2 副本冲突、restore 未演练 |
| I | 文档与可维护性 | 3.5 | 良好 | 文档体系齐全含多副本验证手册；PLATFORM_SNAPSHOT 落后 8 个 migration、CHANGELOG 缺 0040+ 条目、PIPELINE_DAG_DESIGN 标"待确认" |

### 总分

| 指标 | 值 |
|---|---|
| 原始总分 | **32 / 45** |
| 百分制 | **71 / 100** |
| 总体评级 | **良好**（可上线运营，但 P0 项需在扩容/多副本生产化前闭环） |

**评分证据锚点**：A→`backend/tests/integration/`、`frontend/e2e/smoke.spec.ts`；B→`backend/internal/handler/`（27 文件 2 测试）；C→`frontend/package.json`（无 test:e2e script）；D→`backend/internal/registry/endpoint_guard.go`、`backend/internal/middleware/audit.go`；E→`backend/tests/k6/*.js`、`backend/tests/integration/indexes_batch3_test.go`；F→`backend/tests/integration/deployment_recovery_test.go`、`cmd/server/main.go:585-602`；G→`backend/internal/metrics/metrics.go`、`deploy/prometheus/alerts.yml`；H→`deploy/k8s/backend-deployment.yaml`（PVC RWO 注释）、`ci.yml:105-130`；I→`docs/PLATFORM_SNAPSHOT.md`、`CHANGELOG.md`。

## 第3章 测试缺口矩阵

图例：**有**=覆盖充分｜**弱**=有但明显不足｜**无**=缺失

| 核心模块 | 单元测试 | 集成测试 | E2E测试 | 性能/安全测试 | 状态评估 |
|---|---|---|---|---|---|
| backend/internal/handler（27 文件） | **无**（仅 2 个 WS 日志测试，auth/deployment/takeover handler 均无） | **有**（多链路兜底） | **弱**（冒烟触及页面） | **弱**（security_validation 仅制品/分支） | 高风险：HTTP 层契约缺失 |
| backend/internal/service（44 业务文件） | **有**（36 测试，15 文件无专属：auth/token/permission/retention/outbox 等） | **有**（token/outbox/retention 由集成兜底） | — | **弱** | 中风险：安全域 service 靠慢路径 |
| backend/internal/middleware | **弱**（6/16 有测试；**auth.go/permission.go/cors.go 无**） | **有**（间接） | **弱**（未登录跳转 1 条） | **弱** | 高风险：认证/授权门零单测 |
| backend/internal/repository（26 文件） | **无**（仅 3 测试；deployment_repository 588 行/32 函数无单测） | **有**（stale/recovery/ordering 间接覆盖） | — | — | 高风险：状态机语义靠间接覆盖 |
| backend/internal/pipeline + executors | **有**（engine/graph/failfast；**shell.go 无**） | **有**（failure/dag_ops/replay） | — | — | 中风险：shell 执行器无护栏测试 |
| backend/internal/takeover（7 文件） | **有**（6 测试；**chartsource.go 无**） | **有**（execute/full_flow/preview/scan/task 5 个） | **无** | — | 良好，仅剩边角 |
| backend/internal/gitops | **有**（writer/lock） | **有**（concurrency：并发/冲突/重试/Redis 锁） | — | — | 良好 |
| backend/internal/webhook | **无**（git_webhook.go 143 行无单测） | **弱**（registry_webhook_test 实测 ArgoCD，命名误导） | — | **弱**（签名有测，**重放无测**） | 中高风险 |
| backend migrations（0001~0048） | **有**（migration_drift + executor：漂移/幂等/fail-fast/并发索引） | 有 | — | **有**（indexes EXPLAIN 断言） | 优；**无 down 回滚 SQL** |
| backend/pkg（crypto/jwtx/errx/rt/safego） | **弱**（errx 仅 1 测；**rt/safego/response 无**；jwtx 缺 alg/issuer 反例） | — | — | — | 中风险 |
| backend auth/LDAP/OAuth 链路 | **弱**（ldap_service 无专属） | **有**（oauth_role/token/auth_password） | **无**（LDAP 登录旅程无 E2E） | **弱**（limiter 多副本降级无测） | 中风险 |
| frontend 核心页面（Login/Dashboard/AppList/DeployConsole/History/PendingApprovals/Takeover/Settings） | **有**（均有 .test.tsx） | — | **弱**（冒烟仅登录+页面可达+SSE 链路，无创建/部署/审批/回滚操作流） | — | 良好但旅程缺失 |
| frontend PipelineConsole / PipelineDagRunPage | **无**（仅子组件测试间接覆盖） | — | **无** | — | 中风险 |
| frontend api 层（client/sse/useSSEInvalidation） | **有**（3 个均有） | — | — | — | 良好 |
| frontend ErrorBoundary / ProtectedRoute | **无**（PermRoute 有测试，这两个无） | — | — | — | 中风险 |
| 全局 | — | — | **Playwright 不进 CI、无 test:e2e script**（package.json） | **k6 仅 login/list/deployment-poll**；无 gosec/trivy；govulncheck 已进 CI | 短板集中于 E2E 与安全扫描 |

**本章证据**：`backend/internal/handler/`、`backend/internal/repository/`、`backend/internal/middleware/`、`backend/internal/webhook/git_webhook.go`、`backend/internal/pipeline/executors/`、`backend/tests/integration/`、`frontend/package.json`、`frontend/e2e/smoke.spec.ts`、`frontend/src/pages/`、`.github/workflows/ci.yml`。`race_on_test.go`/`race_off_test.go`/`deployment_takeover_safe_test.go`：未发现（待确认）。

## 第4章 P0/P1/P2 风险清单

### 4.1 P0 — 致命/阻断生产化

| # | 风险描述 | 证据路径 | 影响 | 建议修复/测试方案 |
|---|---|---|---|---|
| P0-1 | Redis 未配置时安全原语静默降级为进程内存：登录限流、WS ticket、GitOps 锁在多副本下全部失效（限流阈值形同虚设、跨副本 WS 不可用、并发写仓互斥丢失） | `backend/internal/service/login_limiter.go:39`、`backend/internal/gitops/lock.go:4-5`、`backend/internal/middleware/ws_ticket.go:18`、`backend/cmd/server/main.go:499-507` | 多副本生产环境安全与一致性防线整体失效，且无告警提示降级态 | release 模式下多副本强制要求 REDIS_ADDR（启动 fail-fast）；补集成测试：2 副本无 Redis 时断言限流/锁行为并显式报错；新增 `redis_down_degradation` 告警 |
| P0-2 | 认证/授权两大安全门零单测：auth.go（JWT/会话/API token/ws ticket 接线）与 permission.go（RBAC）无任何 middleware 级测试 | `backend/internal/middleware/auth.go`、`backend/internal/middleware/permission.go`、第3章矩阵 | 鉴权回归只能靠集成测试慢路径发现，安全修复易被静默破坏 | 补 auth_test.go/permission_test.go：过期 token、token version 不匹配、错误 alg、scope 越权、cookie 属性各 1 用例 |
| P0-3 | HTTP 层契约缺失：handler 27 文件仅 2 个 WS 测试，deployment_handler（部署主链路 11 端点）、auth_handler（登录/OAuth 回调/Cookie）、takeover_handler（Execute 直接写集群+GitOps）均无测试 | `backend/internal/handler/`（27 文件实测）、`backend/internal/handler/deployment_handler.go`（388 行）、`backend/internal/handler/takeover_handler.go` | 参数校验、状态码、权限前置无契约，重构静默破坏 API；takeover 误操作风险靠下游测试兜底 | 优先补 auth/deployment/takeover 三个 handler 的 httptest 契约测试（权限拒绝、参数非法、404/409 分支） |
| P0-4 | deployment_repository 条件状态机（588 行/32 函数：UpdateStatusIfActive/TransitionStatus 等）无单测，且该文件当前有未提交改动 | `backend/internal/repository/deployment_repository.go`（git status: M）、第3章矩阵 | 并发状态迁移与幂等语义回归风险最高，恰在活跃修改期 | 先落状态机表驱动单测（全部迁移分支+非法迁移拒绝），再继续改动 |

### 4.2 P1 — 严重/高概率故障

| # | 风险描述 | 证据路径 | 影响 | 建议修复/测试方案 |
|---|---|---|---|---|
| P1-1 | 全部 webhook（Jenkins/通用 CI/ArgoCD/Git）为静态令牌/HMAC，无时间戳+nonce 重放防护 | `backend/internal/handler/pipeline_handler.go:423-430,481-488`、`backend/internal/webhook/git_webhook.go:125-143`、`backend/internal/argocd/webhook.go:115-120` | 令牌泄露即可无限重放触发构建/部署 | 增加 timestamp±5min 校验与 nonce 缓存（Redis SETNX）；补重放拒绝单测 |
| P1-2 | 审计盲区：`PUT /profile/password`、应用成员增删不在 auditRoutes 映射表，静默不审计；映射表与 router 靠注释人工同步 | `backend/internal/middleware/audit.go:20-23,28-95` | 敏感操作无留痕，合规缺口；新增路由持续脱审 | 映射表改为注册时声明式挂载或启动时 diff 校验（新增路由未进表即 fail/告警）；补两条审计断言 |
| P1-3 | E2E 不进 CI：Playwright 配置齐备但无 test:e2e script、CI 无 e2e job，5 条冒烟只能手动跑 | `frontend/package.json`（scripts）、`.github/workflows/ci.yml:81-103` | 关键用户旅程（部署/审批/回滚）无自动化回归门禁 | 加 `test:e2e` script 与 CI job（webServer 自举已就绪）；按第5章旅程清单逐条补用例 |
| P1-4 | shell 执行器零测试 + 集群内执行任意用户脚本：BuildKit 特权 Job、build 命名空间 SA 权限未验证收敛 | `backend/internal/pipeline/executors/shell.go:26-31`、`executors/buildkit.go:28` | 越权配置流水线可借 build SA 横向移动 | shell.go 补超时/输出截断/注入参数单测；审计 native-builder-rbac 最小权限；补 SA 权限清单测试 |
| P1-5 | k8s 多副本与 RWO PVC 冲突：backend artifacts PVC RWO + replicas=2，自认"过渡形态" | `deploy/k8s/backend-deployment.yaml:157-159` | 副本间制品不一致、Pod 重调度后丢制品 | 短期：artifacts 切 MinIO/S3 后端（storage 已有抽象）；长期 RWX 或对象存储；补双副本制品读写集成测试 |
| P1-6 | /metrics 默认无鉴权，METRICS_TOKEN 可选；compose 形态注释自认靠网络隔离 | `backend/internal/middleware/metrics_auth.go`、`deploy/prometheus/prometheus-compose.yml:21-26` | 端口误暴露即泄露业务指标 | release 默认强制 METRICS_TOKEN；补无 token 401 集成测试 |
| P1-7 | SSH 部署默认 `StrictHostKeyChecking=no`，无 known_hosts pinning | `backend/internal/pipeline/executors/ssh_deploy.go:39-41` | MITM 可窃取部署凭证 | 支持 per-environment known_hosts/指纹配置；补指纹不匹配拒绝测试 |
| P1-8 | SIGTERM 后未主动翻转 readiness，仅靠 HTTP Shutdown 排空，滚动更新瞬窗可能 502 | `backend/cmd/server/main.go:585-602`（对照 `readiness_drain_test.go` 仅测 DB 探针） | 滚动发布瞬窗请求失败 | Shutdown 前置 atomic 标志使 /readyz 返回 503 + preStop sleep；扩展 readiness_drain_test 覆盖 SIGTERM 路径 |

**本章证据**：上表路径均经代码调研核实；`deployment_takeover_safe_test.go`、`race_on_test.go`/`race_off_test.go` 未发现（待确认）。P2 见 4.3。

### 4.3 P2 — 一般/改进项

| # | 风险描述 | 证据路径 | 影响 | 建议修复/测试方案 |
|---|---|---|---|---|
| P2-1 | SSRF guard 非 release 模式放行全部内网端点，且自认不防 DNS rebinding | `backend/internal/registry/endpoint_guard.go:24-28,61-62` | 开发/测试环境可探测内网；生产依赖 release 开关正确 | 文档明示开关语义；rebinding 用 pins DNS 解析结果复校（待确认优先级） |
| P2-2 | pkg/rt（重试错误分类）无测试，误分类会重放非幂等调用；pkg/errx 仅 1 个测试；jwtx 缺 issuer/alg 反例 | `backend/pkg/rt/retry.go:71-99`、`backend/pkg/errx/errors_test.go`、`backend/pkg/jwtx/jwt_test.go:8-32` | 基础库边界缺陷晚发现 | 补 rt 错误分类表驱动测试、jwtx 反例、crypto GCM 篡改失败路径（`backend/pkg/crypto/aes_test.go` 现缺） |
| P2-3 | 前端 ErrorBoundary、ProtectedRoute、PipelineConsole/DagRunPage、RecordsPage/OAuthCallbackPage 无测试 | `frontend/src/components/ErrorBoundary.tsx`、`frontend/src/router/`（PermRoute 有测）、`frontend/src/pages/PipelineConsole.tsx` | 崩溃兜底与登录守卫回归无门禁；OAuth 回调属安全敏感面 | 各补 1 个最小测试：fallback 渲染/reset、未登录跳转、页面挂载与权限分支 |
| P2-4 | vitest 无 coverage 配置与阈值（coverage-v8 已装未启用），CI 无前端覆盖率门禁（后端有 55%） | `frontend/vite.config.ts:33-42`、`.github/workflows/ci.yml:69-75 vs 100-101` | 前端覆盖率不可度量、不可守门 | 启用 coverage-v8 + thresholds（初始 40~50%），进 CI |
| P2-5 | 依赖审计弱：npm audit `|| true` 非阻断且 --omit=dev；CI 无 gosec/trivy/镜像扫描 | `.github/workflows/ci.yml:96-97`、`ci.yml` 全文 | 供应链漏洞（含 dev 链 vite/playwright）不入门禁 | npm audit 改阻断（high+）；加 trivy fs/image 扫描 job；gosec 选配 |
| P2-6 | config 缺整体 Load() 测试：env 解析/默认值/非法值容错无覆盖 | `backend/internal/config/config_test.go`（187 行，6 测试，无 Load 全链路） | 配置错误以运行时故障形式暴露 | 补 Load 快照测试：非法 DSN/端口/类型错误 env 的容错断言 |
| P2-7 | webhook 单测缺失：git_webhook.go 无单测；registry_webhook_test.go 命名与内容不符（实测 ArgoCD） | `backend/internal/webhook/git_webhook.go`（143 行）、`backend/tests/integration/registry_webhook_test.go:35` | 签名校验回归仅靠一条集成测试 | 补 HMAC/令牌恒时比较/错误格式单测；测试文件更名 argocd_webhook_test.go |
| P2-8 | LDAP 登录链路无集成测试（仅 client 单测）；config env 无未知项告警 | `backend/internal/service/ldap_service.go:191` | 企业登录主路径无回归 | 增加可注入假 LDAP 服务的集成测试（待确认成本） |
| P2-9 | 备份恢复未演练闭环：restore-job backoffLimit=0 需人工，无演练文档/测试 | `deploy/k8s/restore-job.yaml:31`、`deploy/k8s/backup-cronjob.yaml` | 灾时恢复不可信 | 按 MULTI_REPLICA_VERIFICATION 模式写 RESTORE_DRILL.md 并季度演练；备份后加校验 job |
| P2-10 | 文档漂移：PLATFORM_SNAPSHOT 落后 8 个 migration；CHANGELOG 缺 0040+ 条目；PIPELINE_DAG_DESIGN 标"待确认"；无 Grafana；k6 缺流水线/审批场景 | `docs/PLATFORM_SNAPSHOT.md`（自述 38 迁移）、`CHANGELOG.md`、`docs/PIPELINE_DAG_DESIGN.md:2` | 文档误导运维与新人 | 平台快照改自动生成或标注截止日期；CHANGELOG 补 0040~0048；补 Grafana 基础面板与 k6 场景 |
| P2-11 | k6 数据规模与容量基线缺失：脚本无造数 setup，结论不可复现 | `backend/tests/k6/{login,list,deployment-poll}.js` | 压测结果无参照系 | k6 setup 造数（1000 应用/万级 deployment 记录），产出基线报告入库 docs |
| P2-12 | outbox 超限 failed（5 次后）无专属告警；Redis 单实例、compose 默认空密码 | `backend/internal/repository/outbox_repository.go:11,123-141`、`deploy/docker-compose.yml:43`、`deploy/k8s/redis.yaml` | 事件静默丢失；Redis 裸奔依赖网络隔离 | 加 OutboxDispatchFailed 告警；compose redis 强制密码；评估哨兵/托管 Redis |

## 第5章 关键用户旅程清单

| 编号 | 用户旅程描述 | 预期结果 | 推荐测试方式 |
|---|---|---|---|
| J1 | 用户名密码登录成功→进入仪表盘 | 200、HttpOnly Cookie 下发、跳转 Dashboard | E2E（已有冒烟①，保留） |
| J2 | 连续错误密码触发限流 | 递增延迟→429；账号+IP 键控 | 集成（现缺，P0-1 关联） |
| J3 | LDAP 账号首次登录自动建户/映射角色 | 建户成功、按 LDAP 组赋角色 | 集成（假 LDAP 服务，现缺） |
| J4 | OAuth2 登录回调→groups 提权/不降级 | state Cookie 校验、角色按规则合并 | 集成（oauth_role_test 已有）+ E2E 补回调页 |
| J5 | 无权限用户访问受限页面/API | 路由层 403 Result；API 层 403；audit 记录 | E2E + 集成（PermRoute 有单测） |
| J6 | 创建应用（关联 GitLab 仓库/registry 项目/环境） | 应用落库、成员/可见性生效 | E2E 补全（冒烟未覆盖创建流） |
| J7 | 应用成员增删与归属校验 | 非 owner 403；成员变更生效 | 集成（application_member_test 已有）+ **补审计断言**（P1-2） |
| J8 | 配置 GitOps 应用→ArgoCD Application 生成/漂移检测 | 仓库出现期望清单、drift 指标更新 | 集成（gitops_concurrency 已有）+ 手工核 ArgoCD |
| J9 | 触发 Jenkins 构建→日志实时查看（WS） | 构建触发、日志流经 ws ticket 鉴权 | E2E 补日志页 + 集成（jenkins_test 已有） |
| J10 | DAG 流水线编排：多阶段/并行节点执行 | 按 DAG 依赖调度、断点续跑 | 集成（pipeline_dag_ops 已有）+ E2E 补画布操作 |
| J11 | DAG 中审批节点：批准/拒绝/超时 | 审批落库、approved 后继续、超时自动过期 | 集成（approval_race/approval_chain 已有）+ E2E 补审批操作 |
| J12 | DAG 节点失败→重试/replay | 失败原因脱敏落库、replay 从断点恢复 | 集成（pipeline_failure/pipeline_replay 已有） |
| J13 | 触发部署→轮询状态→成功收敛 | 状态机 queued→approved→started→succeeded、SSE 推送刷新 | E2E（冒烟⑤已测 SSE 链路，补完整部署操作流） |
| J14 | 部署回滚（可要求审批） | 先落库后调外部、失败收敛 | 集成（rollback_failpath/rollback_approval 已有）+ E2E 补回滚按钮流 |
| J15 | 在途互斥：重复触发同一应用部署被拒 | 409/排队语义按 0012 互斥索引 | 集成（deployment_queue/stale 已有） |
| J16 | Takeover 全流程：注册→扫描→预览→执行→任务查询 | 清单生成、预览 diff、执行写 GitOps、任务可追溯 | 集成（takeover 5 个测试已有）+ E2E 补 TakeoverPage 操作流 |
| J17 | Takeover 失败→RetryTask/RollbackTask | 重试幂等、回滚不放大故障 | 集成（takeover_execute/task 已有）+ 手工演练 |
| J18 | 制品上传/下载/同名冲突 | 路径穿越拒绝、同名 409、分页正常 | 集成（security_validation/artifact_pagination 已有） |
| J19 | Pod 日志/终端（WS ticket）与 SSE 实时失效刷新 | ticket 一次性 60s、断线退避重连、last_event_id 续传 | E2E（冒烟⑤部分）+ 单测（sse.test.ts 已有） |
| J20 | 异常路径：kill -9 后恢复、过期部署收敛、DB 故障 readiness 503 | 孤儿 approved 恢复、fail 收敛、摘流量 | 集成（deployment_recovery/stale/readiness_drain 已有）+ 手工混沌演练（kill 副本） |

覆盖核对：认证权限 J1-J5｜应用管理 J6-J8｜构建与流水线（DAG+审批）J9-J12｜部署与回滚 J13-J15｜Takeover 全流程 J16-J17｜日志与 SSE/WS J19｜异常失败路径 J18/J20。

**本章证据**：旅程与现有测试的映射依据 `backend/tests/integration/`（58 文件）、`frontend/e2e/smoke.spec.ts`（5 用例）、`backend/internal/middleware/ws_ticket.go`、`backend/migrations/0012_deployment_active_mutex.sql`；标注"已有"的均经测试语义审阅核实。

## 第6章 安全测试用例

### 6.1 认证 / 越权 / 凭据 / 重放防爆破（第 1~15 条）

| 编号 | 类别 | 测试用例描述 | 预期安全防线 | 推荐测试工具/方式 |
|---|---|---|---|---|
| S1 | JWT | 使用错误签名算法（alg=none/HS384 混淆）的 token 请求 API | WithValidMethods 白名单拒绝（jwt.go:48,58） | Go 单测（jwtx 补反例，P2-2） |
| S2 | JWT | 过期 token / issuer 不匹配 token 访问 | 401 并清理会话 Cookie | Go 单测 + 集成 |
| S3 | JWT | token version 提升后旧 token 访问（模拟改密吊销） | ValidateTokenUser 回查版本拒绝（auth.go:217-229） | 集成：改 version 后旧会话 401 |
| S4 | API Token | `unid_` token 携带 read scope 调写接口 | 403（auth.go:120-154 二档 scope） | 集成 |
| S5 | API Token | 数据库不存明文：直接查 api_tokens 表断言仅 SHA256 哈希+前缀 | 泄露库不泄露令牌（migrations/0024:9-10） | 集成 SQL 断言 |
| S6 | OAuth | 回调 state Cookie 缺失/不匹配（CSRF） | 拒绝回调（auth_handler.go:254-276） | 集成（扩展 oauth_role_test） |
| S7 | 越权-水平 | 用户 A 访问用户 B 可见应用的 deployment/podlogs | RequireVisible/RequireDeploymentVisible 拒绝 404/403（deployment_handler.go:40,91,209） | 集成：双账号交叉访问矩阵 |
| S8 | 越权-垂直 | 普通 deploy 角色调 settings:manage / 触发 SSRF 类 test-connection 接口 | perm.Require 403（router.go:144-397） | 集成：角色×路由全遍历 |
| S9 | 越权-接管 | 非 owner 对未注册应用执行 takeover Execute | handler 归属校验拒绝 | 集成（takeover_execute 扩展负例） |
| S10 | 凭据加密 | AES-GCM 密文被篡改单字节后解密 | GCM 认证失败、明确报错不输出明文（aes.go，aes_test 现缺此例） | Go 单测（P2-2） |
| S11 | 凭据轮换 | 错旧密钥跑 reencrypt | dry-run 校验失败即中止、单事务回写不产生半迁移（reencrypt_test.go:193,304,349 已有） | 集成（保留+回归） |
| S12 | 脱敏-引擎日志 | 流水线日志含密码/token 行 | RedactLine 打码（engine_impl.go:449、redact.go） | Go 单测：构造敏感行矩阵 |
| S13 | 脱敏-审计 | 审计请求体含 password/kubeconfig/sk/ak | 按键名打码（audit.go:103-157） | Go 单测 + 集成断言落库值 |
| S14 | 防爆破 | 单账号 6 次错密 + 换 IP；同 IP 打 6 个账号 | 账号+IP 双键递增→429（login_limiter.go:124）；**多副本共享断言（P0-1）** | 集成：双副本并发错密 |
| S15 | 防重放-会话 | 窃取 Cookie 在第二副本使用；登出后 Cookie 复用 | 会话服务端校验/登出失效（待确认服务端会话存储语义） | 集成：跨副本会话验证 |

### 6.2 注入 / SSRF / Webhook / 审计（第 16~25 条）

| 编号 | 类别 | 测试用例描述 | 预期安全防线 | 推荐测试工具/方式 |
|---|---|---|---|---|
| S16 | SQL 注入 | 制品名/应用名/环境名携带 `' OR 1=1--`、`;%DROP--` 检索与写入 | GORM 全参数化，按字面量匹配无注入（application_repository.go:57-82 等） | 集成：恶意参数矩阵+断言结果为空/404 |
| S17 | 命令注入 | git ref 传 `main;rm -rf /`、`$(calc)`、反引号 | git ref 白名单正则拒绝（git_clone.go:35）；ssh 参数 shQuote（ssh_deploy.go:52-58,316-331） | 集成（security_validation 已有分支用例，扩展 ref/ssh 参数负例） |
| S18 | 命令注入 | ssh 目标 host/user 传带空格/单引号/分号值 | 白名单+单引号包裹，非法值拒绝 | Go 单测：shQuote 渲染快照 |
| S19 | 路径穿越 | 制品上传文件名 `../../etc/passwd`、`a/../../b` | safeKey+前缀双重校验（artifact/storage.go:73-95） | 集成（security_validation_test.go:41 已有，保留回归） |
| S20 | 路径穿越 | 下载响应 Content-Disposition 含 `../` | sanitizeFilename 清洗（artifact_handler.go:221） | Go 单测 |
| S21 | SSRF | registry endpoint 配 `http://127.0.0.1`、`169.254.169.254`、内网域名 | release 拒绝回环/私网/链路本地+DNS 全记录复查（endpoint_guard.go:24-135）；**非 release 放行（P2-1）** | 集成：release 模式负例矩阵；重定向每跳复检 |
| S22 | SSRF | endpoint 302 跳转至内网地址 | 每跳复检+3 跳上限，错误不透传下游响应体 | 集成：假 DNS/假 HTTP 服务 |
| S23 | Webhook 伪造 | Jenkins/ArgoCD/Git webhook 错误令牌、缺令牌、恒时比较旁路计时 | fail-closed+ConstantTimeCompare 401（pipeline_handler.go:423-430,481-488；git_webhook.go:125-143；argocd/webhook.go:115-120） | 集成（registry_webhook_test 已有部分，扩展 Git/Jenkins 负例） |
| S24 | Webhook 重放 | 抓包合法 webhook 原样重发 N 次 | **当前无时间戳/nonce 防线（P1-1），修复后断言 ±5min 窗外拒绝、nonce 幂等** | 集成：重放脚本（先记录现状为已知缺口） |
| S25 | 供应链/审计 | CI 断言：govulncheck 无已知漏洞、npm audit high+ 阻断、trivy 镜像扫描、敏感路由审计覆盖（改密/成员增删入表，P1-2） | 三道扫描门禁进 CI；auditRoutes 全覆盖写路由 | CI job（trivy/gosec 选配）+ 集成审计断言 |

### 本章说明

- S16~S20 为**已有防线的回归测试**（证据见上表），S24 为**已知缺口先记录后修复**；S15 的会话跨副本语义**待确认**（会话存储实现未逐行核实）。
- 优先执行顺序建议：S14（P0-1 关联）→ S7/S8（P0-2/P0-3 关联）→ S24（P1-1）→ 其余按 P2 批次。

## 第7章 性能测试方案

现有脚本：`backend/tests/k6/{login,list,deployment-poll}.js`，阈值统一 p95<500ms、失败率<1%（README.md:17）；login 会触发限流 429 使失败率阈值失真（README.md:46-50）。

| 测试场景 | 模拟数据规模/并发 | 性能阈值 (SLO) | 核心观测指标 | 潜在瓶颈假设 |
|---|---|---|---|---|
| K1 登录鉴权（现有 login.js） | ramping-vus 0→20 VU（60s 升/40s 保持/20s 降）；先造 500 用户 | p95<500ms、失败率<1%（限流 429 需在脚本区分阈值外判定） | http_req_duration、限流命中数、DB 连接池（db_pool_in_use/wait） | bcrypt 成本、limiter 锁竞争、连接池上限 |
| K2 应用/制品大列表（现有 list.js） | 20 VU；数据规模：1,000 应用 + 10 万 deployment_records + 5 万 artifacts（k6 setup 造数，现缺） | p95<500ms；深分页 p95<800ms | EXPLAIN 是否命中 0045~0047 复合索引（indexes_batch3_test 已断言单查询）、db_pool_wait | 缺索引的全表扫描、COUNT 深分页、artifact 大字段 |
| K3 部署状态轮询（现有 deployment-poll.js） | constant-vus 5 VU×3m（建议提至 50 VU）；造 200 个在途部署 | p95<500ms、失败率<1% | unideploy_deployment_duration_seconds、deployment_status_cache 命中率（ttlcache）、active_pollers | 状态缓存穿透打爆 DB、poller 每 key 5s 轮询叠加 |
| K4 高并发 SSE 连接（**新脚本，现缺**） | 500~1000 长连接 VU，每连接订阅 events/stream；后端每 5s 广播事件 | 建连 p95<300ms；断线重连成功率>99%；内存增幅线性 | unideploy_sse_clients、sse_events_dropped、容器 RSS、last_event_id 续传延迟 | 每连接 goroutine+channel 内存、广播 fan-out 锁竞争、outbox 积压放大事件量 |
| K5 WS 日志流（**新脚本，现缺**） | 100 并发 WS 日志订阅 + 构建产生 1k 行/s 日志 | 端到端日志延迟 p95<1s；无丢行（计数对账） | ws_ticket 签发耗时、Redis GETDEL 吞吐 | ws ticket Redis 往返、日志 fan-out、xterm 前端渲染 |
| K6 流水线触发风暴（**新脚本，现缺**） | 50 并发触发 DAG 流水线，每条 5 节点 | 触发 API p95<500ms；pipeline_run 入库无积压 | unideploy_pipeline_run_duration、platform_events 三件套、outbox_pending/oldest_age | engine scheduler 锁（engine_impl.go）、outbox dispatcher 5s 单线程批处理 |
| K7 审批+接管混合峰（**新脚本，现缺**） | 20 并发审批操作 + 5 并发 takeover scan/preview | p95<800ms；无死锁（pg_stat_activity 等待=0） | approval_wait 指标、0012 互斥索引冲突率、takeover sync 状态 | 互斥部分唯一索引冲突重试、scan 全表遍历 |

数据规模基准（K2 造数脚本建议入库 `backend/tests/k6/setup/`）：应用 1k、deployment 记录 10w、artifacts 5w、platform_events 50w（触发 retention 路径）、用户 500。容量结论可复现要求：每次跑前重置造数、产出基线报告入库 docs/（P2-11）。

观测栈：Prometheus 15s 抓取（prometheus-compose.yml）+ 24 个 unideploy_* 指标（metrics.go:16-142）+ http_requests_total/duration（middleware/metrics.go:16-31）；无 Grafana（P2-10），建议先补最小面板再压测。

**本章证据**：`backend/tests/k6/*.js` 与 README、`backend/internal/metrics/metrics.go`、`backend/internal/repository/ttlcache.go` 与 `deployment_status_cache.go`（缓存存在，命中率指标待确认是否有暴露）、`backend/migrations/0045~0048`、`backend/tests/integration/indexes_batch3_test.go`。

## 第8章 可执行测试计划

### 8.1 后端测试

```bash
cd backend
# 单元+集成（集成需本地 Postgres，TestMain 连 TEST_DB_URL；每个测试包自动创建独立 schema ut_<pkg>，
# 跨包默认并行互不污染；连不上即失败防假绿）
export TEST_DB_URL="postgres://postgres:postgres@localhost:5432/test_db?sslmode=disable"
go test ./...                              # 全量（CI 默认并行）
go test -race ./...                        # 竞态检测（ci.yml 同款）
go test ./pkg/... ./internal/pipeline/...  # 仅单元层快速回归
go test ./tests/integration/ -run 'TestMigration|TestIndexes' -v   # migration drift/executor/索引
go test -coverprofile=coverage.out ./... && go tool cover -func=coverage.out | tail -1   # 覆盖率（CI 门禁 55%）
go test -bench=. -benchmem ./internal/service/...                  # benchmark（现有基准函数待确认）
go vet ./... && golangci-lint run          # 静态检查
```

### 8.2 前端测试

```bash
cd frontend
npx tsc -b --force          # 类型检查（tsc -b 缓存会漏报，存疑加 --force）
npm run lint                # eslint
npm run test                # vitest run（492 用例基线，约 8-10 分钟）
npm run test -- src/api     # 仅 api 层快速回归
npx playwright install && npx playwright test   # E2E 冒烟 5 条（playwright.config.ts webServer 自举；暂无 test:e2e script）
npm run build               # tsc -b && vite build
npx vite build --mode production 2>&1 | tail -20   # 观察分包（antd/echarts/xterm chunk）
# 打包分析（如未装依赖则 npx 临时拉起）
npx rollup-plugin-visualizer@latest --template sunburst 2>/dev/null || echo "待确认：建议 vite.config 加 visualizer 插件"
```

### 8.3 部署校验

```bash
# compose 配置校验（不启动）
docker compose -f deploy/docker-compose.yml config -q
# 多副本形态（本地惯例：backend 必须 --scale 2）
docker compose -f deploy/docker-compose.yml up -d --scale unideploy-backend=2
# k8s dry-run + 结构校验（CI config-scan job 已含 promtool+kubeconform，ci.yml:105-130）
kubectl apply -f deploy/k8s/ --dry-run=client
kubeconform -strict -summary deploy/k8s/*.yaml
kustomize build deploy/overlays/prod | kubeconform -strict -summary -
promtool check rules deploy/prometheus/alerts.yml
promtool check config deploy/prometheus/prometheus-compose.yml
# 备份恢复演练（手工，P2-9）
kubectl create job --from=cronjob/unideploy-backup backup-manual-001
# 然后人工执行 restore-job 流程并验证数据完整
```

### 8.4 安全扫描

```bash
cd backend
govulncheck ./...                        # 已进 CI（ci.yml:61-64）
gosec -severity medium ./...             # 待接入 CI（P2-5）
cd .. && trivy fs --severity HIGH,CRITICAL .          # 仓库文件扫描（待接入）
trivy fs --scanners vuln frontend/package-lock.json    # 前端锁文件
cd frontend && npm audit --omit=dev --audit-level=high   # CI 现状：|| true 不阻断（P2-5）
npm audit --audit-level=high             # 含 dev 链，建议本地跑
# k6 性能（配合第7章）
cd backend/tests/k6 && k6 run login.js && k6 run -e POLL_VUS=50 list.js && k6 run deployment-poll.js
```

## 第9章 30/60/90 天改进路线图

### 30 天 — 短期止血（P0 全清 + P1 关键）

| 任务 | 关联风险 | 验收标准 |
|---|---|---|
| 多副本 Redis 强制化：release 多副本缺 REDIS_ADDR 启动 fail-fast + 降级告警 | P0-1 | 集成测试断言双副本无 Redis 时启动拒绝 |
| middleware/auth.go + permission.go 单测补齐 | P0-2 | 过期/版本/alg/scope 各 ≥1 用例，进入 CI 覆盖率 |
| auth/deployment/takeover 三大 handler httptest 契约测试 | P0-3 | 每个端点至少权限拒绝+参数非法 2 负例 |
| deployment_repository 状态机表驱动单测（先测后改，配合当前未提交改动） | P0-4 | 32 函数中条件迁移分支全覆盖 |
| webhook 重放防护（timestamp±5min + nonce） | P1-1 | S24 重放用例从"记录缺口"转绿 |
| 审计盲区修补：改密/成员增删入 auditRoutes + 启动时 diff 校验 | P1-2 | S25 审计断言通过 |
| E2E 进 CI：加 test:e2e script + CI job，先跑通现有 5 条冒烟 | P1-3 | CI 红绿门禁生效 |
| /metrics release 强制 METRICS_TOKEN | P1-6 | 无 token 访问 401 集成测试 |

### 60 天 — 中期建设（P1 收尾 + 缺口矩阵补强）

| 任务 | 关联风险 | 验收标准 |
|---|---|---|
| shell.go 执行器测试 + native-builder SA 最小权限审计 | P1-4 | 超时/截断/注入负例全绿；SA 权限清单评审 |
| artifacts 存储切 MinIO/S3 后端，解除 RWO×2 副本冲突 | P1-5 | 双副本制品读写集成测试 |
| SSH known_hosts/指纹配置支持 | P1-7 | 指纹不匹配拒绝测试 |
| SIGTERM 主动摘流（readiness 503 + preStop） | P1-8 | readiness_drain_test 扩展 SIGTERM 路径 |
| 前端补测：ErrorBoundary/ProtectedRoute/PipelineConsole/OAuthCallbackPage；vitest coverage 阈值 40%+ 进 CI | P2-3/P2-4 | 前端 CI 覆盖率门禁生效 |
| pkg 基础库补测：rt 错误分类、jwtx 反例、crypto 篡改、config Load | P2-2/P2-6 | pkg 覆盖率≥70%（待确认基线） |
| k6 造数 setup + K2/K3 放量 + 基线报告入库 docs | P2-11 | K1~K3 在 10w 记录规模出基线数据 |
| git_webhook 单测 + registry_webhook_test 更名；LDAP 假服务集成测试 | P2-7/P2-8 | 缺口矩阵 webhook/LDAP 转"有" |

### 90 天 — 长期优化（P2 收尾 + 体系化）

| 任务 | 关联风险 | 验收标准 |
|---|---|---|
| trivy + gosec + npm audit 阻断化进 CI | P2-5 | 三道扫描门禁全绿基准 |
| 新增 K4~K7 性能场景（SSE 500 连接/WS 日志/流水线风暴/审批峰） | 第7章 | 全场景出基线并纳入发布前检查 |
| Grafana 最小面板（部署成功率/延迟/SSE/outbox 四板）+ SLI/SLO 定义 | P2-10 | 与 alerts.yml 12 条告警联动 |
| 备份恢复演练制度化：RESTORE_DRILL.md + 季度演练 | P2-9 | 演练记录归档 |
| outbox failed 告警 + Redis 密码强制 + 托管/哨兵评估 | P2-12 | 告警规则上线 |
| 文档再同步：PLATFORM_SNAPSHOT 自动化再生成、CHANGELOG 补 0040~0048 | P2-10 | 文档与 48 migration 零漂移 |
| 关键旅程 E2E 扩展至第5章 J6/J9~J17 操作流 | 第5章 | 冒烟 5 条 → 旅程 ≥12 条 |

## 第10章 结论与证据索引

### 10.1 最终结论

**一句话定性：UniDeploy 是一个测试工程化水准"良好"（32/45，71 分）的平台——集成测试与故障注入设计精良、安全设计成熟，但覆盖呈哑铃型，handler/middleware/repository 三个横切层与多副本 Redis 降级、E2E 缺位是上线扩容前必须闭环的四类 P0/P1 风险。**

### 10.2 核心证据与文件路径索引

| 类别 | 路径 | 用于 |
|---|---|---|
| 后端集成测试 | `backend/tests/integration/`（58 文件：approval_race、artifact_upload_race、gitops_concurrency、ordering/rollback_failpath、deployment_recovery/stale、migration_drift/executor、contract_drift、security_validation、indexes_batch3、readiness_drain、leader_election、reencrypt、oauth_role） | 维度 A/B/F 评分、第5章映射 |
| 后端单元测试分布 | `backend/internal/handler/`（27 文件 2 测试）、`backend/internal/middleware/`（16 文件 6 测试）、`backend/internal/repository/`（26 文件 3 测试）、`backend/internal/service/`（44 文件 36 测试） | P0-2/P0-3/P0-4、第3章矩阵 |
| 安全核心实现 | `backend/internal/registry/endpoint_guard.go`、`backend/internal/middleware/{auth,ws_ticket,audit,metrics_auth}.go`、`backend/internal/gitops/lock.go`、`backend/pkg/crypto/aes.go`、`backend/pkg/jwtx/jwt.go`、`backend/internal/service/login_limiter.go`、`backend/internal/pipeline/redact.go`、`backend/internal/pipeline/executors/{shell,ssh_deploy,buildkit,git_clone}.go`、`backend/internal/webhook/git_webhook.go`、`backend/internal/handler/pipeline_handler.go` | 维度 D、第6章 S1~S25 |
| 状态机热点 | `backend/internal/repository/deployment_repository.go`（588 行/32 函数，git status: M） | P0-4 |
| 可观测性 | `backend/internal/metrics/metrics.go`（24 指标）、`backend/internal/middleware/metrics.go`、`backend/cmd/server/main.go:585-602`（优雅退出）、`deploy/prometheus/{alerts.yml,prometheus-compose.yml}`（12 条告警） | 维度 G、K1~K7 |
| 部署清单 | `deploy/docker-compose.yml`、`deploy/k8s/{backend-deployment,redis,backup-cronjob,restore-job,secrets}.yaml`、`deploy/k8s/kustomization.yaml`、`deploy/overlays/{dev,prod}` | 维度 H、P1-5/P2-9/P2-12 |
| CI | `.github/workflows/ci.yml`（backend 覆盖率 55% 门禁、govulncheck、race、kubeconform/promtool；无 e2e/镜像扫描） | P1-3/P2-5、第8章 |
| 前端测试 | `frontend/src/**/*.test.ts(x)`（70 个）、`frontend/e2e/smoke.spec.ts`（5 用例）、`frontend/playwright.config.ts`、`frontend/vite.config.ts:33-42`、`frontend/package.json` | 维度 C、P2-3/P2-4 |
| k6 | `backend/tests/k6/{login,list,deployment-poll}.js`、`backend/tests/k6/README.md` | 维度 E、第7章 |
| 文档 | `docs/ARCHITECTURE.md`、`docs/DEPLOYMENT.md`、`docs/MULTI_REPLICA_VERIFICATION.md`、`docs/PLATFORM_SNAPSHOT.md`（过时）、`docs/PIPELINE_DAG_DESIGN.md`（标待确认）、`CHANGELOG.md`（缺 0040+） | 维度 I、P2-10 |
| 待确认项 | `race_on_test.go`/`race_off_test.go`/`deployment_takeover_safe_test.go`（未发现）；S15 会话跨副本语义；k6 benchmark 基准函数；pkg 覆盖率基线 | 第1.4/6/8/9章标注 |
