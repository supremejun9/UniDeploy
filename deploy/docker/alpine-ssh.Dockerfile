# SSH 任务镜像：alpine + 预装 openssh-client/sshpass，供 SSH 部署与探测 Job 使用，
# 免去每次在线 apk add（探测 8s 连接预算不再被安装耗时挤占，且不依赖构建期外网）。
# 海外构建可传 --build-arg APK_MIRROR=dl-cdn.alpinelinux.org
ARG ALPINE_IMAGE=alpine:3.20
FROM ${ALPINE_IMAGE}
ARG APK_MIRROR=mirrors.aliyun.com
RUN sed -i "s/dl-cdn.alpinelinux.org/${APK_MIRROR}/g" /etc/apk/repositories \
	&& apk add --no-cache ca-certificates tzdata openssh-client sshpass
