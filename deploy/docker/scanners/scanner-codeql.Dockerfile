# UniDeploy CodeQL 深度安全分析 + MonkeyCode AI 审计上报一体化镜像
# 跨环境便携配方：默认基于官方 maven:3.9-eclipse-temurin-17，内网可传 --build-arg BASE_IMAGE=... 覆盖
ARG BASE_IMAGE=maven:3.9-eclipse-temurin-17
FROM ${BASE_IMAGE}
USER root
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git python3 python3-requests tar gzip \
    && rm -rf /var/lib/apt/lists/*
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY codeql /opt/codeql
COPY codeqlrules /opt/codeqlrules
COPY monkeycodescan /opt/monkeycodescan
RUN chmod +x /opt/unideploy-tools/ud-transfer /opt/codeql/codeql
ENTRYPOINT []
WORKDIR /workspace
