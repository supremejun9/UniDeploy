#!/usr/bin/env bash
# ==============================================================================
# UniDeploy v2.0 一键部署与生命周期运维工具（单机 Docker Compose / K8s 双形态）
#
# 标准子命令：
#   ./deploy/unideployctl.sh preflight                   # 环境、端口、磁盘与外部中间件预检
#   ./deploy/unideployctl.sh install [--render-only]     # 首次生成机密种子并一键部署
#   ./deploy/unideployctl.sh upgrade [--render-only]     # 只读保留 .unideploy.secrets 平滑升级
#   ./deploy/unideployctl.sh backup  [bundle.tar.gz]     # 数据库 + .unideploy.secrets 捆绑备份
#   ./deploy/unideployctl.sh restore <bundle.tar.gz> --yes # 校验并原子恢复密钥种子与数据库
#   ./deploy/unideployctl.sh offline-bundle [out.tar.gz | --load in.tar.gz] # 离线镜像导出/导入
# ==============================================================================
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
CONFIG_FILE="${UNIDEPLOY_CONFIG:-${SCRIPT_DIR}/unideploy.yaml}"
SECRETS_FILE="${UNIDEPLOY_SECRETS:-${SCRIPT_DIR}/.unideploy.secrets}"
RENDER_DIR="${SCRIPT_DIR}/.rendered"
ENV_FILE="${SCRIPT_DIR}/.env"
TLS_DIR="${SCRIPT_DIR}/data/postgres-tls"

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
  preflight                         检查依赖工具、磁盘容量、端口占用、配置合法性及外置中间件连通性
  install [--render-only]           首次生成 deploy/.unideploy.secrets 机密种子并一键安装（幂等）
  upgrade [--render-only]           严格只读复用 deploy/.unideploy.secrets 重渲染并平滑滚动升级
  backup [output-bundle.tar.gz]     将 PostgreSQL 数据与 .unideploy.secrets 加密种子捆绑打包备份
  restore <bundle.tar.gz> --yes     从捆绑备份包校验并恢复 .unideploy.secrets 与 PostgreSQL 数据
  offline-bundle [images.tar.gz]    按当前配置打包离线镜像归档（或 --load <images.tar.gz> 导入）
  install-buildkitd                 可选：在 unideploy-builds 命名空间部署常驻 buildkitd 守护池（50Gi 缓存 PVC）

快速上手:
  cp deploy/unideploy.yaml.example deploy/unideploy.yaml
  ./deploy/unideployctl.sh install
EOF
}

# ---- 纯 POSIX awk 零依赖两级 YAML 读取器（免装 python3-yaml / yq）----
yaml_get() {
  local query="$1"
  local def="${2:-}"
  if [ ! -f "$CONFIG_FILE" ]; then
    printf '%s' "$def"
    return 0
  fi
  local val
  val="$(awk -v q="$query" '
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
          if (q == key) { print unquote(rest); found = 1; exit }
        }
        next
      }
      if (section != "" && line ~ /^[ \t]+[A-Za-z0-9_-]+[ \t]*:/) {
        colon = index(line, ":")
        key = trim(substr(line, 1, colon - 1))
        rest = strip_comment(substr(line, colon + 1))
        if (q == (section "." key)) { print unquote(rest); found = 1; exit }
      }
    }
  ' "$CONFIG_FILE")"
  if [ -n "$val" ]; then
    printf '%s' "$val"
  else
    printf '%s' "$def"
  fi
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

  EXTERNAL_URL="$(yaml_get platform.external_url "http://127.0.0.1")"
  IMAGE_TAG="$(yaml_get platform.image_tag "local")"
  BACKEND_IMAGE="$(yaml_get platform.backend_image "unideploy/backend")"
  FRONTEND_IMAGE="$(yaml_get platform.frontend_image "unideploy/frontend")"
  FRONTEND_PORT="$(yaml_get platform.frontend_port "80")"
  BACKEND_PORT="$(yaml_get platform.backend_port "8080")"
  ADMIN_USERNAME="$(yaml_get platform.admin_username "admin")"
  REGISTRY_ALLOW_PRIVATE="$(bool_str "$(yaml_get platform.registry_allow_private_endpoints true)")"
  TRUSTED_PROXIES="$(yaml_get platform.trusted_proxies "")"
  OUTBOUND_WEBHOOK_ALLOWLIST="$(yaml_get platform.outbound_webhook_allowlist "")"

  K8S_CONTEXT="$(yaml_get k8s.context "")"
  K8S_NAMESPACE="$(yaml_get k8s.namespace "unideploy")"
  K8S_INGRESS_HOST="$(yaml_get k8s.ingress_host "unideploy.example.com")"
  K8S_INGRESS_CLASS="$(yaml_get k8s.ingress_class "nginx")"
  K8S_TLS_SECRET="$(yaml_get k8s.tls_secret_name "unideploy-tls")"
  K8S_STORAGE_CLASS="$(yaml_get k8s.storage_class "")"
  K8S_BACKEND_REPLICAS="$(yaml_get k8s.backend_replicas "2")"
  K8S_FRONTEND_REPLICAS="$(yaml_get k8s.frontend_replicas "2")"
  K8S_DEPLOY_NATIVE_BUILDER="$(bool_str "$(yaml_get k8s.deploy_native_builder true)")"

  BUILD_NAMESPACE="$(yaml_get build.namespace "unideploy-builds")"
  BUILDKIT_IMAGE="$(yaml_get build.buildkit_image "moby/buildkit:buildx-stable-1-rootless")"
  GIT_CLONE_IMAGE="$(yaml_get build.git_clone_image "alpine/git:latest")"
  ALPINE_IMAGE="$(yaml_get build.alpine_image "alpine:3.20")"
  BUILD_PROFILE="$(yaml_get build.default_profile "medium")"
  BUILD_CACHE_ENABLED="$(bool_str "$(yaml_get build.cache_enabled true)")"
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
    cat > "$SECRETS_FILE" <<EOF
# UniDeploy 机密种子文件（首次安装自动生成，严禁删除或提交 Git！）
# 注意：SECRET_ENCRYPT_KEY 用于解密数据库中的 Kubeconfig / GitLab PAT / 镜像仓密码，请与数据库同步备份。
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

  if [ "$K8S_NAMESPACE" = "unideploy-builds" ] || [ "$K8S_NAMESPACE" = "unideploy-system" ]; then
    die "k8s.namespace 严禁与构建隔离命名空间 unideploy-builds 或目标集群 RBAC 命名空间 unideploy-system 共用"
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

kubectl_cmd() {
  if [ -n "$K8S_CONTEXT" ]; then
    kubectl --context "$K8S_CONTEXT" "$@"
  else
    kubectl "$@"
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
  umask 077
  cat > "$ENV_FILE" <<EOF
# 由 unideployctl.sh 根据 deploy/unideploy.yaml 与 deploy/.unideploy.secrets 自动渲染（请勿手工编辑）
COMPOSE_PROFILES=${profiles}
APP_MODE=release
UNIDEPLOY_IMAGE_TAG=${IMAGE_TAG}
BACKEND_IMAGE=${BACKEND_IMAGE}
FRONTEND_IMAGE=${FRONTEND_IMAGE}
FRONTEND_PORT=${FRONTEND_PORT}
BACKEND_PORT=${BACKEND_PORT}
FRONTEND_URL=${EXTERNAL_URL}
CORS_ORIGINS=${EXTERNAL_URL}
TRUSTED_PROXIES=${TRUSTED_PROXIES}
OUTBOUND_WEBHOOK_ALLOWLIST=${OUTBOUND_WEBHOOK_ALLOWLIST}
REGISTRY_ALLOW_PRIVATE_ENDPOINTS=${REGISTRY_ALLOW_PRIVATE}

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
  chmod 600 "$ENV_FILE"
  log_ok "已渲染 Compose 环境配置 -> ${ENV_FILE} (profiles: ${profiles:-none-all-external})"
}

indent_pem() {
  sed 's/^/    /' "$1"
}

render_k8s_overlay() {
  local kdir="${RENDER_DIR}/k8s"
  rm -rf "$kdir"
  umask 077
  mkdir -p "$kdir"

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

  cat > "${kdir}/secrets-patch.yaml" <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: unideploy-secrets
type: Opaque
stringData:
  DB_PASSWORD: "${EFF_DB_PASSWORD}"
  DB_EXTERNAL: "${PG_EXTERNAL}"
  DB_ALLOW_INSECURE_SSL: "${PG_ALLOW_INSECURE}"
  REDIS_PASSWORD: "${EFF_REDIS_PASSWORD}"
  REDIS_USERNAME: "${REDIS_USERNAME}"
  REDIS_TLS_ENABLED: "${REDIS_TLS}"
  JWT_SECRET: "${JWT_SECRET}"
  SECRET_ENCRYPT_KEY: "${SECRET_ENCRYPT_KEY}"
  METRICS_TOKEN: "${METRICS_TOKEN}"
  INIT_ADMIN_PASSWORD: "${INIT_ADMIN_PASSWORD}"
  GRAFANA_ADMIN_PASSWORD: "${BUILTIN_GRAFANA_PASSWORD}"
  FRONTEND_URL: "${EXTERNAL_URL}"
  CORS_ORIGINS: "${EXTERNAL_URL}"
  TRUSTED_PROXIES: "${TRUSTED_PROXIES}"
  OUTBOUND_WEBHOOK_ALLOWLIST: "${OUTBOUND_WEBHOOK_ALLOWLIST}"
  REGISTRY_ALLOW_PRIVATE_ENDPOINTS: "${REGISTRY_ALLOW_PRIVATE}"
  S3_EXTERNAL: "${S3_EXTERNAL}"
  S3_SKIP_MAKE_BUCKET: "${S3_SKIP_MAKE_BUCKET}"
  S3_ENDPOINT: "${EFF_S3_ENDPOINT}"
  S3_PRESIGN_ENDPOINT: "${EFF_S3_PRESIGN}"
  S3_REGION: "${S3_REGION}"
  S3_BUCKET_LOOKUP: "${S3_BUCKET_LOOKUP}"
  S3_SECURE: "${S3_SECURE}"
  S3_ACCESS_KEY: "${EFF_S3_AK}"
  S3_SECRET_KEY: "${EFF_S3_SK}"
  S3_BUCKET_WORKSPACE: "${S3_BUCKET_WORKSPACE}"
  S3_BUCKET_ARTIFACTS: "${S3_BUCKET_ARTIFACTS}"
  S3_BUCKET: "${S3_BUCKET_BACKUP}"
  AWS_ACCESS_KEY_ID: "${aws_ak}"
  AWS_SECRET_ACCESS_KEY: "${aws_sk}"
  BUILD_NAMESPACE: "${BUILD_NAMESPACE}"
  BUILDKIT_IMAGE: "${BUILDKIT_IMAGE}"
  GIT_CLONE_IMAGE: "${GIT_CLONE_IMAGE}"
  ALPINE_IMAGE: "${ALPINE_IMAGE}"
  BUILD_RESOURCE_PROFILE: "${BUILD_PROFILE}"
  BUILD_CACHE_ENABLED: "${BUILD_CACHE_ENABLED}"
  BUILDKIT_MODE: "${BUILDKIT_MODE}"
  BUILDKIT_DAEMON_ADDR: "${BUILDKIT_DAEMON_ADDR}"
EOF
  if [ "$PG_EXTERNAL" = "false" ]; then
    cat >> "${kdir}/secrets-patch.yaml" <<EOF
  POSTGRES_SSL_CERT: |
${pg_cert}
  POSTGRES_SSL_KEY: |
${pg_key}
EOF
  fi

  {
    cat <<EOF
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization

namespace: ${K8S_NAMESPACE}

resources:
  - ../../k8s
EOF
    if [ "$PG_EXTERNAL" = "false" ] || [ "$REDIS_EXTERNAL" = "false" ] || [ "$S3_EXTERNAL" = "false" ] || [ "$MON_EXTERNAL" = "false" ]; then
      echo ""
      echo "components:"
      [ "$PG_EXTERNAL" = "false" ]    && echo "  - ../../components/postgres"
      [ "$REDIS_EXTERNAL" = "false" ] && echo "  - ../../components/redis"
      [ "$S3_EXTERNAL" = "false" ]    && echo "  - ../../components/minio"
      [ "$MON_EXTERNAL" = "false" ]   && echo "  - ../../components/monitoring"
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

  chmod 600 "${kdir}/secrets-patch.yaml" "${kdir}/kustomization.yaml"
  if command -v kubectl >/dev/null 2>&1; then
    kubectl kustomize "$kdir" >/dev/null
    log_ok "已渲染并通过 Kustomize 预校验 -> ${kdir}"
  else
    log_ok "已渲染 K8s Kustomize overlay -> ${kdir}"
  fi
}

deploy_apply() {
  local readonly_secrets="$1"
  local render_only="$2"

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
    (
      cd "$SCRIPT_DIR"
      if [ "$S3_EXTERNAL" = "false" ] && ! docker image inspect "unideploy/minio:RELEASE.2025-04-22T22-12-26Z" >/dev/null 2>&1; then
        log_info "制备内置 MinIO 与基础执行器镜像..."
        bash ./prepare-images.sh
      fi
      if [ "$IMAGE_TAG" = "local" ]; then
        log_info "现场构建前后端镜像 (tag=local)..."
        DOCKER_BUILDKIT=1 docker compose --env-file "$ENV_FILE" -f docker-compose.yml build unideploy-backend unideploy-frontend
      fi
      log_info "启动 UniDeploy Compose 服务栈..."
      docker compose --env-file "$ENV_FILE" -f docker-compose.yml up -d
    )
    log_info "等待后端 /readyz 就绪..."
    for _ in $(seq 1 45); do
      if curl --noproxy '*' -fsS --max-time 2 "http://127.0.0.1:${BACKEND_PORT}/readyz" >/dev/null 2>&1; then
        log_ok "UniDeploy 已就绪: ${EXTERNAL_URL}（初始管理员 ${ADMIN_USERNAME} 口令见 ${SECRETS_FILE}）"
        return 0
      fi
      sleep 2
    done
    die "后端未在预期时间内通过 /readyz 探活，请执行 'cd deploy && docker compose logs unideploy-backend' 排查"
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
      log_info "独立下发 unideploy-builds 原生构建隔离空间与配额围栏..."
      kubectl_cmd apply -f "${SCRIPT_DIR}/k8s/native-builder-rbac.yaml"
      kubectl_cmd apply -f "${SCRIPT_DIR}/k8s/native-builder.yaml"
      kubectl_cmd apply -f "${SCRIPT_DIR}/k8s/native-builder-netpol.yaml"
    fi
    kubectl_cmd -n "$K8S_NAMESPACE" rollout status deployment/unideploy-backend --timeout=180s
    kubectl_cmd -n "$K8S_NAMESPACE" rollout status deployment/unideploy-frontend --timeout=180s
    log_ok "UniDeploy K8s 部署完成 (namespace=${K8S_NAMESPACE}, host=${K8S_INGRESS_HOST})"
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
    (cd "$SCRIPT_DIR" && docker compose --env-file "$ENV_FILE" -f docker-compose.yml exec -T postgres \
      pg_dump -U "$PG_USER" -d "$PG_DB" --format=custom) > "${work}/database.dump"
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

  log_info "正在恢复 PostgreSQL 数据库..."
  if [ "$MODE" = "compose" ] && [ "$PG_EXTERNAL" = "false" ]; then
    (cd "$SCRIPT_DIR" && docker compose --env-file "$ENV_FILE" -f docker-compose.yml exec -T postgres \
      pg_restore -U "$PG_USER" -d "$PG_DB" --clean --if-exists --no-owner) < "${work}/database.dump"
  elif [ "$MODE" = "k8s" ] && [ "$PG_EXTERNAL" = "false" ]; then
    kubectl_cmd -n "$K8S_NAMESPACE" exec -i unideploy-postgres-0 -- \
      pg_restore -U "$PG_USER" -d "$PG_DB" --clean --if-exists --no-owner < "${work}/database.dump"
  else
    command -v pg_restore >/dev/null 2>&1 || die "外置数据库恢复需要本机安装 pg_restore 客户端"
    PGPASSWORD="$EFF_DB_PASSWORD" PGSSLMODE="$EFF_DB_SSLMODE" \
      pg_restore -h "$EFF_DB_HOST" -p "$PG_PORT" -U "$PG_USER" -d "$PG_DB" --clean --if-exists --no-owner "${work}/database.dump"
  fi
  log_ok "数据库与 .unideploy.secrets 加密种子恢复完成，请执行 './deploy/unideployctl.sh upgrade' 重启应用使种子生效"
}

cmd_offline_bundle() {
  command -v docker >/dev/null 2>&1 || die "offline-bundle 需要本机安装 docker"
  if [ "${1:-}" = "--load" ]; then
    local archive="${2:-}"
    [ -n "$archive" ] && [ -f "$archive" ] || die "用法: ./deploy/unideployctl.sh offline-bundle --load <images.tar.gz>"
    log_info "正在导入离线镜像包: ${archive}"
    gzip -dc "$archive" | docker load
    log_ok "离线镜像包导入完成"
    return 0
  fi

  load_config
  local out_archive="${1:-${REPO_ROOT}/unideploy-offline-images.tar.gz}"
  local images=(
    "${BACKEND_IMAGE}:${IMAGE_TAG}"
    "${FRONTEND_IMAGE}:${IMAGE_TAG}"
    "${BUILDKIT_IMAGE}"
    "${GIT_CLONE_IMAGE}"
    "${ALPINE_IMAGE}"
  )
  [ "$PG_EXTERNAL" = "false" ]    && images+=("postgres:15" "rclone/rclone:1.76.0")
  [ "$REDIS_EXTERNAL" = "false" ] && images+=("redis:7-alpine")
  [ "$S3_EXTERNAL" = "false" ]    && images+=("unideploy/minio:RELEASE.2025-04-22T22-12-26Z")
  if [ "$MON_EXTERNAL" = "false" ]; then
    images+=(
      "prom/prometheus:v3.14.0"
      "prom/alertmanager:v0.34.1"
      "grafana/grafana:13.3.0"
    )
  fi

  for img in "${images[@]}"; do
    if ! docker image inspect "$img" >/dev/null 2>&1; then
      log_info "本地未缓存镜像 ${img}，尝试拉取..."
      docker pull "$img"
    fi
  done

  log_info "正在打包 ${#images[@]} 个镜像 -> ${out_archive}"
  docker save "${images[@]}" | gzip > "$out_archive"
  log_ok "离线镜像归档已生成: ${out_archive}"
}

cmd_install_buildkitd() {
  command -v kubectl >/dev/null 2>&1 || die "install-buildkitd 需要本机安装 kubectl"
  if [ -f "$CONFIG_FILE" ]; then
    K8S_CONTEXT="$(yaml_get k8s.context "")"
  else
    K8S_CONTEXT=""
  fi
  log_info "在 unideploy-builds 命名空间部署可选常驻 buildkitd 守护池（50Gi 缓存 PVC）..."
  kubectl_cmd apply -f "${SCRIPT_DIR}/k8s/native-builder-rbac.yaml"
  kubectl_cmd apply -f "${SCRIPT_DIR}/k8s/buildkitd-daemon.yaml"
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

RENDER_ONLY="false"
if [ "${1:-}" = "--render-only" ]; then
  RENDER_ONLY="true"
  shift
fi

case "$SUBCMD" in
  preflight)
    cmd_preflight "$@"
    ;;
  install)
    deploy_apply "false" "$RENDER_ONLY"
    ;;
  upgrade)
    deploy_apply "true" "$RENDER_ONLY"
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
