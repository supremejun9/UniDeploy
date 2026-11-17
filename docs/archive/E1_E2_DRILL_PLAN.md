# E1/E2 演练方案（首次部署前 · 方案 A「安装即演练」）

> 依据：`docs/PRODUCTION_READINESS_PLAN.md` 第 9 节 E1/E2 定义 + 第 3 节第 2 项硬门槛。
> 形态裁定（2026-11-14）：当前无任何在跑部署（首次部署前演练），目标形态为 K8s overlay；
> E1 由「存量库迁移演练」变形为「建库 + 全量迁移 + 升级路径预演」，升级演练以 schema 降级模拟等效覆盖。
> 本文件是执行手册：前置准备、分步命令、每步判据、记录模板。执行由部署方操作，本方案不构成生产授权。

## 1. 目标与映射

| 路线图条目 | 本方案覆盖 |
|---|---|
| 第 2 项：目标 postgres:15 镜像 TLS 私钥权限实活启动 | 阶段一 |
| E1：现用库升级演练（变形：建库迁移 + 升级预演 + 失败恢复） | 阶段二/三/四/五 |
| E2：Secret、证书与外部依赖最小权限验证 | 阶段一/二/六 |
| 顺手验证：overlay 严格校验产物在真集群可用 | 阶段二 |

非目标（后续单独演练）：E3 异地备份恢复（依赖对象存储就绪）、E4 告警送达、E5 压测/滚动升级/杀副本、E6 有状态单点决策。

## 2. 前置准备清单（部署方提供）

| # | 项 | 要求 | 缺省处理 |
|---|---|---|---|
| P-1 | K8s 演练集群 + 独立命名空间 | `unideploy-drill`（与生产命名空间隔离，演练后整体清理） | 必需 |
| P-2 | 镜像 | backend/frontend 当前版本镜像推入真实镜像仓库 | 必需 |
| P-3 | 对象存储 | 真实 S3 或演练集群内 MinIO（release 模式 S3 为必填校验项，不可跳过） | 必需 |
| P-4 | ArgoCD | 服务端 URL + 专用 token（最小权限，见 §6 矩阵） | 已有 |
| P-5 | Git + 镜像仓库 | 只读账号/deploy key + pull 凭据 | 已有 |
| P-6 | Secret 材料 | DB 口令、DB TLS 证书链、JWT 密钥、加密密钥（32B）、OAUTH2_ISSUER、初始管理员口令 | 必需 |

明确不在本次范围（列为遗留）：SSO/OIDC 与告警网关接入（B11/OAUTH2_ISSUER 可先用占位签发方，告警送达属 E4）。

## 3. 阶段一：第 2 项硬门槛——目标 PG 镜像 TLS 实活启动

1. 应用 overlay（postgres StatefulSet 先行）：`kustomize build overlays/prod | kubectl apply -n unideploy-drill -f -`（仅 postgres 资源，或先 apply 全量再删 backend）。
2. 判据（全部满足才算过）：
   - postgres:15 Pod 就绪，日志含 `database system is ready to accept connections` 且 `ssl=on`；
   - TLS 私钥权限：`kubectl exec` 核对 `tls.key` 属主 root:postgres、模式 0640，postgres 进程可读（fd6f7a19 配置的实活确认）；
   - 从集群内跳板 Pod 用 `psql "sslmode=require"`（及配置 verify-full 时的证书校验）连通；
   - 明文连接被拒（`sslmode=disable` 连接失败，pg_hba hostssl-only 生效）。
3. **此项通过即可在路线图勾掉第 2 项。**

## 4. 阶段二：全栈安装 + 全量迁移

1. 注入 §6 Secret 清单，`kustomize build overlays/prod | kubectl apply -n unideploy-drill -f -`。
2. backend 启动即执行内嵌迁移（advisory lock 单连接、按文件序、`schema_migrations` 记版本、10 分钟预算）。
3. 判据：
   - `schema_migrations` 行数 = 迁移文件数（当前 53 个文件，最高版本 0054），无重复版本；
   - backend Pod 就绪，`/healthz`（或等价探针）通过；前端可登录（初始管理员）；
   - MigrationDrift 语义核对：模型与库结构一致（抽查 pipeline_runs 租约三列、deployment_records.idempotency_key、artifacts 部分唯一索引存在）。
4. 首次登录后建 1 应用 + 1 环境（ArgoCD 真实 URL/token），跑一次真实部署链路冒烟（构建或手工上传制品 → 部署 → ArgoCD 同步成功），确认外部依赖全链通。

## 5. 阶段三：仿真数据灌注（生产规模）

以 SQL 批量生成（`generate_series` 为主，脚本留存 `scripts/drill/`），目标量级：

| 表 | 目标行数 | 说明 |
|---|---|---|
| users | 50 | 含自定义角色 |
| applications / environments | 300 / 30 | |
| deployment_records + approvals | 50,000 / 5,000 | 含各状态分布 |
| pipeline_runs + run_nodes | 20,000 / 80,000 | 含终态/失败分布 |
| audit_logs | 2,000,000 | 最大表，验证备份体积与查询 |
| artifacts（记录） | 5,000 | 物理文件不必真实灌注（存储后端留少量真实对象即可） |
| platform_events | 200,000 | |

判据：灌注后核心列表/详情接口响应正常（抽 3 个页面），`vacuum analyze` 完成；记录灌注耗时与库体积（后续 E3 备份演练复用该库作源）。

## 6. 阶段四：升级路径演练（E1 核心，schema 降级模拟）

首次部署没有「上一版本」，用「dump 回灌 + 手工降级」等效覆盖增量迁移接管路径：

1. `pg_dump -Fc` 全量备份阶段三的库（留存演练证据）。
2. 在**副本库**恢复该 dump；手工降级到升级前形态：
   - 执行 `backend/migrations/0053_pipeline_run_lease.sql`、`0054_deploy_idempotency.sql` 文件内注释的对称回滚 SQL（删列/删索引）；
   - `DELETE FROM schema_migrations WHERE version IN (53, 54);`
3. 用当前版本镜像重启 backend（连副本库）：迁移器应接管增量迁移。
4. 判据：
   - 启动日志 `applied=2 skipped=51`（恰好两个增量文件）；
   - 数据无损：deployment_records / pipeline_runs 行数与降级前一致（`idempotency_key` 回填 NULL、租约三列回填默认值）；
   - 功能抽查：部署列表、DAG 运行列表、制品列表正常。
5. 制度化说明：从第二次发布起，每次发布前用演练库 dump 重复本阶段（恢复 → 真实新版本镜像升级），替代降级模拟。

## 7. 阶段五：故障注入

| # | 注入 | 方法 | 判据 |
|---|---|---|---|
| F-1 | 迁移中途杀 backend | 全新库重启安装，`pg_stat_activity` 见迁移语句执行中时 `kubectl delete pod backend --force --grace-period=0` | 新 Pod 接管续跑迁移至完成；`schema_migrations` 无重复版本；应用正常。半应用文件（如 CONCURRENTLY 索引）按迁移器失败重试语义自愈，不能需要人工修库 |
| F-2 | 迁移中杀 postgres | F-1 时机 `kubectl delete pod postgres` | backend 迁移报错进入重启循环（无 panic/数据损坏）；PG 重新就绪后下一轮启动完成迁移；advisory lock 随旧会话消失自动释放（无死锁残留） |
| F-3 | 二次启动幂等 | 正常完成迁移后重启 backend | 日志 `applied=0`、全部 53 个文件 skipped；应用正常 |
| F-4 | 依赖故障可见性 | 停 ArgoCD token（改错 token）→ 触发一次部署 | 部署创建/同步以明确错误失败并落事件，节点/部署记录状态收敛为失败，不悬挂 |

## 8. E2 验证矩阵（与阶段二/四合并执行）

| 依赖 | 验证方法 | 判据 |
|---|---|---|
| DB 凭据/TLS | 阶段一 + backend 连接（sslmode=require/verify-full） | 连通且明文被拒；backend DB 角色非超级用户、仅拥有本 schema |
| 加密密钥/JWT | 启动 + 登录 + 制品上传下载往返 | 内容可解密（跨重启取回制品 SHA 一致）；token 过期/改密失效 |
| OAUTH2_ISSUER | release 模式缺省启动 | **拒绝启动**并指明缺 OAUTH2_ISSUER（fail-fast 生效） |
| S3 对象存储 | release 模式缺省启动 + 制品上传 | 缺 S3 拒绝启动；配置后上传/下载/删除物理对象生效（抽查存储桶对象） |
| ArgoCD token | 真实部署冒烟 + 负向：尝试非授权操作（删应用/改仓库） | 部署链路通；越权操作被 ArgoCD 拒绝（403），UniDeploy 侧错误可见 |
| Git 只读账号 | 接管/GitOps 读取仓库 | 只读可拉；负向推送被拒 |
| 镜像仓库 pull 凭据 | 拉私有镜像的业务部署冒烟 | imagePullSecret 生效，Pod Running |
| 无示例口令/空 endpoint | release 启动核对 | 默认口令/空 endpoint 均拒绝启动（D20/D22 校验生效） |

## 9. 记录模板

演练记录写入 `docs/E1_E2_DRILL_RECORD.md`（格式对齐 `docs/RESTORE_DRILL.md`：环境与对象 / 步骤与结果 / 发现的缺陷 / 遗留与提醒 / 结论）。每阶段记录：开始/结束时间、关键命令、判据逐项勾选、日志证据留存位置、发现的缺陷与处置。

## 10. 回退与清理

- 演练全程限定 `unideploy-drill` 命名空间；演练后 `kubectl delete namespace unideploy-drill` + 删除演练 S3 前缀对象 + 清理演练 Secret。
- 不触碰生产命名空间与生产数据；演练镜像与生产镜像同 tag 时，生产部署前必须以生产 Secret 重新走阶段一/二（演练通过 ≠ 生产就绪声明）。

## 11. 授权边界

本方案由用户确认后仅作为执行手册；实际执行（集群操作、ArgoCD/Git/Registry 接入、Secret 注入）由部署方操作或逐项授权。演练结果回填路线图 E1/E2 与第 2 项状态，不提前勾选。
