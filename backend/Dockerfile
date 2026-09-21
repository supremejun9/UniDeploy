# 基础镜像可覆盖：Docker Hub 不可达时可传 --build-arg GO_IMAGE=docker.1ms.run/library/golang:1.25-alpine
ARG GO_IMAGE=golang:1.25-alpine
FROM ${GO_IMAGE} AS builder
# 国内网络可保持默认 goproxy.cn；海外构建可传 --build-arg GOPROXY=https://proxy.golang.org,direct
ARG GOPROXY=https://goproxy.cn,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/unideploy ./cmd/server
# 密钥轮换工具（R02）：镜像内置，配合 deploy/.env.example 顶部轮换步骤使用
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/unideploy-reencrypt ./cmd/reencrypt

FROM alpine:3.20
# Alpine apk 使用国内镜像源；海外构建可传 --build-arg APK_MIRROR=dl-cdn.alpinelinux.org
ARG APK_MIRROR=mirrors.aliyun.com
RUN sed -i "s/dl-cdn.alpinelinux.org/${APK_MIRROR}/g" /etc/apk/repositories \
	&& apk add --no-cache ca-certificates tzdata
RUN addgroup -S app && adduser -S app -G app
COPY --from=builder /out/unideploy /usr/local/bin/unideploy
COPY --from=builder /out/unideploy-reencrypt /usr/local/bin/unideploy-reencrypt
USER app
EXPOSE 8080
ENTRYPOINT ["unideploy"]
