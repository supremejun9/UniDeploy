#!/usr/bin/env bash
# 数据库恢复脚本：pg_restore 恢复 -Fc 自定义格式备份，恢复前要求二次确认
#
# 用法：
#   ./restore.sh [--clean] <备份文件.dump>
#     --clean  恢复前先删除目标库中同名对象（pg_restore --clean --if-exists）
#
# 连接参数与 backup.sh 一致：DB_* 系列变量或 DATABASE_URL 二选一
set -euo pipefail

CLEAN=0
while [[ $# -gt 0 ]]; do
    case "$1" in
        --clean)
            CLEAN=1
            shift
            ;;
        -h | --help)
            grep '^#' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *)
            break
            ;;
    esac
done

BACKUP_FILE="${1:-}"
[[ -n "$BACKUP_FILE" ]] || { echo "用法: $0 [--clean] <备份文件.dump>" >&2; exit 1; }
[[ -f "$BACKUP_FILE" ]] || { echo "错误: 备份文件不存在: $BACKUP_FILE" >&2; exit 1; }

# 目标库描述（DATABASE_URL 做密码脱敏展示）
if [[ -n "${DATABASE_URL:-}" ]]; then
    TARGET_DESC="${DATABASE_URL//:*@/:***@}"
else
    : "${DB_NAME:?缺少 DB_NAME（或改用 DATABASE_URL）}"
    TARGET_DESC="${DB_HOST:-localhost}:${DB_PORT:-5432}/${DB_NAME}"
fi

echo "备份文件: $BACKUP_FILE"
echo "目标库:   $TARGET_DESC"
echo "清理模式: $( [ "$CLEAN" -eq 1 ] && echo '开启（--clean，先删除目标库同名对象）' || echo '关闭' )"
read -r -p "恢复可能覆盖目标库现有数据，确认恢复请输入 y (y/N): " ANSWER
if [[ "$ANSWER" != "y" && "$ANSWER" != "Y" ]]; then
    echo "已取消恢复"
    exit 1
fi

RESTORE_ARGS=(--format=custom --no-owner)
if [[ "$CLEAN" -eq 1 ]]; then
    RESTORE_ARGS+=(--clean --if-exists)
fi

if [[ -n "${DATABASE_URL:-}" ]]; then
    pg_restore "${RESTORE_ARGS[@]}" --dbname="$DATABASE_URL" "$BACKUP_FILE"
else
    export PGHOST="${DB_HOST:?缺少 DB_HOST}"
    export PGPORT="${DB_PORT:-5432}"
    export PGUSER="${DB_USER:?缺少 DB_USER}"
    export PGSSLMODE="${PGSSLMODE:-${DB_SSLMODE:-require}}"
    if [[ -n "${DB_PASSWORD:-}" ]]; then
        export PGPASSWORD="$DB_PASSWORD"
    fi
    pg_restore "${RESTORE_ARGS[@]}" --dbname="$DB_NAME" "$BACKUP_FILE"
fi

echo "恢复完成: $BACKUP_FILE -> $TARGET_DESC"
