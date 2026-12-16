# Alertmanager→IM 适配层（E4）：静态单二进制，与 db-backup rclone 同款最小镜像思路
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /alertgw .

FROM alpine:3.20
COPY --from=build /alertgw /alertgw
EXPOSE 8080
ENTRYPOINT ["/alertgw"]
