# UniDeploy MurphySec（墨菲安全）SCA 组件依赖扫描镜像
# 跨环境便携配方：默认基于官方 ubuntu:24.04，内网环境可通过 --build-arg RUNTIME_BASE=... 覆盖
ARG RUNTIME_BASE=ubuntu:24.04
FROM ${RUNTIME_BASE}
# apt 源镜像（内网或海外构建可通过 --build-arg APT_MIRROR=... 覆盖，传空值保持默认源）
ARG APT_MIRROR=mirrors.aliyun.com
USER root
RUN if [ -n "${APT_MIRROR}" ]; then \
      for f in /etc/apt/sources.list /etc/apt/sources.list.d/ubuntu.sources /etc/apt/sources.list.d/debian.sources; do \
        if [ -f "$f" ]; then \
          sed -i -E "s#(archive|security|ports)\.ubuntu\.com|deb\.debian\.org|security\.debian\.org#${APT_MIRROR}#g" "$f"; \
        fi; \
      done; \
    fi \
    && apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git tar gzip \
    && rm -rf /var/lib/apt/lists/*
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY murphysec /usr/bin/murphysec
RUN chmod +x /opt/unideploy-tools/ud-transfer /usr/bin/murphysec \
    && groupadd -g 10001 scanner 2>/dev/null || true \
    && useradd -u 10001 -g 10001 -m -d /home/scanner -s /bin/bash scanner 2>/dev/null || true \
    && mkdir -p /workspace /home/scanner \
    && chown -R 10001:10001 /workspace /home/scanner
ENV HOME=/home/scanner
WORKDIR /workspace
USER 10001:10001
