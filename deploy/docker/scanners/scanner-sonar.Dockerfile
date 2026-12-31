# UniDeploy SonarQube 代码质量与 SARIF 安全报告汇集扫描镜像
# 跨环境便携配方：默认基于官方 eclipse-temurin:17-jre-alpine，内网可传 --build-arg BASE_IMAGE=... 覆盖
ARG BASE_IMAGE=eclipse-temurin:17-jre-alpine
FROM ${BASE_IMAGE}
USER root
# Alpine apk 使用国内镜像源；海外构建可传 --build-arg APK_MIRROR=dl-cdn.alpinelinux.org
ARG APK_MIRROR=mirrors.aliyun.com
RUN sed -i "s/dl-cdn.alpinelinux.org/${APK_MIRROR}/g" /etc/apk/repositories \
    && apk add --no-cache bash ca-certificates curl git nodejs tar gzip unzip
COPY ud-transfer /opt/unideploy-tools/ud-transfer
COPY sonar-scanner /opt/sonar-scanner
RUN chmod +x /opt/unideploy-tools/ud-transfer /opt/sonar-scanner/bin/sonar-scanner \
    && ln -sf /opt/sonar-scanner/bin/sonar-scanner /usr/local/bin/sonar-scanner
ENV SONAR_SCANNER_HOME=/opt/sonar-scanner
WORKDIR /workspace
