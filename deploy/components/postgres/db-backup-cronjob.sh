#!/bin/sh
# 数据库每日备份（CronJob 主容器入口，生产就绪第 21 项）。
# 本文件为唯一同源脚本（deploy/components/postgres/db-backup-cronjob.sh），
# K8s 由 deploy/components/postgres/kustomization.yaml 的 configMapGenerator 打包为
# unideploy-db-backup-script，Compose 由 postgres-backup 侧车只读挂载到 /opt/scripts 执行。
#
# 失败语义（任何一步失败都必须让 Job Failed，不允许静默降级）：
#   - S3_BUCKET 为空 → 正常跳过远端上传（仅本地 PVC 备份），即使 S3_ENDPOINT 已配给后端制品/工作区存储
#   - S3_BUCKET 非空但 S3_ENDPOINT 或凭据缺失 → 启动即失败，不产出"以为有异地备份"的本地成功
#   - pg_dump 失败 / dump 为空 → 非零退出
#   - 上传失败 → 保留本地文件、非零退出，且不执行远程清理
#   - 清理失败 → 只告警不染红（备份本身有效，染色会误导值班）
# 成功记录分开写：last_local_success / last_remote_success（供恢复选择与排障核对）。
set -eu

BACKUP_DIR="${BACKUP_DIR:-/backups}"
RCLONE_BIN="${RCLONE_BIN:-/opt/bin/rclone}"

# 0. 对象存储配置完整性：
#    - S3_BUCKET 为空 = 仅本地 PVC 备份（合法模式；S3_ENDPOINT 可能已配置给后端制品/工作区存储，不得因此失败）
#    - S3_BUCKET 非空 = 启用远端上传，此时 S3_ENDPOINT 与 AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY 必须齐全
if [ -n "${S3_BUCKET:-}" ]; then
  if [ -z "${S3_ENDPOINT:-}" ]; then
    echo "错误: S3_BUCKET 已配置但 S3_ENDPOINT 缺失——远端备份配置不完整，拒绝降级为仅本地备份" >&2
    exit 1
  fi
  if [ -z "${AWS_ACCESS_KEY_ID:-}" ] || [ -z "${AWS_SECRET_ACCESS_KEY:-}" ]; then
    echo "错误: S3_BUCKET 已配置但 AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY 缺失——拒绝在无凭据时静默只做本地备份" >&2
    exit 1
  fi
fi

# 1. rclone 远端配置：全部走环境变量（凭证不进 argv）；显式 endpoint + path-style
#    指向 S3 兼容服务，endpoint 为空才用 AWS 默认端点
export HOME=/tmp XDG_CACHE_HOME=/tmp/.cache RCLONE_CONFIG=/dev/null
export RCLONE_CONFIG_BACKUP_TYPE=s3
export RCLONE_CONFIG_BACKUP_ACCESS_KEY_ID="${AWS_ACCESS_KEY_ID:-}"
export RCLONE_CONFIG_BACKUP_SECRET_ACCESS_KEY="${AWS_SECRET_ACCESS_KEY:-}"
export RCLONE_CONFIG_BACKUP_NO_CHECK_BUCKET=true
if [ -n "${S3_REGION:-}" ]; then
  export RCLONE_CONFIG_BACKUP_REGION="$S3_REGION"
fi
if [ -n "${S3_ENDPOINT:-}" ]; then
  export RCLONE_CONFIG_BACKUP_ENDPOINT="$S3_ENDPOINT"
  export RCLONE_CONFIG_BACKUP_PROVIDER=Other
  case "$(printf '%s' "${S3_BUCKET_LOOKUP:-auto}" | tr '[:upper:]' '[:lower:]')" in
    dns)
      # 阿里云 OSS / 腾讯云 COS 等强制 Virtual-Hosted 寻址（bucket_lookup=dns）时必须关闭 path-style
      export RCLONE_CONFIG_BACKUP_FORCE_PATH_STYLE=false
      ;;
    *)
      export RCLONE_CONFIG_BACKUP_FORCE_PATH_STYLE=true
      ;;
  esac
fi

mkdir -p "$BACKUP_DIR"
TS=$(date +%Y%m%d_%H%M%S)
OUT="${BACKUP_DIR}/unideploy_${TS}.dump"

# 2. 全量备份：失败立即非零退出；空文件同样按失败处理（零字节 = 静默丢备份）
pg_dump --format=custom --file="$OUT" || {
  rc=$?
  echo "错误: pg_dump 失败（退出码 ${rc}），本次备份无效" >&2
  exit 1
}
if [ ! -s "$OUT" ]; then
  echo "错误: pg_dump 产出为空文件 ${OUT}，按失败处理" >&2
  rm -f -- "$OUT"
  exit 1
fi
SIZE=$(du -h "$OUT" | cut -f1)
printf '%s\n' "local_ts=${TS} file=${OUT} size=${SIZE}" > "${BACKUP_DIR}/last_local_success.tmp"
mv "${BACKUP_DIR}/last_local_success.tmp" "${BACKUP_DIR}/last_local_success"
echo "本地备份成功: $OUT (${SIZE})"

# 3. 上传对象存储（可选）：失败保留本地文件并退出非零；远程清理只在上传成功之后
if [ -n "${S3_BUCKET:-}" ]; then
  REMOTE_URI="backup:${S3_BUCKET}/unideploy/unideploy_${TS}.dump"
  if ! "$RCLONE_BIN" copyto "$OUT" "$REMOTE_URI"; then
    echo "错误: 远端上传失败: ${REMOTE_URI}（本地备份已保留: ${OUT}）" >&2
    exit 1
  fi
  printf '%s\n' "remote_ts=${TS} uri=${REMOTE_URI} size=${SIZE}" > "${BACKUP_DIR}/last_remote_success.tmp"
  mv "${BACKUP_DIR}/last_remote_success.tmp" "${BACKUP_DIR}/last_remote_success"
  echo "远端备份成功: s3://${S3_BUCKET}/unideploy/unideploy_${TS}.dump"

  # 远程保留 30 天：--min-age 按对象修改时间筛，覆盖全部过期对象；
  # --include 限定备份文件名，避免误删同前缀下的其他对象
  if ! "$RCLONE_BIN" delete --min-age 30d --include "unideploy_*.dump" \
    "backup:${S3_BUCKET}/unideploy/"; then
    echo "警告: 清理过期远程备份失败（不影响本次备份有效性）" >&2
  fi
else
  echo "S3_BUCKET 未配置，跳过对象存储上传（仅 PVC 保留 7 份）"
fi

# 4. 本地保留最近 7 份（仅在有效备份确认之后执行）
ls -1t "${BACKUP_DIR}/unideploy_"*.dump 2>/dev/null | tail -n +8 | while IFS= read -r old; do
  rm -f -- "$old"
done
echo "本地保留 $(ls -1 "${BACKUP_DIR}/unideploy_"*.dump 2>/dev/null | wc -l | tr -d ' ') 份"