# UniDeploy SonarQube 代码质量与 SARIF 安全报告汇集扫描镜像
ARG BASE_IMAGE=zh-harbor.dev.bitv-ex.com/runtime/alpine/alpine3.23:jdk17-p2
FROM ${BASE_IMAGE}
USER root
RUN apk add --no-cache bash ca-certificates curl git nodejs tar gzip unzip
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY sonar-scanner /opt/sonar-scanner
RUN chmod +x /opt/unideploy-tools/ud-transfer /opt/sonar-scanner/bin/sonar-scanner \
    && ln -sf /opt/sonar-scanner/bin/sonar-scanner /usr/local/bin/sonar-scanner
ENV SONAR_SCANNER_HOME=/opt/sonar-scanner
WORKDIR /workspace
