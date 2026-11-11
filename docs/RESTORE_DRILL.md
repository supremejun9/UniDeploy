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
