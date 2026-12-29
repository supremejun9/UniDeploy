# Alertmanager→IM 适配层（E4）：静态单二进制，与 db-backup rclone 同款最小镜像思路
# 基础镜像可覆盖：Docker Hub 不可达时可传 --build-arg GO_IMAGE=docker.1ms.run/library/golang:1.26-alpine
ARG GO_IMAGE=golang:1.26-alpine
ARG ALPINE_IMAGE=alpine:3.20
FROM ${GO_IMAGE} AS build
ARG GOPROXY=https://goproxy.cn,direct
ENV GOPROXY=${GOPROXY}
ENV GOTOOLCHAIN=auto
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /alertgw .

FROM ${ALPINE_IMAGE}
COPY --from=build /alertgw /alertgw
EXPOSE 8080
ENTRYPOINT ["/alertgw"]
