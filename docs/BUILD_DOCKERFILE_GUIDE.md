# 应用构建与 Dockerfile 三种方式完全指南（含生产样例）

> 面向业务研发、SRE 与平台管理员。完整说明 UniDeploy 中应用镜像构建的 **Dockerfile 三选一模式**、参数注入机制、基础镜像动态替换（`BUILD_BASE_IMAGE` / `RUNTIME_BASE_IMAGE`），以及按环境独立配置与生产级样例。
>
> 代码事实源：`backend/internal/service/application_dockerfile.go`、`backend/internal/service/build_template_render.go`、`frontend/src/components/build/DockerfileSourceFields.tsx`。

---

## 一、三种 Dockerfile 来源对比与选型

在 **「新建应用」** 或 **「应用详情 → 选择环境 → 配置与密钥 / 应用设置 → 本环境构建配置」** 中，每个应用（以及每个环境）均可独立选择以下三种方式之一：

| 对比维度 | 方式一：仓库内文件（`repo`，默认） | 方式二：平台模板（`template`） | 方式三：自定义内容（`inline`，存平台） |
| :--- | :--- | :--- | :--- |
| **Dockerfile 存放位置** | 业务 Git 源码仓库（默认 `/Dockerfile`） | 「系统设置 → 构建模板」（集中维护、带版本号 `v1/v2`） | UniDeploy 平台数据库（按应用/环境独立保存） |
| **是否需要改动业务仓库** | 需要提交 `Dockerfile` 到代码仓 | **不需要**（仓库可零 Dockerfile） | **不需要**（不污染业务代码仓） |
| **多环境差异化能力** | 支持为不同环境指定不同路径（如 `/Dockerfile.prod`） | 支持不同环境绑定不同模板或不同模板参数 | **最强**：同应用 dev/uat/prod 可各自维护独立 Dockerfile 内容与 `ARG` 参数 |
| **参数注入机制** | 通过 `BUILD_BASE_IMAGE` / `RUNTIME_BASE_IMAGE` 注入 | 模板 Schema 声明的 `ARG` 参数 + 保留基础镜像 `ARG` | 平台自动解析正文中的 `ARG` 生成表单 + 保留基础镜像 `ARG` |
| **版本治理与安全隔离** | 随 Git 分支/Commit 演化 | **版本钉住（Pin）**：应用锁定 `vN`，模板升级不静默波及存量应用，按需手动点击升级 | 随应用/环境构建配置即时生效，受应用编辑权限管控 |
| **推荐适用场景** | 研发自主掌控构建细节、已有成熟 Dockerfile 或 Monorepo 多服务仓库 | 中大型团队统一 Java / Node / Go 标准化镜像规范、安全合规基线 | 存量老项目无 Dockerfile 且不便改代码仓、或某环境需临时定制构建步骤 |

---

## 二、三种方式共通的核心规则（必读）

1. **两大平台保留构建参数（基础镜像解耦）**
   - `ARG BUILD_BASE_IMAGE`：编译阶段基础镜像（如 Maven / Node / Go 编译环境）。
   - `ARG RUNTIME_BASE_IMAGE`：最终运行阶段基础镜像（如 Alpine JRE / Nginx / Distroless）。
   - **生效方式**：在 DAG 流水线 `buildkit` 节点（或主机环境的「构建配置」）中下拉选择「编译基础镜像 / 运行基础镜像」时，平台自动作为 `--opt build-arg:BUILD_BASE_IMAGE=...` 传入 BuildKit。
   - **关键约束**：
     - 必须在 Dockerfile 对应 `FROM` 之前声明 `ARG BUILD_BASE_IMAGE=...`（建议带默认值，脱离平台本机 `docker build` 也能直接跑）；
     - 严禁在「平台模板参数 Schema」或「自定义内容 `inline_params`」中手动定义同名参数，平台将其锁定为保留键以防与基础镜像库冲突。
2. **`ARG` 参数校验规则（BuildKit 防静默失效）**
   - 参数名必须为大写字母开头的 `[A-Z][A-Z0-9_]*`（如 `APP_PORT`、`BUILD_ENV`、`JAR_PATH`）；
   - 参数值不允许包含换行符或单/双引号；
   - 任何传入的参数必须在 Dockerfile 正文中显式写明 `ARG <KEY>`，未声明的键在保存时即被平台拒绝，杜绝 BuildKit 静默忽略。
3. **私有依赖凭证自动挂载（无需把密码写进 Dockerfile）**
   - 在「系统设置 → 构建凭证」维护 Maven `settings.xml`、npm `.npmrc` 或私有 Git Token 后，在流水线 `buildkit` 节点勾选对应凭证，BuildKit 会以只读 Secret 安全挂载，**不留镜像层残留**。
4. **按环境独立配置与继承**
   - 新建应用时填写的构建配置为「应用级初始值」；
   - 进入某个环境（如 `prod`）点击「编辑本环境构建配置」并保存后，该环境即与应用级初始值脱钩，独立生效（例如 `dev` 用仓库 `/Dockerfile`，`prod` 切到带加固基线的平台模板或定制 `inline` 内容）。

---

## 三、方式一：仓库内文件（`repo`）使用说明与样例

### 操作步骤
1. 在业务代码仓库根目录（或 Monorepo 子目录）提交 `Dockerfile`。
2. 在 UniDeploy「新建应用」或「应用详情 → 环境 → 构建配置」中，**Dockerfile 来源** 选择 **「仓库内文件」**。
3. 填写 **Dockerfile 路径**（相对仓库根路径，以 `/` 开头，留空默认 `/Dockerfile`；Monorepo 子服务可填 `/services/payment/Dockerfile`，并在 DAG `buildkit` 节点按需配置 `context_dir`）。
4. （可选）若 Dockerfile 顶部声明了 `ARG BUILD_BASE_IMAGE` / `ARG RUNTIME_BASE_IMAGE`，可在 DAG `buildkit` 节点下拉覆盖镜像版本，实现不改代码仓升级 JDK/Node 基线。

### 样例 1：Java Spring Boot（多阶段构建，支持与 DevSecOps `java_compile` 协同）

> 提示：若使用内置模板 **「K8s Java 标准发布 + 安全扫描」**，上游 `java_compile` 节点已预先编好 `target/*.jar`，下面写法会自动检测并**复用已编译产物、免二次 `mvn package`**；单跑 `buildkit` 时则自动回退容器内编译。

```dockerfile
# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=maven:3.9-eclipse-temurin-17
ARG RUNTIME_BASE_IMAGE=eclipse-temurin:17-jre-alpine

FROM ${BUILD_BASE_IMAGE} AS builder
WORKDIR /src
COPY . .
# 若上游 java_compile 已产出 target/*.jar 则直接跳过重复编译；否则在容器内执行 Maven 打包
RUN if ! ls target/*.jar >/dev/null 2>&1; then \
      mvn -B -DskipTests clean package; \
    fi

FROM ${RUNTIME_BASE_IMAGE}
WORKDIR /app
# 建议非 root 运行并固定东八区时区
ENV TZ=Asia/Shanghai JAVA_OPTS="-XX:MaxRAMPercentage=75.0 -XX:+UseG1GC"
COPY --from=builder /src/target/*.jar /app/app.jar
EXPOSE 8080
ENTRYPOINT ["sh", "-c", "exec java $JAVA_OPTS -jar /app/app.jar"]
```

### 样例 2：前端 SPA（Vue / React + 非特权 Nginx 8080）

```dockerfile
# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=node:20-alpine
ARG RUNTIME_BASE_IMAGE=nginxinc/nginx-unprivileged:1.27-alpine

FROM ${BUILD_BASE_IMAGE} AS builder
WORKDIR /app
COPY package.json package-lock.json* ./
RUN npm ci --no-fund --no-audit
COPY . .
RUN npm run build

FROM ${RUNTIME_BASE_IMAGE}
COPY --from=builder /app/dist /usr/share/nginx/html
COPY nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080
```

---

## 四、方式二：平台构建模板（`template`）使用说明与样例

### 1. 管理员维护模板（一次性配置）
1. 进入 **「系统设置 → 构建与制品 → 构建模板」**，点击 **「新建模板」**。
2. 填写模板名称（如 `Java 17 标准多阶段模板`）、描述、**Dockerfile 正文**，并在下方添加 **参数 Schema**（参数名、是否必填、默认值、说明）。
3. 保存后自动生成 **`v1`** 快照；后续修改模板会递增为 `v2 / v3`，**已绑定 `v1` 的存量应用自动锁定 `v1` 不受影响**。

### 2. 业务方选用模板
1. 在「新建应用」或「应用详情 → 环境 → 构建配置」中，**Dockerfile 来源** 选择 **「平台模板」**。
2. 下拉选择对应模板，平台自动渲染该模板声明的参数输入框并预填默认值。
3. 当管理员发布新版模板（如 `v2`）后，应用配置页会提示「当前固定 v1，最新 v2」，业务方可按需点击 **「升级到 v2」** 并在测试环境验证后推广。

### 模板样例 A：Go 微服务标准构建模板

- **参数 Schema 配置**：
  - `MAIN_PKG`（非必填，默认 `./cmd/server`）：入口包路径
  - `APP_PORT`（非必填，默认 `8080`）：服务监听端口
  - `GOPROXY_URL`（非必填，默认 `https://goproxy.cn,direct`）：Go 模块代理
- **模板 Dockerfile 正文**：

```dockerfile
# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=golang:1.25-alpine
ARG RUNTIME_BASE_IMAGE=alpine:3.20

FROM ${BUILD_BASE_IMAGE} AS builder
ARG MAIN_PKG=./cmd/server
ARG GOPROXY_URL=https://goproxy.cn,direct
ENV GOPROXY=${GOPROXY_URL} CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -trimpath -ldflags="-s -w" -o /out/app "${MAIN_PKG}"

FROM ${RUNTIME_BASE_IMAGE}
ARG APP_PORT=8080
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 10001 app
ENV TZ=Asia/Shanghai
WORKDIR /app
COPY --from=builder /out/app /app/app
USER 10001:10001
EXPOSE ${APP_PORT}
ENTRYPOINT ["/app/app"]
```

### 模板样例 B：前端多环境构建模板（按 `BUILD_SCRIPT` 区分环境）

- **参数 Schema 配置**：
  - `BUILD_SCRIPT`（非必填，默认 `build`）：`package.json` 中的构建脚本名（如 `build:uat` / `build:prod`）
  - `DIST_DIR`（非必填，默认 `dist`）：编译输出目录
- **模板 Dockerfile 正文**：

```dockerfile
# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=node:20-alpine
ARG RUNTIME_BASE_IMAGE=nginxinc/nginx-unprivileged:1.27-alpine

FROM ${BUILD_BASE_IMAGE} AS builder
ARG BUILD_SCRIPT=build
WORKDIR /app
COPY package.json package-lock.json* ./
RUN npm ci --no-fund --no-audit
COPY . .
RUN npm run "${BUILD_SCRIPT}"

FROM ${RUNTIME_BASE_IMAGE}
ARG DIST_DIR=dist
COPY --from=builder /app/${DIST_DIR} /usr/share/nginx/html
EXPOSE 8080
```

---

## 五、方式三：应用自定义 Dockerfile（`inline`，存平台）使用说明与样例

> **核心价值**：当业务代码仓库本身没有 Dockerfile（如老项目迁移、外包仓库、或多环境构建脚本差异大不想在代码仓堆 `Dockerfile.dev/uat/prod`）时，可直接在 UniDeploy 平台编写并托管 Dockerfile 内容，**零改动业务代码仓**即可构建。

### 操作步骤
1. 进入 **「应用详情 → 选择目标环境 → 应用设置 / 配置与密钥 → 本环境构建配置」**，点击 **「编辑本环境构建配置」**（或新建应用向导第 2 步）。
2. **Dockerfile 来源** 选择 **「自定义内容」**。
3. 在代码编辑区粘贴或编写 Dockerfile（必须包含至少一条 `FROM` 指令）。
4. **自动识别 `ARG` 参数**（环境构建配置页支持）：
   - 平台会实时正则扫描正文中的所有 `ARG KEY` 或 `ARG KEY=default`（自动跳过 `BUILD_BASE_IMAGE` / `RUNTIME_BASE_IMAGE` 两个保留键）；
   - **无默认值的 `ARG`**（如 `ARG MODULE_DIR`）自动标为**必填输入框**；
   - **带默认值的 `ARG`**（如 `ARG PROFILE=uat`）为**可选输入框**，留空时自动沿用 Dockerfile 中的默认值（平台不会注入空串覆盖默认值）。
5. 点击保存后，下次触发 DAG 流水线 `buildkit` 节点时，平台自动把该正文作为构建 Dockerfile，并将填写的 `inline_params` 经 BuildKit `build-arg` 注入。

### 样例 1：多模块 Java Maven 项目（按环境指定模块与打包参数）

```dockerfile
# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=maven:3.9-eclipse-temurin-17
ARG RUNTIME_BASE_IMAGE=eclipse-temurin:17-jre-alpine

FROM ${BUILD_BASE_IMAGE} AS builder
# 无默认值 -> 平台表单自动生成「必填」参数框
ARG MODULE_DIR
# 有默认值 -> 平台表单自动生成「可选」参数框（留空使用 uat）
ARG MAVEN_PROFILE=uat
WORKDIR /src
COPY . .
RUN mvn -B -pl "${MODULE_DIR}" -am -P "${MAVEN_PROFILE}" -DskipTests clean package

FROM ${RUNTIME_BASE_IMAGE}
ARG MODULE_DIR
ARG SERVER_PORT=8080
WORKDIR /app
ENV TZ=Asia/Shanghai
COPY --from=builder /src/${MODULE_DIR}/target/*.jar /app/app.jar
EXPOSE ${SERVER_PORT}
ENTRYPOINT ["java", "-XX:MaxRAMPercentage=75.0", "-jar", "/app/app.jar"]
```

保存前在下方自动出现的参数框填写：
- `MODULE_DIR`：`order-service`
- `MAVEN_PROFILE`：`uat`（或留空使用默认值）
- `SERVER_PORT`：`8081`

### 样例 2：Python FastAPI / Gunicorn 服务（零改代码仓快速容器化）

```dockerfile
# syntax=docker/dockerfile:1.7
ARG RUNTIME_BASE_IMAGE=python:3.12-slim

FROM ${RUNTIME_BASE_IMAGE}
ARG PIP_INDEX_URL=https://pypi.tuna.tsinghua.edu.cn/simple
ARG APP_ENTRY=app.main:app
ARG WORKERS=2
ARG APP_PORT=8000

WORKDIR /app
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 TZ=Asia/Shanghai
COPY requirements.txt ./
RUN pip install --no-cache-dir -i "${PIP_INDEX_URL}" -r requirements.txt
COPY . .
RUN useradd -m -u 10001 appuser && chown -R appuser:appuser /app
USER appuser
EXPOSE ${APP_PORT}
CMD ["sh", "-c", "exec uvicorn ${APP_ENTRY} --host 0.0.0.0 --port ${APP_PORT} --workers ${WORKERS}"]
```

### 样例 3：静态构建产物极速打包（前端无 `nginx.conf` 老项目兜底 SPA 路由）

```dockerfile
# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=node:20-alpine
ARG RUNTIME_BASE_IMAGE=nginxinc/nginx-unprivileged:1.27-alpine

FROM ${BUILD_BASE_IMAGE} AS builder
ARG NPM_REGISTRY=https://registry.npmmirror.com
ARG BUILD_CMD=build
WORKDIR /app
RUN npm config set registry "${NPM_REGISTRY}"
COPY package.json package-lock.json* ./
RUN npm ci --no-fund --no-audit
COPY . .
RUN npm run "${BUILD_CMD}"

FROM ${RUNTIME_BASE_IMAGE}
COPY --from=builder /app/dist /usr/share/nginx/html
# 内联生成最小 SPA fallback 配置，无需业务仓库维护 nginx.conf
RUN printf 'server {\n  listen 8080;\n  root /usr/share/nginx/html;\n  index index.html;\n  location / { try_files $uri $uri/ /index.html; }\n}\n' \
    > /etc/nginx/conf.d/default.conf
EXPOSE 8080
```

---

## 六、常见问题排查

| 现象 | 原因与解决方法 |
| :--- | :--- |
| 保存自定义内容提示「缺少 FROM 指令」 | Dockerfile 正文必须至少包含一条 `FROM` 指令。 |
| 保存提示「参数 XXX 为平台保留键」 | `BUILD_BASE_IMAGE` 与 `RUNTIME_BASE_IMAGE` 仅供基础镜像库自动注入，请勿在模板参数 Schema 或 inline 参数表单中手动添加；但在 Dockerfile 正文中仍需写 `ARG BUILD_BASE_IMAGE=...` 接收注入。 |
| 修改了 `ARG` 但构建时参数未生效 | 多阶段构建中，每个 `FROM` 之后的 `ARG` 作用域仅限当前阶段！若构建阶段与运行阶段都需要同一个 `ARG`（如 `MODULE_DIR`），必须在两个 `FROM` 下分别声明一次 `ARG MODULE_DIR`。 |
| 「新建应用」选自定义内容时没看到 ARG 参数框 | 应用级创建页仅保存初始 Dockerfile 正文；创建后进入具体环境的「构建配置」即可按环境独立填写各 `ARG` 参数值。 |
| 不同环境想用不同的镜像仓库或 Dockerfile | 进入目标环境 Tab → 「构建配置 → 编辑本环境构建配置」保存即可，只影响当前环境，不干扰其他环境。 |
