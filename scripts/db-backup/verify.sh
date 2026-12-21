#!/usr/bin/env bash
# 恢复演练脚本：把备份恢复进带随机后缀的临时库，逐张业务表 SELECT count(*) 抽查，
# 全部通过后删除临时库并输出结论；任一步失败 exit 1（临时库由 trap 兜底清理）
#
# 用法：
#   ./verify.sh <备份文件.dump>
# 连接参数与 backup.sh 一致：DB_* 系列变量或 DATABASE_URL 二选一
set -euo pipefail

BACKUP_FILE="${1:-}"
[[ -n "$BACKUP_FILE" ]] || { echo "用法: $0 <备份文件.dump>" >&2; exit 1; }
[[ -f "$BACKUP_FILE" ]] || { echo "错误: 备份文件不存在: $BACKUP_FILE" >&2; exit 1; }

# 临时库名带随机后缀，避免与现有库冲突（两次 $RANDOM 拼接，均为合法库名字符）
VERIFY_DB="unideploy_verify_$RANDOM$RANDOM"

if [[ -n "${DATABASE_URL:-}" ]]; then
    # 分离 query string（如 ?sslmode=require），替换库名后再拼回，避免丢失 TLS 等连接参数
    URL_BASE="${DATABASE_URL%%\?*}"
    URL_QUERY=""
    if [[ "$DATABASE_URL" == *"?"* ]]; then
        URL_QUERY="?${DATABASE_URL#*\?}"
    fi
    MAINT_TARGET="${URL_BASE%/*}/postgres${URL_QUERY}"
    VERIFY_TARGET="${URL_BASE%/*}/${VERIFY_DB}${URL_QUERY}"
else
    : "${DB_HOST:?缺少 DB_HOST（或改用 DATABASE_URL）}"
    : "${DB_NAME:?缺少 DB_NAME（或改用 DATABASE_URL）}"
    : "${DB_USER:?缺少 DB_USER（或改用 DATABASE_URL）}"
    export PGHOST="$DB_HOST"
    export PGPORT="${DB_PORT:-5432}"
    export PGUSER="$DB_USER"
    export PGSSLMODE="${PGSSLMODE:-${DB_SSLMODE:-require}}"
    if [[ -n "${DB_PASSWORD:-}" ]]; then
        export PGPASSWORD="$DB_PASSWORD"
    fi
    MAINT_TARGET="postgres"
    VERIFY_TARGET="$VERIFY_DB"
fi

# 无论成败都尝试删除临时库，避免演练残留。
# 用 psql DROP ... WITH (FORCE)（与建库同一连接方式）而非 dropdb URI 形态：
# dropdb 位置参数遇带查询串（?sslmode=...）的 URI 会回落本地 socket 连不上（PG15 实测）
cleanup() {
    echo "清理临时库 $VERIFY_DB ..."
    if ! psql "$MAINT_TARGET" -v ON_ERROR_STOP=1 \
        -c "DROP DATABASE IF EXISTS \"$VERIFY_DB\" WITH (FORCE)" >/dev/null 2>&1; then
        echo "警告: 临时库 $VERIFY_DB 删除失败，请手动清理" >&2
    fi
}
trap cleanup EXIT

echo "创建临时库 $VERIFY_DB ..."
psql "$MAINT_TARGET" -v ON_ERROR_STOP=1 -c "CREATE DATABASE \"$VERIFY_DB\""

echo "恢复备份到临时库 ..."
pg_restore --format=custom --no-owner --dbname="$VERIFY_TARGET" "$BACKUP_FILE"

# 从 pg_tables 取业务表清单（排除系统 schema）
TABLES="$(psql "$VERIFY_TARGET" -At -v ON_ERROR_STOP=1 \
    -c "SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename")"
if [[ -z "$TABLES" ]]; then
    echo "错误: 临时库 public schema 中没有任何业务表，备份内容异常" >&2
    exit 1
fi

echo "逐表抽查行数:"
TABLE_COUNT=0
while IFS= read -r t; do
    [[ -z "$t" ]] && continue
    ROWS="$(psql "$VERIFY_TARGET" -At -v ON_ERROR_STOP=1 -c "SELECT count(*) FROM \"$t\"")"
    echo "  $t: ${ROWS} 行"
    TABLE_COUNT=$((TABLE_COUNT + 1))
done <<< "$TABLES"

# 成功路径：关闭 trap 后手动清理，保证只清理一次
trap - EXIT
cleanup

echo "结论：备份可恢复（$BACKUP_FILE，共 $TABLE_COUNT 张业务表抽查通过）"
