# UniDeploy CodeQL 深度安全分析 + MonkeyCode AI 审计上报一体化镜像
# 跨环境便携配方：默认基于官方 maven:3.9-eclipse-temurin-17，内网可传 --build-arg BASE_IMAGE=... 覆盖
ARG BASE_IMAGE=maven:3.9-eclipse-temurin-17
FROM ${BASE_IMAGE}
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
      ca-certificates curl git python3 python3-requests tar gzip \
    && rm -rf /var/lib/apt/lists/*
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY codeql /opt/codeql
COPY codeqlrules /opt/codeqlrules
COPY monkeycodescan /opt/monkeycodescan
RUN chmod +x /opt/unideploy-tools/ud-transfer /opt/codeql/codeql \
    && chmod -R a+rX /opt/unideploy-tools /opt/codeql /opt/codeqlrules /opt/monkeycodescan \
    && groupadd -g 10001 scanner 2>/dev/null || true \
    && useradd -u 10001 -g 10001 -m -d /home/scanner -s /bin/bash scanner 2>/dev/null || true \
    && mkdir -p /workspace /home/scanner/.m2 \
    && chown -R 10001:10001 /workspace /home/scanner
ENV HOME=/home/scanner
ENTRYPOINT []
WORKDIR /workspace
USER 10001:10001
