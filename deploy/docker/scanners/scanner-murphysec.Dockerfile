# UniDeploy MurphySec（墨菲安全）SCA 组件依赖扫描镜像
ARG MURPHY_BASE=zh-harbor.dev.bitv-ex.com/base/murphysec:1.0
ARG RUNTIME_BASE=ubuntu:24.04
FROM ${MURPHY_BASE} AS murphy_src
FROM ${RUNTIME_BASE}
USER root
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git tar gzip \
    && rm -rf /var/lib/apt/lists/*
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY murphysec /usr/bin/murphysec
RUN chmod +x /opt/unideploy-tools/ud-transfer /usr/bin/murphysec
WORKDIR /workspace
