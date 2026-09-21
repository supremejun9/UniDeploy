# 数据库备份与恢复演练

针对 UniDeploy PostgreSQL 数据库的备份、恢复与恢复演练脚本。三个脚本连接参数一致，支持两种方式（二选一）：

1. 独立变量（与 `backend/.env.example` 命名一致）：
   `DB_HOST` / `DB_PORT` / `DB_USER` / `DB_PASSWORD` / `DB_NAME` / `DB_SSLMODE`
2. 连接串：`DATABASE_URL`（如 `postgres://unideploy:pass@localhost:5432/unideploy`）

## 脚本说明

| 脚本 | 作用 |
| --- | --- |
| `backup.sh` | `pg_dump -Fc` 自定义格式全量备份，输出 `backups/<库名>_<时间戳>.dump`，完成后打印文件大小 |
| `restore.sh` | `pg_restore` 恢复到目标库，恢复前交互式二次确认（y/N）；`--clean` 先删除目标库同名对象（`--clean --if-exists`） |
| `verify.sh` | 恢复演练：把备份恢复进 `unideploy_verify_<随机后缀>` 临时库，从 `pg_tables`（排除系统 schema）取业务表清单逐表 `SELECT count(*)` 抽查，成功后删除临时库并输出"备份可恢复"；任一步失败 exit 1 |

可选环境变量：`BACKUP_DIR`（`backup.sh` 输出目录，默认 `./backups`）。

## 备份策略建议

- **频率**：每日凌晨全量备份一次（`pg_dump -Fc` 自定义格式，支持并行恢复与选择性恢复），业务量大的环境可加密级至每 6 小时。
- **保留**：本地保留 7~30 天（按磁盘容量与合规要求定），建议同步上传一份到对象存储（S3 / OSS / COS）异地保存，防止单机故障。
- **加密**：含敏感数据的备份文件建议离机加密存储（如 `age` / `gpg` 对称加密后再上传）。
- **演练**：备份不演练等于没有备份，见下文恢复演练。

## crontab 示例

```bash
# 编辑 root 或应用账号的 crontab
crontab -e

# 每日 02:30 全量备份，保留最近 14 天（密码等敏感信息建议放受保护的凭据文件而非 crontab）
30 2 * * * DB_HOST=127.0.0.1 DB_PORT=5432 DB_USER=unideploy DB_NAME=unideploy DB_PASSWORD=<密码> \
    /opt/unideploy/scripts/db-backup/backup.sh >> /var/log/unideploy-backup.log 2>&1

# 备份后清理 14 天前的旧文件
45 2 * * * find /opt/unideploy/backups -name '*.dump' -mtime +14 -delete
```

生产环境建议用 `DATABASE_URL` 搭配 `chmod 600` 的凭据文件（`source` 后再调用脚本），避免密码出现在进程列表与 crontab 明文中。

## 恢复演练

**建议每月一次**，在测试环境对最近一份备份执行：

```bash
# 1. 恢复演练（临时库自动创建、抽查、清理，全程不影响生产库）
./verify.sh backups/unideploy_20260910_023001.dump

# 2. 完整恢复流程演练（目标测试库，交互确认）
./restore.sh --clean backups/unideploy_20260910_023001.dump
```

演练记录建议留存：备份文件名、恢复耗时、抽查表数与行数、执行人。

## 注意事项

- `verify.sh` 会在备份所在实例上创建临时库，请确保执行账号有 `CREATEDB` 权限；演练完成后临时库自动删除。
- `restore.sh` 带 `--clean` 会先删除目标库同名对象，务必确认目标库，脚本已内置二次确认，但请勿在生产库上顺手执行。
- 恢复大库时可给 `pg_restore` 加 `-j <N>` 并行参数（`backup.sh` 产物为 `-Fc` 格式，支持并行恢复）。
