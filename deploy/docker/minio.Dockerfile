# 平台本地构建的 MinIO 镜像（单节点部署用）。
# MinIO 自 2025 年起收回公开容器镜像分发（Docker Hub/quay/dl.min.io 均已下架），
# 本镜像以官方 GitHub Release 的 linux-amd64 二进制 + alpine 基底自建，
# 版本对应 minio/minio RELEASE.2025-04-22T22-12-26Z。
# 构建方式（二进制经代理或离线获取后置于本目录）：
#   docker build -f deploy/docker/minio.Dockerfile \
#     -t unideploy/minio:RELEASE.2025-04-22T22-12-26Z deploy/docker
FROM alpine/git:latest
COPY minio /usr/bin/minio
# 预建数据目录属主：命名卷首次挂载继承镜像内属主，避免 uid 1000 写不进 root 目录
RUN chmod +x /usr/bin/minio \
    && adduser -D -u 1000 minio \
    && mkdir -p /data && chown -R minio:minio /data
USER minio
EXPOSE 9000 9001
ENTRYPOINT ["/usr/bin/minio"]
CMD ["server", "/data"]
