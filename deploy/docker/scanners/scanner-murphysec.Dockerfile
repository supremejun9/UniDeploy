# UniDeploy MurphySec（墨菲安全）SCA 组件依赖扫描镜像
# 跨环境便携配方：默认基于官方 ubuntu:24.04，内网环境可通过 --build-arg RUNTIME_BASE=... 覆盖
ARG RUNTIME_BASE=ubuntu:24.04
FROM ${RUNTIME_BASE}
USER root
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git tar gzip \
    && rm -rf /var/lib/apt/lists/*
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY murphysec /usr/bin/murphysec
RUN chmod +x /opt/unideploy-tools/ud-transfer /usr/bin/murphysec
WORKDIR /workspace
