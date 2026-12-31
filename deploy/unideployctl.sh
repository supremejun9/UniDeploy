#!/usr/bin/env bash
# ==============================================================================
# UniDeploy v2.0 一键部署与生命周期运维工具（单机 Docker Compose / K8s 双形态）
#
# 标准子命令：
#   ./deploy/unideployctl.sh preflight                         # 环境、端口、磁盘与外部中间件预检
#   ./deploy/unideployctl.sh install [--render-only] [--build] # 首次生成机密种子并一键部署
#   ./deploy/unideployctl.sh upgrade [--render-only] [--build] # 只读保留 .unideploy.secrets 平滑升级
#   ./deploy/unideployctl.sh status                            # 查看平台服务/工作负载与健康探针状态
#   ./deploy/unideployctl.sh logs [service] [options]          # 查看平台服务/工作负载日志
#   ./deploy/unideployctl.sh stop [service...]                 # 暂停平台运行（保留数据卷与机密种子）
#   ./deploy/unideployctl.sh restart [service...]              # 重启平台服务/滚动重启 K8s 工作负载
#   ./deploy/unideployctl.sh uninstall [--purge-data] --yes    # 卸载运行容器/工作负载（默认保留数据卷）
#   ./deploy/unideployctl.sh backup  [bundle.tar.gz]           # 数据库 + .unideploy.secrets 捆绑备份
#   ./deploy/unideployctl.sh restore <bundle.tar.gz> --yes     # 停后端写流并原子恢复密钥种子与数据库
#   ./deploy/unideployctl.sh offline-bundle [out.tar.gz | --load in.tar.gz] # 离线镜像导出/导入
#   ./deploy/unideployctl.sh install-buildkitd                 # 部署常驻 buildkitd 守护池（自动放宽 PVC 配额）
# ==============================================================================
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
CONFIG_FILE="${UNIDEPLOY_CONFIG:-${SCRIPT_DIR}/unideploy.yaml}"
SECRETS_FILE="${UNIDEPLOY_SECRETS:-${SCRIPT_DIR}/.unideploy.secrets}"
RENDER_DIR="${UNIDEPLOY_RENDER_DIR:-${SCRIPT_DIR}/.rendered}"
ENV_FILE="${UNIDEPLOY_ENV_FILE:-${SCRIPT_DIR}/.env}"
ENV_LOCAL_FILE="${UNIDEPLOY_ENV_LOCAL:-${SCRIPT_DIR}/.env.local}"
DATA_DIR="${UNIDEPLOY_DATA_DIR:-${SCRIPT_DIR}/data}"
TLS_DIR="${UNIDEPLOY_TLS_DIR:-${DATA_DIR}/postgres-tls}"

log_info()  { printf '[INFO]  %s\n' "$*"; }
log_ok()    { printf '[OK]    %s\n' "$*"; }
log_warn()  { printf '[WARN]  %s\n' "$*" >&2; }
log_err()   { printf '[ERROR] %s\n' "$*" >&2; }
die()       { log_err "$*"; exit 1; }

usage() {
  cat <<'EOF'
用法:
  ./deploy/unideployctl.sh [--config <path>] <subcommand> [options]

子命令:
  preflight                              检查依赖工具、磁盘容量、端口占用、配置合法性及外置中间件连通性
  install [--render-only] [--build]      首次生成 deploy/.unideploy.secrets 机密种子并一键安装（幂等）
  upgrade [--render-only] [--build]      严格只读复用 deploy/.unideploy.secrets 重渲染并平滑滚动升级
  status                                 查看当前模式下的服务容器 / K8s 工作负载状态与 /readyz 探活结果
  logs [service] [extra-args...]         追踪服务日志（默认追踪 unideploy-backend 最近 100 行）
  stop [service...]                      暂停平台服务（保留持久化数据卷与 .unideploy.secrets）
  restart [service...]                   重启平台服务（Compose 容器重启 / K8s Deployment 滚动重启）
  uninstall [--purge-data] --yes         卸载平台实例（默认保留数据卷与机密种子；--purge-data 彻底销毁数据卷）
  backup [output-bundle.tar.gz]          将 PostgreSQL 数据与 .unideploy.secrets 加密种子捆绑打包备份
  restore <bundle.tar.gz> --yes          停后端释放连接锁，校验并恢复 .unideploy.secrets 与 PostgreSQL 数据
  offline-bundle [images.tar.gz]         按当前配置打包离线镜像归档（或 --load <images.tar.gz> 自动适配 docker/nerdctl/ctr 导入）
  install-buildkitd                      可选：在 unideploy-builds 部署常驻 buildkitd 守护池（自动放宽 PVC 配额并适配 StorageClass）

快速上手:
  cp deploy/unideploy.yaml.example deploy/unideploy.yaml
  ./deploy/unideployctl.sh install
EOF
}

# ---- 纯 POSIX awk 零依赖两级 YAML 读取器（免装 python3-yaml / yq；精确区分显式空串 "" 与键缺失）----
yaml_get() {
  local query="$1"
  local def="${2:-}"
  if [ ! -f "$CONFIG_FILE" ]; then
    printf '%s' "$def"
    return 0
  fi
  awk -v q="$query" -v def="$def" '
    function trim(s) {
      sub(/^[ \t\r\n]+/, "", s)
      sub(/[ \t\r\n]+$/, "", s)
      return s
    }
    function strip_comment(s,   i, c, in_sq, in_dq, out) {
      in_sq = 0; in_dq = 0; out = ""
      for (i = 1; i <= length(s); i++) {
        c = substr(s, i, 1)
        if (c == "\047" && !in_dq) { in_sq = !in_sq; out = out c; continue }
        if (c == "\"" && !in_sq)   { in_dq = !in_dq; out = out c; continue }
        if (c == "#" && !in_sq && !in_dq) {
          if (i == 1 || substr(s, i - 1, 1) ~ /[ \t]/) break
        }
        out = out c
      }
      return trim(out)
    }
    function unquote(s) {
      if ((substr(s, 1, 1) == "\"" && substr(s, length(s), 1) == "\"") ||
          (substr(s, 1, 1) == "\047" && substr(s, length(s), 1) == "\047")) {
        return substr(s, 2, length(s) - 2)
      }
      return s
    }
    BEGIN { section = ""; found = 0 }
    {
      line = $0
      sub(/\r$/, "", line)
      if (line ~ /^[ \t]*#/ || line ~ /^[ \t]*$/) next
      if (line ~ /^[A-Za-z0-9_-]+[ \t]*:/) {
        colon = index(line, ":")
        key = trim(substr(line, 1, colon - 1))
        rest = strip_comment(substr(line, colon + 1))
        if (rest == "") {
          section = key
        } else {
          section = ""
          if (q == key) { printf "%s", unquote(rest); found = 1; exit }
        }
        next
      }
      if (section != "" && line ~ /^[ \t]+[A-Za-z0-9_-]+[ \t]*:/) {
        colon = index(line, ":")
        key = trim(substr(line, 1, colon - 1))
        rest = strip_comment(substr(line, colon + 1))
        if (q == (section "." key)) { printf "%s", unquote(rest); found = 1; exit }
      }
    }
    END {
      if (!found) printf "%s", def
    }
  ' "$CONFIG_FILE"
}

is_true() {
  case "$(printf '%s' "${1:-}" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|on) return 0 ;;
    *) return 1 ;;
  esac
}

bool_str() {
  if is_true "${1:-false}"; then printf 'true'; else printf 'false'; fi
}

require_config_file() {
  if [ ! -f "$CONFIG_FILE" ]; then
    die "未找到配置文件 ${CONFIG_FILE}，请先执行: cp deploy/unideploy.yaml.example deploy/unideploy.yaml"
  fi
}

load_config() {
  require_config_file
  MODE="$(yaml_get mode compose)"
  case "$MODE" in
    compose|k8s) ;;
    *) die "unideploy.yaml 中 mode='${MODE}' 非法（仅支持 compose 或 k8s）" ;;
  esac

  local ext_raw
  ext_raw="$(yaml_get platform.external_url "http://127.0.0.1")"
  EXTERNAL_URL="${ext_raw%/}"
  [ -n "$EXTERNAL_URL" ] || EXTERNAL_URL="http://127.0.0.1"

  local cors_cfg
  cors_cfg="$(yaml_get platform.cors_origins "")"
  if [ -n "$cors_cfg" ]; then
    CORS_ORIGINS="$(printf '%s' "$cors_cfg" | awk -F',' '{
      out = ""
      for (i = 1; i <= NF; i++) {
        s = $i
        gsub(/^[ \t]+|[ \t]+$/, "", s)
        sub(/\/+$/, "", s)
        if (s != "") out = (out == "" ? s : out "," s)
      }
      printf "%s", out
    }')"
  else
    CORS_ORIGINS="$EXTERNAL_URL"
  fi
  [ -n "$CORS_ORIGINS" ] || CORS_ORIGINS="$EXTERNAL_URL"

  COOKIE_SECURE_RAW="$(yaml_get platform.cookie_secure "")"
  case "$(printf '%s' "$COOKIE_SECURE_RAW" | tr '[:upper:]' '[:lower:]')" in
    "")          COOKIE_SECURE="" ;;
    1|true|yes)  COOKIE_SECURE="true" ;;
    0|false|no)  COOKIE_SECURE="false" ;;
    *)           COOKIE_SECURE="$COOKIE_SECURE_RAW" ;;
  esac

  IMAGE_TAG="$(yaml_get platform.image_tag "local")"
  [ -n "$IMAGE_TAG" ] || IMAGE_TAG="local"
  BACKEND_IMAGE="$(yaml_get platform.backend_image "unideploy/backend")"
  FRONTEND_IMAGE="$(yaml_get platform.frontend_image "unideploy/frontend")"
  FRONTEND_PORT="$(yaml_get platform.frontend_port "80")"
  BACKEND_PORT="$(yaml_get platform.backend_port "8080")"
  ADMIN_USERNAME="$(yaml_get platform.admin_username "admin")"
  REGISTRY_ALLOW_PRIVATE="$(bool_str "$(yaml_get platform.registry_allow_private_endpoints true)")"
  TRUSTED_PROXIES="$(yaml_get platform.trusted_proxies "")"
  OUTBOUND_WEBHOOK_ALLOWLIST="$(yaml_get platform.outbound_webhook_allowlist "")"
  ARTIFACTS_ENABLED="$(bool_str "$(yaml_get platform.artifacts_enabled false)")"
  SSH_DEPLOY_ENABLED="$(bool_str "$(yaml_get platform.ssh_deploy_enabled true)")"
  POD_PROD_OPERATIONS_ENABLED="$(bool_str "$(yaml_get platform.pod_prod_operations_enabled false)")"

  K8S_CONTEXT="$(yaml_get k8s.context "")"
  K8S_NAMESPACE="$(yaml_get k8s.namespace "unideploy")"
  [ -n "$K8S_NAMESPACE" ] || K8S_NAMESPACE="unideploy"
  K8S_INGRESS_HOST="$(yaml_get k8s.ingress_host "unideploy.example.com")"
  K8S_INGRESS_CLASS="$(yaml_get k8s.ingress_class "nginx")"
  K8S_TLS_SECRET="$(yaml_get k8s.tls_secret_name "unideploy-tls")"
  K8S_STORAGE_CLASS="$(yaml_get k8s.storage_class "")"
  K8S_BACKEND_REPLICAS="$(yaml_get k8s.backend_replicas "2")"
  K8S_FRONTEND_REPLICAS="$(yaml_get k8s.frontend_replicas "2")"
  K8S_DEPLOY_NATIVE_BUILDER="$(bool_str "$(yaml_get k8s.deploy_native_builder true)")"

  BUILD_NAMESPACE="$(yaml_get build.namespace "unideploy-builds")"
  [ -n "$BUILD_NAMESPACE" ] || BUILD_NAMESPACE="unideploy-builds"
  BUILDKIT_IMAGE="$(yaml_get build.buildkit_image "moby/buildkit:buildx-stable-1-rootless")"
  GIT_CLONE_IMAGE="$(yaml_get build.git_clone_image "unideploy/git-curl:v1")"
  ALPINE_IMAGE="$(yaml_get build.alpine_image "unideploy/alpine-ssh:v1")"
  BUILD_PROFILE="$(yaml_get build.default_profile "medium")"
  BUILD_CACHE_ENABLED="$(bool_str "$(yaml_get build.cache_enabled true)")"
  BUILD_ALLOW_PRIVATE_EGRESS="$(bool_str "$(yaml_get build.allow_private_egress true)")"
  BUILDKIT_MODE="$(yaml_get buildkit.mode "job")"
  BUILDKIT_DAEMON_ADDR="$(yaml_get buildkit.daemon_addr "")"

  PG_EXTERNAL="$(bool_str "$(yaml_get postgres.external false)")"
  PG_HOST="$(yaml_get postgres.host "postgres")"
  PG_PORT="$(yaml_get postgres.port "5432")"
  PG_USER="$(yaml_get postgres.user "unideploy")"
  PG_PASSWORD_CFG="$(yaml_get postgres.password "")"
  PG_DB="$(yaml_get postgres.database "unideploy")"
  PG_SSLMODE="$(yaml_get postgres.sslmode "require")"
  PG_SSLROOTCERT="$(yaml_get postgres.sslrootcert "")"
  PG_ALLOW_INSECURE="$(bool_str "$(yaml_get postgres.allow_insecure_ssl false)")"
  PG_BACKUP_INTERVAL="$(yaml_get postgres.backup_interval_seconds "86400")"

  REDIS_EXTERNAL="$(bool_str "$(yaml_get redis.external false)")"
  REDIS_ADDR="$(yaml_get redis.addr "redis:6379")"
  REDIS_USERNAME="$(yaml_get redis.username "")"
  REDIS_PASSWORD_CFG="$(yaml_get redis.password "")"
  REDIS_DB="$(yaml_get redis.db "0")"
  REDIS_TLS="$(bool_str "$(yaml_get redis.tls_enabled false)")"

  S3_EXTERNAL="$(bool_str "$(yaml_get s3.external false)")"
  S3_ENDPOINT="$(yaml_get s3.endpoint "minio:9000")"
  S3_PRESIGN_ENDPOINT="$(yaml_get s3.presign_endpoint "http://127.0.0.1:9000")"
  S3_MINIO_API_PORT="$(yaml_get s3.minio_api_port "9000")"
  S3_MINIO_CONSOLE_PORT="$(yaml_get s3.minio_console_port "9001")"
  S3_REGION="$(yaml_get s3.region "us-east-1")"
  S3_BUCKET_LOOKUP="$(yaml_get s3.bucket_lookup "auto")"
  S3_SECURE="$(bool_str "$(yaml_get s3.secure false)")"
  S3_SKIP_MAKE_BUCKET_RAW="$(yaml_get s3.skip_make_bucket "")"
  if [ -z "$S3_SKIP_MAKE_BUCKET_RAW" ]; then
    S3_SKIP_MAKE_BUCKET="$S3_EXTERNAL"
  else
    S3_SKIP_MAKE_BUCKET="$(bool_str "$S3_SKIP_MAKE_BUCKET_RAW")"
  fi
  S3_ACCESS_KEY_CFG="$(yaml_get s3.access_key "")"
  S3_SECRET_KEY_CFG="$(yaml_get s3.secret_key "")"
  S3_BUCKET_WORKSPACE="$(yaml_get s3.bucket_workspace "unideploy-workspace")"
  S3_BUCKET_ARTIFACTS="$(yaml_get s3.bucket_artifacts "unideploy-artifacts")"
  S3_BUCKET_BACKUP="$(yaml_get s3.bucket_backup "")"

  MON_EXTERNAL="$(bool_str "$(yaml_get monitoring.external false)")"
  AM_WEBHOOK_URL="$(yaml_get monitoring.alertmanager_webhook_url "alertgw:8080")"
  AM_ONCALL_URL="$(yaml_get monitoring.alertmanager_oncall_webhook_url "alertgw:8080")"
}

# ---- 机密种子管理（deploy/.unideploy.secrets：首次生成，upgrade 严格只读）----
read_secret_key() {
  local key="$1"
  if [ ! -f "$SECRETS_FILE" ]; then
    return 0
  fi
  grep -E "^${key}=" "$SECRETS_FILE" 2>/dev/null | tail -n 1 | cut -d= -f2- || true
}

ensure_secrets() {
  local readonly_mode="${1:-false}"
  command -v openssl >/dev/null 2>&1 || die "缺少 openssl 命令，无法生成或校验平台加密种子"

  if [ "$readonly_mode" = "true" ] && [ ! -f "$SECRETS_FILE" ]; then
    die "upgrade 模式要求已存在机密种子文件 ${SECRETS_FILE}（防止误生成新 SECRET_ENCRYPT_KEY 导致存量库密文无法解密）"
  fi

  if [ ! -f "$SECRETS_FILE" ]; then
    log_info "首次安装：生成 32B AES-256-GCM 密钥与随机强口令种子 -> ${SECRETS_FILE}"
    umask 077
    mkdir -p "$(dirname "$SECRETS_FILE")"
    cat > "$SECRETS_FILE" <<EOF
# UniDeploy 机密种子文件（首次安装自动生成，严禁删除或提交 Git！）
# 注意：SECRET_ENCRYPT_KEY 用于解密数据库中的 Kubeconfig / GitLab PAT / 镜像仓密码 / 应用加密 Secret，请与数据库同步备份。
SECRET_ENCRYPT_KEY=$(openssl rand -base64 32)
JWT_SECRET=$(openssl rand -hex 32)
METRICS_TOKEN=ud-metrics-$(openssl rand -hex 20)
INIT_ADMIN_PASSWORD=UdAdmin-$(openssl rand -hex 12)
BUILTIN_DB_PASSWORD=ud-pg-$(openssl rand -hex 16)
BUILTIN_REDIS_PASSWORD=ud-rd-$(openssl rand -hex 16)
BUILTIN_S3_ACCESS_KEY=udak$(openssl rand -hex 10)
BUILTIN_S3_SECRET_KEY=udsk$(openssl rand -hex 20)
BUILTIN_GRAFANA_PASSWORD=ud-gf-$(openssl rand -hex 12)
EOF
    chmod 600 "$SECRETS_FILE"
  else
    chmod 600 "$SECRETS_FILE" 2>/dev/null || true
    log_info "复用已有机密种子文件（只读保护）: ${SECRETS_FILE}"
  fi

  SECRET_ENCRYPT_KEY="$(read_secret_key SECRET_ENCRYPT_KEY)"
  JWT_SECRET="$(read_secret_key JWT_SECRET)"
  METRICS_TOKEN="$(read_secret_key METRICS_TOKEN)"
  INIT_ADMIN_PASSWORD="$(read_secret_key INIT_ADMIN_PASSWORD)"
  BUILTIN_DB_PASSWORD="$(read_secret_key BUILTIN_DB_PASSWORD)"
  BUILTIN_REDIS_PASSWORD="$(read_secret_key BUILTIN_REDIS_PASSWORD)"
  BUILTIN_S3_ACCESS_KEY="$(read_secret_key BUILTIN_S3_ACCESS_KEY)"
  BUILTIN_S3_SECRET_KEY="$(read_secret_key BUILTIN_S3_SECRET_KEY)"
  BUILTIN_GRAFANA_PASSWORD="$(read_secret_key BUILTIN_GRAFANA_PASSWORD)"

  [ -n "$SECRET_ENCRYPT_KEY" ] || die "${SECRETS_FILE} 缺少 SECRET_ENCRYPT_KEY"
  [ -n "$JWT_SECRET" ] || die "${SECRETS_FILE} 缺少 JWT_SECRET"
  [ -n "$METRICS_TOKEN" ] || die "${SECRETS_FILE} 缺少 METRICS_TOKEN"
  [ -n "$INIT_ADMIN_PASSWORD" ] || die "${SECRETS_FILE} 缺少 INIT_ADMIN_PASSWORD"
}

resolve_effective_endpoints() {
  # PostgreSQL
  if [ "$PG_EXTERNAL" = "true" ]; then
    EFF_DB_HOST="$PG_HOST"
    EFF_DB_PASSWORD="$PG_PASSWORD_CFG"
    EFF_DB_SSLMODE="$PG_SSLMODE"
  else
    if [ "$MODE" = "k8s" ]; then
      EFF_DB_HOST="unideploy-postgres"
    else
      EFF_DB_HOST="postgres"
    fi
    EFF_DB_PASSWORD="${PG_PASSWORD_CFG:-$BUILTIN_DB_PASSWORD}"
    EFF_DB_SSLMODE="require"
  fi

  # Redis
  if [ "$REDIS_EXTERNAL" = "true" ]; then
    EFF_REDIS_ADDR="$REDIS_ADDR"
    EFF_REDIS_PASSWORD="$REDIS_PASSWORD_CFG"
  else
    if [ "$MODE" = "k8s" ]; then
      EFF_REDIS_ADDR="unideploy-redis:6379"
    else
      EFF_REDIS_ADDR="redis:6379"
    fi
    EFF_REDIS_PASSWORD="${REDIS_PASSWORD_CFG:-$BUILTIN_REDIS_PASSWORD}"
  fi

  # S3 / MinIO
  if [ "$S3_EXTERNAL" = "true" ]; then
    EFF_S3_ENDPOINT="$S3_ENDPOINT"
    EFF_S3_PRESIGN="${S3_PRESIGN_ENDPOINT:-$S3_ENDPOINT}"
    EFF_S3_AK="$S3_ACCESS_KEY_CFG"
    EFF_S3_SK="$S3_SECRET_KEY_CFG"
  else
    if [ "$MODE" = "k8s" ]; then
      EFF_S3_ENDPOINT="http://unideploy-minio:9000"
      if [ "$S3_PRESIGN_ENDPOINT" = "http://127.0.0.1:9000" ] || [ -z "$S3_PRESIGN_ENDPOINT" ]; then
        EFF_S3_PRESIGN="http://unideploy-minio.${K8S_NAMESPACE}.svc:9000"
      else
        EFF_S3_PRESIGN="$S3_PRESIGN_ENDPOINT"
      fi
    else
      EFF_S3_ENDPOINT="minio:9000"
      EFF_S3_PRESIGN="${S3_PRESIGN_ENDPOINT:-http://127.0.0.1:${S3_MINIO_API_PORT}}"
    fi
    EFF_S3_AK="${S3_ACCESS_KEY_CFG:-$BUILTIN_S3_ACCESS_KEY}"
    EFF_S3_SK="${S3_SECRET_KEY_CFG:-$BUILTIN_S3_SECRET_KEY}"
  fi
}

validate_semantic_rules() {
  # 铁律：严禁通过前端 Nginx /s3/ 子路径重写反代暴露内置 MinIO（破坏 SigV4 签名且限制 2Gi 工作区上传）
  case "${S3_PRESIGN_ENDPOINT:-}" in
    */s3|*/s3/*)
      die "s3.presign_endpoint='${S3_PRESIGN_ENDPOINT}' 非法：严禁走前端 Nginx /s3/ 子路径重写反代（破坏 SigV4 签名与 2Gi 工作区上传），请改用宿主机独立端口（如 :${S3_MINIO_API_PORT}）或独立无路径改写域名直通"
      ;;
  esac

  case "$COOKIE_SECURE" in
    ""|"true"|"false") ;;
    *) die "platform.cookie_secure='${COOKIE_SECURE}' 非法（仅支持 \"\" 自动 | \"true\" | \"false\"）" ;;
  esac

  case "$(printf '%s' "$S3_BUCKET_LOOKUP" | tr '[:upper:]' '[:lower:]')" in
    auto|dns|path) ;;
    *) die "s3.bucket_lookup='${S3_BUCKET_LOOKUP}' 非法（仅支持 auto | dns | path）" ;;
  esac

  if [ "$PG_EXTERNAL" = "false" ]; then
    if [ "$PG_ALLOW_INSECURE" = "true" ] || [ "$PG_SSLMODE" = "disable" ] || [ "$PG_SSLMODE" = "allow" ] || [ "$PG_SSLMODE" = "prefer" ]; then
      die "内置 PostgreSQL 强制启用 TLS，不允许设置 sslmode=${PG_SSLMODE} 或 allow_insecure_ssl=true"
    fi
  else
    [ -n "$PG_HOST" ] && [ "$PG_HOST" != "postgres" ] || log_warn "postgres.external=true 但 host 仍为 '${PG_HOST}'，请确认外部数据库地址"
    [ -n "$PG_PASSWORD_CFG" ] || die "postgres.external=true 时必须在 unideploy.yaml 中填写 postgres.password"
    case "$PG_SSLMODE" in
      require|verify-ca|verify-full) ;;
      disable|allow|prefer)
        if [ "$PG_ALLOW_INSECURE" != "true" ]; then
          die "外置 PostgreSQL 使用非加密 sslmode=${PG_SSLMODE} 时，必须显式设置 postgres.allow_insecure_ssl: true"
        fi
        log_warn "外置 PostgreSQL 已显式启用非 TLS 连接（sslmode=${PG_SSLMODE}），请确保处于受控内网"
        ;;
      *) die "postgres.sslmode='${PG_SSLMODE}' 非法" ;;
    esac
  fi

  if [ "$REDIS_EXTERNAL" = "true" ]; then
    [ -n "$REDIS_ADDR" ] || die "redis.external=true 时必须填写 redis.addr"
    [ -n "$REDIS_PASSWORD_CFG" ] || die "redis.external=true 时必须填写 redis.password（release 模式禁止空口令 Redis）"
  fi

  if [ "$S3_EXTERNAL" = "true" ]; then
    [ -n "$S3_ENDPOINT" ] && [ -n "$S3_ACCESS_KEY_CFG" ] && [ -n "$S3_SECRET_KEY_CFG" ] || \
      die "s3.external=true 时必须填写 s3.endpoint、s3.access_key 与 s3.secret_key"
  fi

  if [ "$K8S_NAMESPACE" = "unideploy-builds" ] || [ "$K8S_NAMESPACE" = "unideploy-system" ] || [ "$K8S_NAMESPACE" = "$BUILD_NAMESPACE" ]; then
    die "k8s.namespace 严禁与构建隔离命名空间 ${BUILD_NAMESPACE} 或目标集群 RBAC 命名空间 unideploy-system 共用"
  fi

  case "$(printf '%s' "$BUILDKIT_MODE" | tr '[:upper:]' '[:lower:]')" in
    job|daemon) ;;
    *) die "buildkit.mode='${BUILDKIT_MODE}' 非法（仅支持 job | daemon）" ;;
  esac
  if [ "$(printf '%s' "$BUILDKIT_MODE" | tr '[:upper:]' '[:lower:]')" = "daemon" ] && [ -z "$BUILDKIT_DAEMON_ADDR" ]; then
    die "buildkit.mode=daemon 时必须填写 buildkit.daemon_addr（如 tcp://buildkitd.unideploy-builds.svc.cluster.local:1234）"
  fi
}

ensure_postgres_tls() {
  if [ "$PG_EXTERNAL" = "true" ]; then
    return 0
  fi
  mkdir -p "$TLS_DIR"
  if [ ! -f "${TLS_DIR}/server.crt" ] || [ ! -f "${TLS_DIR}/server.key" ]; then
    log_info "自动签发内置 PostgreSQL TLS 证书 -> ${TLS_DIR}"
    openssl req -new -x509 -days 3650 -nodes -subj "/CN=postgres" \
      -addext "subjectAltName=DNS:postgres,DNS:unideploy-postgres,DNS:localhost" \
      -keyout "${TLS_DIR}/server.key" -out "${TLS_DIR}/server.crt" >/dev/null 2>&1
    chmod 600 "${TLS_DIR}/server.key"
    chmod 644 "${TLS_DIR}/server.crt"
  fi
}

ensure_compose_data_dirs() {
  mkdir -p "${DATA_DIR}/artifacts" "${DATA_DIR}/backups"
  if [ "$(id -u)" -eq 0 ]; then
    # backend 运行于 uid=100/gid=101，postgres-backup 运行于 uid=999/gid=999
    chown -R 100:101 "${DATA_DIR}/artifacts" 2>/dev/null || true
    chown -R 999:999 "${DATA_DIR}/backups" 2>/dev/null || true
    chmod 0775 "${DATA_DIR}/artifacts" "${DATA_DIR}/backups" 2>/dev/null || true
  else
    chmod 0750 "${DATA_DIR}/artifacts" "${DATA_DIR}/backups" 2>/dev/null || true
  fi
}

kubectl_cmd() {
  if [ -n "${K8S_CONTEXT:-}" ]; then
    kubectl --context "$K8S_CONTEXT" "$@"
  else
    kubectl "$@"
  fi
}

compose_cmd() {
  if [ -f "$ENV_FILE" ]; then
    (cd "$SCRIPT_DIR" && docker compose --env-file "$ENV_FILE" -f docker-compose.yml "$@")
  else
    (cd "$SCRIPT_DIR" && docker compose -f docker-compose.yml "$@")
  fi
}

probe_tcp() {
  local hostport="$1" label="$2"
  local clean="${hostport#http://}"
  clean="${clean#https://}"
  clean="${clean%%/*}"
  local host="${clean%:*}"
  local port="${clean##*:}"
  if [ "$host" = "$port" ]; then
    case "$hostport" in
      https://*) port=443 ;;
      *) port=80 ;;
    esac
  fi
  if command -v nc >/dev/null 2>&1; then
    if nc -z -w 3 "$host" "$port" >/dev/null 2>&1; then
      log_ok "外置 ${label} 连通性探测通过 (${host}:${port})"
    else
      die "外置 ${label} 无法连通 (${host}:${port})"
    fi
  else
    log_warn "未检测到 nc，跳过外置 ${label} TCP 端口探测 (${host}:${port})"
  fi
}

is_local_port_listening() {
  local port="$1"
  if command -v lsof >/dev/null 2>&1; then
    lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1
    return $?
  elif command -v ss >/dev/null 2>&1; then
    ss -ltn "sport = :${port}" 2>/dev/null | awk 'NR>1 {found=1} END {exit !found}'
    return $?
  elif command -v nc >/dev/null 2>&1; then
    nc -z -w 1 127.0.0.1 "$port" >/dev/null 2>&1
    return $?
  fi
  return 1
}

is_port_owned_by_unideploy() {
  local port="$1"
  if ! command -v docker >/dev/null 2>&1; then
    return 1
  fi
  local ports_out
  ports_out="$(docker ps --format '{{.Names}} {{.Labels}} {{.Ports}}' 2>/dev/null || true)"
  if printf '%s\n' "$ports_out" | grep -E '(unideploy|com\.docker\.compose\.project=deploy)' | grep -qE ":${port}->"; then
    return 0
  fi
  return 1
}

check_compose_ports() {
  local specs=(
    "${FRONTEND_PORT}:平台前端 HTTP"
    "${BACKEND_PORT}:平台后端 API"
  )
  if [ "$S3_EXTERNAL" = "false" ]; then
    specs+=(
      "${S3_MINIO_API_PORT}:内置 MinIO S3 API"
      "${S3_MINIO_CONSOLE_PORT}:内置 MinIO 控制台"
    )
  fi
  if [ "$MON_EXTERNAL" = "false" ]; then
    specs+=(
      "9090:内置 Prometheus"
      "9093:内置 Alertmanager"
      "5001:内置告警网关 alertgw"
      "3000:内置 Grafana"
    )
  fi

  local item port label
  for item in "${specs[@]}"; do
    port="${item%%:*}"
    label="${item#*:}"
    if is_local_port_listening "$port"; then
      if is_port_owned_by_unideploy "$port"; then
        log_ok "宿主机端口 :${port} (${label}) 已由当前 UniDeploy 容器占用（升级场景正常）"
      else
        die "宿主机端口 :${port} (${label}) 已被其他进程占用，请在 unideploy.yaml 调整端口或释放后再安装"
      fi
    else
      log_ok "宿主机端口 :${port} (${label}) 空闲可用"
    fi
  done
}

cmd_preflight() {
  load_config
  validate_semantic_rules
  command -v openssl >/dev/null 2>&1 || die "缺少依赖命令: openssl"
  log_ok "主配置语法与架构护栏校验通过 (mode=${MODE})"

  # 磁盘剩余容量检查（建议 >= 5GB）
  local avail_kb
  avail_kb="$(df -Pk "$SCRIPT_DIR" | awk 'NR==2 {print $4}')"
  if [ -n "$avail_kb" ] && [ "$avail_kb" -lt 5242880 ]; then
    log_warn "当前分区剩余磁盘不足 5GB（约 $((avail_kb / 1024)) MB），构建缓存或数据库运行可能受限"
  else
    log_ok "宿主机磁盘容量充足（剩余约 $((avail_kb / 1024 / 1024)) GB）"
  fi

  if [ "$MODE" = "compose" ]; then
    command -v docker >/dev/null 2>&1 || die "mode=compose 需要安装 Docker"
    docker compose version >/dev/null 2>&1 || die "mode=compose 需要安装 Docker Compose v2 插件"
    log_ok "Docker 与 Compose v2 插件就绪"
    check_compose_ports
  else
    command -v kubectl >/dev/null 2>&1 || die "mode=k8s 需要安装 kubectl"
    kubectl_cmd version --client >/dev/null 2>&1 || die "kubectl 客户端不可用"
    if kubectl_cmd cluster-info >/dev/null 2>&1; then
      log_ok "Kubernetes 集群连通性就绪"
      if [ -n "$K8S_STORAGE_CLASS" ]; then
        kubectl_cmd get storageclass "$K8S_STORAGE_CLASS" >/dev/null 2>&1 || \
          die "指定的 k8s.storage_class='${K8S_STORAGE_CLASS}' 在集群中不存在"
        log_ok "StorageClass '${K8S_STORAGE_CLASS}' 校验通过"
      fi
    else
      log_warn "当前无法连接 Kubernetes API Server（离线渲染可加 --render-only，实装前请检查 kubeconfig）"
    fi
  fi

  [ "$PG_EXTERNAL" = "true" ]    && probe_tcp "${PG_HOST}:${PG_PORT}" "PostgreSQL"
  [ "$REDIS_EXTERNAL" = "true" ] && probe_tcp "${REDIS_ADDR}" "Redis"
  [ "$S3_EXTERNAL" = "true" ]    && probe_tcp "${S3_ENDPOINT}" "S3 对象存储"
  log_ok "Preflight 预检全部完成"
}

compute_compose_profiles() {
  local profiles=()
  [ "$PG_EXTERNAL" = "false" ]    && profiles+=("builtin-postgres")
  [ "$REDIS_EXTERNAL" = "false" ] && profiles+=("builtin-redis")
  [ "$S3_EXTERNAL" = "false" ]    && profiles+=("builtin-s3")
  [ "$MON_EXTERNAL" = "false" ]   && profiles+=("builtin-monitoring")
  local IFS=,
  printf '%s' "${profiles[*]-}"
}

render_compose_env() {
  local profiles
  profiles="$(compute_compose_profiles)"
  local artifact_backend="s3"
  local aws_ak="" aws_sk=""
  if [ -n "$S3_BUCKET_BACKUP" ]; then
    aws_ak="$EFF_S3_AK"
    aws_sk="$EFF_S3_SK"
  fi
  umask 077
  mkdir -p "$(dirname "$ENV_FILE")"
  cat > "$ENV_FILE" <<EOF
# 由 unideployctl.sh 根据 deploy/unideploy.yaml 与 deploy/.unideploy.secrets 自动渲染（请勿手工编辑；扩展变量请写 deploy/.env.local）
COMPOSE_PROFILES=${profiles}
APP_MODE=release
UNIDEPLOY_IMAGE_TAG=${IMAGE_TAG}
BACKEND_IMAGE=${BACKEND_IMAGE}
FRONTEND_IMAGE=${FRONTEND_IMAGE}
FRONTEND_PORT=${FRONTEND_PORT}
BACKEND_PORT=${BACKEND_PORT}
FRONTEND_URL=${EXTERNAL_URL}
CORS_ORIGINS=${CORS_ORIGINS}
COOKIE_SECURE=${COOKIE_SECURE}
TRUSTED_PROXIES=${TRUSTED_PROXIES}
OUTBOUND_WEBHOOK_ALLOWLIST=${OUTBOUND_WEBHOOK_ALLOWLIST}
REGISTRY_ALLOW_PRIVATE_ENDPOINTS=${REGISTRY_ALLOW_PRIVATE}
ARTIFACTS_ENABLED=${ARTIFACTS_ENABLED}
SSH_DEPLOY_ENABLED=${SSH_DEPLOY_ENABLED}
POD_PROD_OPERATIONS_ENABLED=${POD_PROD_OPERATIONS_ENABLED}

INIT_ADMIN_USERNAME=${ADMIN_USERNAME}
INIT_ADMIN_PASSWORD=${INIT_ADMIN_PASSWORD}
JWT_SECRET=${JWT_SECRET}
SECRET_ENCRYPT_KEY=${SECRET_ENCRYPT_KEY}
METRICS_TOKEN=${METRICS_TOKEN}
GRAFANA_ADMIN_PASSWORD=${BUILTIN_GRAFANA_PASSWORD}

DB_EXTERNAL=${PG_EXTERNAL}
DB_HOST=${EFF_DB_HOST}
DB_PORT=${PG_PORT}
DB_USER=${PG_USER}
DB_PASSWORD=${EFF_DB_PASSWORD}
DB_NAME=${PG_DB}
DB_SSLMODE=${EFF_DB_SSLMODE}
DB_SSLROOT_CERT=${PG_SSLROOTCERT}
DB_ALLOW_INSECURE_SSL=${PG_ALLOW_INSECURE}
BACKUP_INTERVAL_SECONDS=${PG_BACKUP_INTERVAL}

REDIS_ADDR=${EFF_REDIS_ADDR}
REDIS_USERNAME=${REDIS_USERNAME}
REDIS_PASSWORD=${EFF_REDIS_PASSWORD}
REDIS_DB=${REDIS_DB}
REDIS_TLS_ENABLED=${REDIS_TLS}

S3_EXTERNAL=${S3_EXTERNAL}
S3_SKIP_MAKE_BUCKET=${S3_SKIP_MAKE_BUCKET}
S3_ENDPOINT=${EFF_S3_ENDPOINT}
S3_PRESIGN_ENDPOINT=${EFF_S3_PRESIGN}
S3_REGION=${S3_REGION}
S3_BUCKET_LOOKUP=${S3_BUCKET_LOOKUP}
S3_SECURE=${S3_SECURE}
S3_ACCESS_KEY=${EFF_S3_AK}
S3_SECRET_KEY=${EFF_S3_SK}
S3_BUCKET_WORKSPACE=${S3_BUCKET_WORKSPACE}
S3_BUCKET_ARTIFACTS=${S3_BUCKET_ARTIFACTS}
S3_BUCKET=${S3_BUCKET_BACKUP}
AWS_ACCESS_KEY_ID=${aws_ak}
AWS_SECRET_ACCESS_KEY=${aws_sk}
ARTIFACT_STORAGE_BACKEND=${artifact_backend}
MINIO_API_PORT=${S3_MINIO_API_PORT}
MINIO_CONSOLE_PORT=${S3_MINIO_CONSOLE_PORT}

BUILD_NAMESPACE=${BUILD_NAMESPACE}
BUILDKIT_IMAGE=${BUILDKIT_IMAGE}
GIT_CLONE_IMAGE=${GIT_CLONE_IMAGE}
ALPINE_IMAGE=${ALPINE_IMAGE}
BUILD_RESOURCE_PROFILE=${BUILD_PROFILE}
BUILD_CACHE_ENABLED=${BUILD_CACHE_ENABLED}
BUILDKIT_MODE=${BUILDKIT_MODE}
BUILDKIT_DAEMON_ADDR=${BUILDKIT_DAEMON_ADDR}

ALERTMANAGER_WEBHOOK_URL=${AM_WEBHOOK_URL}
ALERTMANAGER_ONCALL_WEBHOOK_URL=${AM_ONCALL_URL}
EOF
  if [ -f "$ENV_LOCAL_FILE" ]; then
    {
      echo ""
      echo "# ---- 以下附加自 ${ENV_LOCAL_FILE}（运维自定义扩展变量，install/upgrade 自动保留）----"
      cat "$ENV_LOCAL_FILE"
      echo ""
    } >> "$ENV_FILE"
    log_info "已合并自定义环境变量扩展文件: ${ENV_LOCAL_FILE}"
  fi
  chmod 600 "$ENV_FILE"
  log_ok "已渲染 Compose 环境配置 -> ${ENV_FILE} (profiles: ${profiles:-none-all-external})"
}

indent_pem() {
  sed 's/^/    /' "$1"
}

# 将基准 ENV 文件与可选 .env.local 合并为严格无重复键的 YAML stringData 条目（支持双引号多行/转义与单引号值）
emit_yaml_string_data() {
  awk '
    function yaml_escape(s,   out, i, c) {
      out = ""
      for (i = 1; i <= length(s); i++) {
        c = substr(s, i, 1)
        if (c == "\\")      out = out "\\\\"
        else if (c == "\"") out = out "\\\""
        else if (c == "\n") out = out "\\n"
        else if (c == "\t") out = out "\\t"
        else if (c == "\r") continue
        else                out = out c
      }
      return out
    }
    function unescape_dq(s,   out, i, c, nxt) {
      out = ""
      i = 1
      while (i <= length(s)) {
        c = substr(s, i, 1)
        if (c == "\\" && i < length(s)) {
          nxt = substr(s, i + 1, 1)
          if (nxt == "n")       out = out "\n"
          else if (nxt == "t")  out = out "\t"
          else if (nxt == "r")  out = out "\r"
          else if (nxt == "\"") out = out "\""
          else if (nxt == "\\") out = out "\\"
          else                  out = out "\\" nxt
          i += 2
        } else {
          out = out c
          i++
        }
      }
      return out
    }
    function has_closing_dq(s,   i, c, esc) {
      if (length(s) < 2 || substr(s, 1, 1) != "\"") return 0
      esc = 0
      for (i = 2; i <= length(s); i++) {
        c = substr(s, i, 1)
        if (esc) { esc = 0; continue }
        if (c == "\\") { esc = 1; continue }
        if (c == "\"" && i == length(s)) return 1
      }
      return 0
    }
    function store_kv(k, v) {
      if (!(k in seen)) {
        order[++count] = k
        seen[k] = 1
      }
      vals[k] = v
    }
    BEGIN { in_ml = 0; ml_key = ""; ml_val = ""; count = 0 }
    {
      line = $0
      sub(/\r$/, "", line)
      if (in_ml) {
        ml_val = ml_val "\n" line
        if (has_closing_dq(ml_val)) {
          raw = substr(ml_val, 2, length(ml_val) - 2)
          store_kv(ml_key, unescape_dq(raw))
          in_ml = 0; ml_key = ""; ml_val = ""
        }
        next
      }
      if (line ~ /^[ \t]*#/ || line ~ /^[ \t]*$/) next
      sub(/^[ \t]*export[ \t]+/, "", line)
      eq = index(line, "=")
      if (eq == 0) next
      key = substr(line, 1, eq - 1)
      gsub(/^[ \t]+|[ \t]+$/, "", key)
      if (key !~ /^[A-Za-z_][A-Za-z0-9_]*$/) next
      val = substr(line, eq + 1)
      if (substr(val, 1, 1) == "\"") {
        if (has_closing_dq(val)) {
          raw = substr(val, 2, length(val) - 2)
          store_kv(key, unescape_dq(raw))
        } else {
          in_ml = 1; ml_key = key; ml_val = val
        }
      } else if (length(val) >= 2 && substr(val, 1, 1) == "\047" && substr(val, length(val), 1) == "\047") {
        store_kv(key, substr(val, 2, length(val) - 2))
      } else {
        store_kv(key, val)
      }
    }
    END {
      for (i = 1; i <= count; i++) {
        k = order[i]
        printf "  %s: \"%s\"\n", k, yaml_escape(vals[k])
      }
    }
  ' "$@"
}

# 计算从目录 $1 到目录 $2 的纯相对路径（Kustomize 禁止绝对路径 root）
relpath_between() {
  local src_dir dst_dir
  src_dir="$(cd "$1" && pwd -P)"
  dst_dir="$(cd "$2" && pwd -P)"
  awk -v s="$src_dir" -v d="$dst_dir" '
    BEGIN {
      ns = split(s, sa, "/")
      nd = split(d, da, "/")
      i = 1
      while (i <= ns && i <= nd && sa[i] == da[i]) i++
      out = ""
      for (j = i; j <= ns; j++) {
        if (sa[j] != "") out = (out == "" ? ".." : out "/..")
      }
      for (j = i; j <= nd; j++) {
        if (da[j] != "") out = (out == "" ? da[j] : out "/" da[j])
      }
      if (out == "") out = "."
      printf "%s", out
    }
  '
}

render_native_builder_overlay() {
  local nbdir="${RENDER_DIR}/native-builder"
  rm -rf "$nbdir"
  mkdir -p "$nbdir"
  cp "${SCRIPT_DIR}/k8s/native-builder-rbac.yaml" \
     "${SCRIPT_DIR}/k8s/native-builder.yaml" \
     "${SCRIPT_DIR}/k8s/native-builder-netpol.yaml" "$nbdir/"

  {
    cat <<'EOF'
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization

resources:
  - native-builder-rbac.yaml
  - native-builder.yaml
  - native-builder-netpol.yaml
EOF
    if [ "$BUILD_ALLOW_PRIVATE_EGRESS" = "true" ]; then
      echo "  - private-egress-netpol.yaml"
    fi

    local has_nb_patches="false"
    if [ "$(printf '%s' "$BUILDKIT_MODE" | tr '[:upper:]' '[:lower:]')" = "daemon" ] || [ "$BUILD_NAMESPACE" != "unideploy-builds" ]; then
      has_nb_patches="true"
    fi
    if [ "$has_nb_patches" = "true" ]; then
      echo ""
      echo "patches:"
    fi
    if [ "$(printf '%s' "$BUILDKIT_MODE" | tr '[:upper:]' '[:lower:]')" = "daemon" ]; then
      cat <<'EOF'
  - target:
      kind: ResourceQuota
      name: unideploy-builds-quota
    patch: |-
      - op: replace
        path: /spec/hard/persistentvolumeclaims
        value: "2"
EOF
    fi
    if [ "$BUILD_NAMESPACE" != "unideploy-builds" ]; then
      cat <<EOF
  - target:
      kind: Namespace
      name: unideploy-builds
    patch: |-
      - op: replace
        path: /metadata/name
        value: ${BUILD_NAMESPACE}
  - target:
      namespace: unideploy-builds
    patch: |-
      - op: replace
        path: /metadata/namespace
        value: ${BUILD_NAMESPACE}
EOF
    fi
  } > "${nbdir}/kustomization.yaml"

  if [ "$BUILD_ALLOW_PRIVATE_EGRESS" = "true" ]; then
    cat > "${nbdir}/private-egress-netpol.yaml" <<'EOF'
# 企业内网自建基础设施出站放行（build.allow_private_egress: true）：
# 放行 RFC1918 私有网段（10/8、172.16/12、192.168/16）TCP 出站以对接企业内网 GitLab / Harbor / Nexus / MinIO / SSH 主机，
# 同时继续封禁链路本地云元数据（169.254.0.0/16）；平台自身 DB/Redis 仍受平台命名空间入站 NetworkPolicy 保护。
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: unideploy-builds-allow-private-egress
  namespace: unideploy-builds
  labels:
    app.kubernetes.io/part-of: unideploy
spec:
  podSelector: {}
  policyTypes: ["Egress"]
  egress:
    - to:
        - ipBlock:
            cidr: 10.0.0.0/8
        - ipBlock:
            cidr: 172.16.0.0/12
        - ipBlock:
            cidr: 192.168.0.0/16
EOF
  fi
}

render_k8s_overlay() {
  local kdir="${RENDER_DIR}/k8s"
  rm -rf "$kdir"
  umask 077
  mkdir -p "$kdir"

  # 计算相对于 ${kdir} 的 deploy 目录纯相对路径（支持默认 deploy/.rendered/k8s 及任意自定义 UNIDEPLOY_RENDER_DIR）
  local rel_deploy
  rel_deploy="$(relpath_between "$kdir" "$SCRIPT_DIR")"

  local pg_cert="" pg_key=""
  if [ "$PG_EXTERNAL" = "false" ]; then
    pg_cert="$(indent_pem "${TLS_DIR}/server.crt")"
    pg_key="$(indent_pem "${TLS_DIR}/server.key")"
  fi

  local aws_ak="" aws_sk=""
  if [ -n "$S3_BUCKET_BACKUP" ]; then
    aws_ak="$EFF_S3_AK"
    aws_sk="$EFF_S3_SK"
  fi

  local base_kv
  base_kv="$(mktemp)"
  cat > "$base_kv" <<EOF
DB_PASSWORD=${EFF_DB_PASSWORD}
DB_EXTERNAL=${PG_EXTERNAL}
DB_ALLOW_INSECURE_SSL=${PG_ALLOW_INSECURE}
REDIS_PASSWORD=${EFF_REDIS_PASSWORD}
REDIS_USERNAME=${REDIS_USERNAME}
REDIS_TLS_ENABLED=${REDIS_TLS}
JWT_SECRET=${JWT_SECRET}
SECRET_ENCRYPT_KEY=${SECRET_ENCRYPT_KEY}
METRICS_TOKEN=${METRICS_TOKEN}
INIT_ADMIN_PASSWORD=${INIT_ADMIN_PASSWORD}
GRAFANA_ADMIN_PASSWORD=${BUILTIN_GRAFANA_PASSWORD}
FRONTEND_URL=${EXTERNAL_URL}
CORS_ORIGINS=${CORS_ORIGINS}
COOKIE_SECURE=${COOKIE_SECURE}
TRUSTED_PROXIES=${TRUSTED_PROXIES}
OUTBOUND_WEBHOOK_ALLOWLIST=${OUTBOUND_WEBHOOK_ALLOWLIST}
REGISTRY_ALLOW_PRIVATE_ENDPOINTS=${REGISTRY_ALLOW_PRIVATE}
ARTIFACTS_ENABLED=${ARTIFACTS_ENABLED}
SSH_DEPLOY_ENABLED=${SSH_DEPLOY_ENABLED}
POD_PROD_OPERATIONS_ENABLED=${POD_PROD_OPERATIONS_ENABLED}
S3_EXTERNAL=${S3_EXTERNAL}
S3_SKIP_MAKE_BUCKET=${S3_SKIP_MAKE_BUCKET}
S3_ENDPOINT=${EFF_S3_ENDPOINT}
S3_PRESIGN_ENDPOINT=${EFF_S3_PRESIGN}
S3_REGION=${S3_REGION}
S3_BUCKET_LOOKUP=${S3_BUCKET_LOOKUP}
S3_SECURE=${S3_SECURE}
S3_ACCESS_KEY=${EFF_S3_AK}
S3_SECRET_KEY=${EFF_S3_SK}
S3_BUCKET_WORKSPACE=${S3_BUCKET_WORKSPACE}
S3_BUCKET_ARTIFACTS=${S3_BUCKET_ARTIFACTS}
S3_BUCKET=${S3_BUCKET_BACKUP}
AWS_ACCESS_KEY_ID=${aws_ak}
AWS_SECRET_ACCESS_KEY=${aws_sk}
BUILD_NAMESPACE=${BUILD_NAMESPACE}
BUILDKIT_IMAGE=${BUILDKIT_IMAGE}
GIT_CLONE_IMAGE=${GIT_CLONE_IMAGE}
ALPINE_IMAGE=${ALPINE_IMAGE}
BUILD_RESOURCE_PROFILE=${BUILD_PROFILE}
BUILD_CACHE_ENABLED=${BUILD_CACHE_ENABLED}
BUILDKIT_MODE=${BUILDKIT_MODE}
BUILDKIT_DAEMON_ADDR=${BUILDKIT_DAEMON_ADDR}
EOF

  {
    cat <<'EOF'
apiVersion: v1
kind: Secret
metadata:
  name: unideploy-secrets
type: Opaque
stringData:
EOF
    if [ -f "$ENV_LOCAL_FILE" ]; then
      emit_yaml_string_data "$base_kv" "$ENV_LOCAL_FILE"
    else
      emit_yaml_string_data "$base_kv"
    fi
    if [ "$PG_EXTERNAL" = "false" ]; then
      cat <<EOF
  POSTGRES_SSL_CERT: |
${pg_cert}
  POSTGRES_SSL_KEY: |
${pg_key}
EOF
    fi
  } > "${kdir}/secrets-patch.yaml"
  rm -f "$base_kv"
  [ -f "$ENV_LOCAL_FILE" ] && log_info "已合并自定义环境变量扩展文件至 K8s Secret: ${ENV_LOCAL_FILE}"

  {
    cat <<EOF
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization

namespace: ${K8S_NAMESPACE}

resources:
  - ${rel_deploy}/k8s
EOF
    if [ "$PG_EXTERNAL" = "false" ] || [ "$REDIS_EXTERNAL" = "false" ] || [ "$S3_EXTERNAL" = "false" ] || [ "$MON_EXTERNAL" = "false" ]; then
      echo ""
      echo "components:"
      [ "$PG_EXTERNAL" = "false" ]    && echo "  - ${rel_deploy}/components/postgres"
      [ "$REDIS_EXTERNAL" = "false" ] && echo "  - ${rel_deploy}/components/redis"
      [ "$S3_EXTERNAL" = "false" ]    && echo "  - ${rel_deploy}/components/minio"
      [ "$MON_EXTERNAL" = "false" ]   && echo "  - ${rel_deploy}/components/monitoring"
    fi

    cat <<EOF

images:
  - name: ghcr.io/<org>/unideploy-backend
    newName: ${BACKEND_IMAGE}
    newTag: "${IMAGE_TAG}"
  - name: ghcr.io/<org>/unideploy-frontend
    newName: ${FRONTEND_IMAGE}
    newTag: "${IMAGE_TAG}"

patches:
  - path: secrets-patch.yaml
  - target:
      kind: Deployment
      name: unideploy-backend
    patch: |-
      apiVersion: apps/v1
      kind: Deployment
      metadata:
        name: unideploy-backend
      spec:
        replicas: ${K8S_BACKEND_REPLICAS}
        template:
          spec:
            containers:
              - name: backend
                env:
                  - name: DB_HOST
                    value: "${EFF_DB_HOST}"
                  - name: DB_PORT
                    value: "${PG_PORT}"
                  - name: DB_USER
                    value: "${PG_USER}"
                  - name: DB_NAME
                    value: "${PG_DB}"
                  - name: DB_SSLMODE
                    value: "${EFF_DB_SSLMODE}"
                  - name: INIT_ADMIN_USERNAME
                    value: "${ADMIN_USERNAME}"
                  - name: REDIS_ADDR
                    value: "${EFF_REDIS_ADDR}"
  - target:
      kind: Deployment
      name: unideploy-frontend
    patch: |-
      - op: replace
        path: /spec/replicas
        value: ${K8S_FRONTEND_REPLICAS}
EOF

    if [ -n "$K8S_TLS_SECRET" ]; then
      cat <<EOF
  - target:
      kind: Ingress
      name: unideploy
    patch: |-
      - op: replace
        path: /spec/ingressClassName
        value: ${K8S_INGRESS_CLASS}
      - op: replace
        path: /spec/tls/0/secretName
        value: ${K8S_TLS_SECRET}
      - op: replace
        path: /spec/tls/0/hosts/0
        value: ${K8S_INGRESS_HOST}
      - op: replace
        path: /spec/rules/0/host
        value: ${K8S_INGRESS_HOST}
EOF
    else
      cat <<EOF
  - target:
      kind: Ingress
      name: unideploy
    patch: |-
      - op: replace
        path: /spec/ingressClassName
        value: ${K8S_INGRESS_CLASS}
      - op: remove
        path: /spec/tls
      - op: replace
        path: /spec/rules/0/host
        value: ${K8S_INGRESS_HOST}
EOF
    fi

    if [ "$PG_EXTERNAL" = "false" ]; then
      cat <<EOF
  - target:
      kind: StatefulSet
      name: unideploy-postgres
    patch: |-
      apiVersion: apps/v1
      kind: StatefulSet
      metadata:
        name: unideploy-postgres
      spec:
        template:
          spec:
            containers:
              - name: postgres
                env:
                  - name: POSTGRES_USER
                    value: "${PG_USER}"
                  - name: POSTGRES_DB
                    value: "${PG_DB}"
  - target:
      kind: CronJob
      name: unideploy-db-backup
    patch: |-
      apiVersion: batch/v1
      kind: CronJob
      metadata:
        name: unideploy-db-backup
      spec:
        jobTemplate:
          spec:
            template:
              spec:
                containers:
                  - name: backup
                    env:
                      - name: PGUSER
                        value: "${PG_USER}"
                      - name: PGDATABASE
                        value: "${PG_DB}"
EOF
    fi

    if [ "$K8S_BACKEND_REPLICAS" -le 1 ]; then
      cat <<'EOF'
  - patch: |-
      apiVersion: policy/v1
      kind: PodDisruptionBudget
      metadata:
        name: unideploy-backend
      $patch: delete
EOF
    fi

    if [ -n "$K8S_STORAGE_CLASS" ]; then
      if [ "$PG_EXTERNAL" = "false" ]; then
        cat <<EOF
  - target:
      kind: StatefulSet
      name: unideploy-postgres
    patch: |-
      - op: add
        path: /spec/volumeClaimTemplates/0/spec/storageClassName
        value: ${K8S_STORAGE_CLASS}
  - target:
      kind: PersistentVolumeClaim
      name: unideploy-db-backup
    patch: |-
      - op: add
        path: /spec/storageClassName
        value: ${K8S_STORAGE_CLASS}
EOF
      fi
      if [ "$REDIS_EXTERNAL" = "false" ]; then
        cat <<EOF
  - target:
      kind: PersistentVolumeClaim
      name: unideploy-redis-data
    patch: |-
      - op: add
        path: /spec/storageClassName
        value: ${K8S_STORAGE_CLASS}
EOF
      fi
      if [ "$S3_EXTERNAL" = "false" ]; then
        cat <<EOF
  - target:
      kind: StatefulSet
      name: unideploy-minio
    patch: |-
      - op: add
        path: /spec/volumeClaimTemplates/0/spec/storageClassName
        value: ${K8S_STORAGE_CLASS}
EOF
      fi
    fi
  } > "${kdir}/kustomization.yaml"

  if [ "$K8S_DEPLOY_NATIVE_BUILDER" = "true" ]; then
    render_native_builder_overlay
  fi

  chmod 600 "${kdir}/secrets-patch.yaml" "${kdir}/kustomization.yaml"
  if command -v kubectl >/dev/null 2>&1; then
    kubectl kustomize "$kdir" >/dev/null
    if [ "$K8S_DEPLOY_NATIVE_BUILDER" = "true" ]; then
      kubectl kustomize "${RENDER_DIR}/native-builder" >/dev/null
    fi
    log_ok "已渲染并通过 Kustomize 预校验 -> ${kdir}"
  else
    log_ok "已渲染 K8s Kustomize overlay -> ${kdir}"
  fi
}

needs_prepare_helper_images() {
  if [ "$S3_EXTERNAL" = "false" ] && ! docker image inspect "unideploy/minio:RELEASE.2025-04-22T22-12-26Z" >/dev/null 2>&1; then
    return 0
  fi
  if [ "$MON_EXTERNAL" = "false" ] && ! docker image inspect "unideploy/alertgw:local" >/dev/null 2>&1; then
    return 0
  fi
  if [ "$GIT_CLONE_IMAGE" = "unideploy/git-curl:v1" ] && ! docker image inspect "unideploy/git-curl:v1" >/dev/null 2>&1; then
    return 0
  fi
  if [ "$ALPINE_IMAGE" = "unideploy/alpine-ssh:v1" ] && ! docker image inspect "unideploy/alpine-ssh:v1" >/dev/null 2>&1; then
    return 0
  fi
  return 1
}

deploy_apply() {
  local readonly_secrets="$1"
  local render_only="$2"
  local force_build="${3:-false}"

  load_config
  validate_semantic_rules
  ensure_secrets "$readonly_secrets"
  ensure_postgres_tls
  resolve_effective_endpoints

  if [ "$MODE" = "compose" ]; then
    render_compose_env
    if [ "$render_only" = "true" ]; then
      log_ok "已完成 --render-only 渲染（未启动容器）"
      return 0
    fi
    command -v docker >/dev/null 2>&1 || die "未安装 docker"
    ensure_compose_data_dirs
    (
      cd "$SCRIPT_DIR"
      if needs_prepare_helper_images; then
        log_info "本地缺少内置 MinIO / 执行器 / 告警网关镜像，执行 prepare-images.sh 制备..."
        bash ./prepare-images.sh
      fi
      if [ "$IMAGE_TAG" = "local" ]; then
        if [ "$force_build" = "true" ] || \
           ! docker image inspect "${BACKEND_IMAGE}:${IMAGE_TAG}" >/dev/null 2>&1 || \
           ! docker image inspect "${FRONTEND_IMAGE}:${IMAGE_TAG}" >/dev/null 2>&1; then
          log_info "构建平台前后端镜像 (${BACKEND_IMAGE}:${IMAGE_TAG}, ${FRONTEND_IMAGE}:${IMAGE_TAG})..."
          DOCKER_BUILDKIT=1 docker compose --env-file "$ENV_FILE" -f docker-compose.yml build unideploy-backend unideploy-frontend
        else
          log_info "检测到本地已缓存 ${BACKEND_IMAGE}:${IMAGE_TAG} 与 ${FRONTEND_IMAGE}:${IMAGE_TAG}，跳过在线构建（如需从源码重编请附加 --build）"
        fi
      fi
      log_info "启动 UniDeploy Compose 服务栈..."
      docker compose --env-file "$ENV_FILE" -f docker-compose.yml up -d --no-build
    )
    log_info "等待后端 /readyz 就绪..."
    for _ in $(seq 1 45); do
      if curl --noproxy '*' -fsS --max-time 2 "http://127.0.0.1:${BACKEND_PORT}/readyz" >/dev/null 2>&1; then
        log_ok "UniDeploy 已就绪: ${EXTERNAL_URL}（初始管理员 ${ADMIN_USERNAME} 口令见 ${SECRETS_FILE}）"
        return 0
      fi
      sleep 2
    done
    die "后端未在预期时间内通过 /readyz 探活，请执行 './deploy/unideployctl.sh logs unideploy-backend' 排查"
  else
    render_k8s_overlay
    if [ "$render_only" = "true" ]; then
      log_ok "已完成 --render-only 渲染（未下发集群）"
      return 0
    fi
    command -v kubectl >/dev/null 2>&1 || die "未安装 kubectl"
    kubectl_cmd create namespace "$K8S_NAMESPACE" --dry-run=client -o yaml | kubectl_cmd apply -f -
    kubectl_cmd apply -k "${RENDER_DIR}/k8s"
    if [ "$K8S_DEPLOY_NATIVE_BUILDER" = "true" ]; then
      log_info "独立下发 ${BUILD_NAMESPACE} 原生构建隔离空间、配额与网络围栏..."
      kubectl_cmd apply -k "${RENDER_DIR}/native-builder"
      if [ "$BUILD_ALLOW_PRIVATE_EGRESS" = "false" ]; then
        kubectl_cmd -n "$BUILD_NAMESPACE" delete networkpolicy unideploy-builds-allow-private-egress --ignore-not-found >/dev/null 2>&1 || true
      fi
      if kubectl_cmd -n "$BUILD_NAMESPACE" get statefulset buildkitd >/dev/null 2>&1; then
        kubectl_cmd -n "$BUILD_NAMESPACE" patch resourcequota unideploy-builds-quota \
          --type=merge -p '{"spec":{"hard":{"persistentvolumeclaims":"2"}}}' >/dev/null 2>&1 || true
      fi
    fi
    kubectl_cmd -n "$K8S_NAMESPACE" rollout status deployment/unideploy-backend --timeout=180s
    kubectl_cmd -n "$K8S_NAMESPACE" rollout status deployment/unideploy-frontend --timeout=180s
    log_ok "UniDeploy K8s 部署完成 (namespace=${K8S_NAMESPACE}, host=${K8S_INGRESS_HOST})"
  fi
}

cmd_status() {
  load_config
  log_info "当前部署模式: ${MODE} | 访问入口: ${EXTERNAL_URL}"
  if [ "$MODE" = "compose" ]; then
    command -v docker >/dev/null 2>&1 || die "未安装 docker"
    compose_cmd ps
    if command -v curl >/dev/null 2>&1; then
      if curl --noproxy '*' -fsS --max-time 2 "http://127.0.0.1:${BACKEND_PORT}/readyz" >/dev/null 2>&1; then
        log_ok "后端就绪探针 (/readyz): HEALTHY (127.0.0.1:${BACKEND_PORT})"
      else
        log_warn "后端就绪探针 (/readyz): UNREACHABLE 或未就绪 (127.0.0.1:${BACKEND_PORT})"
      fi
    fi
  else
    command -v kubectl >/dev/null 2>&1 || die "未安装 kubectl"
    kubectl_cmd -n "$K8S_NAMESPACE" get deployments,statefulsets,pods,svc,ingress,pvc
    if kubectl_cmd get namespace "$BUILD_NAMESPACE" >/dev/null 2>&1; then
      log_info "构建命名空间 (${BUILD_NAMESPACE}) 状态:"
      kubectl_cmd -n "$BUILD_NAMESPACE" get statefulsets,pods,resourcequota
    fi
  fi
}

cmd_logs() {
  load_config
  if [ "$MODE" = "compose" ]; then
    command -v docker >/dev/null 2>&1 || die "未安装 docker"
    if [ $# -eq 0 ]; then
      compose_cmd logs -f --tail=100 unideploy-backend
    else
      compose_cmd logs "$@"
    fi
  else
    command -v kubectl >/dev/null 2>&1 || die "未安装 kubectl"
    if [ $# -eq 0 ]; then
      kubectl_cmd -n "$K8S_NAMESPACE" logs -f --tail=100 deployment/unideploy-backend
      return 0
    fi
    local target="$1"
    case "$target" in
      -*)
        kubectl_cmd -n "$K8S_NAMESPACE" logs "$@" deployment/unideploy-backend
        ;;
      backend|unideploy-backend)
        shift
        kubectl_cmd -n "$K8S_NAMESPACE" logs deployment/unideploy-backend "$@"
        ;;
      frontend|unideploy-frontend)
        shift
        kubectl_cmd -n "$K8S_NAMESPACE" logs deployment/unideploy-frontend "$@"
        ;;
      postgres|unideploy-postgres)
        shift
        kubectl_cmd -n "$K8S_NAMESPACE" logs statefulset/unideploy-postgres "$@"
        ;;
      redis|unideploy-redis)
        shift
        kubectl_cmd -n "$K8S_NAMESPACE" logs deployment/unideploy-redis "$@"
        ;;
      minio|unideploy-minio)
        shift
        kubectl_cmd -n "$K8S_NAMESPACE" logs statefulset/unideploy-minio "$@"
        ;;
      *)
        kubectl_cmd -n "$K8S_NAMESPACE" logs "$@"
        ;;
    esac
  fi
}

cmd_stop() {
  load_config
  if [ "$MODE" = "compose" ]; then
    command -v docker >/dev/null 2>&1 || die "未安装 docker"
    log_info "正在暂停 UniDeploy Compose 容器（保留数据卷与 .unideploy.secrets）..."
    compose_cmd stop "$@"
    log_ok "已暂停运行"
  else
    command -v kubectl >/dev/null 2>&1 || die "未安装 kubectl"
    log_info "正在将 K8s 无状态前后端缩容至 0 副本（保留数据库/PVC 与 Secret）..."
    kubectl_cmd -n "$K8S_NAMESPACE" scale deployment/unideploy-frontend deployment/unideploy-backend --replicas=0
    log_ok "已暂停前后端流量入口（恢复请执行 './deploy/unideployctl.sh restart' 或 'upgrade'）"
  fi
}

cmd_restart() {
  load_config
  if [ "$MODE" = "compose" ]; then
    command -v docker >/dev/null 2>&1 || die "未安装 docker"
    if [ $# -gt 0 ]; then
      compose_cmd restart "$@"
    else
      compose_cmd up -d --no-build
      compose_cmd restart unideploy-backend unideploy-frontend
    fi
    log_ok "Compose 服务已重启"
  else
    command -v kubectl >/dev/null 2>&1 || die "未安装 kubectl"
    kubectl_cmd -n "$K8S_NAMESPACE" scale deployment/unideploy-backend --replicas="$K8S_BACKEND_REPLICAS"
    kubectl_cmd -n "$K8S_NAMESPACE" scale deployment/unideploy-frontend --replicas="$K8S_FRONTEND_REPLICAS"
    kubectl_cmd -n "$K8S_NAMESPACE" rollout restart deployment/unideploy-backend deployment/unideploy-frontend
    kubectl_cmd -n "$K8S_NAMESPACE" rollout status deployment/unideploy-backend --timeout=180s
    kubectl_cmd -n "$K8S_NAMESPACE" rollout status deployment/unideploy-frontend --timeout=180s
    log_ok "K8s 前后端工作负载已完成滚动重启"
  fi
}

cmd_uninstall() {
  local purge_data="false"
  local confirmed="false"
  while [ $# -gt 0 ]; do
    case "$1" in
      --purge-data) purge_data="true"; shift ;;
      --yes)        confirmed="true"; shift ;;
      *) die "uninstall 未知参数: $1（用法: ./deploy/unideployctl.sh uninstall [--purge-data] --yes）" ;;
    esac
  done
  [ "$confirmed" = "true" ] || die "卸载操作必须显式附加 --yes 确认（默认保留数据卷与 .unideploy.secrets；彻底销毁数据卷请附加 --purge-data --yes）"

  load_config
  if [ "$MODE" = "compose" ]; then
    command -v docker >/dev/null 2>&1 || die "未安装 docker"
    if [ "$purge_data" = "true" ]; then
      log_warn "正在卸载 Compose 容器并彻底销毁持久化数据卷 (--purge-data)..."
      compose_cmd down -v --remove-orphans
      rm -rf "${DATA_DIR}/artifacts" "${DATA_DIR}/backups" "$ENV_FILE"
      log_ok "Compose 实例及持久化卷已销毁（机密种子 ${SECRETS_FILE} 已保留备份，如不再需要请手动删除）"
    else
      log_info "正在移除 Compose 运行容器与网络（保留持久化数据卷与 ${SECRETS_FILE}）..."
      compose_cmd down --remove-orphans
      log_ok "Compose 容器已卸载（数据卷与机密种子完整保留）"
    fi
  else
    command -v kubectl >/dev/null 2>&1 || die "未安装 kubectl"
    if [ "$purge_data" = "true" ]; then
      log_warn "正在删除 K8s 命名空间 ${K8S_NAMESPACE} 及其中全部 PVC 数据 (--purge-data)..."
      kubectl_cmd delete namespace "$K8S_NAMESPACE" --ignore-not-found
      if [ "$K8S_DEPLOY_NATIVE_BUILDER" = "true" ]; then
        kubectl_cmd delete namespace "$BUILD_NAMESPACE" --ignore-not-found
      fi
      rm -rf "$RENDER_DIR"
      log_ok "K8s 命名空间与 PVC 已销毁（本机 ${SECRETS_FILE} 已保留备份）"
    else
      log_info "正在卸载 ${K8S_NAMESPACE} 无状态工作负载与服务（保留 PVC 数据卷与 Secret）..."
      kubectl_cmd -n "$K8S_NAMESPACE" delete deployment,service,ingress,poddisruptionbudget,hpa,cronjob \
        -l app.kubernetes.io/part-of=unideploy --ignore-not-found
      log_ok "K8s 无状态工作负载已卸载（StatefulSet/PVC 数据卷与 Secret 已保留）"
    fi
  fi
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

cmd_backup() {
  local out_bundle="${1:-}"
  load_config
  [ -f "$SECRETS_FILE" ] || die "未找到 ${SECRETS_FILE}，无法生成可解密的完整备份包"
  ensure_secrets "true"
  resolve_effective_endpoints

  local ts
  ts="$(date +%Y%m%d_%H%M%S)"
  if [ -z "$out_bundle" ]; then
    mkdir -p "${REPO_ROOT}/backups"
    out_bundle="${REPO_ROOT}/backups/unideploy_backup_${ts}.tar.gz"
  fi

  local work
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' RETURN

  log_info "正在导出 PostgreSQL 数据库快照..."
  if [ "$MODE" = "compose" ] && [ "$PG_EXTERNAL" = "false" ]; then
    compose_cmd exec -T postgres \
      pg_dump -U "$PG_USER" -d "$PG_DB" --format=custom > "${work}/database.dump"
  elif [ "$MODE" = "k8s" ] && [ "$PG_EXTERNAL" = "false" ]; then
    kubectl_cmd -n "$K8S_NAMESPACE" exec unideploy-postgres-0 -- \
      pg_dump -U "$PG_USER" -d "$PG_DB" --format=custom > "${work}/database.dump"
  else
    command -v pg_dump >/dev/null 2>&1 || die "外置数据库备份需要本机安装 pg_dump 客户端"
    PGPASSWORD="$EFF_DB_PASSWORD" PGSSLMODE="$EFF_DB_SSLMODE" \
      pg_dump -h "$EFF_DB_HOST" -p "$PG_PORT" -U "$PG_USER" -d "$PG_DB" --format=custom > "${work}/database.dump"
  fi

  [ -s "${work}/database.dump" ] || die "pg_dump 导出的 database.dump 为空，备份失败"
  cp "$SECRETS_FILE" "${work}/.unideploy.secrets"
  cp "$CONFIG_FILE" "${work}/unideploy.yaml"
  chmod 600 "${work}/.unideploy.secrets" "${work}/database.dump"

  (
    cd "$work"
    printf '%s  %s\n' "$(sha256_file database.dump)" "database.dump" > SHA256SUMS
    printf '%s  %s\n' "$(sha256_file .unideploy.secrets)" ".unideploy.secrets" >> SHA256SUMS
  )

  umask 077
  tar -czf "$out_bundle" -C "$work" database.dump .unideploy.secrets unideploy.yaml SHA256SUMS
  chmod 600 "$out_bundle"
  log_ok "数据库与机密种子已捆绑备份至: ${out_bundle}"
}

cmd_restore() {
  local bundle="${1:-}"
  local confirm="${2:-}"
  [ -n "$bundle" ] && [ -f "$bundle" ] || die "用法: ./deploy/unideployctl.sh restore <bundle.tar.gz> --yes"
  [ "$confirm" = "--yes" ] || die "恢复操作将覆盖当前数据库与 .unideploy.secrets，请附加 --yes 显式确认"

  load_config
  local work
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' RETURN

  tar -xzf "$bundle" -C "$work"
  [ -s "${work}/database.dump" ] || die "备份包内缺少有效的 database.dump"
  [ -s "${work}/.unideploy.secrets" ] || die "备份包内缺少 .unideploy.secrets"

  if [ -f "${work}/SHA256SUMS" ]; then
    local want_db got_db want_sec got_sec
    want_db="$(awk '$2=="database.dump"{print $1}' "${work}/SHA256SUMS")"
    got_db="$(sha256_file "${work}/database.dump")"
    want_sec="$(awk '$2==".unideploy.secrets"{print $1}' "${work}/SHA256SUMS")"
    got_sec="$(sha256_file "${work}/.unideploy.secrets")"
    [ "$want_db" = "$got_db" ] || die "database.dump SHA256 校验失败，拒绝恢复损坏备份"
    [ "$want_sec" = "$got_sec" ] || die ".unideploy.secrets SHA256 校验失败，拒绝恢复损坏备份"
    log_ok "备份包完整性 SHA256 校验通过"
  fi

  umask 077
  cp "${work}/.unideploy.secrets" "$SECRETS_FILE"
  chmod 600 "$SECRETS_FILE"
  ensure_secrets "true"
  resolve_effective_endpoints

  # 恢复前先停掉 unideploy-backend 释放活跃连接池与表锁，确保 pg_restore --clean 对象级重建零锁冲突
  if [ "$MODE" = "compose" ]; then
    if command -v docker >/dev/null 2>&1; then
      log_info "暂停 unideploy-backend 容器以释放数据库连接锁..."
      compose_cmd stop unideploy-backend >/dev/null 2>&1 || true
    fi
  else
    if command -v kubectl >/dev/null 2>&1; then
      log_info "缩容 unideploy-backend 至 0 副本以释放数据库连接锁..."
      kubectl_cmd -n "$K8S_NAMESPACE" scale deployment/unideploy-backend --replicas=0 >/dev/null 2>&1 || true
      kubectl_cmd -n "$K8S_NAMESPACE" rollout status deployment/unideploy-backend --timeout=60s >/dev/null 2>&1 || true
    fi
  fi

  log_info "正在恢复 PostgreSQL 数据库..."
  if [ "$MODE" = "compose" ] && [ "$PG_EXTERNAL" = "false" ]; then
    compose_cmd exec -T postgres \
      pg_restore -U "$PG_USER" -d "$PG_DB" --clean --if-exists --no-owner < "${work}/database.dump"
  elif [ "$MODE" = "k8s" ] && [ "$PG_EXTERNAL" = "false" ]; then
    kubectl_cmd -n "$K8S_NAMESPACE" exec -i unideploy-postgres-0 -- \
      pg_restore -U "$PG_USER" -d "$PG_DB" --clean --if-exists --no-owner < "${work}/database.dump"
  else
    command -v pg_restore >/dev/null 2>&1 || die "外置数据库恢复需要本机安装 pg_restore 客户端"
    PGPASSWORD="$EFF_DB_PASSWORD" PGSSLMODE="$EFF_DB_SSLMODE" \
      pg_restore -h "$EFF_DB_HOST" -p "$PG_PORT" -U "$PG_USER" -d "$PG_DB" --clean --if-exists --no-owner "${work}/database.dump"
  fi
  log_ok "数据库与 .unideploy.secrets 加密种子恢复完成（unideploy-backend 已暂停），请立即执行 './deploy/unideployctl.sh upgrade' 应用新种子并恢复服务"
}

cmd_offline_bundle() {
  if [ "${1:-}" = "--load" ]; then
    local archive="${2:-}"
    [ -n "$archive" ] && [ -f "$archive" ] || die "用法: ./deploy/unideployctl.sh offline-bundle --load <images.tar.gz>"
    log_info "正在导入离线镜像包: ${archive}"
    if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
      gzip -dc "$archive" | docker load
      log_ok "离线镜像包已通过 docker load 导入完成"
    elif command -v nerdctl >/dev/null 2>&1; then
      gzip -dc "$archive" | nerdctl -n k8s.io load
      log_ok "离线镜像包已通过 nerdctl (-n k8s.io) 导入 K8s 节点容器运行时"
    elif command -v ctr >/dev/null 2>&1; then
      gzip -dc "$archive" | ctr -n k8s.io images import -
      log_ok "离线镜像包已通过 ctr (-n k8s.io) 导入 K8s 节点 containerd"
    else
      die "未检测到可用的容器运行时（docker / nerdctl / ctr），无法导入离线镜像包"
    fi
    return 0
  fi

  command -v docker >/dev/null 2>&1 || die "导出离线镜像包需要本机安装 docker"
  load_config
  local out_archive="${1:-${REPO_ROOT}/unideploy-offline-images.tar.gz}"

  # 若本地尚未制备私有名称辅助镜像（minio / git-curl / alpine-ssh / alertgw），先自动调用 prepare-images.sh
  if ! docker image inspect "unideploy/git-curl:v1" >/dev/null 2>&1 || \
     ! docker image inspect "unideploy/alpine-ssh:v1" >/dev/null 2>&1 || \
     { [ "$S3_EXTERNAL" = "false" ] && ! docker image inspect "unideploy/minio:RELEASE.2025-04-22T22-12-26Z" >/dev/null 2>&1; } || \
     { [ "$MON_EXTERNAL" = "false" ] && ! docker image inspect "unideploy/alertgw:local" >/dev/null 2>&1; }; then
    log_info "本地缺少 unideploy/* 基础辅助镜像，先调用 prepare-images.sh 本地制备..."
    (cd "$SCRIPT_DIR" && bash ./prepare-images.sh)
  fi

  if [ "$IMAGE_TAG" = "local" ]; then
    if ! docker image inspect "${BACKEND_IMAGE}:local" >/dev/null 2>&1; then
      log_info "本地未构建 ${BACKEND_IMAGE}:local，正在从源码构建..."
      DOCKER_BUILDKIT=1 docker build -t "${BACKEND_IMAGE}:local" "${REPO_ROOT}/backend"
    fi
    if ! docker image inspect "${FRONTEND_IMAGE}:local" >/dev/null 2>&1; then
      log_info "本地未构建 ${FRONTEND_IMAGE}:local，正在从源码构建..."
      DOCKER_BUILDKIT=1 docker build -t "${FRONTEND_IMAGE}:local" "${REPO_ROOT}/frontend"
    fi
  fi

  local raw_images=(
    "${BACKEND_IMAGE}:${IMAGE_TAG}"
    "${FRONTEND_IMAGE}:${IMAGE_TAG}"
    "${BUILDKIT_IMAGE}"
    "moby/buildkit:buildx-stable-1"
    "${GIT_CLONE_IMAGE}"
    "${ALPINE_IMAGE}"
  )
  [ "$PG_EXTERNAL" = "false" ]    && raw_images+=("postgres:15" "rclone/rclone:1.76.0")
  [ "$REDIS_EXTERNAL" = "false" ] && raw_images+=("redis:7-alpine")
  [ "$S3_EXTERNAL" = "false" ]    && raw_images+=("unideploy/minio:RELEASE.2025-04-22T22-12-26Z")
  if [ "$MON_EXTERNAL" = "false" ]; then
    raw_images+=(
      "prom/prometheus:v3.14.0"
      "prom/alertmanager:v0.34.1"
      "unideploy/alertgw:local"
      "grafana/grafana:13.3.0"
    )
  fi

  local scanner_prefix="${SCANNER_REGISTRY_PREFIX:-unideploy}"
  local include_scanners="${INCLUDE_SCANNER_IMAGES:-false}"
  if [ "$include_scanners" = "true" ]; then
    raw_images+=(
      "${scanner_prefix}/unideploy-scanner-murphysec:v1"
      "${scanner_prefix}/unideploy-scanner-sonar:v1"
      "${scanner_prefix}/unideploy-codeql-bundle:${CODEQL_BUNDLE_VERSION:-v2.25.6}"
      "${scanner_prefix}/unideploy-scanner-codeql:v1"
    )
  fi

  local images=()
  local img existing dup
  for img in "${raw_images[@]}"; do
    dup="false"
    for existing in "${images[@]-}"; do
      if [ "$existing" = "$img" ]; then
        dup="true"
        break
      fi
    done
    [ "$dup" = "false" ] && images+=("$img")
  done

  for img in "${images[@]}"; do
    if ! docker image inspect "$img" >/dev/null 2>&1; then
      log_info "本地未缓存镜像 ${img}，尝试拉取..."
      docker pull "$img"
    fi
  done

  log_info "正在打包 ${#images[@]} 个镜像 -> ${out_archive}"
  docker save "${images[@]}" | gzip > "$out_archive"
  log_ok "离线镜像归档已生成: ${out_archive}"
  if [ "$include_scanners" != "true" ]; then
    log_warn "提示：本归档不包含 4 个 DevSecOps 安全扫描器镜像（murphysec / sonarqube / codeql-bundle / codeql）。"
    log_warn "若离线环境需启用安全扫描节点，请额外执行：bash deploy/docker/scanners/build-and-push.sh --local-only --export ./unideploy-scanners-offline.tar.gz（或以 INCLUDE_SCANNER_IMAGES=true 重跑 offline-bundle）。"
  fi
}

cmd_install_buildkitd() {
  command -v kubectl >/dev/null 2>&1 || die "install-buildkitd 需要本机安装 kubectl"
  if [ -f "$CONFIG_FILE" ]; then
    K8S_CONTEXT="$(yaml_get k8s.context "")"
    K8S_STORAGE_CLASS="$(yaml_get k8s.storage_class "")"
  else
    K8S_CONTEXT=""
    K8S_STORAGE_CLASS=""
  fi
  log_info "在 unideploy-builds 命名空间部署可选常驻 buildkitd 守护池（50Gi 缓存 PVC）..."
  kubectl_cmd apply -f "${SCRIPT_DIR}/k8s/native-builder-rbac.yaml"

  if kubectl_cmd -n unideploy-builds get resourcequota unideploy-builds-quota >/dev/null 2>&1; then
    log_info "检测到 ResourceQuota/unideploy-builds-quota，自动将 persistentvolumeclaims 配额调整为 2..."
    kubectl_cmd -n unideploy-builds patch resourcequota unideploy-builds-quota \
      --type=merge -p '{"spec":{"hard":{"persistentvolumeclaims":"2"}}}'
  fi

  local bkdir="${RENDER_DIR}/buildkitd"
  rm -rf "$bkdir"
  mkdir -p "$bkdir"
  cp "${SCRIPT_DIR}/k8s/buildkitd-daemon.yaml" "$bkdir/"
  {
    cat <<'EOF'
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization

resources:
  - buildkitd-daemon.yaml
EOF
    if [ -n "$K8S_STORAGE_CLASS" ]; then
      cat <<EOF

patches:
  - target:
      kind: StatefulSet
      name: buildkitd
    patch: |-
      - op: add
        path: /spec/volumeClaimTemplates/0/spec/storageClassName
        value: ${K8S_STORAGE_CLASS}
EOF
    fi
  } > "${bkdir}/kustomization.yaml"

  kubectl_cmd apply -k "$bkdir"
  kubectl_cmd -n unideploy-builds rollout status statefulset/buildkitd --timeout=180s
  log_ok "buildkitd 守护池已就绪；请在 unideploy.yaml 中设置 buildkit.mode=daemon 及 buildkit.daemon_addr=tcp://buildkitd.unideploy-builds.svc.cluster.local:1234"
}

# ---- CLI 入口解析 ----
while [ $# -gt 0 ]; do
  case "$1" in
    --config)
      [ $# -ge 2 ] || die "--config 需要指定文件路径"
      CONFIG_FILE="$2"
      shift 2
      ;;
    -h|--help|help)
      usage
      exit 0
      ;;
    *)
      break
      ;;
  esac
done

SUBCMD="${1:-}"
[ -n "$SUBCMD" ] || { usage; exit 1; }
shift

parse_deploy_flags() {
  RENDER_ONLY="false"
  FORCE_BUILD="false"
  while [ $# -gt 0 ]; do
    case "$1" in
      --render-only) RENDER_ONLY="true"; shift ;;
      --build)       FORCE_BUILD="true"; shift ;;
      *) die "${SUBCMD} 未知选项: $1（仅支持 --render-only / --build）" ;;
    esac
  done
}

case "$SUBCMD" in
  preflight)
    cmd_preflight "$@"
    ;;
  install)
    parse_deploy_flags "$@"
    deploy_apply "false" "$RENDER_ONLY" "$FORCE_BUILD"
    ;;
  upgrade)
    parse_deploy_flags "$@"
    deploy_apply "true" "$RENDER_ONLY" "$FORCE_BUILD"
    ;;
  status)
    cmd_status "$@"
    ;;
  logs)
    cmd_logs "$@"
    ;;
  stop)
    cmd_stop "$@"
    ;;
  restart)
    cmd_restart "$@"
    ;;
  uninstall)
    cmd_uninstall "$@"
    ;;
  backup)
    cmd_backup "$@"
    ;;
  restore)
    cmd_restore "$@"
    ;;
  offline-bundle)
    cmd_offline_bundle "$@"
    ;;
  install-buildkitd)
    cmd_install_buildkitd "$@"
    ;;
  *)
    log_err "未知子命令: ${SUBCMD}"
    usage
    exit 1
    ;;
esac
