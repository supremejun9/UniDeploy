#!/usr/bin/env bash
# 镜像制备：compose/k8s 引用的私有 tag 镜像在目标机本地制备，任何新机器跑一遍即就绪。
# 用法：bash prepare-images.sh           （直连失败自动回退 docker.1ms.run）
#       MIRROR_PREFIX=docker.1ms.run bash prepare-images.sh   （强制走指定镜像源）
# 说明：
#   - unideploy/* 私有名被 compose 与 deploy/k8s 双形态引用，刻意不改名；
#     本脚本保证任何机器都能从官方源制备出同名镜像
#   - postgres/redis 等官方名镜像由 compose 自行拉取，无需制备
#   - grafana/prometheus 为 digest 锁定，若目标机直连 Docker Hub 不通且
#     本脚本制备后 compose 仍拉取失败，需配置 daemon.json registry-mirrors
#     （透传代理保留 manifest digest，与 compose 锁定指纹一致）
set -euo pipefail

MIRROR_PREFIX="${MIRROR_PREFIX:-}"
# 直连失败时的镜像源回退链（按序尝试；MIRROR_PREFIX 设置后只用指定源）
MIRRORS_DEFAULT="dockerproxy.net docker.m.daocloud.io docker.1ms.run docker.1panel.live"

# get_image <官方引用>：确保本地存在该名字镜像
# 顺序：本地已有 → 直连拉取 → 依次尝试回退链镜像源（拉取后 retag 回官方名）
get_image() {
  local official="$1" m src
  if docker image inspect "$official" >/dev/null 2>&1; then
    echo "[ok] 已存在: $official"
    return
  fi
  if docker pull "$official" >/dev/null 2>&1; then
    echo "[ok] 直连拉取: $official"
    return
  fi
  if [ -n "$MIRROR_PREFIX" ]; then
    docker pull "$MIRROR_PREFIX/$official"
    docker tag "$MIRROR_PREFIX/$official" "$official"
    echo "[ok] 经镜像源制备: $official"
    return
  fi
  for m in $MIRRORS_DEFAULT; do
    src="$m/$official"
    if docker pull "$src" >/dev/null 2>&1; then
      docker tag "$src" "$official"
      echo "[ok] 经镜像源 $m 制备: $official"
      return
    fi
    echo "[info] 源不可用: $src"
  done
  echo "[error] 所有源均无法拉取: $official" >&2
  exit 1
}

# 1) 私有 minio（compose 与 deploy/k8s/minio.yaml 引用）
MINIO_IMAGE="minio/minio:RELEASE.2025-04-22T22-12-26Z"
get_image "$MINIO_IMAGE"
docker tag "$MINIO_IMAGE" "unideploy/minio:RELEASE.2025-04-22T22-12-26Z"
echo "[ok] retag -> unideploy/minio:RELEASE.2025-04-22T22-12-26Z"

# 2) git-curl 执行器镜像（git_clone 节点运行时需要：alpine/git + curl + 国内 apk 源）
if docker image inspect "unideploy/git-curl:v1" >/dev/null 2>&1; then
  echo "[ok] 已存在: unideploy/git-curl:v1"
else
  get_image "alpine/git"
  tmp="$(mktemp -d)"
  cat > "$tmp/Dockerfile" <<'EOF'
ARG BASE=alpine/git
FROM ${BASE}
RUN sed -i "s/dl-cdn.alpinelinux.org/mirrors.tuna.tsinghua.edu.cn/g" /etc/apk/repositories && apk add --no-cache curl
EOF
  docker build -t unideploy/git-curl:v1 --build-arg BASE="alpine/git" "$tmp"
  rm -rf "$tmp"
  echo "[ok] 构建: unideploy/git-curl:v1"
fi

echo "镜像制备完成。backend/frontend 由 docker compose up -d --build 现场构建。"
