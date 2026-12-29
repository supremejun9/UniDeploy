#!/usr/bin/env bash
# 镜像制备：compose/k8s 引用的私有 tag 镜像在目标机本地制备，任何新机器跑一遍即就绪。
# 用法：bash prepare-images.sh           （直连失败自动回退 docker.1ms.run）
#       MIRROR_PREFIX=docker.1ms.run bash prepare-images.sh   （强制走指定镜像源）
# 说明：
#   - unideploy/* 私有名被 compose 与 deploy/k8s 双形态引用，刻意不改名；
#     本脚本保证任何机器都能从官方源制备出同名镜像（minio / git-curl / alpine-ssh / alertgw）
#   - postgres/redis/prometheus/alertmanager/grafana 等官方版本化 tag 镜像由 compose
#     或 unideployctl.sh offline-bundle 按锁定版本号拉取/打包
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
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
  return 1
}

# 1) 私有 minio（compose 与 deploy/k8s/minio.yaml 引用）
# 上游已下架（Docker Hub/quay/各镜像源均无 manifest），所有源拉取失败时
# 回退源码重建：clone 锁定 tag → go 交叉编译 → 基于 alpine/git 打镜像
# （配方与留存镜像 docker history 一致，要求构建机有 Go >= 1.23）
build_minio_from_source() {
  local tag="$1" arch
  case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) echo "[error] 未知架构 $(uname -m)，无法源码重建 minio" >&2; return 1 ;;
  esac
  if ! command -v go >/dev/null 2>&1; then
    echo "[error] 本机无 Go 工具链，无法源码重建 minio。请安装 Go >= 1.23 后重跑，" >&2
    echo "        或在联网机器上 docker save 留存镜像后传输（见 docs/DEPLOYMENT.md §2.1）。" >&2
    return 1
  fi
  echo "[info] 源码重建 minio $tag (linux/$arch)……"
  local tmp; tmp="$(mktemp -d)"
  git clone --depth 1 --branch "$tag" https://github.com/minio/minio "$tmp/src"
  (cd "$tmp/src" && GOOS=linux GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X github.com/minio/minio/cmd.Version=$tag" -o "$tmp/minio" .)
  get_image "alpine/git"
  cp "$tmp/minio" "$tmp/build/minio" 2>/dev/null || { mkdir -p "$tmp/build"; cp "$tmp/minio" "$tmp/build/minio"; }
  cat > "$tmp/build/Dockerfile" <<'EOF'
FROM alpine/git
COPY minio /usr/bin/minio
RUN chmod +x /usr/bin/minio \
    && adduser -D -u 1000 minio \
    && mkdir -p /data && chown -R minio:minio /data
USER minio
EXPOSE 9000 9001
ENTRYPOINT ["/usr/bin/minio"]
CMD ["server", "/data"]
EOF
  docker build --platform "linux/$arch" -t "unideploy/minio:$tag" "$tmp/build"
  rm -rf "$tmp"
  echo "[ok] 源码重建: unideploy/minio:$tag"
}

if docker image inspect "unideploy/minio:RELEASE.2025-04-22T22-12-26Z" >/dev/null 2>&1; then
  echo "[ok] 已存在: unideploy/minio:RELEASE.2025-04-22T22-12-26Z"
else
  MINIO_IMAGE="minio/minio:RELEASE.2025-04-22T22-12-26Z"
  if get_image "$MINIO_IMAGE"; then
    docker tag "$MINIO_IMAGE" "unideploy/minio:RELEASE.2025-04-22T22-12-26Z"
    echo "[ok] retag -> unideploy/minio:RELEASE.2025-04-22T22-12-26Z"
  else
    build_minio_from_source "RELEASE.2025-04-22T22-12-26Z"
  fi
fi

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

# 3) alpine-ssh 执行器镜像（SSH 部署与主机探测任务需要：openssh-client + sshpass）
if docker image inspect "unideploy/alpine-ssh:v1" >/dev/null 2>&1; then
  echo "[ok] 已存在: unideploy/alpine-ssh:v1"
else
  get_image "alpine:3.20"
  docker build -t unideploy/alpine-ssh:v1 \
    --build-arg ALPINE_IMAGE="alpine:3.20" \
    -f "${SCRIPT_DIR}/docker/alpine-ssh.Dockerfile" "${SCRIPT_DIR}/docker"
  echo "[ok] 构建: unideploy/alpine-ssh:v1"
fi

# 4) alertgw 告警网关镜像（内置监控栈 Alertmanager -> 企业微信/钉钉/飞书适配层）
if docker image inspect "unideploy/alertgw:local" >/dev/null 2>&1; then
  echo "[ok] 已存在: unideploy/alertgw:local"
else
  get_image "alpine:3.20"
  ALERTGW_GO_IMAGE="${GO_IMAGE:-golang:1.26-alpine}"
  if ! get_image "$ALERTGW_GO_IMAGE"; then
    echo "[info] 回退尝试 golang:1.25-alpine (GOTOOLCHAIN=auto)..."
    ALERTGW_GO_IMAGE="golang:1.25-alpine"
    get_image "$ALERTGW_GO_IMAGE"
  fi
  docker build -t unideploy/alertgw:local \
    --build-arg GO_IMAGE="$ALERTGW_GO_IMAGE" \
    --build-arg ALPINE_IMAGE="alpine:3.20" \
    "${SCRIPT_DIR}/docker/alertgw"
  echo "[ok] 构建: unideploy/alertgw:local"
fi

echo "镜像制备完成（unideploy/minio、git-curl:v1、alpine-ssh:v1、alertgw:local）。"
