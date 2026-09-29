# 基础镜像可覆盖：Docker Hub 不可达时可传 --build-arg NODE_IMAGE=docker.1ms.run/library/node:20-alpine
ARG NODE_IMAGE=node:20-alpine
FROM ${NODE_IMAGE} AS builder
# npm 使用国内镜像源；海外构建可传 --build-arg NPM_REGISTRY=https://registry.npmjs.org
ARG NPM_REGISTRY=https://registry.npmmirror.com
WORKDIR /app
RUN npm config set registry ${NPM_REGISTRY}
COPY package.json package-lock.json* ./
# legacy-peer-deps：vitest 与 @vitest/coverage-v8 peer 版本不一致，与本地安装方式保持一致；
# 依赖以 package-lock.json 为准（npm ci），不再回退 npm install，装不上即构建失败
RUN --mount=type=cache,id=unideploy-npm,target=/root/.npm,sharing=locked \
    npm ci --legacy-peer-deps --no-fund --no-audit
COPY . .
RUN npm run build

# 非特权镜像：内置 USER 101，监听 8080（R04 容器安全基线，与 k8s/compose 端口配置联动）
FROM nginxinc/nginx-unprivileged:1.27-alpine
COPY --from=builder /app/dist /usr/share/nginx/html
COPY nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080
