# UniDeploy CodeQL 工具注入包镜像（供 java_compile 节点 initContainer 将 /opt/codeql 与静态 ud-transfer 注入任意版本 JDK Maven 容器）
# 跨环境便携配方：默认基于 alpine:3.20，支持 --build-arg BASE_IMAGE=... 与 APK_MIRROR=... 覆盖
ARG BASE_IMAGE=alpine:3.20
FROM ${BASE_IMAGE}
ARG APK_MIRROR=mirrors.aliyun.com
RUN sed -i "s/dl-cdn.alpinelinux.org/${APK_MIRROR}/g" /etc/apk/repositories \
    && apk add --no-cache ca-certificates tar gzip
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY codeql /opt/codeql
RUN chmod +x /opt/unideploy-tools/ud-transfer /opt/codeql/codeql \
    && chmod -R a+rX /opt/unideploy-tools /opt/codeql
USER 10001:10001
