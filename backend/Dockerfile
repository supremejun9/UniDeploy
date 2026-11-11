# 基础镜像可覆盖：Docker Hub 不可达时可传 --build-arg GO_IMAGE=docker.1ms.run/library/golang:1.25-alpine
ARG GO_IMAGE=golang:1.25-alpine
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS builder
# 国内网络可保持默认 goproxy.cn；海外构建可传 --build-arg GOPROXY=https://proxy.golang.org,direct
ARG GOPROXY=https://goproxy.cn,direct
ENV GOPROXY=${GOPROXY}
# go.mod 要求 go >= 1.26：镜像基线为 1.25 时经 GOPROXY 自动拉取工具链
#（GOTOOLCHAIN=local 会直接拒绝构建）；工具链模块与依赖同走 GOPROXY 缓存
ENV GOTOOLCHAIN=auto
ARG TARGETOS
ARG TARGETARCH
WORKDIR /app
COPY go.mod go.sum ./
RUN --mount=type=cache,id=unideploy-go-mod,target=/go/pkg/mod,sharing=locked \
    go mod download
COPY . .
# 缓存独立于 COPY 源码层：修改业务代码后复用已编译依赖，按目标架构隔离。
# 三个入口在同一构建步骤中共享缓存：服务、密钥轮换工具（R02）、制品迁移工具（P1-5）。
RUN --mount=type=cache,id=unideploy-go-mod,target=/go/pkg/mod,sharing=locked \
    --mount=type=cache,id=unideploy-go-build-${TARGETOS}-${TARGETARCH},target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" -o /out/unideploy ./cmd/server \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" -o /out/unideploy-reencrypt ./cmd/reencrypt \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" -o /out/unideploy-artifact-migrate ./cmd/artifact-migrate

FROM alpine:3.20
# Alpine apk 使用国内镜像源；海外构建可传 --build-arg APK_MIRROR=dl-cdn.alpinelinux.org
ARG APK_MIRROR=mirrors.aliyun.com
RUN sed -i "s/dl-cdn.alpinelinux.org/${APK_MIRROR}/g" /etc/apk/repositories \
	&& apk add --no-cache ca-certificates tzdata
RUN addgroup -S app && adduser -S app -G app
# 制品本地存储默认路径（storage.go 未配 ARTIFACT_STORAGE_DIR 时）：非 root 用户需预建属主目录，
# 否则启动时 mkdir permission denied、制品功能不可用
RUN mkdir -p /var/lib/unideploy/artifacts && chown -R app:app /var/lib/unideploy
COPY --from=builder /out/unideploy /usr/local/bin/unideploy
COPY --from=builder /out/unideploy-reencrypt /usr/local/bin/unideploy-reencrypt
COPY --from=builder /out/unideploy-artifact-migrate /usr/local/bin/unideploy-artifact-migrate
USER app
EXPOSE 8080
ENTRYPOINT ["unideploy"]
