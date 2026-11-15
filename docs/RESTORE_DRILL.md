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

## 演练二：2026-11-15（K8s + 对象存储形态，进行中）

> 对应路线图 E3「异地备份恢复与密钥配套」。演练一已覆盖 compose 形态三脚本；本轮补 K8s CronJob
> 备份 → 对象存储 → 真实下载 → 隔离库恢复 → 解密与制品可下载 → RPO/RTO。
> **当前状态：未通过，阻塞在 s5cmd 镜像的内网来源**（见发现 1 与待办）。

### 环境与对象

| 项 | 值 |
|---|---|
| 环境 | kind `unideploy` / ns `unideploy-drill`（E1/E2 演练同一套） |
| 源库 | `unideploy` 1034 MB（阶段三仿真数据：deployment_records 50,005 / audit_logs 2,000,026） |
| 对象存储 | 集群内 MinIO，`S3_ENDPOINT=http://unideploy-minio:9000`，`S3_BUCKET=unideploy-artifacts`，备份前缀 `unideploy/` |
| 备份入口 | `kubectl create job --from=cronjob/unideploy-db-backup unideploy-db-backup-e3` |
| 隔离恢复目标 | 计划用新库 `unideploy_e3`（不复用 `unideploy_restore`，便于与 E1 副本对照） |

### 步骤与结果

| 步骤 | 时刻 | 结果 |
|---|---|---|
| 1. 首次触发备份 Job | 17:33:22 | ❌ 卡在 `Init:0/1` 超 4 分钟，init 容器持续 `Pulling ghcr.io/peak/s5cmd:v2.3.0`（发现 1） |
| 2. 预加载 s5cmd 镜像后重跑 | 17:41:46 | ⚠️ 本地备份成功 `/backups/unideploy_20261115_094147.dump`（172 MB），**远端上传失败、Job Failed**（发现 2） |
| 3. 对象存储下载 → 恢复 → 校验 | — | 未执行，待发现 2 修复后重跑上传 |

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

### 待办（阻塞项与后续判据）

- **阻塞**：取得内网 s5cmd（或 `minio/mc`）镜像地址 → 改两份清单 image → 撤掉 GitHub 来源自建镜像 → 重跑备份。
- 后续判据：对象存储真实下载 dump（记录耗时/大小/SHA）→ 恢复至 `unideploy_e3` → 逐表行数与源库一致
  → 临时 backend（`DB_NAME=unideploy_e3`、`LEADER_ELECTION=off` 避免与现网选主争抢）验证
  加密配置可解密（环境 test-connection 双绿）、制品上传下载 SHA 一致、迁移 `applied=0 skipped=53`
  → 记录 RPO/RTO。
- RPO 现状（未实测）：CronJob `0 2 * * *` Asia/Shanghai，最坏数据丢失窗口 24 h；RTO 待本轮实测。
- 异地属性打折：本轮对象存储是**集群内 MinIO**，与数据库同集群，只验证了「离开 PG 存储 + 经对象存储
  取回」的链路，不构成真异地；真异地需生产对象存储到位后补一轮（与 E2 同款部分覆盖标注）。
