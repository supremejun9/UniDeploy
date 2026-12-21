#!/usr/bin/env bash
# 数据库备份脚本：pg_dump 自定义格式（-Fc，支持 pg_restore 增量恢复与并行恢复）
#
# 连接参数二选一：
#   1) 独立变量（与 backend/.env.example 命名一致）：
#      DB_HOST / DB_PORT / DB_USER / DB_PASSWORD / DB_NAME / DB_SSLMODE
#   2) DATABASE_URL（postgres://user:pass@host:5432/db）
#
# 可选：BACKUP_DIR（默认 ./backups）
#
# 用法示例：
#   DB_HOST=localhost DB_PORT=5432 DB_USER=unideploy DB_PASSWORD=unideploy DB_NAME=unideploy ./backup.sh
#   DATABASE_URL=postgres://unideploy:pass@localhost:5432/unideploy ./backup.sh
set -euo pipefail

BACKUP_DIR="${BACKUP_DIR:-./backups}"
mkdir -p "$BACKUP_DIR"

# 文件名标签：优先取库名
if [[ -n "${DATABASE_URL:-}" ]]; then
    # 去掉 URL 查询串后取路径尾段作为库名（%%\?* 剥离 "?..." 整段；
    # 原 %%\? 仅匹配单字符 "?" 后缀，带 sslmode 查询串时查询串会漏进文件名）
    DB_LABEL="$(basename "${DATABASE_URL%%\?*}")"
else
    : "${DB_HOST:?缺少 DB_HOST（或改用 DATABASE_URL）}"
    : "${DB_NAME:?缺少 DB_NAME（或改用 DATABASE_URL）}"
    : "${DB_USER:?缺少 DB_USER（或改用 DATABASE_URL）}"
    DB_LABEL="$DB_NAME"
fi

TIMESTAMP="$(date +%Y%m%d_%H%M%S)"
OUT_FILE="${BACKUP_DIR}/${DB_LABEL}_${TIMESTAMP}.dump"

if [[ -n "${DATABASE_URL:-}" ]]; then
    pg_dump --format=custom --file="$OUT_FILE" "$DATABASE_URL"
else
    export PGHOST="$DB_HOST"
    export PGPORT="${DB_PORT:-5432}"
    export PGUSER="$DB_USER"
    export PGSSLMODE="${PGSSLMODE:-${DB_SSLMODE:-require}}"
    # 仅在提供时覆盖，避免清空环境中已有的 PGPASSWORD
    if [[ -n "${DB_PASSWORD:-}" ]]; then
        export PGPASSWORD="$DB_PASSWORD"
    fi
    pg_dump --format=custom --file="$OUT_FILE" "$DB_NAME"
fi

SIZE="$(du -h "$OUT_FILE" | cut -f1)"
echo "备份完成: $OUT_FILE (${SIZE})"
