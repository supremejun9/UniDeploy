# UniDeploy CodeQL 工具注入包镜像（供 java_compile 节点 initContainer 将 /opt/codeql 与静态 ud-transfer 注入任意版本 JDK Maven 容器）
ARG BASE_IMAGE=alpine:3.23
FROM ${BASE_IMAGE}
RUN apk add --no-cache ca-certificates tar gzip
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY codeql /opt/codeql
RUN chmod +x /opt/unideploy-tools/ud-transfer /opt/codeql/codeql
