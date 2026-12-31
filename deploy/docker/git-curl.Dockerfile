# DAG git_clone 节点执行镜像：alpine/git + curl（用于通过预签名 URL 上传/下载工作区压缩包）
# 构建示例：
#   docker build -f deploy/docker/git-curl.Dockerfile -t unideploy/git-curl:v1 deploy/docker
# 海外网络可传 --build-arg APK_MIRROR=dl-cdn.alpinelinux.org
ARG BASE=alpine/git
FROM ${BASE}
ARG APK_MIRROR=mirrors.aliyun.com
RUN sed -i "s/dl-cdn.alpinelinux.org/${APK_MIRROR}/g" /etc/apk/repositories \
    && apk add --no-cache ca-certificates curl
