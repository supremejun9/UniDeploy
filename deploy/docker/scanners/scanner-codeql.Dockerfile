# UniDeploy CodeQL 深度安全分析 + MonkeyCode AI 审计上报一体化镜像
# 内置预编译固化的 .qlx 查询缓存，消除 K8s 临时 Pod 每次冷编译 67 类 CWE 规则的 2~4 分钟开销
ARG BASE_IMAGE=zh-harbor.dev.bitv-ex.com/builder/ubuntu24.04/jdk17-corretto/maven:3.8.7hk-s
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
