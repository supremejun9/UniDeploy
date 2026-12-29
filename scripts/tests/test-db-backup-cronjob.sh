#!/usr/bin/env bash
# 备份 CronJob 脚本回归（生产就绪第 21 项）：
# 空配置/权限拒绝/网络故障必须非零退出且不误报成功；清理失败不染红；
# 本地与异地成功分开记录；本地保留 7 份。
# 用法：scripts/tests/test-db-backup-cronjob.sh
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="$ROOT/deploy/components/postgres/db-backup-cronjob.sh"
LEGACY_SCRIPT="$ROOT/deploy/k8s/db-backup-cronjob.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

PASS=0
FAIL=0
ok() { PASS=$((PASS + 1)); echo "ok   - $1"; }
bad() { FAIL=$((FAIL + 1)); echo "FAIL - $1"; }

assert_eq() { # actual expected label
  if [ "$1" = "$2" ]; then ok "$3"; else bad "$3（期望 $2，实际 $1）"; fi
}

mkdir -p "$TMP/bin"
cat > "$TMP/bin/pg_dump" <<'STUB'
#!/bin/sh
for a in "$@"; do case "$a" in --file=*) f="${a#--file=}" ;; esac; done
case "${PGDUMP_MODE:-ok}" in
  fail) exit 3 ;;
  empty) : > "$f"; exit 0 ;;
  *) printf 'custom dump' > "$f"; exit 0 ;;
esac
STUB
cat > "$TMP/bin/rclone" <<'STUB'
#!/bin/sh
echo "FORCE_PATH_STYLE=${RCLONE_CONFIG_BACKUP_FORCE_PATH_STYLE:-unset} $*" >> "${RCLONE_LOG:?}"
case "$1" in
  copyto) [ "${RCLONE_MODE:-ok}" = upload-fail ] && exit 9; exit 0 ;;
  delete) [ "${RCLONE_MODE:-ok}" = cleanup-fail ] && exit 8; exit 0 ;;
esac
exit 0
STUB
chmod +x "$TMP/bin/pg_dump" "$TMP/bin/rclone"

# run <dir>：隔离环境执行脚本；AWS/S3 变量按调用方显式传入
run() {
  local dir="$1"
  shift
  env -u S3_BUCKET -u S3_ENDPOINT -u S3_BUCKET_LOOKUP -u S3_REGION -u AWS_ACCESS_KEY_ID -u AWS_SECRET_ACCESS_KEY \
    PATH="$TMP/bin:$PATH" BACKUP_DIR="$dir" RCLONE_BIN="$TMP/bin/rclone" \
    RCLONE_LOG="$dir/rclone.log" "$@" \
    sh "$SCRIPT" >"$dir/out.log" 2>&1
}

new_case() { mktemp -d "$TMP/case.XXXXXX"; }

RC=0
run_rc() { set +e; run "$@"; RC=$?; set -e; }

# 1. 仅本地成功：退出 0，只写本地成功记录
d=$(new_case); run_rc "$d" PGDUMP_MODE=ok
assert_eq "$RC" "0" "仅本地成功退出码 0"
[ -f "$d/last_local_success" ] && ok "仅本地成功写本地记录" || bad "仅本地成功缺本地记录"
[ ! -f "$d/last_remote_success" ] && ok "仅本地成功不写远端记录" || bad "未配 S3 却出现远端记录"
assert_eq "$(ls -1 "$d"/unideploy_*.dump 2>/dev/null | wc -l | tr -d ' ')" "1" "仅本地成功产出 1 份 dump"

# 2. 配了 S3_ENDPOINT（例如后端制品/工作区存储共用）但 S3_BUCKET 为空：正常跳过远端上传，仅做本地备份
d=$(new_case); run_rc "$d" S3_ENDPOINT=http://minio:9000 AWS_ACCESS_KEY_ID=ak AWS_SECRET_ACCESS_KEY=sk
assert_eq "$RC" "0" "S3_BUCKET 为空即使已配 S3_ENDPOINT 仍退出 0"
[ -f "$d/last_local_success" ] && ok "仅配 S3_ENDPOINT 写本地记录" || bad "仅配 S3_ENDPOINT 缺本地记录"
[ ! -f "$d/last_remote_success" ] && ok "仅配 S3_ENDPOINT 不写远端记录" || bad "S3_BUCKET 为空却出现远端记录"
[ ! -s "$d/rclone.log" ] && ok "仅配 S3_ENDPOINT 不调用 rclone" || bad "S3_BUCKET 为空仍调用了 rclone"
assert_eq "$(ls -1 "$d"/unideploy_*.dump 2>/dev/null | wc -l | tr -d ' ')" "1" "仅配 S3_ENDPOINT 产出 1 份本地 dump"

# 2b. 配了 S3_BUCKET 但缺 S3_ENDPOINT：拒绝执行，不出 dump
d=$(new_case); run_rc "$d" S3_BUCKET=bkt AWS_ACCESS_KEY_ID=ak AWS_SECRET_ACCESS_KEY=sk
assert_eq "$RC" "1" "S3_BUCKET 非空但缺 S3_ENDPOINT 拒绝执行"
assert_eq "$(ls -1 "$d"/unideploy_*.dump 2>/dev/null | wc -l | tr -d ' ')" "0" "缺 S3_ENDPOINT 不产出 dump"

# 3. 配了 bucket 与 endpoint 但缺凭据：拒绝执行，不调用 rclone（权限缺失不得静默降级）
d=$(new_case); run_rc "$d" S3_BUCKET=bkt S3_ENDPOINT=http://minio:9000
assert_eq "$RC" "1" "bucket 缺凭据拒绝执行"
[ ! -s "$d/rclone.log" ] && ok "bucket 缺凭据不调用 rclone" || bad "bucket 缺凭据仍调用了 rclone"

# 4. pg_dump 失败：非零退出，不写成功记录
d=$(new_case); run_rc "$d" PGDUMP_MODE=fail
assert_eq "$RC" "1" "pg_dump 失败退出码 1"
[ ! -f "$d/last_local_success" ] && ok "pg_dump 失败不写本地成功记录" || bad "pg_dump 失败仍写成功记录"

# 5. 空 dump：按失败处理并删除空文件
d=$(new_case); run_rc "$d" PGDUMP_MODE=empty
assert_eq "$RC" "1" "空 dump 退出码 1"
assert_eq "$(ls -1 "$d"/unideploy_*.dump 2>/dev/null | wc -l | tr -d ' ')" "0" "空 dump 被清理不冒充成功"

# 6. 上传失败（权限拒绝/网络故障同路径）：非零退出、保留本地、不清理远程
d=$(new_case); run_rc "$d" S3_BUCKET=bkt S3_ENDPOINT=http://minio:9000 AWS_ACCESS_KEY_ID=ak AWS_SECRET_ACCESS_KEY=sk RCLONE_MODE=upload-fail
assert_eq "$RC" "1" "上传失败退出码 1"
[ -f "$d/last_local_success" ] && ok "上传失败保留本地成功记录" || bad "上传失败缺本地记录"
[ ! -f "$d/last_remote_success" ] && ok "上传失败不写远端成功记录" || bad "上传失败仍写远端记录"
grep -q ' delete ' "$d/rclone.log" && bad "上传失败后仍执行远程清理" || ok "上传失败不执行远程清理"

# 7. 上传成功 + 清理失败：备份有效，退出 0，两类记录齐全
d=$(new_case); run_rc "$d" S3_BUCKET=bkt S3_ENDPOINT=http://minio:9000 AWS_ACCESS_KEY_ID=ak AWS_SECRET_ACCESS_KEY=sk RCLONE_MODE=cleanup-fail
assert_eq "$RC" "0" "清理失败不染红备份 Job"
[ -f "$d/last_local_success" ] && ok "清理失败保留本地记录" || bad "清理失败缺本地记录"
[ -f "$d/last_remote_success" ] && ok "清理失败保留远端成功记录" || bad "清理失败缺远端记录"

# 8. 本地保留 7 份：8 份旧备份 + 本次 = 9 → 保留 7
d=$(new_case)
for i in 1 2 3 4 5 6 7 8; do
  f="$d/unideploy_2020010${i}_000000.dump"
  printf 'old' > "$f"
  touch -t "202001010000.0${i}" "$f"
done
run_rc "$d" PGDUMP_MODE=ok
assert_eq "$RC" "0" "保留策略场景退出码 0"
assert_eq "$(ls -1 "$d"/unideploy_*.dump | wc -l | tr -d ' ')" "7" "本地仅保留最近 7 份"

# 9. 清理失败提示写到 stderr（不吞掉告警）
grep -q '清理过期远程备份失败' "$TMP"/case.*/out.log && ok "清理失败留下告警日志" || bad "清理失败无告警日志"

# 10. S3_BUCKET_LOOKUP=dns 时关闭 FORCE_PATH_STYLE（适配阿里云 OSS / 腾讯云 COS Virtual-Hosted 寻址），默认/path 保持 true
grep -q '^FORCE_PATH_STYLE=true copyto' "$d/rclone.log" 2>/dev/null || true
d_path=$(new_case); run_rc "$d_path" S3_BUCKET=bkt S3_ENDPOINT=http://minio:9000 AWS_ACCESS_KEY_ID=ak AWS_SECRET_ACCESS_KEY=sk
assert_eq "$RC" "0" "默认 S3_BUCKET_LOOKUP 上传退出码 0"
grep -q '^FORCE_PATH_STYLE=true copyto' "$d_path/rclone.log" && ok "默认 S3_BUCKET_LOOKUP 启用 FORCE_PATH_STYLE=true" || bad "默认 S3_BUCKET_LOOKUP 未设 FORCE_PATH_STYLE=true"

d_dns=$(new_case); run_rc "$d_dns" S3_BUCKET=bkt S3_ENDPOINT=https://oss-cn-hangzhou.aliyuncs.com S3_BUCKET_LOOKUP=dns AWS_ACCESS_KEY_ID=ak AWS_SECRET_ACCESS_KEY=sk
assert_eq "$RC" "0" "S3_BUCKET_LOOKUP=dns 上传退出码 0"
grep -q '^FORCE_PATH_STYLE=false copyto' "$d_dns/rclone.log" && ok "S3_BUCKET_LOOKUP=dns 自动切换 FORCE_PATH_STYLE=false" || bad "S3_BUCKET_LOOKUP=dns 未切换 FORCE_PATH_STYLE=false"

# 11. 同源去重校验：已彻底移除旧重复副本 deploy/k8s/db-backup-cronjob.sh，仅保留唯一同源脚本
[ ! -e "$LEGACY_SCRIPT" ] && ok "db-backup-cronjob.sh 唯一同源无冗余副本" || bad "仍存在旧重复副本 $LEGACY_SCRIPT"

echo
echo "通过 ${PASS} 项，失败 ${FAIL} 项"
[ "$FAIL" -eq 0 ]