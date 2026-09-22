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

compose=("$docker_bin" compose -p unideploy-original -f docker-compose.yml -f compose.local.yml)
if [ "$mode" = rebuild ]; then
  echo "正在从 UniDeploy 当前本地代码构建，首次安装依赖可能需要几分钟……"
  "${compose[@]}" build unideploy-backend unideploy-frontend
else
  for image in unideploy/backend:latest unideploy/frontend:latest; do
    if ! "$docker_bin" image inspect "$image" >/dev/null 2>&1; then
      echo "缺少 $image，请双击“更新代码并启动.command”完成首次构建。"; exit 1
    fi
  done
fi

echo "正在启动本地发布平台……"
"${compose[@]}" up -d --no-build unideploy-backend unideploy-frontend
echo "正在检查页面与数据库连接……"
for ((attempt=0; attempt<60; attempt++)); do
  if curl --noproxy '*' -fsS --max-time 2 http://localhost:8080/readyz >/dev/null 2>&1 &&
     curl --noproxy '*' -fsS --max-time 2 http://localhost/login >/dev/null 2>&1; then
    echo "启动成功：http://localhost"
    if [ "${UNIDEPLOY_NO_BROWSER:-0}" != 1 ]; then open http://localhost; fi
    exit 0
  fi
  sleep 2
done
echo "服务未能在等待时间内就绪。容器状态如下："
"${compose[@]}" ps
echo "可使用相同 Compose 配置执行 logs --tail=80 查看错误。"
exit 1
