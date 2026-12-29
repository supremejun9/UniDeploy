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

## 演练二：2026-11-15（K8s + 对象存储形态，链路全绿 / 真异地待补）

> 对应路线图 E3「异地备份恢复与密钥配套」。演练一已覆盖 compose 形态三脚本；本轮补 K8s CronJob
> 备份 → 对象存储 → 真实下载 → 隔离库恢复 → 解密与制品可下载 → RPO/RTO。
> **当前状态：全链路通过**——备份 Job 18 s Complete（PVC + MinIO 双产物）→ 对象存储真实下载 1 s、
> SHA 与原件一致 → **产品 `restore-job.yaml` 走 `s3://` 路径**恢复到隔离库 52 s、30/30 表行数一致
> → 迁移 `applied=0 skipped=53` → 环境 test-connection 双绿（密文可解密）→ 制品上传下载 SHA 与字节级一致
> → 30 天清理选择逻辑 dry-run 验证。
> **E3 仍保持未勾**，唯一剩余判据是**真异地**：对象存储是集群内 MinIO，与 DB 同故障域。
> **用户裁定（2026-11-15）**：「存量制品可下载」接受新上传等效的变形覆盖（发现 4：仿真行无真实对象、
> 产品 404 降级正确）；「真异地」不接受——同故障域下一次集群故障会同时丢库与备份，与 E1「无存量库」不等价。

### 环境与对象

| 项 | 值 |
|---|---|
| 环境 | kind `unideploy` / ns `unideploy-drill`（E1/E2 演练同一套） |
| 源库 | `unideploy` 1034 MB（阶段三仿真数据，经 retention 清理后现值见下表） |
| 对象存储 | 集群内 MinIO，`S3_ENDPOINT=http://unideploy-minio:9000`，`S3_BUCKET=unideploy-artifacts`，备份前缀 `unideploy/` |
| 备份入口 | `kubectl -n unideploy-drill create job --from=cronjob/unideploy-db-backup unideploy-db-backup-e3b` |
| S3 客户端 | **rclone v1.76.0**（`rclone/rclone:1.76.0`，公网拉取，digest `sha256:7cbeec24a44f…`）；原 s5cmd 与拟用的 minio/mc 均不可得，见发现 1 / 6 |
| 隔离恢复目标 | 新库 `unideploy_e3`（不复用 `unideploy_restore`，便于与 E1 副本对照） |
| 恢复方式 | 两轮：①一次性 Pod `e3-restore`（postgres:15 + PVC）执行与 `restore-job.yaml` 同款 flags，源为 PVC 内 dump；②**产品 Job 本体** `unideploy-db-restore-e3`（由 `restore-job.yaml` 渲染，仅改 `BACKUP_FILE=s3://…` 与 `PGDATABASE=unideploy_e3`，不覆盖主库） |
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
| 11. 换 rclone 后重跑备份 Job | 19:25:16 → 19:25:34 | ✅ **18 s Complete**：本地 `/backups/unideploy_20261115_112518.dump`（172 MB）+ **远端上传成功** `s3://unideploy-artifacts/unideploy/unideploy_20261115_112518.dump`；30 天清理无过期对象（空操作，无报错） |
| 12. 对象存储独立下载 + SHA 比对 | 19:27 | ✅ Pod `e3-s3-verify`：桶内对象 179,724,916 字节，**下载 1 s**，sha256 `b1c0a100673ad77b6696a003e8690f7da5aaa6b06fc71996064ff415e3719550` **与 PVC 本地原件逐字节一致**；`rclone lsl` 修改时间 11:25:30Z 与上传时刻吻合 |
| 13. **产品恢复 Job 走 s3:// 路径** | 19:26:44 → 19:27:36 | ✅ **52 s Complete**，分项：安全备份当前库 11 s（19:26:46→19:26:57）→ rclone 下载 **1 s**（→19:26:58）→ `pg_restore --clean --if-exists --exit-on-error --no-owner` **34 s**（→19:27:32）→ 验证 30 表、users 50 / roles 6 / applications 300 / deployment_records 27,162；回滚保险 `pre_restore_20261115_112646.dump` 已产出 |
| 14. S3 恢复库逐表比对 | 19:28 | ✅ **30/30 与源库一致**，且与步骤 5（PVC 源恢复）结果**零差异**——两条取回路径等价 |
| 15. 30 天清理选择逻辑 | 19:28:57 | ✅ `--min-age 30d` 实跑无过期对象、无报错；`--min-age 0s --dry-run` 精确选中 `unideploy_20261115_112518.dump`；同前缀放入 `keep_me.txt` 后**不被选中**（`--include "unideploy_*.dump"` 生效），探针已删 |
| 16. S3 恢复库上复验业务 | 19:29:09 → 19:30 | ✅ 重启临时 backend：**迁移 `applied=0 skipped=53`**；admin 登录 200；`e2-drill` test-connection **k8s v1.34.0 + ArgoCD 双绿（21 ms）**；制品上传 201 → 下载 200，sha256 `4406a93b…` 三方一致 + `cmp` 字节级一致，演练制品已删 |

### 演练发现

1. **备份链路硬依赖外部镜像，受限网络下静默不产出（已修）**：`backup-cronjob.yaml` 与 `restore-job.yaml`
   的 init 容器原取 `ghcr.io/peak/s5cmd:v2.3.0`。本轮实测该地址在节点内拉不动（宿主机 Docker
   加速器只代理 docker.io，ghcr 直连 EOF；DaoCloud ghcr 代理不在白名单），init 容器长时间
   `Pulling`——Job **既不 Complete 也不 Failed**，`KubeJobFailed` 告警不会触发，只有备份新鲜度
   告警能兜底。CronJob 02:00 的调度产物同样卡死（演练中见 `unideploy-db-backup-29911320` 长期
   Running 0/1，`concurrencyPolicy: Forbid` 下后续调度全被跳过）。
   - 修复：①客户端换成公开可得的 `rclone/rclone:1.76.0`（见发现 6）；②两份清单加
     `activeDeadlineSeconds`（备份 1800 s / 恢复 3600 s），拉镜像卡死到点强制 Failed，让
     `KubeJobFailed` 能触发；③`TROUBLESHOOTING.md` 补 `Init:0/1` 长期 Pulling 症状行。
   - **生产仍须把客户端镜像收入私有仓库或安装时预加载**——公网可得 ≠ 受限网络可得，本轮 kind
     节点也是 `kind load` 预加载后才跑通。
   - 本轮偏差（已撤销）：为打通链路曾从 GitHub Releases 取 s5cmd v2.3.0 二进制自建镜像并 `kind load`。
     **用户要求不使用 GitHub**；该自建镜像已从宿主机 `docker rmi` 与节点 `crictl rmi` 双侧删除，
     `/tmp` 下二进制/压缩包/Dockerfile 一并清除，其结果不作为 E3 证据。
2. **S3 客户端未拿到自定义 endpoint，备份被发往 AWS（缺陷，已修并复验）**：原清单只注入平台的
   `S3_ENDPOINT`，而 s5cmd 认的是 `--endpoint-url` / `S3_ENDPOINT_URL`。结果请求打到
   `https://unideploy-artifacts.s3.amazonaws.com/unideploy/...`，报 `fetching region failed` /
   `EOF`，Job Failed。两重风险：配了真 AWS 凭据时**内网备份会被传到 AWS**；日志先打
   「本地备份成功」，值班易误判已有异地备份。原注释「s5cmd 原生识别 S3_ENDPOINT 环境变量」是错的。
   - 修复：换 rclone 后在脚本内**显式导出** `RCLONE_CONFIG_BACKUP_ENDPOINT="$S3_ENDPOINT"`，
     endpoint 非空时同时设 `PROVIDER=Other` + `FORCE_PATH_STYLE=true`（S3 兼容服务），
     为空才走 AWS 默认；凭证全部经环境变量传入，不进 argv。上传/列举/删除/下载共用同一套配置。
   - 复验通过：步骤 11 对象落在 MinIO（`rclone ls` 可见、`lsl` 时间吻合），步骤 12 下载 SHA 一致，
     步骤 15 的 `delete --dry-run` 同样走自定义 endpoint，全程无任何 AWS 端点请求。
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
6. **MinIO 官方已归档开源版并停止分发（选型级风险，需决策）**：用户指定改用 `minio/mc` 从公网取，
   实测**取不到**——`https://dl.min.io/client/mc/release/linux-arm64/mc` 返回 **410 Gone**，正文明确
   「The open-source MinIO Server, MinIO Client (mc) and MinIO KES projects are archived and no longer
   maintained. MinIO does not provide product support, security updates, or security advisories for them」；
   Docker Hub `minio/mc` 匿名拉取 denied、`quay.io/minio/mc` 与 `quay.io/minio/minio` unauthorized
   （对照组 `library/postgres` 正常，排除工具/网络因素）；`mirror.gcr.io/minio/mc` 仓库存在但标签为空，
   dockerproxy / 1ms.run / DaoCloud 均无缓存。
   - 处置：改用 **`rclone/rclone:1.76.0`**（公开维护、静态单二进制 78 MB、Alpine 带 sh，
     可原样沿用「init 拷二进制 → postgres:15 主容器」架构，不需要改主容器镜像）。
   - **连带风险（超出 E3 范围，须单独决策）**：演练与生产清单里的对象存储服务端
     `minio:RELEASE.2025-04-22T22-12-26Z` 同属已归档的开源 MinIO——**上游不再提供安全更新与漏洞公告**。
     生产要么接受该风险并锁定版本 + 网络隔离，要么换托管对象存储 / 仍在维护的 S3 兼容实现。
     已登记到路线图 E6（有状态组件可用性决策）。

### RPO / RTO（本轮实测分项）

| 分项 | 实测 | 说明 |
|---|---|---|
| RPO（数据丢失窗口） | **最坏 24 h** | CronJob `0 2 * * *` Asia/Shanghai，每日一份；未做 WAL 归档/PITR。要压到分钟级需另上连续归档（本轮未实施） |
| 备份 Job 端到端 | **18 s** | 19:25:16 创建 → 19:25:34 Complete：`pg_dump` 约 11 s（1034 MB 库 → 172 MB dump）+ rclone 上传约 1 s（对象 mtime 11:25:30Z）+ 清理与收尾 |
| 取回备份（对象存储下载） | **1 s** | 179,724,916 字节，集群内 MinIO → PVC；SHA 与原件一致。**异地/跨网带宽下会显著变长，本轮不代表生产取回耗时** |
| 产品恢复 Job 端到端 | **52 s** | 19:26:44 → 19:27:36：安全备份当前库 11 s + 下载 1 s + `pg_restore` 34 s + 验证 2 s + 调度启动约 4 s |
| 起服务到 ready | **6 s** | 临时 backend 含迁移 `applied=0 skipped=53`、连接池与路由装配 |
| 业务可用性验证 | **约 1 min** | 登录 + 环境双绿 + 制品上传下载（人工操作时间，非系统耗时） |
| **恢复侧合计（隔离库路径）** | **约 59 s** | 取回 1 s + 恢复 Job 52 s + 起服务 6 s；不含建库/改连接串/切流等人工步骤 |

口径提醒：以上是**「隔离库恢复 + 临时副本验证」**路径的实测值，不是生产 in-place 恢复的 RTO。
生产走 `restore-job.yaml` 覆盖主库时还要加上：停写/摘流、恢复后前端与 Ingress 复位、以及真实异地
对象存储的取回耗时（本轮 1 s 是同集群内网值，不可外推）。安全备份 11 s 已计入 Job 的 52 s。
**不得把 59 s 当作承诺 RTO。**

### 待办（剩余判据与收尾）

- 本轮已全部完成：备份 Job Complete（PVC + MinIO 双产物）→ 对象存储真实下载（1 s / SHA 一致）
  → **产品恢复 Job 走 `s3://` 路径**恢复到 `unideploy_e3`（52 s）→ 30/30 表行数与源库一致，
  且与 PVC 源恢复结果零差异 → 迁移 `applied=0 skipped=53`、环境 test-connection 双绿、
  制品上传下载 SHA 与字节级一致 → 30 天清理选择逻辑 dry-run 验证 → RPO/RTO 分项记录。
- **未达成（E3 保持未勾的唯一原因）**：**真异地**——对象存储是集群内 MinIO，与 DB 同故障域。
  需生产对象存储（跨集群/跨机房）到位后补一轮，并重测取回耗时（本轮 1 s 不可外推）。
- **已裁定接受变形覆盖（用户，2026-11-15）**：「存量制品可下载」以新上传 2 MiB 的三方 SHA 一致 +
  `cmp` 字节级一致为证据（发现 4：仿真行无真实对象，产品 404 降级正确）。生产有真实制品后按同款
  判据复验，**不再是 E3 的阻塞项**。
- **需决策（发现 6 连带）**：开源 MinIO 已归档、上游无安全更新——生产对象存储选型须单独拍板
  （接受并锁版本 + 网络隔离 / 换托管 S3 / 换仍在维护的实现），已登记路线图 E6。
- 生产安装必做：客户端镜像 `rclone/rclone:1.76.0` 收入私有仓库或预加载（公网可得 ≠ 受限网络可得）；
  备份桶与制品桶分离（发现 3）。
- **演练残留已清理（2026-11-15，用户授权）**：库 `unideploy_e3`（882 MB）/ `unideploy_f1` /
  `unideploy_f2` / `unideploy_restore`（898 MB）已 `DROP DATABASE … WITH (FORCE)`；
  Deployment + Service `unideploy-backend-e3`、Pod `e3-restore` / `e3-rclone-probe` /
  `e3-s3-verify` / `e3-retention-check` / `pg-jumper`、Job `unideploy-db-backup-e3b` /
  `unideploy-db-restore-e3`、port-forward 18099 全部删除；PVC 内 4 份 dump 与 MinIO 内
  `unideploy_20261115_112518.dump` 已删（桶内对象数归零，制品对象未受影响）。
  清理后核对：`pg_database` 只剩 `unideploy`（1034 MB）+ 系统库；主库 users 50 /
  applications 300 / deployment_records 27,162 / schema_migrations 53 不变；
  backend×2 `readyz`/`healthz` 200；CronJob `unideploy-db-backup`（rclone 版）与 PVC 保留。
  - 清理坑：s5cmd 时代的两个备份 Pod 在镜像被 `crictl rmi` 后**长期卡 Terminating**
    （deletionTimestamp 已过 2 h、init 容器仍 `PodInitializing`、无 Events），常规删除无效，
    须 `--grace-period=0 --force`；容器从未启动，强删无写路径风险。

## 演练四：E7 变更窗口配套（UAT compose，2026-12-14）

生产就绪 E7「数据库迁移后的恢复不能仅靠回滚镜像」的直接证据：正式变更窗口操作序列中，
备份（pg_dump -Fc）→ 恢复验证（隔离库 dump 重放）全链在 UAT 实测。

### 环境与对象

| 项 | 值 |
|---|---|
| 环境 | UAT 10.80.2.18 compose（deploy_default 网络），`unideploy-postgres`（postgres:15） |
| 源库 | `unideploy`（UAT 真实数据：users 174 / takeover_items 77 / pipeline_runs 49 / deployment_records 35 / platform_events 435 / schema_migrations 71） |
| 备份入口 | `scripts/db-backup/backup.sh` 经一次性 postgres:15 容器执行（模拟容器化生产形态，不经宿主机 pg_dump） |
| 凭据 | `DATABASE_URL` 由 600 权限 env 文件注入（密码取自 postgres 容器 env），演练后即删 |
| 验证方式 | `verify.sh`：恢复进 `unideploy_verify_<随机后缀>` 临时库 → `pg_tables` 取业务表逐表 `SELECT count(*)` → 临时库自动删除 |

### 结果

| 步骤 | 结果 |
|---|---|
| 备份 | ✅ `unideploy_20261214_072751.dump`（788,099 字节，-Fc 格式） |
| 恢复验证 | ✅ **35 张业务表逐表行数抽查全部通过**（users 174 / takeover_items 77 / pipeline_run_nodes 159 / platform_events 435 等），结论「备份可恢复」，exit 0 |
| 残留 | 临时库自动删除；env 凭据文件已删；dump 留存 `/tmp/e7-backup/`（tmpfs 自动老化） |

### 踩坑

- 两个脚本均 bash 语法（`[[ ]]`），一次性容器必须 `bash /scripts/xxx.sh` 而非 `sh`（alpine/postgres:15 镜像内 sh 不支持）。
- UAT `deploy/.env` 无 `POSTGRES_PASSWORD`（compose 由 override/env 注入），凭据应从 postgres 容器 `printenv POSTGRES_PASSWORD` 取。
- **坑 7 升级**：UAT sshd 节流在密集轮询（30s 间隔）下会升级为长封禁，且封禁期内每次失败重试都会重置计时——彻底静默 15 分钟才解禁。可靠形态：连接间隔 ≥2 分钟，或单连接内远端 `until … done` 轮询 + 服务端 nohup。

### E7 变更窗口拍板（2026-12-14，用户确认）

- **部署授权**：由薛彦君本人批准。
- **变更窗口**：每周三 20:00–22:00；紧急修复不受窗口限制，事后补记。
- **操作者**：薛彦君执行；AI 辅助准备命令与核对，不直接操作生产。
- **版本口径**：首个生产版本于正式上线前另行选定（当前候选基线为 rc.11 = 4a5c2a98 / MR!27 之后的 UAT HEAD）。
- **恢复步骤**：按 UPGRADE_RUNBOOK 流程 + 本节演练四路径（pg_dump -Fc → 隔离库 dump 重放 → 逐表行数核对）执行，不依赖镜像回滚。

至此 E7 判据（授权/窗口/操作者/版本/恢复步骤）全部明确，生产就绪计划中已勾选。
本拍板仅登记变更管理制度，不构成任何生产部署动作；实际首次上线仍须届时单独授权。

---

## 下轮季度演练基线提示（2026-12-29 v2.0.0 更新）

> 以上演练一～演练四为历史实测原始记录，原值保留不篡改。后续按季度开展新一轮恢复演练时，请对齐以下最新 **v2.0.0（`0088` 基线）** 库结构与运维工具：

- **最新正式基线**：`v2.0.0`（迁移 `0001`～`0088`）；
- **迁移版本总数**：最新迁移号已推进至 **`0088`**，全量共 **87 个迁移文件**（其中 `0050` 为历史永久缺号，详见 `backend/migrations/README.md`，`schema_migrations` 计为 87 行，二次重启期望 `applied=0 skipped=87`）；
- **一键捆绑备份/恢复演练入口**：除 K8s `restore-job.yaml` 与 `scripts/db-backup/` 外，新增 `./deploy/unideployctl.sh backup`（自动将 PostgreSQL custom dump、`deploy/.unideploy.secrets` 与 `SHA256SUMS` 捆绑打包）及 `./deploy/unideployctl.sh restore <bundle.tar.gz> --yes`（恢复前自动暂停 `unideploy-backend` 释放连接锁）；
- **表结构变更核对点（`0073`～`0088`）**：
  - `0074` / `0075`：新增 `build_template_versions`，已移除历史死表 `credentials`；
  - `0080` / `0081`：新增 **`deploy_hosts`**（部署主机池）与 **`pipeline_templates`**（DAG 编排模板库）；
  - `0085`（v2.0 去 Helm 化）：`applications` 已移除旧 `takeover` / `gitops` / `graduation_attempted_at` 列，`application_gitops_bindings` 为唯一绑定事实源，`notification_outbox.deployment_id` 拓宽为 `VARCHAR(255)`；
  - `0086`：新增 **`project_groups`** 与 **`project_group_members`** 两张项目组授权表；
  - `0087`：新增 **`application_secrets`**（AES-256-GCM 加密业务 Secret，演练恢复后须核验旧 `SECRET_ENCRYPT_KEY` 可正常解密下发）、**`release_trains`** 与 **`release_train_items`** 组合发版单表；
  - `0088`：扩充环境定时休眠（`auto_sleep_*`）、归档 Git Tag、流水线 `tag_push` / Monorepo `watch_paths` 与镜像仓 `insecure_skip_tls_verify`。
- **K8s 内置组件核查**：`deploy/components/redis/redis.yaml` 现已默认启用 1Gi PVC（`unideploy-redis-data`）与 `strategy: Recreate`，`deploy/components/postgres/` 承载内置 PG StatefulSet 与备份 CronJob。
