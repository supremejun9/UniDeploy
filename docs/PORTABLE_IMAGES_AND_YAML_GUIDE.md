# 跨环境部署镜像完备性核查与基础 YAML 模板指南

> 面向平台管理员与跨环境/离线交付负责人。全面盘点 UniDeploy 迁移到**全新环境（含纯内网 Air-gapped 环境）**所需的全部镜像、本地 Dockerfile 封装路径，以及平台与业务两侧 YAML 模板的完备性核查。

---

## 一、换环境部署：全部镜像清单与本地封装核查

**核心结论**：UniDeploy **不存在任何依赖旧机或隐藏私仓而无法本地封装的镜像**。所有自研与辅助镜像均已在仓库中提供独立、无内网硬编码的 Dockerfile 与自动化制备脚本，切换到任何新环境均可通过「联网一键制备」或「离线包导出/导入」100% 复现全部功能。

### 1. 平台控制面自研镜像（3 个，100% 本地源码封装）

| 镜像名（默认） | 用途 | 本地 Dockerfile | 跨环境构建说明 |
| :--- | :--- | :--- | :--- |
| `unideploy/backend:<tag>` | Go 后端 API、GitOps 引擎、DAG 调度器 | [backend/Dockerfile](../backend/Dockerfile) | 支持 `--build-arg GOPROXY=...` / `APK_MIRROR=...` / `GO_IMAGE=...` 覆盖 |
| `unideploy/frontend:<tag>` | React SPA + 非特权 Nginx 8080 | [frontend/Dockerfile](../frontend/Dockerfile) | 支持 `--build-arg NPM_REGISTRY=...` / `NODE_IMAGE=...` 覆盖 |
| `unideploy/alertgw:local` | Alertmanager → 企微/钉钉/飞书告警适配层 | [deploy/docker/alertgw/Dockerfile](../deploy/docker/alertgw/Dockerfile) | 已内置 `ca-certificates` + `tzdata` + 非 root UID 10001 + `/healthz` |

### 2. 平台辅助执行器与对象存储镜像（3 个，100% 本地 Dockerfile + `prepare-images.sh` 自动封装）

| 镜像名（默认） | 用途 | 本地 Dockerfile | 缺省会导致什么 & 如何封装 |
| :--- | :--- | :--- | :--- |
| `unideploy/minio:RELEASE.2025-04-22T22-12-26Z` | 内置 S3 对象存储（工作区压缩包 + SARIF/制品持久化） | [deploy/docker/minio.Dockerfile](../deploy/docker/minio.Dockerfile) | 仅内置 S3 时必需（`s3.external: true` 对接外部 OSS/S3/MinIO 可省略）。`deploy/prepare-images.sh` 自动拉取，上游不可用时**自动克隆官方 tag 源码交叉编译封装** |
| `unideploy/git-curl:v1` | DAG `git_clone` 节点源码克隆与工作区上传 | [deploy/docker/git-curl.Dockerfile](../deploy/docker/git-curl.Dockerfile) | 缺少则 `git_clone` 节点无法拉起；`prepare-images.sh` 一键基于 `alpine/git` 本地封装，亦可通过 `build.git_clone_image` 指向新环境私仓 |
| `unideploy/alpine-ssh:v1` | DAG `shell` / `ssh_deploy` / 主机探测默认执行镜像 | [deploy/docker/alpine-ssh.Dockerfile](../deploy/docker/alpine-ssh.Dockerfile) | 缺少则 SSH 主机发布/探测不可用；`prepare-images.sh` 一键基于 `alpine:3.20` 预装 `openssh-client` + `sshpass` 本地封装 |

### 3. 第三方锁定版本官方镜像（按 `unideploy.yaml` 开关按需拉取，`offline-bundle` 一键打包）

| 镜像 | 归属模块 | 可否用外部已有替换 |
| :--- | :--- | :--- |
| `moby/buildkit:buildx-stable-1-rootless` | K8s Native Builder（`job` 模式默认镜像） | 可通过 `build.buildkit_image` 改指新环境 Harbor 镜像 |
| `moby/buildkit:buildx-stable-1` | K8s 常驻 `buildkitd` 守护池（`daemon` 模式） | 可在 `deploy/k8s/buildkitd-daemon.yaml` 改指新环境 Harbor 镜像 |
| `postgres:15`、`rclone/rclone:1.76.0` | 内置强制 TLS PostgreSQL + 每日定时备份 | `postgres.external: true` 直连外部 RDS/PG 时免拉取 |
| `redis:7-alpine` | 内置 Redis（锁、会话吊销、多副本 SSE 广播） | `redis.external: true` 直连外部企业 Redis 时免拉取 |
| `prom/prometheus:v3.14.0`、`prom/alertmanager:v0.34.1`、`grafana/grafana:13.3.0` | 内置监控告警与大盘 | `monitoring.external: true` 对接外部监控栈时免拉取 |

### 4. DevSecOps 安全扫描 4 大镜像（可选模块，100% 便携可自建）

> 仅启用 DAG 安全扫描节点（`java_compile` / `murphysec_scan` / `codeql_scan` / `sonarqube_scan`）时使用；**不使用安全扫描节点不影响核心构建与发布功能**。

| 镜像名 | 用途 | 本地 Dockerfile | 换环境封装说明 |
| :--- | :--- | :--- | :--- |
| `<prefix>/unideploy-scanner-murphysec:v1` | 墨菲安全开源依赖 SCA 扫描 | [scanner-murphysec.Dockerfile](../deploy/docker/scanners/scanner-murphysec.Dockerfile) | 基于官方 `ubuntu:24.04`，脚本自动从官方源下载 `murphysec`（或复用本地二进制）+ 静态编译 `ud-transfer`（兼容位置/Flag 参数与 `UD_TRANSFER_TIMEOUT` 超时配置） |
| `<prefix>/unideploy-scanner-sonar:v1` | SonarQube 代码质量与 SARIF 汇聚 | [scanner-sonar.Dockerfile](../deploy/docker/scanners/scanner-sonar.Dockerfile) | 基于官方 `eclipse-temurin:17-jre-alpine` + Node.js，脚本自动从 Maven Central 下载 SonarScanner CLI |
| `<prefix>/unideploy-codeql-bundle:v2.25.6` | `java_compile` 无侵入 initContainer 注入包 | [codeql-bundle.Dockerfile](../deploy/docker/scanners/codeql-bundle.Dockerfile) | 基于官方 `alpine:3.20`，脚本自动从 GitHub Releases 下载官方 `codeql-bundle-linux64.tar.gz`（或复用本地 `/opt/codeql`） |
| `<prefix>/unideploy-scanner-codeql:v1` | CodeQL 深度数据流分析 + MonkeyCode AI 上报 | [scanner-codeql.Dockerfile](../deploy/docker/scanners/scanner-codeql.Dockerfile) | 基于官方 `maven:3.9-eclipse-temurin-17`；全新环境无本地 `/opt/codeqlrules` 时自动使用 Bundle 内置 `codeql/java-queries`；无本地 MonkeyCode SDK 时仍支持纯 CodeQL SARIF 扫描与 SonarQube 导入 |

### 5. 其他需注意的业务/预设镜像（换环境按需替换）

- **DAG 画布 Shell 预设变体**：拖入「单元测试」「静态检查」「Webhook 通知 (curl)」节点时，默认填写 `golang:1.25`、`golangci/golangci-lint:v2.1-alpine`、`curlimages/curl:8.12.1`；纯内网新环境可在画布节点属性面板直接改填新环境私仓镜像（通知更推荐使用进程内原生 **`notify`** 节点，零容器镜像依赖）。
- **业务应用编译/运行基础镜像**：如 Java Maven / JDK / Node / Nginx 基础镜像，属于业务镜像仓库资产，统一在 **「系统设置 → 构建与制品 → 基础镜像」** 登记新环境镜像仓库地址即可全平台复用。

---

## 二、换全新环境一键迁移操作流程

### 场景 A：新环境可访问公网（或已配置企业镜像加速）

```bash
# 1. 核心平台一键安装（自动制备 unideploy/minio、git-curl、alpine-ssh、alertgw 并启动全套服务）
cp deploy/unideploy.yaml.example deploy/unideploy.yaml
# 按新环境修改 external_url、build.*_image（如有私有 Harbor）、postgres/redis/s3 external 开关
./deploy/unideployctl.sh install

# 2. （按需）如启用 DevSecOps 安全扫描，一键从官方源构建并推送 4 个扫描器镜像到新环境 Harbor
SCANNER_REGISTRY_PREFIX=harbor.new-env.local/base \
  bash deploy/docker/scanners/build-and-push.sh
```

随后进入新环境 Web 控制台 **「系统设置 → 安全扫描集成」**，将 4 个镜像前缀、服务端地址与 Token 更新为新环境值并保存即可。

### 场景 B：目标环境为纯内网（Air-gapped，完全无外网）

```bash
# === 第一步：在任意联网跳板机（同目标架构 linux/amd64 或 linux/arm64）===
# 1) 打包核心平台全量镜像（含 backend/frontend/alertgw/minio/git-curl/alpine-ssh/buildkit/postgres/redis/监控栈）
./deploy/unideployctl.sh offline-bundle ./unideploy-core-offline.tar.gz

# 2) （按需）打包 4 个 DevSecOps 安全扫描器镜像
SCANNER_REGISTRY_PREFIX=harbor.airgap.local/base \
  bash deploy/docker/scanners/build-and-push.sh --local-only \
  --export ./unideploy-scanners-offline.tar.gz

# === 第二步：拷贝 tar.gz 到目标内网机并导入 ===
./deploy/unideployctl.sh offline-bundle --load ./unideploy-core-offline.tar.gz
./deploy/unideployctl.sh offline-bundle --load ./unideploy-scanners-offline.tar.gz

# （若目标为 K8s 构建集群，将 buildkit / git-curl / alpine-ssh / 4 个扫描器镜像推送至内网 Harbor，
#  并在 unideploy.yaml 与「系统设置 → 安全扫描集成」中填入该内网 Harbor 地址）
./deploy/unideployctl.sh install
```

---

## 三、基础 YAML 模板核查：现在还缺什么吗？

### 1. 平台自身部署 YAML（✅ 已 100% 完备，无需补写）

| 场景 | 已有清单位置 | 用途 |
| :--- | :--- | :--- |
| 单机 Docker Compose | `deploy/docker-compose.yml` + `deploy/unideploy.yaml.example` | 全功能单机版（含强制 TLS PG、定时备份、MinIO、监控告警栈） |
| K8s 平台核心（高可用） | `deploy/k8s/{backend-deployment,backend-pdb,frontend-deployment,ingress,rbac,networkpolicy,secrets,restore-job}.yaml` + `deploy/overlays/{dev,prod}/`（含 HPA） | 多副本无状态控制面 + 可插拔 `deploy/components/{postgres,redis,minio,monitoring}` |
| K8s 原生构建集群池 | `deploy/k8s/{native-builder,native-builder-rbac,native-builder-netpol,buildkitd-daemon}.yaml` | 独立 `unideploy-builds` 命名空间、配额、网络围栏与可选非特权常驻 `buildkitd` 守护池 |
| 目标业务集群最小权限 | `deploy/k8s/target-cluster-rbac.yaml` | 被纳管业务 K8s 集群接入时的只读/运维最小 RBAC（独立 `unideploy-system` 命名空间） |

### 2. 业务应用 K8s GitOps YAML（✅ 日常无状态服务全自动生成，无需手写基础模板）

UniDeploy v2.0 采用 **原生 Kustomize GitOps 引擎**：
- **新建应用首次初始化环境**：平台自动在 GitOps 仓 `envs/<env>/<app>/` 生成标准的 `deployment.yaml`、`service.yaml`（可选）、`ingress.yaml`（可选）与 `kustomization.yaml`，日常调整副本数、CPU/内存配额、环境变量、探针均在界面「运行配置」可视化完成，**不需要运维/研发手工维护基础 YAML 模板**。
- **存量集群应用接管**：平台「存量纳管」或应用内「+ 接入环境 → 场景 B」自动读取现网 Deployment / Service / Ingress 并清洗运行时噪声落盘为原生清单，**零重启原样纳管**。

### 3. 进阶业务场景可选 YAML 片段模板（按需拷贝）

仅当业务需要 **弹性伸缩（HPA）**、**防中断预算（PDB）** 或 **Prometheus 自动采集指标（ServiceMonitor）** 时，可在平台 **「应用详情 → 配置与密钥 → 部署清单 (YAML)」**（或直接提交至 GitOps 仓 `envs/<env>/<app>/`）新增对应文件，并在同目录 `kustomization.yaml` 的 `resources:` 下追加文件名即可（平台 `krusty` 门禁会自动渲染校验，且自动识别 HPA 保护副本数不被覆盖）：

#### 可选模板 1：`hpa.yaml`（自动水平扩缩容）

```yaml
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: my-app
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: my-app
  minReplicas: 2
  maxReplicas: 10
  metrics:
    - type: Resource
      resource:
        name: cpu
        target:
          type: Utilization
          averageUtilization: 70
```

#### 可选模板 2：`pdb.yaml`（生产滚动发布防全量中断保护）

```yaml
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: my-app-pdb
spec:
  minAvailable: 1
  selector:
    matchLabels:
      app: my-app
```

#### 可选模板 3：`servicemonitor.yaml`（Prometheus Operator 业务指标采集）

```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: my-app
spec:
  selector:
    matchLabels:
      app: my-app
  endpoints:
    - port: http
      path: /metrics
      interval: 30s
```

在同目录 `kustomization.yaml` 中声明引入即可生效：

```yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - deployment.yaml
  - service.yaml
  - hpa.yaml
  - pdb.yaml
```
