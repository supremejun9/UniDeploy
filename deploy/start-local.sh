#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
mode="${1:-start}"
case "$mode" in
  start|rebuild) ;;
  *) echo "用法：$0 [start|rebuild]"; exit 1 ;;
esac

docker_bin=""
for candidate in "$HOME/Applications/Docker.app/Contents/Resources/bin/docker" /Applications/Docker.app/Contents/Resources/bin/docker; do
  if [ -x "$candidate" ]; then docker_bin="$candidate"; break; fi
done
if [ -z "$docker_bin" ]; then docker_bin="$(command -v docker || true)"; fi
if [ -z "$docker_bin" ]; then echo "未找到 Docker Desktop，请先安装。"; exit 1; fi
export PATH="$(dirname "$docker_bin"):$PATH"
if [ ! -f .env ]; then echo "缺少 UniDeploy/deploy/.env，请先完成本地环境配置。"; exit 1; fi

# 数据库 TLS（D20）：compose 中 postgres 以 ssl=on + hostssl 启动，依赖以下证书文件。
# 不存在时自动生成本地开发证书（与生产同构；CN/SAN 必须是 compose 服务名 postgres，
# verify-full 靠它校验主机名）。证书/私钥本地生成，不入库。
tls_dir="$(pwd)/data/postgres-tls"
if [ ! -f "$tls_dir/server.crt" ] || [ ! -f "$tls_dir/server.key" ]; then
  echo "生成数据库 TLS 证书（$tls_dir）……"
  mkdir -p "$tls_dir"
  openssl req -new -x509 -days 3650 -nodes -subj "/CN=postgres" \
    -addext "subjectAltName=DNS:postgres" \
    -keyout "$tls_dir/server.key" -out "$tls_dir/server.crt" >/dev/null 2>&1
  chmod 600 "$tls_dir/server.key"
fi

# compose 对 DB_PASSWORD/REDIS_PASSWORD/METRICS_TOKEN/S3_ACCESS_KEY/S3_SECRET_KEY/
# GRAFANA_ADMIN_PASSWORD 用 ${VAR:?} 拒绝缺省或空值（P1-5.7 模式）：
# 本地 .env 缺失时为 S3 生成强随机凭据（避免 unideploy/change-me 被 APP_MODE=release 拒启）
if ! grep -qE '^S3_ACCESS_KEY=.' .env; then
  s3_ak="ud-ak-$(openssl rand -hex 12)"
  echo "本地 .env 缺少 S3_ACCESS_KEY，已自动生成随机强凭据并写入 .env"
  printf 'S3_ACCESS_KEY=%s\n' "$s3_ak" >> .env
fi
if ! grep -qE '^S3_SECRET_KEY=.' .env; then
  s3_sk="ud-sk-$(openssl rand -hex 20)"
  echo "本地 .env 缺少 S3_SECRET_KEY，已自动生成随机强凭据并写入 .env"
  printf 'S3_SECRET_KEY=%s\n' "$s3_sk" >> .env
fi
if ! grep -qE '^GRAFANA_ADMIN_PASSWORD=.' .env; then
  echo "本地 .env 缺少 GRAFANA_ADMIN_PASSWORD，已补充开发默认值（生产请配置强值）"
  printf 'GRAFANA_ADMIN_PASSWORD=%s\n' "unideploy-grafana-dev" >> .env
fi

if ! "$docker_bin" info >/dev/null 2>&1; then
  echo "正在启动 Docker Desktop，请稍候……"
  if [ -d "$HOME/Applications/Docker.app" ]; then
    open -a "$HOME/Applications/Docker.app"
  else
    open -a Docker
  fi
  for ((attempt=0; attempt<90; attempt++)); do
    if "$docker_bin" info >/dev/null 2>&1; then break; fi
    sleep 2
  done
  if ! "$docker_bin" info >/dev/null 2>&1; then
    echo "Docker 尚未就绪，请检查 Docker Desktop 后重新双击。"; exit 1
  fi
fi

export COMPOSE_PROFILES="${COMPOSE_PROFILES:-builtin-postgres,builtin-redis,builtin-s3}"
compose=("$docker_bin" compose -p unideploy-original -f docker-compose.yml -f compose.local.yml)
if [ -f ./builder-kubeconfig.local ] && "$docker_bin" network inspect unideploy-mgmt >/dev/null 2>&1; then
  compose+=(-f compose.dev.override.yml)
fi
if [ "$mode" = rebuild ]; then
  echo "正在从 UniDeploy 当前本地代码构建，首次填充编译缓存可能需要几分钟……"
  # 本地 Docker 内存有限，依次构建避免 Go 与 Node 同时争用内存。
  # BuildKit 的 Go/npm 缓存会跨源码修改保留，后续更新复用依赖和编译结果。
  export DOCKER_BUILDKIT=1
  echo "[1/2] 构建后端……"
  task_build_started=$SECONDS
  "${compose[@]}" build unideploy-backend
  echo "后端构建完成，耗时 $((SECONDS - task_build_started)) 秒。"
  echo "[2/2] 构建前端……"
  task_build_started=$SECONDS
  "${compose[@]}" build unideploy-frontend
  echo "前端构建完成，耗时 $((SECONDS - task_build_started)) 秒。"
else
  tag="${UNIDEPLOY_IMAGE_TAG:-}"
  if [ -z "$tag" ]; then
    tag="$(grep -E '^UNIDEPLOY_IMAGE_TAG=' .env | tail -n 1 | cut -d= -f2- | tr -d '[:space:]"'"'" || true)"
  fi
  tag="${tag:-local}"
  for image in "unideploy/backend:$tag" "unideploy/frontend:$tag"; do
    if ! "$docker_bin" image inspect "$image" >/dev/null 2>&1; then
      echo "缺少 $image，请双击“更新代码并启动.command”完成首次构建。"; exit 1
    fi
  done
fi

read_env_port() {
  local key="$1" fallback="$2" val=""
  val="$(grep -E "^${key}=" .env 2>/dev/null | tail -n 1 | cut -d= -f2- | tr -d '[:space:]"'"'" || true)"
  printf '%s' "${val:-$fallback}"
}
backend_port="${BACKEND_PORT:-$(read_env_port BACKEND_PORT 8080)}"
frontend_port="${FRONTEND_PORT:-$(read_env_port FRONTEND_PORT 80)}"
frontend_url="http://localhost"
if [ "$frontend_port" != "80" ]; then
  frontend_url="http://localhost:${frontend_port}"
fi

echo "正在启动本地发布平台……"
"${compose[@]}" up -d --no-build postgres redis minio unideploy-backend unideploy-frontend
echo "正在检查页面资源与数据库连接……"
frontend_error=""
for ((attempt=0; attempt<60; attempt++)); do
  if curl --noproxy '*' -fsS --max-time 2 "http://localhost:${backend_port}/readyz" >/dev/null 2>&1 &&
     frontend_error="$(FRONTEND_PORT="$frontend_port" bash ./check-frontend.sh "$frontend_url" 2>&1)"; then
    echo "启动成功：${frontend_url}"
    # 避免浏览器首次修复前留下的旧 HTML 缓存，后续响应使用 no-store。
    if [ "${UNIDEPLOY_NO_BROWSER:-0}" != 1 ]; then open "${frontend_url}/?startup=$(date +%s)"; fi
    exit 0
  fi
  sleep 2
done
echo "服务未能在等待时间内就绪。容器状态如下："
[ -z "$frontend_error" ] || echo "$frontend_error"
"${compose[@]}" ps
echo "可使用相同 Compose 配置执行 logs --tail=80 查看错误。"
exit 1
