# 备份恢复演练记录

> 频率要求：季度演练（P2-9）。本文件记录每次演练的环境、步骤、结果与发现，模式对齐 `MULTI_REPLICA_VERIFICATION.md`。
> 生产就绪判定（设计审查 2026-11-11）：P0-A/B 清零 + 本演练通过后可上线。

## 演练一：2026-11-11（上线前首次全流程演练）

### 环境与对象

| 项 | 值 |
|---|---|
| 环境 | 本机 compose（deploy_default 网络），`unideploy-postgres`（postgres:15） |
| 源库 | `unideploy`（开发环境真实数据：8 应用 / 44 部署记录 / 42 构建运行 / 532 审计日志 / 5 用户） |
| 方式 | 一次性 `postgres:15` 容器挂载 `scripts/db-backup` 真实脚本执行（不经宿主机 pg_dump，模拟容器化生产形态的网络内连接） |
| 凭据 | 经 `--env-file`（600 权限）注入 `DATABASE_URL`，演练后即删 |

### 步骤与结果

| 步骤 | 命令 | 结果 |
|---|---|---|
| 1. 备份 | `backup.sh`（pg_dump -Fc custom 格式） | ✅ `unideploy_20261111_110659.dump`（371K） |
| 2. 恢复演练 | `verify.sh`（随机后缀临时库 → pg_restore → 逐表 `SELECT count(*)`） | ✅ **28 张业务表全部恢复并抽查通过**，行数与源库一致（users 5 / deployment_records 44 / audit_logs 532 / platform_events 494 等），临时库自动清理 |
| 3. 恢复入口实测 | `restore.sh --clean`（交互确认 y）→ 独立 scratch 库 | ✅ `--clean --if-exists` 幂等重放通过（scratch 库重复存在时直接恢复成功），恢复后抽查 users 5 / deployment_records 44 / audit_logs 532 与源库一致 |
| 残留检查 | pg_database 清点 | ✅ 0 个演练残留库 |

### 演练发现的脚本缺陷（已修）

1. **backup.sh 库名提取漏查询串**：`${DATABASE_URL%%\?}` 仅匹配单字符 `?` 后缀，URL 带 `?sslmode=disable` 时查询串漏进备份文件名（`unideploy?sslmode=disable_<ts>.dump`）。修正为 `${DATABASE_URL%%\?*}`（剥离 `?...` 整段）。
2. **verify.sh 临时库清理失败**：`dropdb` 位置参数遇带查询串的 URI 回落本地 socket（PG15 客户端实测），临时库残留。修正为 `psql "$MAINT_TARGET" -c "DROP DATABASE ... WITH (FORCE)"`（与建库同一连接方式），复跑验证清理成功。

### 遗留与提醒

- 备份文件不入库（`backups/` 已加 .gitignore）；演练 dump 保留于本机 `backups/` 作为证据。
- **现网（k8s）形态尚未执行实际备份**：`backup-cronjob.yaml` 部署后应跑一次手动触发（`kubectl create job --from=cronjob/unideploy-db-backup`）并核对 PVC 产物；S3 异地上传（5.2）落地后补一轮含对象存储的演练。
- 备份告警闭环（KubeJobFailed + 新鲜度）见修复清单 5.2，未实施前备份失败仍靠人工发现。

### 结论

**备份可恢复，三脚本全链路（backup → verify → restore --clean）通过。上线判定中的「备份恢复演练」门槛达成。**

## 演练二：2026-11-15（K8s + 对象存储形态，部分通过）

> 对应路线图 E3「异地备份恢复与密钥配套」。演练一已覆盖 compose 形态三脚本；本轮补 K8s CronJob
> 备份 → 对象存储 → 真实下载 → 隔离库恢复 → 解密与制品可下载 → RPO/RTO。
> **当前状态：恢复侧全绿（备份产物 → 隔离库恢复 → 30 表行数一致 → 迁移幂等 → 密文可解密 → 制品上传下载 SHA 一致）；
> 对象存储上传/下载腿未通过，阻塞在 s5cmd 镜像的内网来源**（见发现 1 与待办）。E3 整体保持未勾。

### 环境与对象

| 项 | 值 |
|---|---|
| 环境 | kind `unideploy` / ns `unideploy-drill`（E1/E2 演练同一套） |
| 源库 | `unideploy` 1034 MB（阶段三仿真数据，经 retention 清理后现值见下表） |
| 对象存储 | 集群内 MinIO，`S3_ENDPOINT=http://unideploy-minio:9000`，`S3_BUCKET=unideploy-artifacts`，备份前缀 `unideploy/` |
| 备份入口 | `kubectl create job --from=cronjob/unideploy-db-backup unideploy-db-backup-e3` |
| 隔离恢复目标 | 新库 `unideploy_e3`（不复用 `unideploy_restore`，便于与 E1 副本对照） |
| 恢复方式 | 一次性 Pod `e3-restore`（postgres:15 + PVC `unideploy-db-backup`），执行**与 `restore-job.yaml` 完全同款**的 `pg_restore --clean --if-exists --exit-on-error --no-owner` |
| 验证副本 | Deployment `unideploy-backend-e3`（镜像 `unideploy/backend:drill`，`DB_NAME=unideploy_e3`、`LEADER_ELECTION=off` 不与现网争抢选主）+ 同名 Service，port-forward 18099 |

### 步骤与结果

| 步骤 | 时刻 | 结果 |
|---|---|---|
| 1. 首次触发备份 Job | 17:33:22 | ❌ 卡在 `Init:0/1` 超 4 分钟，init 容器持续 `Pulling ghcr.io/peak/s5cmd:v2.3.0`（发现 1） |
| 2. 预加载 s5cmd 镜像后重跑 | 17:41:46 | ⚠️ 本地备份成功 `/backups/unideploy_20261115_094147.dump`（172 MB，`pg_dump` 约 11 s），**远端上传失败、Job Failed**（发现 2）；Job 17:45:24 结束，失败耗时几乎全在打往 AWS 端点的重试 |
| 3. 备份产物核对 | — | ✅ 179,724,909 字节，sha256 `9cb746f710784abb632a89cde115b2c8cffd44fb14b9d3a25ba5876cf03cff1a` |
| 4. 源库逐表精确行数基线 | 18:52:53 | ✅ 30 张表（users 50 / applications 300 / environments 30 / deployment_records 27,162 / pipeline_runs 20,000 / pipeline_run_nodes 80,000 / audit_logs 1,991,516 / artifacts 5,000 / platform_events 192,154 / schema_migrations 53 …） |
| 5. 建隔离库 + 产品同款 flags 恢复 | 18:54:21 完成 | ✅ `CREATE DATABASE unideploy_e3` → `pg_restore` **33 s、0 warning、public 30 张表** |
| 6. 恢复库 vs 源库逐表比对 | 18:54:34 / 18:54:35 | ✅ **30/30 张表行数完全一致**；源库两次快照（18:52:53 与 18:54:35）无漂移，排除比对期间写入干扰 |
| 7. 临时 backend 起在恢复库上 | 18:57:32 → 18:57:38 | ✅ **6 s ready**；日志 `SQL 迁移执行完成 applied=0 skipped=53`（恢复库已含全部迁移，迁移器幂等接管，advisory lock 按库隔离不影响现网） |
| 8. 登录 + 环境 test-connection | 18:59:03 | ✅ admin 登录成功（JWT_SECRET 与 users 口令哈希均可用）；`e2-drill` 环境 **k8s `ok=true` v1.34.0 + ArgoCD `ok=true`（42 ms）双绿** → 库内 kubeconfig / ArgoCD token 密文用现网 `SECRET_ENCRYPT_KEY` 可解密 |
| 9. 制品上传 → 下载 | 18:59:46 → 18:59:52 | ✅ 2 MiB 随机文件经恢复库 backend 上传（201，90 ms）→ 下载（200，54 ms），sha256 `4406a93bccdbbc329784c21ebc31a972b608482d116a3293c6c952235c98e48c` **上传/下载/原文件三方一致，`cmp` 字节级一致**；演练制品已 DELETE 清理 |
| 10. 存量仿真制品行下载 | 19:00:12 | ⚠️ 404 `40401 制品文件不存在或已被清理`——阶段三只灌了 DB 行、MinIO 无对应对象（发现 4）。产品降级正确，非恢复缺陷 |
| 11. 对象存储真实下载 → 恢复 | — | ❌ 未执行：上传腿未打通，桶内无本轮备份对象（阻塞项） |

### 演练发现

1. **备份链路硬依赖外部镜像，受限网络下静默不产出**：`backup-cronjob.yaml` 与 `restore-job.yaml`
   的 init 容器都取 `ghcr.io/peak/s5cmd:v2.3.0`。本轮实测该地址在节点内拉不动（宿主机 Docker
   加速器只代理 docker.io，ghcr 直连 EOF；DaoCloud ghcr 代理不在白名单），init 容器长时间
   `Pulling`——Job **既不 Complete 也不 Failed**，`KubeJobFailed` 告警不会触发，只有备份新鲜度
   告警能兜底。该 CronJob 自 2026-11-14 创建以来 `LAST SCHEDULE` 一直为空，即从未成功产出备份。
   **生产必须把 s5cmd 镜像收入私有仓库或安装时预加载**，不能依赖公网 ghcr。
   - 本轮偏差（已获用户纠正）：为打通链路曾从 GitHub Releases 取官方 v2.3.0 二进制
     （`s5cmd version` = v2.3.0-991c9fb，静态 ELF aarch64；该 release 无 checksums 资产）
     以节点已有 alpine 为底自建镜像并 `kind load`。**用户要求不使用 GitHub**，该自建镜像待撤换为
     内网镜像源后重跑，本轮上传结果不作为 E3 通过证据。
2. **s5cmd 不认 `S3_ENDPOINT`，备份被发往 AWS（缺陷，已修）**：清单只注入平台的 `S3_ENDPOINT`，
   而 s5cmd 认的是 `--endpoint-url` / **`S3_ENDPOINT_URL`**（`s5cmd --help` 实测）。结果请求打到
   `https://unideploy-artifacts.s3.amazonaws.com/unideploy/...`，报 `fetching region failed` /
   `EOF`，Job Failed。两重风险：配了真 AWS 凭据时**内网备份会被传到 AWS**；日志先打
   「本地备份成功」，值班易误判已有异地备份。原注释「s5cmd 原生识别 S3_ENDPOINT 环境变量」是错的。
   - 修复：`backup-cronjob.yaml`、`restore-job.yaml` 均把 Secret 的 `S3_ENDPOINT` 同时注入为
     `S3_ENDPOINT_URL`（一处映射覆盖 cp/ls/rm 全部调用），纠正注释，`TROUBLESHOOTING.md` 补症状行。
     两份清单 `kubectl apply --dry-run=server` 通过，渲染结果确认各含 1 处 `S3_ENDPOINT_URL`。
   - 待验证：修复后重跑备份，确认对象落在 MinIO 而非 AWS，且 `ls`/30 天清理同样走自定义 endpoint。
3. **备份与制品共用一个桶**：`S3_BUCKET=unideploy-artifacts`，备份走 `unideploy/` 前缀。两者保留
   策略不同（备份 30 天自动清理 vs 制品按业务生命周期），同桶易互相影响，建议生产用独立备份桶。
4. **仿真制品行没有真实对象，制品校验必须用「新上传→下载」**：阶段三灌注的 5,000 条 artifacts 只有
   DB 行，MinIO 内无对应对象，恢复后下载返回 `40401 制品文件不存在或已被清理`。这是演练数据保真度
   问题（产品降级正确、不崩），但意味着**「存量制品可下载」这条判据在仿真库上无法成立**；本轮以
   新上传 2 MiB 文件的三方 SHA 一致作为制品链路证据。生产验收须用真实制品重跑。
5. **演练行数基线不能用阶段三的目标值**：`retention.cleaner`（`backend/cmd/server/leader_tasks.go:202`，
   24 h 一轮 + 0~30 min 抖动）已按保留策略裁剪老化仿真数据，deployment_records 从 50,005 降到 27,162、
   audit_logs 从 2,000,026 降到 1,991,516。**这不是丢数据**，比对基线必须取 dump 时刻的源库快照
   （本轮取两次快照确认无漂移）。

### RPO / RTO（本轮实测分项）

| 分项 | 实测 | 说明 |
|---|---|---|
| RPO（数据丢失窗口） | **最坏 24 h** | CronJob `0 2 * * *` Asia/Shanghai，每日一份；未做 WAL 归档/PITR。要压到分钟级需另上连续归档（本轮未实施） |
| 备份产出 `pg_dump` | **约 11 s** | 1034 MB 库 → 172 MB custom dump（17:41:47 → 17:41:58） |
| 取回备份 | **未实测** | 对象存储下载腿阻塞；PVC 内取文件为本地 cp，可忽略 |
| 恢复 `pg_restore` | **33 s** | 产品同款 `--clean --if-exists --exit-on-error --no-owner`，172 MB dump → 30 表，0 warning |
| 起服务到 ready | **6 s** | 临时 backend 含迁移 `applied=0 skipped=53`、DB 连接池与路由装配 |
| 业务可用性验证 | **约 1 min** | 登录 + 环境双绿 + 制品上传下载（人工操作时间，非系统耗时） |
| **恢复侧合计** | **约 40 s + 取回时间** | 不含建库/改连接串/切流等人工步骤 |

口径提醒：以上是**「隔离库恢复 + 临时副本验证」**路径的实测值，不是生产 in-place 恢复的 RTO。
生产走 `restore-job.yaml` 覆盖主库时还要加上：停写/摘流、Job 调度与镜像拉取、安全备份（恢复前
`pg_dump` 当前库，约 11 s）、恢复后前端与 Ingress 复位。这些本轮未实测，**不得把 40 s 当作承诺 RTO**。

### 待办（阻塞项与后续判据）

- **阻塞**：取得内网 s5cmd（或 `minio/mc`）镜像地址 → 改两份清单 image → 撤掉 GitHub 来源自建镜像
  （宿主机 + kind 节点各一份）→ 重跑备份。
- 已完成（本轮）：PVC 备份产物核对（大小/SHA）→ 恢复至 `unideploy_e3` → 30 表行数与源库一致
  → 临时 backend 迁移 `applied=0 skipped=53`、加密配置可解密（环境 test-connection 双绿）、
  制品上传下载 SHA 与字节级一致 → RPO/RTO 分项记录。
- 待补判据：对象存储**真实下载** dump（记录耗时/大小/SHA，与上传前 SHA 比对）→ 用下载回来的文件
  再走一次恢复（证明异地副本本身可恢复，而非只证明 PVC 内文件可恢复）→ 确认 `ls`/30 天清理同样
  走自定义 endpoint（发现 2 修复的完整验证）。
- 异地属性打折：本轮对象存储是**集群内 MinIO**，与数据库同集群，只验证了「离开 PG 存储 + 经对象存储
  取回」的链路，不构成真异地；真异地需生产对象存储到位后补一轮（与 E2 同款部分覆盖标注）。
- 演练残留（收尾时清理，需确认）：库 `unideploy_e3`、Pod `e3-restore`、Deployment/Service
  `unideploy-backend-e3`、Failed 的备份 Job；主库 `unideploy` 保留作后续演练源。
