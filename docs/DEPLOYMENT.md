# UniDeploy 部署文档（Ubuntu 24.04 / Kubernetes）

本文提供三种部署形态（推荐使用 **v2.0 一键部署工具 `./deploy/unideployctl.sh`** 统一管理单机 Docker Compose 与高可用 Kubernetes）：

| 方式 | 适用场景 | 复杂度 |
| --- | --- | --- |
| **方式一：`unideployctl.sh` 一键部署（推荐：Compose / K8s 双形态）** | 单机快速上线、离线内网装机、UAT 与 K8s 高可用生产环境 | 低 |
| 方式二：原生二进制 + systemd + Nginx | 需要自定义目录、无容器运行时的传统物理机/虚机 | 中 |
| 方式三：CI GitOps Kustomize Overlays（`deploy/overlays/{dev,prod}`） | 平台自身交由 CI/ArgoCD 持续部署的集群形态 | 中 |

> **两步一键装机**：管理员仅维护唯一主配置文件 `deploy/unideploy.yaml`（支持 `mode: compose | k8s`，PostgreSQL / Redis / S3 / 监控四大基础设施默认 `external: false` 自动创建，改为 `external: true` 即零冗余直连外部已有中间件）：
> ```bash
> cp deploy/unideploy.yaml.example deploy/unideploy.yaml
> ./deploy/unideployctl.sh preflight && ./deploy/unideployctl.sh install
> ```
> - **机密种子自动保护**：首次 `install` 自动生成 32B `SECRET_ENCRYPT_KEY`、`JWT_SECRET`、`METRICS_TOKEN` 与随机强口令写入 `deploy/.unideploy.secrets`（`upgrade` 严格只读复用不覆盖，确保数据库密文永久可解）；
> - **扩展环境变量跨升级保留**：将 `OAUTH2_*`、`BUILDKITD_TOML`、`ARGOCD_WEBHOOK_TOKEN`、`GIT_WEBHOOK_SECRET`、IM 机器人配置等写入 `deploy/.env.local`（已被 Git 忽略），每次 `install` / `upgrade` 自动合并进 `deploy/.env` 与 K8s `unideploy-secrets`；
> - **全生命周期运维子命令**：`preflight` / `install` / `upgrade` / `status` / `logs` / `stop` / `restart` / `uninstall` / `backup` / `restore` / `offline-bundle` / `install-buildkitd`。
> - **K8s 模块化架构**：`deploy/k8s/` 为 `unideploy` 命名空间无状态核心 Base，`deploy/components/{postgres,redis,minio,monitoring}` 为可插拔有状态组件（内置 Redis 默认挂 1Gi PVC + `Recreate`，内置 Grafana 自动供应数据源与总览大盘）；`deploy/k8s/native-builder*.yaml`、`buildkitd-daemon.yaml`（`unideploy-builds`）与 `target-cluster-rbac.yaml`（目标集群 `unideploy-system`）独立下发。
> - macOS 本地开发/演示可运行 `./deploy/start-local.sh` 一键构建启动，页面自检用 `./deploy/check-frontend.sh`。

统一组件与端口：

| 组件 | 端口 | 说明 |
| --- | --- | --- |
| frontend (nginx) | 80 | 静态页面 + `/api` 反向代理 |
| backend | 8080 | REST API（内网可达即可） |
| PostgreSQL 15 | 5432 | 仅本机/内网暴露 |

---

## 方式一：Docker Compose（推荐）

### 1. 安装 Docker Engine 与 Compose 插件

```bash
# 卸载旧版（如有）
sudo apt-get remove -y docker docker-engine docker.io containerd runc 2>/dev/null || true

# 安装依赖与官方 GPG 源
sudo apt-get update
sudo apt-get install -y ca-certificates curl git
sudo install -m 0755 -d /etc/apt/keyrings
sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
sudo chmod a+r /etc/apt/keyrings/docker.asc
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] \
  https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" | \
  sudo tee /etc/apt/sources.list.d/docker.list > /dev/null

# 安装
sudo apt-get update
sudo apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
sudo systemctl enable --now docker

# 当前用户加入 docker 组（重新登录后生效）
sudo usermod -aG docker $USER
```

国内服务器如拉取镜像缓慢，自行配置镜像加速器（`/etc/docker/daemon.json` 的 `registry-mirrors`）后 `sudo systemctl restart docker`。

### 2. 获取代码并配置 `deploy/unideploy.yaml`

```bash
sudo mkdir -p /opt/unideploy && sudo chown $USER /opt/unideploy
git clone <你的仓库地址> /opt/unideploy/app
cd /opt/unideploy/app

cp deploy/unideploy.yaml.example deploy/unideploy.yaml
```

> GitLab 私有仓库的后续更新：在 GitLab 上为本机生成只读 **Deploy Key**，把服务器公钥（`~/.ssh/id_ed25519.pub`）添加到项目 Settings → Repository → Deploy keys，并将 remote 切换为 SSH 地址（`git remote set-url origin git@gitlab.example.com:devops/UniDeploy.git`），便于后续无人值守升级。

编辑 `deploy/unideploy.yaml` 按需配置核心参数（无需手工生成 `JWT_SECRET` / `SECRET_ENCRYPT_KEY` / 内置数据库密码，`unideployctl.sh install` 会首次自动生成强随机种子并保存至 `deploy/.unideploy.secrets`，权限 `0600`）：

- `mode`：`compose`（单机 Docker Compose）或 `k8s`（Kubernetes 高可用集群）；
- `platform.external_url`：浏览器访问根地址（如 `http://10.0.0.10` 或 `https://unideploy.example.com`）；
- `platform.cors_origins`：可选，多域名逗号分隔；留空时自动取剔除末尾 `/` 的 `external_url`；
- `platform.cookie_secure`：`""`（默认按 HTTPS / `X-Forwarded-Proto` 自动判定）| `"true"` | `"false"`（纯 HTTP 内网环境可显式设为 `"false"` 避免浏览器拒存 Secure Cookie）；
- `platform.trusted_proxies`：部署在 LB / Nginx / Ingress 之后时填写可信反代 IP/CIDR（逗号分隔，默认空 = 不信任 `X-Forwarded-For`；严禁填 `0.0.0.0/0`）；
- `platform.registry_allow_private_endpoints`：对接企业内网自建 Harbor 时保持 `true`；
- `platform.outbound_webhook_allowlist`：内网 IM 机器人或 Webhook 接收端白名单（逗号分隔 IP/CIDR/精确主机名）；
- `platform.{artifacts_enabled,ssh_deploy_enabled,pod_prod_operations_enabled}`：按需模块与生产高危容器终端开关；
- `postgres` / `redis` / `s3` / `monitoring`：默认 `external: false` 自动拉起内置容器/组件；若对接企业已有 RDS / Redis / 阿里云 OSS / 腾讯云 COS（设 `s3.bucket_lookup: "dns"`）或已有 Prometheus，将对应段 `external: true` 并填入连接凭据即可；
- **可选扩展变量（`deploy/.env.local`）**：如需配置 `OAUTH2_*`、`BUILDKITD_TOML`、`ARGOCD_WEBHOOK_TOKEN`、`GIT_WEBHOOK_SECRET`、`ALERTGW_*_WEBHOOK` 等进阶环境变量，新建 `deploy/.env.local` 按 `KEY=VALUE` 写入，`install` 与 `upgrade` 均会自动合并保留。

### 2.1 镜像自动制备与纯离线（Air-gapped）装机

平台内置四个本地辅助镜像：`unideploy/minio:RELEASE.2025-04-22T22-12-26Z`（内置对象存储）、`unideploy/git-curl:v1`（`git_clone` 执行器）、`unideploy/alpine-ssh:v1`（预装 `openssh-client`/`sshpass` 的 Shell/SSH 执行器）与 `unideploy/alertgw:local`（告警转 IM 网关）：

- **联网/半联网机器**：直接运行 `./deploy/unideployctl.sh install`，脚本检测到本地缺少上述镜像时会自动调用 `deploy/prepare-images.sh`（直连 Docker Hub 失败自动按 `dockerproxy.net → daocloud → 1ms → 1panel` 镜像源回退拉取构建；MinIO 上游镜像不可得时自动从锁定 Tag 源码交叉编译重建），也可手动执行：
  ```bash
  MIRROR_PREFIX=docker.1ms.run bash deploy/prepare-images.sh
  ```
- **纯离线 / 全封锁内网装机（`offline-bundle` 一键导出与导入）**：
  compose 与 K8s 内置监控镜像均已移除 `@sha256` 在线校验锁（保留精确版本号 `prom/prometheus:v3.14.0`、`prom/alertmanager:v0.34.1`、`grafana/grafana:13.3.0`），确保离线导入 100% 零外网请求：
  ```bash
  # 1) 在可联网构建机上：自动制备辅助镜像、编译前后端并按 unideploy.yaml 打包全量离线镜像归档
  cp deploy/unideploy.yaml.example deploy/unideploy.yaml
  ./deploy/unideployctl.sh offline-bundle unideploy-offline-images.tar.gz

  # 2) 传输归档包到离线目标机（Compose 宿主机或各 K8s 工作节点）并一键导入
  #    --load 自动检测运行时：优先 docker load，无 docker 的 K8s 节点自动回退 nerdctl -n k8s.io load / ctr -n k8s.io images import
  ./deploy/unideployctl.sh offline-bundle --load unideploy-offline-images.tar.gz

  # 3) 在离线目标机直接一键安装（检测到本地已存在 unideploy/backend:local 与 frontend:local 时自动跳过在线构建！）
  ./deploy/unideployctl.sh preflight
  ./deploy/unideployctl.sh install
  ```
- **DevSecOps 安全扫描 4 大镜像跨环境便携封装（可选）**：所有扫描器 Dockerfile 均已解除旧内网硬编码，换新环境可直接联网自建或导出离线包，详见 [PORTABLE_IMAGES_AND_YAML_GUIDE.md](PORTABLE_IMAGES_AND_YAML_GUIDE.md)：
  ```bash
  # 新环境联网构建并推送至新 Harbor（本地无旧机产物时自动从官方源下载 CLI/Bundle）
  SCANNER_REGISTRY_PREFIX=harbor.new-env.local/base bash deploy/docker/scanners/build-and-push.sh
  # 或仅本地构建并导出纯内网离线镜像归档
  bash deploy/docker/scanners/build-and-push.sh --local-only --export ./unideploy-scanners-offline.tar.gz
  ```

### 3. 一键安装与日常生命周期运维

```bash
# 1) 环境、宿主机端口占用、磁盘空间与外置中间件 TCP 连通性预检
./deploy/unideployctl.sh preflight

# 2) 一键安装（首次生成 deploy/.unideploy.secrets 与内置 PG TLS 证书，预建 ./data/{artifacts,backups} 权限并等待 /readyz 就绪）
./deploy/unideployctl.sh install

# 3) 常用运维管理命令
./deploy/unideployctl.sh status                    # 查看服务容器 / K8s 工作负载与 /readyz 健康状态
./deploy/unideployctl.sh logs unideploy-backend    # 追踪后端日志
./deploy/unideployctl.sh restart                   # 重启服务栈（K8s 执行滚动重启）
./deploy/unideployctl.sh stop                      # 暂停服务（保留数据卷与机密种子）
./deploy/unideployctl.sh backup                    # 将 PostgreSQL dump 与 .unideploy.secrets 捆绑打包备份（含 SHA256 校验清单）
./deploy/unideployctl.sh upgrade [--build]         # 拉取新代码/新镜像后只读复用机密种子平滑升级（--build 强制从本地源码重编）
```

首次启动后端会自动执行内嵌 SQL 迁移建表（默认 `DB_AUTO_MIGRATE=false`、`DB_MIGRATE_ENABLED=true`，按 `schema_migrations` 顺序应用全部 89 个脚本至 `0090`）并创建初始管理员（初始强随机口令见 `deploy/.unideploy.secrets` 中的 `INIT_ADMIN_PASSWORD`）。

### 4. 验证

```bash
curl -s http://127.0.0.1:8080/healthz          # {"status":"ok"}
curl -s -o /dev/null -w "%{http_code}\n" http://127.0.0.1/   # 200
```

浏览器打开 `http://<服务器IP>`（或 `CORS_ORIGINS` 配置的地址），使用初始管理员登录。**立即修改默认密码**。

### 5. 防火墙（UFW）

```bash
sudo ufw allow 22/tcp
sudo ufw allow 80/tcp        # Web 入口
# 8080/5432 不要对公网开放；如需内网访问：sudo ufw allow from 10.0.0.0/8 to any port 8080
sudo ufw enable
```

### 6. HTTPS（可选，有域名时）

宿主机再起一个 Nginx/Caddy 做 TLS 终结，反代到 80 端口；或直接改造 compose 中 frontend 的 nginx 挂载证书。以宿主机 Nginx + certbot 为例：

```bash
sudo apt-get install -y nginx certbot python3-certbot-nginx
sudo tee /etc/nginx/sites-available/unideploy >/dev/null <<'EOF'
server {
    listen 80;
    server_name unideploy.example.com;
    location / {
        proxy_pass http://127.0.0.1:80;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
EOF
sudo ln -s /etc/nginx/sites-available/unideploy /etc/nginx/sites-enabled/
sudo nginx -t && sudo systemctl reload nginx
sudo certbot --nginx -d unideploy.example.com
```

配置 DNS 后将 `CORS_ORIGINS` 改为 `https://unideploy.example.com` 并 `docker compose up -d` 重建后端。

### 7. 集成回调地址（按需配置）

部署完成后，若使用对应集成能力，将以下地址填入外部系统（域名需公网/内网可达）：

| 集成 | 回调地址 | 配置位置 |
| --- | --- | --- |
| ArgoCD 状态回传 | `https://<域名>/api/v1/webhooks/argocd` | 通知转发服务/脚本，Header `X-ArgoCD-Webhook-Token` = `ARGOCD_WEBHOOK_TOKEN` |
| Jenkins 构建回调 | `https://<域名>/api/v1/webhooks/jenkins` | Jenkins Job → Notification Plugin（JSON 格式） |
| Git push 自动构建 | `https://<域名>/api/v1/webhooks/git` | GitHub/GitLab Webhook，Secret = `GIT_WEBHOOK_SECRET` |

**ARGOCD_WEBHOOK_TOKEN 生产必配**（K8s 形态在 `unideploy-secrets` 中填随机长随机串，如 `openssl rand -hex 32`）：

- 该路由**仅在配置了令牌时注册**（router 条件挂载）；不配置 = 接口不存在（404），部署状态完全依赖平台对 ArgoCD 的主动轮询（多副本下轮询由 leader 单点执行），不影响正确性、只影响状态刷新时效；
- 配置后接口走 `X-ArgoCD-Webhook-Token` 头的恒定时间比对校验（`handler/webhook_handler.go`），令牌错误一律 401；
- 轮换：更新 `unideploy-secrets` 后重启 backend 生效，ArgoCD 侧转发配置同步更新，注意轮换窗口内回传会 401（平台轮询兜底，不丢状态）。

### 8. 数据库 TLS 与证书（Compose 形态）

compose 中 postgres 以 `ssl=on` 启动，`pg_hba.conf` 仅放行 `hostssl`（非 TLS 的 TCP 连接一律拒绝；本地 socket 保留给容器内健康检查/运维）。证书文件缺失时容器无法启动，本地开发由 `deploy/start-local.sh` 自动生成，生产按下述命令生成：

```bash
cd deploy/data/postgres-tls
# CN/SAN 必须是 compose 服务名 postgres——verify-full 靠它校验主机名
openssl req -new -x509 -days 3650 -nodes -subj "/CN=postgres" \
  -addext "subjectAltName=DNS:postgres" \
  -keyout server.key -out server.crt
# 官方镜像要求私钥属主 postgres(uid 999) 且 0600（Linux 生产执行；
# compose 已在容器启动前复制并修正属主/权限，此步为纵深防御）
chown 999 server.key && chmod 600 server.key
```

- 证书/私钥本地生成，不入库（.gitignore 保护）；`pg_hba.conf` 入库（`deploy/data/postgres-tls/pg_hba.conf`），仅放行 TLS + `scram-sha-256`。
- backend 默认 `DB_SSLMODE=require`（加密传输、不校验证书）。

**生产推荐**：改用 `verify-full`（强制校验服务器证书链与主机名），在 `deploy/.env` 配置：

```bash
DB_SSLMODE=verify-full
DB_SSLROOT_CERT=/etc/ssl/db-ca.crt
```

并在 `docker-compose.override.yml`（新建）中为 backend 服务加 CA 挂载：

```yaml
- ./data/postgres-tls/ca.crt:/etc/ssl/db-ca.crt:ro
```

自签名场景可直接用 `server.crt` 充当 CA（它既是证书又是签发者）。验证（密码经 `PGPASSWORD` 传入，不进 shell history / ps）：

```bash
PGPASSWORD="$(grep '^DB_PASSWORD=' .env | cut -d= -f2-)" \
docker compose exec postgres psql "host=postgres user=unideploy dbname=unideploy sslmode=verify-full sslrootcert=/etc/ssl/db-ca.crt" \
  -c "select ssl, version from pg_stat_ssl where pid = pg_backend_pid()"   # 期望 ssl = t
```

> 不要直接改 `docker-compose.yml`（产物文件，升级会被覆盖）：放行 CA 挂载等本地调整写 `docker-compose.override.yml`，compose 会自动叠加。

已验证的 TLS 验收矩阵（compose 内 `postgres:15` 客户端实测）：

| 场景 | 连接串 | 结果 |
| --- | --- | --- |
| verify-full + 正确 CA/主机名 | `host=postgres sslrootcert=server.crt` | 成功，`pg_stat_ssl` 显示 `TLSv1.3` |
| 主机名不匹配（按容器 IP 连接） | `host=172.x.x.x sslrootcert=server.crt` | 拒绝：证书名 `postgres` 与 IP 不匹配 |
| CA 不受信（`sslrootcert=system`） | 系统根证书 | 拒绝：`certificate verify failed` |
| 明文连接 | `sslmode=disable` | 拒绝：`pg_hba.conf` 无 `no encryption` 条目 |

> release 模式下 `DB_SSLMODE=disable/allow/prefer` 一律拒绝启动（`prefer` 在服务端不支持 SSL 时会静默明文回退，不能视为加密）。

### 9. 生产配置强校验（release 启动即失败，生产就绪第 20 项）

`APP_MODE=release` 时 backend 在启动阶段校验下列配置，不满足直接退出（错误日志含具体变量名），避免带病上线：

| 变量 | release 拒绝条件 |
| --- | --- |
| `DB_AUTO_MIGRATE` | 设为 `true`（全模式拒绝，统一使用内嵌 SQL 迁移） |
| `DB_SSLMODE` | 非 `require`/`verify-ca`/`verify-full`（`disable`/`allow`/`prefer`/未知值） |
| `DB_SSLROOT_CERT` | `verify-ca`/`verify-full` 时为空 |
| `DB_PASSWORD` | 空、已知默认值（`unideploy`/`minioadmin`/`change-me-strong-password`/`admin123`…）或占位符（`<...>`、`change-me-*`、`replace-with-*`、`your-*`） |
| `INIT_ADMIN_PASSWORD` | 同上 |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` | 启用对象存储（`ARTIFACT_STORAGE_BACKEND=s3` 或配置了 `S3_ENDPOINT`）时为空/默认值/占位符 |
| `S3_ENDPOINT`/`S3_ACCESS_KEY`/`S3_SECRET_KEY` | `ARTIFACT_STORAGE_BACKEND=s3` 时任一缺失 |
| `JWT_SECRET` | 缺失、短于 32 字节、或命中弱默认值/占位符 |
| `JWT_TTL` | 超过 `24h` 上限（默认 `8h`；吊销名单兜底 TTL 24h，超长 Token 会吊销到期后复活） |
| `SECRET_ENCRYPT_KEY` | 缺失或格式非法（解码后非 32 字节，dev/release 双模式拒绝） |
| `METRICS_TOKEN` | 缺失或命中弱默认值/占位符 |
| `REDIS_ADDR` / `REDIS_PASSWORD` | 多副本（配置 `POD_NAMESPACE`）时 `REDIS_ADDR` 缺失；配置了 `REDIS_ADDR` 时 `REDIS_PASSWORD` 为空/弱默认值/占位符 |
| `OAUTH2_ISSUER` 及 OAuth2 必填项 | `OAUTH2_ENABLED=true` 时 `OAUTH2_CLIENT_ID`/`CLIENT_SECRET`/`AUTH_URL`/`TOKEN_URL`/`USERINFO_URL` 缺失，或无法解析有效 `OAUTH2_ISSUER` |
| 通知 Webhook URL（钉钉/飞书/企微） | release 模式下非 `https://` 协议（dev 模式告警放行） |
| `OUTBOUND_WEBHOOK_ALLOWLIST` | 含非法 CIDR/IP/主机名条目（全模式前缀/语法校验 fail-fast） |
| 布尔 / 整数 / 时长型环境变量 | release 模式下解析失败（如非法 bool/int/duration）直接 fail-fast 退出，不静默回退默认值 |

`deploy/k8s/secrets.yaml` 中的 `<placeholder-*>` 值会在 release 启动时被识别并拒绝，未替换的清单无法上线。本地开发（`APP_MODE=debug`）保持宽松，compose 中 `unideploy`/`change-me-*` 等开发默认值可继续使用。

### 10. 上线前最易踩的部署坑检查清单

实际 UAT/生产落地中最常触发 403、阻断或限流误杀的配置项，上线前务必逐项核对：

| 检查项 | 踩坑症状 | 正确配置 |
| --- | --- | --- |
| **`CORS_ORIGINS`** | **K8s 形态未配置时 WebSocket/SSE 握手直接 403**（Origin 校验拦截）或前端跨域失败 | 必须填浏览器实际访问的完整源（含协议与非默认端口，如 `https://unideploy.prod.example.com`，多源逗号分隔） |
| **`REGISTRY_ALLOW_PRIVATE_ENDPOINTS=true`** | 内网自建 Harbor 在 release 模式验证凭证 / 拉 Tag 报「域名解析到内网/回环地址」 | 内网私有镜像仓库**必配** `REGISTRY_ALLOW_PRIVATE_ENDPOINTS=true`（链路本地/云元数据 `169.254.169.254` 仍硬拒绝） |
| **`OUTBOUND_WEBHOOK_ALLOWLIST`** | 通知渠道、平台出站 Webhook 或 DAG 通知节点指向内网网关/机器人时被 SSRF 防线拦截 | 按最小范围配置 CIDR/IP/精确主机名（如 `10.20.0.0/16,alertgw,hook.corp.example.com`），不要配过宽私网段 |
| **`TRUSTED_PROXIES`** | 部署在 Nginx/Ingress/SLB 之后未配置时，平台看到的来源 IP 全为代理 IP，任意几人输错密码即导致**全员登录限流误杀** | 配置实际反代出口 IP 或网段（如单机本机 Nginx 配 `127.0.0.1`，K8s 配 Ingress Controller Pod 网段），禁止 `0.0.0.0/0` |
| **目标集群最小 RBAC（含 HPA/金丝雀/CronJob 触发）** | 存量接管执行阶段触发 HPA fail-closed 拦截、1-Pod 金丝雀创建 `403` 或手动触发 CronJob `403` | 在被管理集群应用最新版 `deploy/k8s/target-cluster-rbac.yaml`（对 `secrets` 保持 0 读权限，包含 `autoscaling` `list`、`apps/deployments` 金丝雀写权限及 `batch/jobs` `create` 权限） |
| **`native-builder-rbac.yaml`（含借用构建集群主体）** | 跨命名空间或借用目标业务集群做构建池（`build_env_id`）触发构建报 `403 Forbidden` | 应用最新版 `deploy/k8s/native-builder-rbac.yaml`（已涵盖 `unideploy` / `unideploy-dev` / `unideploy-prod` 的 `unideploy-backend` 及借用集群 `unideploy-system/unideploy-target-operator` 四主体） |
| **NetworkPolicy：`unideploy-builds` 企业内网与 MinIO 出站** | 构建拉取企业内网自建 GitLab/Harbor 超时，或 `git_clone` 上传工作区到 `unideploy-minio:9000` 超时 | `unideploy.yaml` 默认 `build.allow_private_egress: true` 自动放行 RFC1918 内网出站（仍封禁 `169.254.0.0/16` 云元数据）；纯手工 apply `native-builder-netpol.yaml` 时需为内网 GitLab/Harbor 补充 `ipBlock` |
| **模块与生产容器操作开关** | 找不到侧边栏「制品管理」，或生产环境点 Pod 在线终端/网络探测报 `403` | `ARTIFACTS_ENABLED` 默认 `false`、`SSH_DEPLOY_ENABLED` 默认 `true`；生产环境只读 Pod 日志（含 `--previous`）与事件已默认按 `pods:logs` 开放，仅在线终端（`exec`）/网络探测（`network-test`）受单环境 `allow_pod_exec` 或全局 `POD_PROD_OPERATIONS_ENABLED`（默认 `false`）保护 |
| **纯 HTTP 访问下登录闪回登录页（`COOKIE_SECURE`）** | 未配 HTTPS 的内网环境登录后浏览器拒存 Cookie 立即跳回登录页 | 生产推荐配 HTTPS 反代（透传 `X-Forwarded-Proto: https`）；纯 HTTP 内网验证可在 `unideploy.yaml` 设 `platform.cookie_secure: "false"`（或 `COOKIE_SECURE=false`） |
| **`ALERTGW_SHARED_TOKEN`** | Alertmanager 推送到 `alertgw` 返回 401 Unauthorized，或告警网关被未授权调用 | 在 `deploy/.env.local` / Secret 中设置强随机 `ALERTGW_SHARED_TOKEN`，并确保 Alertmanager 与 `alertgw` 两侧同源配置 |

对象存储连通性验收：运行一次含 `git_clone` 节点的 DAG（对象经预签名 PUT 上传、下游 `buildkit source=upstream` 经预签名 GET 下载）。首次接入时也可用 `mc` 等兼容 S3 客户端确认桶可写、预签名 URL 可读。第 20 项验收使用平台同一 `storage.Client` 代码路径实测：预签名 PUT 上传 54B → 预签名 GET 下载内容一致 → 删除对象，输出 `PASS`。

---

## 方式二：原生部署（二进制 + systemd + Nginx）

### 1. 安装基础软件

```bash
sudo apt-get update
sudo apt-get install -y curl git nginx postgresql postgresql-contrib build-essential

# Go 1.25（官方 tar 包）
curl -fsSL https://go.dev/dl/go1.25.0.linux-amd64.tar.gz | sudo tar -C /usr/local -xz
echo 'export PATH=$PATH:/usr/local/go/bin' | sudo tee /etc/profile.d/go.sh
source /etc/profile.d/go.sh && go version

# Node.js 20（NodeSource）
curl -fsSL https://deb.nodesource.com/setup_20.x | sudo -E bash -
sudo apt-get install -y nodejs
```

### 2. PostgreSQL

```bash
sudo systemctl enable --now postgresql
# 请先确认本机 PostgreSQL 已启用 ssl = on（Ubuntu 官方包默认已生成 snakeoil 证书并开启 SSL）
# 生成数据库强密码：openssl rand -hex 24
sudo -u postgres psql <<'SQL'
CREATE USER unideploy WITH PASSWORD '请替换为强随机数据库密码';
CREATE DATABASE unideploy OWNER unideploy;
SQL
```

### 3. 构建前后端

```bash
sudo mkdir -p /opt/unideploy && sudo chown $USER /opt/unideploy
git clone <你的仓库地址> /opt/unideploy/app

# 后端
cd /opt/unideploy/app/backend
CGO_ENABLED=0 go build -ldflags="-s -w" -o /opt/unideploy/unideploy ./cmd/server

# 前端（产物为静态文件）
cd /opt/unideploy/app/frontend
npm ci --no-fund --no-audit
npm run build
sudo mkdir -p /var/www/unideploy
sudo cp -r dist/* /var/www/unideploy/
```

### 4. 环境变量

```bash
# 提前生成强随机密钥（切勿填入 change-me-* / <...> 占位串，release 模式会直接拒绝启动）：
#   DB_PASSWORD / INIT_ADMIN_PASSWORD / METRICS_TOKEN: openssl rand -hex 24
#   JWT_SECRET:         openssl rand -hex 32
#   SECRET_ENCRYPT_KEY: openssl rand -base64 32
sudo mkdir -p /etc/unideploy
sudo tee /etc/unideploy/unideploy.env >/dev/null <<'EOF'
APP_MODE=release
SERVER_PORT=8080
LOG_LEVEL=info
CORS_ORIGINS=https://unideploy.example.com
TRUSTED_PROXIES=127.0.0.1

DB_HOST=127.0.0.1
DB_PORT=5432
DB_USER=unideploy
DB_PASSWORD=请替换为上面创建数据库用户时的强随机密码
DB_NAME=unideploy
DB_SSLMODE=require
DB_AUTO_MIGRATE=false
DB_MIGRATE_ENABLED=true

JWT_SECRET=请替换为_openssl_rand_-hex_32_输出
JWT_TTL=8h
SECRET_ENCRYPT_KEY=请替换为_openssl_rand_-base64_32_输出
METRICS_TOKEN=请替换为_openssl_rand_-hex_24_输出
INIT_ADMIN_USERNAME=admin
INIT_ADMIN_PASSWORD=请替换为强随机管理员密码

NOTIFICATION_PROVIDER=none
APPROVAL_EXPIRE_HOURS=48
DEPLOYMENT_STALE_THRESHOLD_DAYS=7
EOF
sudo chmod 600 /etc/unideploy/unideploy.env
sudo chown unideploy /etc/unideploy/unideploy.env
```

### 5. systemd 服务

```bash
sudo useradd --system --shell /usr/sbin/nologin unideploy
sudo chown unideploy /opt/unideploy/unideploy

sudo tee /etc/systemd/system/unideploy.service >/dev/null <<'EOF'
[Unit]
Description=UniDeploy backend
After=network.target postgresql.service
Wants=postgresql.service

[Service]
User=unideploy
Group=unideploy
EnvironmentFile=/etc/unideploy/unideploy.env
ExecStart=/opt/unideploy/unideploy
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
ProtectSystem=strict
ReadWritePaths=/opt/unideploy

[Install]
WantedBy=multi-user.target
EOF

sudo systemctl daemon-reload
sudo systemctl enable --now unideploy
curl -s http://127.0.0.1:8080/healthz
```

### 6. Nginx（前端静态 + API 反代）

```bash
sudo rm -f /etc/nginx/sites-enabled/default
sudo tee /etc/nginx/sites-available/unideploy >/dev/null <<'EOF'
server {
    listen 80;
    server_name unideploy.example.com;

    root /var/www/unideploy;
    index index.html;

    location /api/ {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_http_version 1.1;
        proxy_read_timeout 300s;
    }

    # 前端 history 路由回退
    location / {
        try_files $uri $uri/ /index.html;
    }
}
EOF
sudo ln -s /etc/nginx/sites-available/unideploy /etc/nginx/sites-enabled/
sudo nginx -t && sudo systemctl enable --now nginx && sudo systemctl reload nginx
```

HTTPS 同方式一第 6 步（certbot --nginx）。

---

## Redis（多副本必配）

- **何时必须**：多副本部署（K8s `POD_NAMESPACE` 选主形态 / compose `--scale`）必须配置 `REDIS_ADDR`——WS 一次性票据、登录限流计数、JWT 会话吊销名单、GitOps 分布式锁都依赖跨副本共享；置空时退回单副本内存模式（GitOps 并发锁与登出吊销名单仅单副本安全）
- **认证**：`REDIS_PASSWORD` 必配（生产），redis 服务端 `requirepass` 与 backend 连接同源同一变量。K8s 形态在 `deploy/k8s/secrets.yaml` 的 `REDIS_PASSWORD` 条目（redis 容器与 backend 经其注入，两侧自动一致）；compose 形态在 `deploy/.env`
- **持久化语义（内置 Redis 组件标配 PVC）**：Redis 存储短生命周期票据（60s TTL）、限流计数（15m TTL）、分支级 GitOps 锁租约（`gitops:lock:<repo>#<branch>`）与 **JWT 登出吊销名单**（≤ 24h）并开启 AOF（`everysec`）：
  - `deploy/components/redis/redis.yaml` 默认创建 1Gi `PersistentVolumeClaim`（`unideploy-redis-data`）并显式配置 **`strategy: { type: Recreate }`**——既防止 RWO 单卷在滚动更新时跨节点 Multi-Attach 卡死，又确保 Redis Pod 重建后未过期的 JWT 登出吊销记录绝不丢失；当 `unideploy.yaml` 配置 `k8s.storage_class` 时，`unideployctl.sh` 自动为该 PVC 注入对应 StorageClass。
- **不可用时的降级行为**：WS 票据与 JWT 吊销校验 fail-closed；登录限流自动降级为各副本进程内存实现（限流能力保留，仅不再跨副本共享）；GitOps 锁等待超时快速失败（业务重试即可）

### Redis 监控指标

- **`unideploy_redis_up`**（Gauge，每副本独立暴露）：后端每 10 秒 Ping 一次 Redis 刷新，`1`=正常、`0`=异常
- **指标语义**：
  - `REDIS_ADDR` 未配置（单副本模式不需要 Redis）→ 恒为 `1`，不触发告警
  - 配置了但不可用（含启动时 Ping 失败降级的单实例形态）→ `0`，如实反映故障
- **告警规则**（`deploy/prometheus/alerts.yml` 的 `RedisDown`）：`unideploy_redis_up == 0` 持续 1 分钟，severity=critical——多副本部署下分布式锁失效意味着跨副本 GitOps 写互斥丢失，必须尽快恢复
- **告警来源说明**：多副本（K8s）形态下 Redis 崩溃通常伴随 backend 连锁报错 + K8s 自愈重启，Prometheus 侧另有 target down 告警兜底；`unideploy_redis_up == 0` 覆盖的是「Redis 活着但 backend 连不上」（认证错误、网络分区、连接池耗尽）与单实例形态无外部兜底的场景，两层告警互补而非重复

---

## 登录会话（JWT）与吊销

- **短效会话**：`JWT_TTL` 默认 `8h`（release 建议 2～8h，**硬上限 `24h`**，超过 24h 在 release 模式直接拒绝启动）。Token 经 HttpOnly Cookie 下发，携带唯一 `jti`
- **续期**：`POST /api/v1/auth/refresh`（需登录态）签发新 Token 并把旧 `jti` 立即写入吊销名单——旧凭据续期后不可再用，不存在「无限展期」的双活会话。前端可在接近过期时调用，刷新 Cookie
- **登出**：`POST /api/v1/logout` 吊销当前 `jti`（仅本会话，其他设备不受影响）并清 Cookie；吊销存储不可用时返回 503 且不清 Cookie（客户端重试），不产生「假登出」
- **全局吊销**：改密、禁用/删除用户、解绑 SSO 身份会递增 `users.token_version`，该用户全部已签发 Token 与未消费 WS 票据即时 401；权限变更由权限守卫按请求实时判定
- **一致性**：WebSocket 握手（`AuthWS`）对 Authorization 头与一次性票据走同一吊销校验——票据负载携带 `jti`，签发后登出即拒
- **Redis 故障策略（fail-closed）**：吊销名单不做本地缓存，鉴权每次回查；Redis 不可达时登录态请求一律 **503「会话状态校验失败」**（`/readyz` 同时 503 摘流），不放行隐藏授权窗口。单副本未配 Redis 时使用进程内存名单，重启后吊销记录清空——重启不会恢复已登出的旧 Token 可用性，因为登出客户端已丢弃凭据，但**严格多副本/跨重启语义必须配置 Redis**
- **运维**：吊销记录按 Token 剩余有效期自动过期（Redis `EX` / 内存惰性清理），无需清理任务

---

## 网络边界（NetworkPolicy）

平台命名空间清单 `deploy/k8s/networkpolicy.yaml`（已纳入 base，dev/prod overlay 自动跟随目标命名空间）：

| 来源 | 目标 | 端口 | 说明 |
|:--|:--|:--|:--|
| `ingress-nginx` 命名空间 | frontend / backend | 8080（两者容器端口） | 唯一外部入口；`/api` 直连后端 |
| `monitoring` 命名空间 | backend | 8080 | Prometheus 抓取 `/metrics`（路径无法在 L3/4 策略中区分，视为受信监控面） |
| backend、backup、restore Pod | postgres | 5432 | 数据面写/读与备份恢复 |
| backend | redis | 6379 | 票据/限流/会话吊销名单/GitOps 锁 |
| backend、backup、restore（`unideploy-db-restore`）Pod、以及 `unideploy-builds` 命名空间 | minio | 9000 | 制品存储 / 异地备份上传恢复 / DAG `git_clone` 与 `buildkit` 工作区对象读写（9001 控制台不开放入站） |
| 其余来源 | 全部平台 Pod | — | 默认拒绝（`unideploy-default-deny-ingress`） |

- **出站有意不设默认拒绝**：后端必须访问用户配置的外部系统（Git/镜像仓库、Webhook、ArgoCD、SMTP/LDAP/OAuth IdP），逐个白名单不现实。风险由 SSRF 校验（Webhook/端点守卫）与上表数据面入站矩阵承担；构建 Pod 的出站独立默认拒绝。
- **构建网络边界**（`deploy/k8s/native-builder-netpol.yaml`）：`unideploy-builds` 命名空间默认拒绝全部入站（开启常驻 `buildkitd` 时由 `buildkitd-daemon.yaml` 仅放行同命名空间构建 Pod 访问 TCP `1234`），出站放行 DNS（`kube-system:53`）、平台内置 MinIO（`:9000`）与公网 `22/80/443`，始终封禁 `169.254.0.0/16` 链路本地云元数据。
- **企业内网自建 GitLab / Harbor / MinIO 放行**：通过 `unideployctl.sh` 部署时，`unideploy.yaml` 默认 `build.allow_private_egress: true`，会自动额外部署 `unideploy-builds-allow-private-egress` 放行 RFC1918 私有网段（平台自身 DB/Redis 仍受平台命名空间入站 NetworkPolicy 严格隔离）；若需纯公网零信任隔离可设为 `build.allow_private_egress: false`，或手工按最小网段补充 `ipBlock`。
- **监控命名空间**：Prometheus 不在 `monitoring` 时，调整 `unideploy-allow-backend-metrics` 的 `namespaceSelector`。
- **CNI 必须执行策略**：Calico/Cilium/Antrea 等支持；不执行 NetworkPolicy 的 CNI（如未装策略控制器的 flannel）会让本清单静默失效——这不是「看起来配了就行」的配置。

### 网络边界验证

```bash
# 1) 策略已下发
kubectl -n unideploy get networkpolicy
kubectl -n unideploy-builds get networkpolicy

# 2) 合法路径：后端 → postgres/redis 必须通
kubectl -n unideploy exec deploy/unideploy-backend -- sh -c \
  'nc -z -w3 unideploy-postgres 5432 && nc -z -w3 unideploy-redis 6379 && echo OK'

# 3) 构建 Pod 横向访问必须被拒（输出应为超时/拒绝，而不是连接成功）
kubectl -n unideploy-builds run netcheck --rm -i --restart=Never \
  --image=busybox:1.36 -- sh -c \
  'nc -z -w3 unideploy-postgres 5432; echo "postgres exit=$?"; \
   nc -z -w3 unideploy-redis 6379; echo "redis exit=$?"; \
   wget -q -T3 -O- http://unideploy-backend:8080/healthz; echo "backend exit=$?"'

# 4) 构建 Pod 公网出站必须通（拉依赖/镜像）
kubectl -n unideploy-builds run netcheck-pub --rm -i --restart=Never \
  --image=busybox:1.36 -- wget -q -T5 -O- https://example.com | head -1
```

- **探针例外**：kubelet 探针来自节点本地，主流 CNI 不把其纳入 Pod 网络策略；若集群 CNI 版本较旧导致探针被拒，需为节点网段补入站放行（记录在变更单）。
- **IPv6**：构建出站规则仅含 IPv4 公网段，双栈集群的 IPv6-only 目标默认拒绝；需要时追加 `ipBlock`。

---

## 容量与弹性（HPA）

### 连接预算（先于扩缩容确定）

| 资源 | 单副本上限 | 副本上限 | 总量 | 服务端上限 | 余量 |
|:--|:--|:--|:--|:--|:--|
| PostgreSQL 连接 | `DB_MAX_OPEN_CONNS=20` | HPA max 4 | 80 | `max_connections=100`（StatefulSet args 锚定） | 20：备份 pg_dump、恢复、迁移、人工 psql |
| Redis 连接 | go-redis 单客户端池（CPU limit 1 → 约 10） | 4 | ~40 | Redis `maxclients`（默认 10000） | 充裕；锁/票据/限流共用同一客户端 |
| 构建并发 | ResourceQuota pods 8 / 4 并发 | — | 与平台副本独立 | 节点容量 | 构建不受后端 HPA 影响 |

调整 HPA `maxReplicas` 或 `DB_MAX_OPEN_CONNS` 时必须复核 `maxReplicas × DB_MAX_OPEN_CONNS < 100 − 运维余量`；备份/恢复 CronJob 与迁移 Job 也占用连接。

### HPA 配置（仅 prod）

`deploy/overlays/prod/hpa.yaml`：后端与前端各 min 2 / max 4，CPU 目标 70%（相对 requests）；扩容窗口 0s（一次最多翻倍或 +2），缩容 300s 稳定窗口且每 60s 最多缩 1 副本——避免 SSE/WS 长连接集中断开与毛刺震荡。

- **前置**：集群须部署 metrics-server（`kubectl top pods -n unideploy-prod` 有数据）。没有指标时 HPA 保持 `minReplicas`，不会破坏运行，但也**不会扩容**——此时按下方人工扩容方案执行。
- **后台任务不重复**：恢复扫描、审计补派、清理等后台任务经 K8s Lease 选主（`POD_NAMESPACE`）收敛到单副本，扩缩容只影响 HTTP/WS 承载副本，长任务不会随副本数重复执行。滚动更新期间新旧 leader 有续约/接管语义，最长接管窗口见 `docs/archive/E5_DRILL_RECORD.md` 的选主演练。
- **滚动更新**：`backend-pdb.yaml` 维持 `minAvailable=1`（至少 1 副本在线），配合 40s 宽限期与 preStop 摘流，扩缩容与发布互不抢占。

### 验证

```bash
kubectl -n unideploy-prod get hpa
kubectl -n unideploy-prod top pods
# 连接实测（不超过预算）
kubectl -n unideploy-prod exec statefulset/unideploy-postgres -- \
  psql -U unideploy -d unideploy -c \
  "SELECT state, count(*) FROM pg_stat_activity GROUP BY state;"
```

扩容验证：对 staging 施加阶梯负载（k6/hey 打 `/api/v1/dashboard` 与一次部署提交），记录 HPA 触发时的 QPS、p95 延迟与 CPU；缩容验证：停止负载后观察 5 分钟内逐副本回落到 min。

### 容量基线与人工扩容方案

- **现状**：生产默认 2 副本（HPA min），单副本 requests 250m/256Mi、limits 1C/512Mi。该配置保证可用性与滚动更新，不代表已压测饱和点。
- **压测基线（发布前在 staging 记录后回填）**：读路径 QPS@p95、部署提交吞吐、SSE/WS 并发连接数、PostgreSQL `pg_stat_activity` 峰值、Redis `INFO clients` 峰值。没有这组数据时**不要**调大 maxReplicas。
- **人工扩容（metrics-server 不可用或压测表明 CPU 非瓶颈时）**：
  ```bash
  kubectl -n unideploy-prod scale deploy/unideploy-backend --replicas=<N>
  kubectl -n unideploy-prod scale deploy/unideploy-frontend --replicas=<N>
  ```
  扩容前确认节点剩余 CPU/内存 ≥ N × requests，并复核连接预算不等式；扩容后确认 `/readyz` 与 `/metrics` 均正常。
- **长连接注意**：SSE/WS 客户端在副本切换时会重连；缩容窗口已按 5 分钟稳定 + 每分钟 1 副本设计，突发流量下优先扩容而非缩容。

---

## 备份与恢复

### 备份策略

| 层 | 频率 | 保留 | 载体 |
|:--|:--|:--|:--|
| PVC 本地 | 每日 02:00（Asia/Shanghai） | 最近 7 份 | `unideploy-db-backup` PVC（5Gi） |
| 对象存储（**生产必配**） | 每日 02:00 备份后自动上传 | 30 天（`rclone delete --min-age 30d`，按对象修改时间） | S3 兼容（AWS S3 / MinIO / OSS / COS，经 rclone） |

- 实现见 `deploy/components/postgres/backup-cronjob.yaml`（`pg_dump -Fc` custom 格式，支持并行恢复）；备份失败 Job 标记 Failed，`backoffLimit: 0` 不重试堆积；**失败与停摆告警见 `deploy/prometheus/alerts-k8s.yml` 的 `unideploy-backup` 组**（DatabaseBackupJobFailed / Stale / NotSucceeding / absent 守卫，依赖 kube-state-metrics，5.2）
- **对象存储机制保留可选降级**（本地/演示形态可不配），但**生产环境必配**（P1-5.2）：PVC 与数据库同集群，磁盘故障时两者可能一起丢失——`s3.bucket_backup`（即 `S3_BUCKET`）为空 = 仅本地备份；配置 `S3_BUCKET` 后自动启用异地上传（当 `S3_BUCKET_LOOKUP=dns` 对接阿里云 OSS / 腾讯云 COS 时，脚本自动设置 `RCLONE_CONFIG_BACKUP_FORCE_PATH_STYLE=false`）
- 上传失败时本地文件保留（不进清理步骤）、Job 非零退出，人工从 PVC 补传即可
- **失败语义（生产就绪第 21 项）**：唯一同源脚本位于 `deploy/components/postgres/db-backup-cronjob.sh`（K8s 经 `deploy/components/postgres/kustomization.yaml` 的 `configMapGenerator` 挂载到 `/opt/scripts`，Compose `postgres-backup` 侧车直接只读挂载同一脚本）。以下情况一律非零退出、Job Failed、不写成功记录：S3 配了 bucket 但缺 `S3_ENDPOINT` 或 `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`；`pg_dump` 失败；dump 为空；上传失败（权限拒绝/网络故障同路径，且不执行远程清理）。远程清理失败只告警不染红（备份本身有效）。
- **成功分开记录**：PVC 下 `last_local_success`（时间戳/文件名/大小）与 `last_remote_success`（时间戳/URI/大小）分别写入，便于恢复时选择与排障核对"本地成功但异地失败"。
- 回归：`scripts/tests/test-db-backup-cronjob.sh`（32 项断言，桩 `pg_dump`/`rclone` 覆盖全部失败路径、7 份保留策略、`S3_BUCKET_LOOKUP=dns` Virtual-Hosted 寻址及同源脚本校验）；变更脚本后必须重跑。
- 一键捆绑备份与原子恢复（同时备份/恢复数据库与 `deploy/.unideploy.secrets` 加密种子，恢复前自动暂停 `unideploy-backend` 释放连接锁）：`./deploy/unideployctl.sh backup` 与 `./deploy/unideployctl.sh restore <bundle.tar.gz> --yes`。

### 恢复流程（手动 Job）

见 `deploy/k8s/restore-job.yaml`（文件头注释含完整命令）：

1. `sed` 替换 `BACKUP_FILE`（PVC 文件名或 `s3://` 全路径）后 `kubectl apply`——Job 创建前自动先做**安全备份**当前库（`pre_restore_<ts>.dump` 落 PVC，误恢复可回滚）
2. `pg_restore --clean --if-exists --exit-on-error` 恢复（对象级 drop 重建，**幂等**：同一份备份重复执行结果一致）
3. 自动验证：public schema 表数量 + users/roles/applications/deployment_records 关键表抽查
4. 演练完 `kubectl delete job unideploy-db-restore`（Job 不可变，重跑前必须删）

### 演练要求

- **建议每月一次**：对最近一份备份在测试环境走完整恢复 + 验证；备份不演练等于没有备份
- 演练记录留存：备份文件名、恢复耗时、抽查表数与行数、执行人
- 恢复期间平台只读（恢复覆盖主库数据）；演练库与生产库隔离

### Docker Compose / 单机定时备份速查

Compose / 原生单机形态推荐使用仓库自带 `scripts/db-backup/`（`backup.sh` / `verify.sh` / `restore.sh`），也可按需配置基础 crontab：

```bash
# 每日备份（crontab 示例：凌晨 2 点）
0 2 * * * docker exec unideploy-postgres pg_dump -U unideploy unideploy | gzip > /var/backups/unideploy-$(date +\%F).sql.gz

# 恢复
gunzip -c unideploy-2026-09-01.sql.gz | docker exec -i unideploy-postgres psql -U unideploy unideploy
```

> 务必另行备份 `SECRET_ENCRYPT_KEY`：丢失后环境中已加密的 kubeconfig / ArgoCD Token / 凭证将无法解密。

---

## 升级

```bash
cd /opt/unideploy/app
git pull

# 推荐（Compose / K8s 一键平滑升级：严格只读保留 deploy/.unideploy.secrets 与 deploy/.env.local）
./deploy/unideployctl.sh backup
./deploy/unideployctl.sh upgrade --build   # K8s 模式或已导入离线镜像包时无需 --build

# 原生 systemd 方式
cd backend && CGO_ENABLED=0 go build -ldflags="-s -w" -o /opt/unideploy/unideploy ./cmd/server
sudo systemctl restart unideploy
cd ../frontend && npm ci && npm run build && sudo cp -r dist/* /var/www/unideploy/
```

### 数据库迁移

- **开发 / compose / 生产 K8s 统一 SQL 路径**：默认 `DB_AUTO_MIGRATE=false`、`DB_MIGRATE_ENABLED=true`；后端启动时自动执行内嵌的 `backend/migrations/*.sql`（go:embed 打进二进制，与镜像版本严格配套）。旧配置 `DB_AUTO_MIGRATE=true` 会明确报错并拒绝启动，需在升级前改为 false。GORM AutoMigrate 仅供测试；只有 schema 已由外部流程管理时才显式关闭 `DB_MIGRATE_ENABLED`。执行器（`pkg/database/migrator.go`）语义：
  - 按 `schema_migrations` 版本表比对文件名前缀版本号，只执行未应用文件；重复启动跳过已应用版本，幂等；
  - 每文件单事务原子应用：DDL 与版本记录同事务提交，失败整体回滚、版本不落库，不存在半执行状态，重启自动重放（迁移脚本全部 `IF NOT EXISTS` / `IF EXISTS` 幂等）；
  - 含 `CREATE INDEX CONCURRENTLY`（不锁写，如 0033~0036、0045~0048、0076）的文件不能进事务块，执行器自动对该类文件走**词法安全 SQL 语句切分器**（`pkg/database/sql_split.go`，正确识别字符串、注释与 dollar-quote 内的分号，不会错切）逐语句非事务执行，并在完成后校验索引 `indisvalid`；
  - **0050 历史缺号说明**：迁移号 `0049` 之后直接为 `0051`（`0050` 为历史永久缺号，从未发布，详见 `backend/migrations/README.md`）。截至 v2.0 最新 `0090` 全量共 **89 个迁移文件**，migrator 按文件实际版本号升序执行，缺号属正常现象且禁止手工回填 `0050`；
  - Postgres advisory lock 互斥（try-lock 轮询）：滚动更新双副本同时启动时后到者等待先到者完成，不会并发竞争；
  - 存量库（AutoMigrate 或人工 psql 已建表、无版本表）首次接管会重放全部历史 SQL：幂等不等于无数据变更，0015 会按名称回填生产环境标记、0028 会回填接管同步状态、0049 会清理无效审批配置。升级前必须备份并在数据库副本演练，核对这些回填及唯一约束能否应用；不得盲目补录全部版本绕过接管；
  - 迁移失败进程 Fatal 退出（K8s 重启重试），schema 未就绪不起服务。K8s startupProbe 提供约 660 秒启动窗口，覆盖迁移执行器 10 分钟预算；启动探针通过前不执行存活/就绪探针。
- **手动 fallback（应急）**：`psql -f backend/migrations/NNNN_xxx.sql` 按文件名顺序逐文件执行；CONCURRENTLY 文件不得包在事务中。手动执行后须补录版本表 `INSERT INTO schema_migrations (version, name) VALUES (NNNN, 'NNNN_xxx.sql');`，否则下次启动会重放该文件；补录前须核对文件全部语句已成功执行，尤其是数据回填与非事务索引。
- **新增迁移规范**：文件名 `NNNN_描述.sql` 版本号递增；只增不删；语句必须幂等；严禁修改已发布的历史迁移文件。迁移与 GORM 模型有漂移门禁测试（`migration_drift_test`）与执行器集成测试（`migration_executor_test`），CI 强制比对。

## K8s 镜像发布（CI 自举，R26）

镜像由 CI 构建：默认分支 push 后，后端、前端、E2E 与配置扫描全部通过才构建并推送 GHCR；先推送 commit SHA 标签，再更新供 dev 跟随的 `:main` 别名。**手工 docker build / 改 yaml tag 的旧流程作废**，任何镜像变更都必须经由 CI 产出。

```bash
# 1) dev 环境：跟随 main 别名，直接渲染部署（tag 已在 overlays/dev 固定为 main）
kubectl apply -k deploy/overlays/dev

# 2) prod 环境：以 CI 推送的 git sha 发布（占位符必须替换，直接 apply 会拉取失败）
SHA=<git-commit-sha>
cd deploy/overlays/prod
kustomize edit set image "ghcr.io/<org>/unideploy-backend=ghcr.io/<org>/unideploy-backend:${SHA}"
kustomize edit set image "ghcr.io/<org>/unideploy-frontend=ghcr.io/<org>/unideploy-frontend:${SHA}"
kubectl apply -k .

# 3) GHCR 私有时为集群配置拉取凭证（imagePullSecrets，按集群现状接入）
kubectl create secret docker-registry ghcr-pull \
  --docker-server=ghcr.io --docker-username=<user> --docker-password=<PAT>

# 4) Native Builder 清单（仅启用原生构建引擎时需要；新集群首次部署或清单变更时执行，
#    日常滚动更新无需重复 apply）
kubectl apply -f deploy/k8s/native-builder-rbac.yaml
kubectl apply -f deploy/k8s/native-builder-netpol.yaml
kubectl apply -f deploy/k8s/native-builder.yaml
```

- `<org>` 为 GitHub 组织/用户名的小写形式（GHCR 路径必须全小写）。
- base 清单（`deploy/k8s/`）中的 `IMAGE_TAG_PLACEHOLDER` 仅为占位，禁止直接 apply base。
- **发布门禁（生产就绪第 23 项）**：`build-images` 的 `needs` 为 `backend`、`frontend`、`e2e`（Playwright 冒烟）、`config-scan`，并仅限 `push` 到 `main`。任一依赖失败、取消或因条件跳过，GitHub Actions 默认跳过下游 job——不会在测试未过时产出镜像（不写 `if: always()` 是刻意的）。
- `config-scan` 内容：`promtool check config`（compose/k8s 配置，规则文件按容器内绝对路径挂载、k8s bearer token 用占位文件）与 `check rules`（`alerts.yml` + `alerts-k8s.yml`）；`kubeconform -strict` 覆盖 base、`deploy/overlays/*`、5 份独立 K8s 清单（`native-builder*.yaml`、`buildkitd-daemon.yaml`、`target-cluster-rbac.yaml`）及 `unideployctl.sh --render-only` 渲染产物，并带未知字段负向样例——若 strict 未拒绝该样例则构建失败，防止"严格校验"空转。
- 备份脚本回归（`scripts/tests/test-db-backup-cronjob.sh`，32 项断言）同属 config-scan，备份失败语义变更必须同步更新断言。
- CI 的 `build-images` job 仅在默认分支 push 且所有门禁通过时运行；PR 只跑测试与配置扫描，不推送镜像。

## Native Builder 构建引擎

平台流水线支持 Jenkins 与原生构建（Native Builder）双引擎，按应用在流水线配置中选择。构建需要一个可调度的 K8s 集群承载构建 Job：**应用已绑定部署环境时构建集群=该环境集群**（使用环境表的 K8s kubeconfig，Docker Compose 形态的平台同样可用）；未绑定环境的存量应用回退「平台所在集群」（in-cluster 或 `BUILDER_KUBECONFIG`），两者都不可用时原生构建按钮因引擎未就绪报错，此类部署请继续使用 Jenkins 引擎。

### 工作原理

- 引擎实现位于 `backend/internal/native`，支持 **单次 Job 模式（`buildkit.mode: job`，默认）** 与 **常驻 `buildkitd` 守护池模式（`buildkit.mode: daemon`）** 双形态：
  - `job` 模式：每次构建渲染为一个 K8s Job（init 容器非特权浅克隆或拉取工作区 → 主容器 `BUILDKIT_IMAGE` 经 `buildctl-daemonless.sh` 构建并推送镜像，默认 `moby/buildkit:buildx-stable-1-rootless`）；
  - `daemon` 模式（推荐高频构建集群）：先执行 `./deploy/unideployctl.sh install-buildkitd` 在 `unideploy-builds` 部署常驻 `StatefulSet/buildkitd`（自动将 `unideploy-builds-quota` 的 `persistentvolumeclaims` 放宽至 `"2"` 并挂载 50Gi 本地层缓存 PVC，自动适配 `k8s.storage_class`），此后每次构建 Job Pod 降级为**完全非特权（`privileged: false`, `runAsNonRoot: true`）**通过 `buildctl --addr tcp://buildkitd.unideploy-builds.svc.cluster.local:1234` 极速构建；
  - 自适应远端缓存：自建 Harbor 默认开启 `--export-cache=type=registry,ref=<repo>:buildcache,mode=max`，华为云 SWR 自动切换 `type=inline`。
- **构建集群按环境解析与跨环境借用（`build_env_id`）**：所有环境均可直接复用本环境集群，或通过 `build_env_id` 指定借用独立测试/构建 K8s 集群（确保生产 K8s 集群保持 **0 特权构建 Pod**）；被借用的集群只需部署 `deploy/k8s/target-cluster-rbac.yaml` 与 `native-builder*.yaml`（`native-builder-rbac.yaml` 已内置授权 `unideploy-system/unideploy-target-operator`）。无环境绑定时回退 in-cluster 或 `BUILDER_KUBECONFIG`。
- Job 语义：`backoffLimit: 0`（失败不重试，重试归平台）、`activeDeadlineSeconds` 与平台轮询超时对齐、`ttlSecondsAfterFinished: 3600`（集群侧自清理）；构建规格支持 `small`（1C/2Gi）、`medium`（默认 2C/4Gi）、`large`（2C/8Gi）三档；构建凭证 Secret 由平台创建、构建结束即删除。
- 相关环境变量：`BUILD_NAMESPACE`（默认 `unideploy-builds`）、`BUILDKIT_IMAGE`（默认 `moby/buildkit:buildx-stable-1-rootless`）、`ALPINE_IMAGE`（Shell/SSH 部署/SSH 探测任务镜像，默认 `unideploy/alpine-ssh:v1`）、`GIT_CLONE_IMAGE`（默认 `unideploy/git-curl:v1`）、`BUILD_RESOURCE_PROFILE`（默认 `medium`）、`BUILD_CACHE_ENABLED`（默认 `true`）、`BUILDKIT_MODE` / `BUILDKIT_DAEMON_ADDR`、`BUILDKITD_TOML`、`BUILD_TIMEOUT_MINUTES`。

### 前置要求

1. **K8s 清单**：`kubectl apply -f deploy/k8s/native-builder-rbac.yaml`（构建命名空间 + ServiceAccount + Role/RoleBinding，权限覆盖 `jobs`、`pods/log`、`secrets` 含 `get/update`，并覆盖 `unideploy-dev`/`unideploy`/`unideploy-prod` 主体）、`kubectl apply -f deploy/k8s/native-builder-netpol.yaml`（构建命名空间默认拒绝出入站，若用 DAG `git_clone`→`buildkit` 需同时放通到 `unideploy-minio:9000`，见「网络边界（NetworkPolicy）」）与 `kubectl apply -f deploy/k8s/native-builder.yaml`（ResourceQuota/LimitRange 爆炸半径围栏）。这些文件均不纳入 base kustomization——base 的 `namespace: unideploy` 会把构建命名空间资源改写掉。**按环境构建时每个可能被流水线绑定的环境集群都要预先在各自集群 apply 这三份清单**（`unideploy-builds` 命名空间平台不会自动创建）；环境 kubeconfig 需具备在 `unideploy-builds` 内创建 jobs/secrets 与读 Pod 日志的权限，建议直接复用 RBAC 清单创建的 ServiceAccount 令牌。
2. **Harbor 凭证**：应用绑定镜像凭证（系统设置 → 镜像凭证），平台生成 `dockerconfigjson` Secret 挂载给 buildkitd 推送认证。Harbor 走 HTTP 或自签证书时必须配置 `BUILDKITD_TOML`。
3. **代码克隆授权**：代码克隆凭证已收敛至 **系统设置 → 构建凭证 → Git Token**（与 **系统设置 → GitOps 模板仓库** 职责分离，只读权限即可）。克隆凭证的「测试连接」与流水线编辑器的**分支/Tag 下拉**均按 git 协议验证（info/refs 协商，与构建容器内 clone 同链路，下拉直接从 ref advertisement 解析 refs/heads 与 refs/tags）——只读 Token 查 `GET /user` 或 REST branches API 会 403，属正常，不代表凭证不可用。**暂不支持 GitHub 私有仓**——未接入的仓库触发构建直接拒绝。

### 安全约束

- **特权模式**：BuildKit 以 `privileged: true` 运行（init 克隆容器同），等同节点 root。爆炸半径隔离依赖构建命名空间的三层围栏：
  - `ResourceQuota`：命名空间总量封顶（pods/CPU/内存），PVC 数量为 0；
  - `LimitRange`：未声明资源的容器自动补默认 request/limit；
  - 单次构建自身限额（job.go：request 500m/512Mi、limit 2C/2Gi、workspace 2Gi、cache 5Gi emptyDir）。
  - `NetworkPolicy`：构建命名空间默认拒绝全部出入站，仅放行 DNS 与公网 22/80/443，私有网段（含平台 DB/Redis/管理接口/K8s API）默认不可达；内网 GitLab/Harbor 需按「构建网络边界」显式加白。
- **可信构建范围（请据此划定安全边界）**：构建 Pod 以 privileged 运行等同节点 root——可经 hostNetwork/节点文件系统绕过 Pod 网络策略，NetworkPolicy 只能阻断「未逃逸」的横向移动。因此可信范围是**整个构建节点**而非单个 Pod：
  - 生产建议为构建命名空间绑定独立节点池（taint + 仅构建 Pod 容忍），平台副本不调度到该池；
  - 构建命名空间的 RBAC 已是后端所需最小集（jobs、pods、pods/log、secrets），构建 Pod 自身不挂 ServiceAccount Token（见 `internal/native/job.go` 的 `automountServiceAccountToken: false`），无法调用 K8s API；
  - 不要把平台数据库/Redis/对象存储/管理组件部署到构建节点池；节点池内任何同类工作负载都视为同一可信域。
- **Rootless 为何不可用**：默认镜像虽为 rootless 变体，但实机验证部分宿主机内核未开启 user namespaces（`unpriv_userns` 限制/禁用），buildkitd rootless 运行直接失败，故回落特权模式并以配额隔离补偿。

### 超时联动机制

`BUILD_TIMEOUT_MINUTES` 同时约束构建 Job 的 `activeDeadlineSeconds`，且 `PipelineService.pollTimeout` 已支持随 `BUILD_TIMEOUT_MINUTES` 动态热更新为 **`BUILD_TIMEOUT_MINUTES + 5m`**（5 分钟收敛缓冲，`backend/internal/service/pipeline_service.go`），不再受早期硬编码 30 分钟限制；调整构建超时后无需修改代码即可保持 Job 与轮询预算一致。

### 排障指南

- **Job 报 `OOMKilled`**：`kubectl -n unideploy-builds get pods -l unideploy.ai/pipeline-id=<id>` 查看构建 Pod，`kubectl -n unideploy-builds describe pod <pod>` 确认 `Last State: Terminated, Reason: OOMKilled`。构建内存超限，优先检查 Dockerfile 是否存在巨量层缓存或超大上下文；确认命名空间 `LimitRange`/`ResourceQuota` 未收紧后，调大 job.go 中 buildResourceRequests 的 memory limit（当前 2Gi）。
- **拉取镜像 `401`**：构建日志出现 `failed to resolve ... 401 unauthorized`，排查顺序：① 应用是否绑定了目标 registry 的镜像凭证；② 凭证内 `auth` 字段是否为 `user:password` 的 base64（平台生成侧无需人工处理，重点查凭证是否过期/密码轮换）；③ Harbor 走 HTTP/自签证书时 `BUILDKITD_TOML` 是否含 `[registry."harbor地址"] http = true` 或 CA 配置；④ 用凭证手工 `docker login` 验证账号本身有效性。

## 工作区对象与回收（DAG git_clone）

DAG 的 `git_clone` 节点在集群内浅克隆源码后打包上传对象存储：`runs/<runID>/ws.tar.gz`（桶 `S3_BUCKET_WORKSPACE`，默认 `unideploy-workspace`）。下游 `buildkit`（`source=upstream`）凭该对象下载源码构建。

生命周期（生产就绪第 19e 项）：

| 时机 | 行为 |
|---|---|
| run **成功**终态 | 引擎即时删除该 run 的工作区对象（成功 run 不可重试，产出已无消费者）；删除失败仅记日志，不改变 run 终态 |
| run **失败/中止**终态 | 保留对象，供重试复用已成功 `git_clone` 节点的产出；重试成功后随成功终态回收 |
| 进程崩溃 / 回收失败 / 重试窗口到期 | leader 每日一轮补偿 GC：删除 `finished_at` 早于 `RETENTION_WORKSPACE_DAYS`（默认 7 天）的终态 run 对象，单批 1000 条、删除幂等（对象不存在视为成功） |

- 重试窗口即 `RETENTION_WORKSPACE_DAYS`：超过该窗口后再重试失败 run，`source=upstream` 构建节点会因工作区对象已删除而失败；需要更长窗口时调大该值（`0` = 关闭补偿 GC，仅保留成功终态的即时回收）。
- 观察：`unideploy_retention_deleted_total{table="pipeline_workspaces"}` 累计补偿 GC 删除数；删除失败在日志「工作区补偿 GC 失败」中带首个错误。MinIO 容量规划需覆盖工作区峰值（见构建引擎前置要求）。

## 制品存储切换（local → S3）

多副本（`replicas>1`）部署必须使用 s3 制品后端：RWO PVC 跨节点挂载会导致扩缩/滚动更新卡死，且副本间文件不一致、Pod 重建丢制品。切换是一次性操作，工具与清单已就绪（`cmd/artifact-migrate`、`deploy/k8s/backend-deployment.yaml`）。

### 前置检查（不停机）

```bash
# 1) 制品量级（DB 为对账锚点）
kubectl -n unideploy exec statefulset/unideploy-postgres -- \
  psql -U unideploy -c "SELECT count(*), pg_size_pretty(sum(size)::bigint) FROM artifacts;"

# 2) MinIO 容量 >= 制品量 + 工作区峰值 + 备份余量（minio.yaml 数据卷默认 10Gi）
kubectl -n unideploy get pvc data-unideploy-minio-0

# 3) secrets 连通性：unideploy-secrets 已填 S3_ENDPOINT=http://unideploy-minio:9000
#    与 S3_ACCESS_KEY/S3_SECRET_KEY（S3_BUCKET_ARTIFACTS 缺省 unideploy-artifacts，自动创建）
```

### 迁移（停机窗口 30 分钟内）

```bash
# 1) 停平台释放 RWO 卷
kubectl -n unideploy scale deploy/unideploy-backend --replicas=0

# 2) 迁移 Job（一次性，挂同一 PVC）：先 dry-run 看清单，再正式执行，最后 verify-only 复核
kubectl -n unideploy delete job artifact-migrate --ignore-not-found
kubectl -n unideploy apply -f - <<'EOF'
apiVersion: batch/v1
kind: Job
metadata: { name: artifact-migrate }
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: migrate
          image: ghcr.io/<org>/unideploy-backend:IMAGE_TAG_PLACEHOLDER
          # DB_PASSWORD/S3_* 全部来自 unideploy-secrets（envFrom），DSN 在 sh 内组装，
          # 密码不落命令行明文；ARTIFACT_STORAGE_DIR 缺省即 /var/lib/unideploy/artifacts
          command: ["sh","-c","export DATABASE_URL=\"host=$DB_HOST port=$DB_PORT user=$DB_USER password=$DB_PASSWORD dbname=$DB_NAME sslmode=${DB_SSLMODE:-prefer}\" && unideploy-artifact-migrate --dry-run && unideploy-artifact-migrate && unideploy-artifact-migrate --verify-only"]
          envFrom: [{ secretRef: { name: unideploy-secrets } }]
          volumeMounts: [{ name: artifacts, mountPath: /var/lib/unideploy/artifacts }]
      volumes:
        - name: artifacts
          persistentVolumeClaim: { claimName: unideploy-backend-artifacts }
EOF
#    注意：password 不写进 DATABASE_URL 明文，在 sh -c 里用 $DB_PASSWORD 展开
#    （unideploy-secrets 同时含 DB_PASSWORD 与 S3_*）。

# 3) 验收判据（工具输出）：错误 0、本地缺失 0、桶内不一致 0、verify-only 全部跳过
```

### 切换与回滚

- **切换**：`deploy/k8s/backend-deployment.yaml` 当前已是 `ARTIFACT_STORAGE_BACKEND=s3` + 无 PVC 挂载（PVC 对象保留未删）；`kubectl apply -k deploy/k8s` 后 `replicas=2`。验收：双副本各自下载同一制品内容一致、重启 Pod 后制品仍在、经 ingress 上传（需 ingress 已配 `proxy-body-size: 512m`）。
- **回滚**（切换后未产生新写入时）：PVC 重新挂载 + `ARTIFACT_STORAGE_BACKEND` 改回 local，先 `replicas=1` apply 再扩 2（避免 RWO 跨节点同时挂载）。已产生新写入时，新对象只在桶里，需反向迁移后再回滚——因此切换后 24h 内不安排回滚。

### 观察期与收尾

v2.0 起 `deploy/k8s/backend-deployment.yaml` 已正式移除历史遗留的 `unideploy-backend-artifacts` RWO PVC 声明（新装集群默认全量使用 S3 存储）；对于早期从 v1.3 迁移上来的集群，在确认 `unideploy-artifact-migrate --verify-only` 通过且无需回退 local 模式后，可手动执行 `kubectl -n <ns> delete pvc unideploy-backend-artifacts` 释放历史卷。

## PostgreSQL 传输加密（K8s 方式）

`deploy/k8s/backend-deployment.yaml` 已设 `DB_SSLMODE=require`，postgres StatefulSet 以 `ssl=on` 启动，
证书取自 `unideploy-secrets` 的 `POSTGRES_SSL_CERT` / `POSTGRES_SSL_KEY`（当前为 placeholder，必须先生成）：

```bash
# 1) 生成自签证书（生产建议接入企业 CA；10 年有效期，CN 填 Service DNS）
openssl req -newkey rsa:4096 -nodes -x509 -days 3650 \
  -keyout pg.key -out pg.crt -subj "/CN=unideploy-postgres"

# 2) 写入 Secret（替换 placeholder 两个 key）
kubectl -n unideploy create secret generic unideploy-secrets \
  --from-literal=DB_PASSWORD='<实际密码>' \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n unideploy patch secret unideploy-secrets \
  -p "{\"stringData\":{\"POSTGRES_SSL_CERT\":\"$(cat pg.crt)\",\"POSTGRES_SSL_KEY\":\"$(cat pg.key)\"}}"

# 3) 重启生效
kubectl -n unideploy rollout restart statefulset/unideploy-postgres deploy/unideploy-backend
```

**生产必查（E1/E2 阶段五演练发现，PG 重启即挂的根因）**：`deploy/k8s/secrets.yaml` 里所有值是
placeholder，`kubectl apply -f` 会把集群内已经填好的真值一并覆盖成占位串或空值。PostgreSQL 运行中
不重读证书文件，覆盖当场没有任何症状；一旦节点重启或删除 Pod，加载空证书即报
`could not access private key file ... no start line` 进入 CrashLoopBackOff，整个平台随数据库失联。

- 顺序要求：**先准备 TLS 材料与真实 Secret 值，再 apply 清单**；若必须先 apply 全量清单，则 apply 后
  立即按上面第 2 步 patch 回真值，然后再让 PG 首次启动。
- 私钥属主/权限按清单既有约定（root 属主、`0640`、fsGroup 999 组可读），不要改成 0644 或 0600 无组。
- 证书 CN/SAN 必须覆盖 Service 全名（`unideploy-postgres.<namespace>.svc`），否则客户端校验主机名失败。
- 安装后与每次 overlay 变更后校验 Secret 非空、非占位，并复验握手：

```bash
# 关键键：非空且不含 placeholder（逐键解码核对，任何 空值/占位值未替换 都要先补齐再启动）
for k in DB_PASSWORD POSTGRES_SSL_CERT POSTGRES_SSL_KEY JWT_SECRET SECRET_ENCRYPT_KEY INIT_ADMIN_PASSWORD; do
  v=$(kubectl -n unideploy get secret unideploy-secrets -o jsonpath="{.data.$k}" | base64 -d)
  case "$v" in
    "") printf '%s: 空值\n' "$k" ;;
    *placeholder*) printf '%s: 占位值未替换\n' "$k" ;;
    *) printf '%s: ok（%s 字节）\n' "$k" "${#v}" ;;
  esac
done

# 端到端复验：TLS 生效（期望输出 on）
kubectl -n unideploy exec unideploy-postgres-0 -- sh -c \
  'PGPASSWORD="$POSTGRES_PASSWORD" psql "host=127.0.0.1 user=unideploy dbname=unideploy sslmode=require" -Atc "SHOW ssl"'

# 明文必须被拒（期望 FATAL: no pg_hba.conf entry ... no encryption，hostssl-only 生效）
kubectl -n unideploy exec unideploy-postgres-0 -- sh -c \
  'PGPASSWORD="$POSTGRES_PASSWORD" psql "host=127.0.0.1 user=unideploy dbname=unideploy sslmode=disable" -Atc "SELECT 1"'
```

- `verify-full` 目前只在 Compose 形态内置（`DB_SSLMODE` + `DB_SSLROOT_CERT`）；K8s 清单内置的是
  `DB_SSLMODE=require`，改用 verify-full 需自行挂载 CA 并补 `DB_SSLROOT_CERT`，届时换 CA 必须同步更新，
  否则旧 CA 签发的证书校验失败（另见 `docs/PRODUCTION_READINESS_PLAN.md` 第 9 节 E2 待落地项）。

## 数据库最小权限角色（生产必查）

backend **不需要超级用户**。演练实测（`docs/archive/E1_E2_DRILL_RECORD.md` 阶段六 E2-2）两种形态都能跑完
53 个迁移并正常提供业务（登录、列表、制品建仓/上传/下载/删除）：

| 形态 | 授权 | pgcrypto |
|---|---|---|
| A. 应用角色拥有库（推荐，安装最简单） | `CREATE DATABASE unideploy OWNER unideploy_app` | 迁移自动装（PG13+ pgcrypto 属 trusted 扩展，库属主可装） |
| B. 库属 DBA，应用角色只有 schema 权限 | `GRANT USAGE, CREATE ON SCHEMA public TO unideploy_app` | **必须由 DBA 预装** `CREATE EXTENSION pgcrypto` |

```sql
-- 角色本身：不给超级用户/建库/建角色/复制
CREATE ROLE unideploy_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD '<strong>';
-- 形态 B 另需：DBA 先装扩展，再授 schema 权限
CREATE EXTENSION IF NOT EXISTS pgcrypto;
GRANT USAGE, CREATE ON SCHEMA public TO unideploy_app;
-- 纵深防御：PG 默认 PUBLIC 对所有库有 CONNECT，应用角色仍能连到别的库（只是读不到表）
REVOKE CONNECT ON DATABASE unideploy FROM PUBLIC;
GRANT CONNECT ON DATABASE unideploy TO unideploy_app;
```

- **形态 B 漏装 pgcrypto 会启动即失败**（实测）：`迁移 0001_0001_init.sql 执行失败: … permission denied
  to create extension "pgcrypto" (SQLSTATE 42501)`，容器 exitCode=1，不会半迁移静默运行。
  只有 schema 权限不足以装扩展——要么 DBA 预装，要么改用形态 A。
- 迁移建的表/序列属主是应用角色（实测两种形态各 30 张表均属 `unideploy_app`），后续升级迁移不受影响。
- 隔离边界实测：应用角色读其他库的表 → `permission denied for table users`；`CREATE ROLE` /
  `CREATE DATABASE` → `permission denied`；`pg_user.usesuper = f`。
- 备份/恢复用的 `pg_dump`/`pg_restore` 需要读全部表：形态 B 下若 DBA 用另一个角色备份，
  须授予该角色相应读权限（或直接用库属主备份），否则备份会漏表。

## 加密密钥与 JWT 密钥（生产必查）

两把密钥职责分离（演练实测：`docs/archive/E1_E2_DRILL_RECORD.md` 阶段六 E2-5）：

| 密钥 | 管什么 | 换错的后果 |
|---|---|---|
| `SECRET_ENCRYPT_KEY` | 落库密文（9 张表）：环境 kubeconfig / ArgoCD token、GitLab token、镜像与构建凭据、部署主机密码/私钥、应用业务加密 Secret、系统设置与 DAG 节点敏感配置 | 存量密文解不开：环境列表/测试连接、GitLab 仓列表、应用加密 Secret 等接口 **500**，日志 `cipher: message authentication failed` |
| `JWT_SECRET` | 登录态签名（与密文无关） | 旧 token 全部 **401「Token 无效或已过期」**，全员需重新登录；密文不受影响 |

**同密钥重启是安全的**：实测 `rollout restart` 换掉两副本后，重启前签发的 JWT 仍可用、库内密文 md5
逐字节不变、环境 test-connection 与 GitLab 读配置均正常——重启不重加密，也不需要重新登录。
改密与删除账号会即时吊销该用户的旧 token 与尚未消费的 WS/SSE 票据（实测 401）。

### `SECRET_ENCRYPT_KEY` 轮换运维手册（生产就绪第 19a 项，覆盖全量 9 张加密表）

工具 `backend/cmd/reencrypt`（镜像内二进制 `unideploy-reencrypt`）：旧密钥逐行解密 → 新密钥重新加密 → **单事务**回写；任一行失败即中止、库保持原状。覆盖清单见 `reencrypt.CoveredColumns()` 共 **9 张表**：
1. `environments`（`k8s_kubeconfig`、`argocd_token`）
2. `registry_credentials`（`secret`）
3. `build_credentials`（`secret`）
4. `deploy_hosts`（`password`、`private_key`）
5. `gitlab_repos`（`token`）
6. `application_secrets`（`data_encrypted`）
7. `system_settings`（`value` JSONB 树内 `enc:v1` 字段）
8. `pipeline_nodes`（`config` 内 `password` / `private_key` / `webhook_url`）
9. `pipeline_run_nodes`（`config_snapshot` 内 `password` / `private_key` / `webhook_url`）

> 新增加密字段必须同步在 `reencrypt.CoveredColumns()` 登记并实现，防止出现轮换盲区。

```bash
# 0) 变更窗口：选低峰，暂停发布类操作；记录当前密钥版本（Secret 名/版本号）
# 1) 备份：数据库 dump + 当时的 SECRET_ENCRYPT_KEY/JWT_SECRET 一并归档
#    恢复该 dump 必须使用同一对密钥（dump 内密文只能用备份当时密钥解开）
# 2) dry-run（只读）：校验全部加密字段可用旧密钥解密，不写库
OLD_ENCRYPT_KEY=<旧密钥> NEW_ENCRYPT_KEY=<新密钥> \
  DATABASE_URL="host=… port=5432 user=… password=… dbname=unideploy sslmode=require" \
  go run ./cmd/reencrypt --dry-run
# 3) 正式执行（单事务；失败库未做任何变更）
OLD_ENCRYPT_KEY=<旧密钥> NEW_ENCRYPT_KEY=<新密钥> DATABASE_URL="…" go run ./cmd/reencrypt
# 4) 立即更新全部副本的 SECRET_ENCRYPT_KEY（Secret/.env 同一版本）并滚动重启；
#    提交后旧密钥副本读加密字段会 500，窗口越短越好
# 5) 复验：环境 test-connection 双绿、GitLab 读配置 200、构建凭证可读；
#    确认无误后再下线旧密钥
```

失败恢复矩阵（实测覆盖：本地真实库 dry-run 58 行通过；错误旧密钥中止不回写；轮换后误用旧密钥重跑失败且新密文完好；dry-run 不写库）：

| 失败点 | 库状态 | 恢复动作 |
|---|---|---|
| dry-run 报解密失败 | 未写 | 核对 OLD_ENCRYPT_KEY 与 DSN 指向；修复后重跑 dry-run |
| 正式执行报错 | 事务回滚，未变更 | 同上；**不要**改用其他密钥强行执行 |
| 执行成功但 Secret 未更新 | 密文已是新密钥 | 立即把 SECRET_ENCRYPT_KEY 更新为新密钥并重启；**不要**重跑轮换（旧密钥已解不开） |
| 轮换后需回滚到旧密钥 | 密文已是新密钥 | 用新密钥执行一次「新→旧」轮换（互换 OLD/NEW），再同步 Secret |
| 需要恢复轮换前备份 | 备份时密文 | 恢复 dump 后必须同时恢复**备份当时**的 SECRET_ENCRYPT_KEY；否则环境/GitLab/凭证接口全部 500 |
| 忘记新密钥 | 密文无法解开 | 只能回滚到轮换前 dump + 当时密钥；密钥本身必须随备份归档 |

- KMS/Vault 托管暂缓（不阻塞本闭环）；落地前密钥材料仍由 Secret/.env 管理，**必须**与数据库备份分开存放且同时归档。
- `JWT_SECRET` 轮换不需要重加密：选低峰窗口，各副本**同时**换值并重启；旧 token 全部 401（全员重新登录），密文不受影响。

错配排障：

| 症状 | 定位 | 处置 |
|---|---|---|
| 接口 `500 / 50001 服务器内部错误`，日志 `cipher: message authentication failed` | `SECRET_ENCRYPT_KEY` 与落库时不一致 | 换回原密钥，或按上文重加密。**客户端只见通用 500，必须查服务端日志** |
| 登录后接口 `401 Token 无效或已过期` | `JWT_SECRET` 不一致、token 过期、改密或账号被删 | 核对各副本密钥一致后重新登录 |
| 通知 / LDAP 配置显示「已设置」但不生效 | 这两类字段解密失败目前被静默忽略（保留密文原值） | 不能靠接口判断，查日志确认密钥 |

## 私有镜像拉取与目标集群 SSA 归属保护（v2.0 Kustomize）

v2.0 已彻底废除旧版公共 Helm chart 模板仓，所有应用直接以原生 K8s YAML + `kustomization.yaml` 存放在 GitLab 的 `envs/<env>/<app>/` 目录中：

- **私有镜像拉取链路**：应用绑定镜像仓库凭证 → 平台通过零读权限 Server-Side Apply（`FieldManager: unideploy-app-<appID>`）在目标命名空间下发专属 `unideploy-regcred-<app>`（`kubernetes.io/dockerconfigjson`），并将 `imagePullSecrets` 显式写入 `kustomization.yaml` Strategic Merge Patch。
- **平台加密业务 Secret**：业务密钥由平台 PostgreSQL `AES-256-GCM` 加密存储（只写不回显），严禁入 Git；下发时强制 `Force: false` 防止跨应用同名覆盖，Git 内仅存 `envFrom[].secretRef` 引用名。
- **目标集群最小 RBAC**：在目标业务集群部署最新的 `deploy/k8s/target-cluster-rbac.yaml`（已补齐 `secrets` 写权限、新建 Namespace 兜底权限及 `pods/delete` 单 Pod 重建权限）。
- 凭证 `registry_url` 的 host 必须与镜像 registry host 一致（dockerhub 归一为 `docker.io`、华为 SWR 为 `swr.<region>.myhuaweicloud.com`），换绑凭证后可在系统设置一键批量重推集群 PullSecret 并查看逐环境回执。

排障对照：

| Pod 事件 | 含义 | 处置 |
|---|---|---|
| `no basic auth credentials` | `kustomization.yaml` 未绑定 `imagePullSecrets` 或未同步 | 检查应用镜像凭证绑定并在应用详情触发配置同步 |
| `401 Unauthorized` | Secret 已下发但用户名/口令或华为云 SWR AK/SK 失效 | 核对凭证并在镜像凭证页点击「重推集群 PullSecret」 |
| 拉取长时间停滞、无网络请求 | 节点 containerd ingest 状态残留（演练踩到） | 重启节点 containerd（运行中容器由 shim 维持） |

- **应用删除与实时清理**：普通应用删除时支持按环境独立勾选实时清理 ArgoCD Application（`cleanup_argo_env_ids`）与 GitOps 目录（`cleanup_git_env_ids`）；不勾选时仅软删平台记录，保留发布历史与外部资源。已登记未毕业的接管应用不新建外部清理清单，退役工作负载及凭据应走独立审批下线流程。
- **历史清理必须核验原清单**：整批外部回滚已暂停。对已派发过清理的接管明细，管理员在原任务内填写核验依据；平台只读原模板仓、原提交及绑定分支的固定 HEAD，检查三件套不存在，再分别按原项目和不限项目读取 ArgoCD。只有两次均明确返回不存在才记录核验结果；权限不足、读失败、分支变化或同名对象仍在时保留原登记。历史应用删除清单不能降级为普通软删；完成所关联明细核验后，管理员按原确认摘要和理由收尾。平台不补发外部删除。
- **发布回执不明时不重发**：创建 Application 或回滚同步已派发但缺少本次操作证据时，系统保留互斥，不用 HTTP 返回码或旧的 `Healthy/Synced` 判定成功或失败。管理员在发布记录填写核验依据，只读核对原对象及本次操作标记；确认后从 `applied_at` 重开观察窗口，不直接置成功。普通应用和毕业应用的回滚均要求历史发布记录中的原 UID；缺 UID 或同名对象已重建时，改走正常发布流程。

## 告警验证（Docker Compose 形态）

监控栈随 `docker compose up -d` 一起启动（prometheus:9090 / alertmanager:9093 / grafana:3000，均仅绑定 127.0.0.1）。
Grafana 数据源与「UniDeploy 总览」仪表盘经 provisioning 自动装配（`deploy/grafana/`），
覆盖 5xx 错误率、SSE 连接、DB 连接池、部署/流水线结果、outbox 与事件积压、外部 API 时延等面板；
凭据 admin / `GRAFANA_ADMIN_PASSWORD`（缺省 `unideploy-grafana-dev`，生产经 `.env` 覆盖）。
在测试环境按以下步骤验证告警能真正发出（会短暂中断数据库，勿在生产执行）：

```bash
# 1) 启动监控栈并确认两个组件健康
cd deploy && docker compose up -d prometheus alertmanager
curl -s http://127.0.0.1:9090/-/healthy && curl -s http://127.0.0.1:9093/-/healthy

# 2) Prometheus UI（http://127.0.0.1:9090/alerts）确认 14 条业务规则处于 inactive/pending 状态
#    （platform_events 3 条覆盖事件总线健康：积压/滞留/派发失败；outbox 2 条覆盖重试耗尽）
#    备份 5 条规则在 alerts-k8s.yml，仅 K8s 形态加载（compose 无 kube-state-metrics，
#    加载会让 absent 守卫持续误报）

# 3) 制造 5xx：停掉 postgres，后端所有查库请求（如登录）将返回 500
docker compose stop postgres
while true; do
  curl -s -o /dev/null -X POST http://127.0.0.1:8080/api/v1/login \
    -H 'Content-Type: application/json' -d '{"username":"x","password":"x"}'
  sleep 1
done

# 4) 约 5-6 分钟后（for: 5m + group_wait: 30s），打开 Alertmanager UI 确认告警进入：
#    http://127.0.0.1:9093 可见 HTTPErrorRateHigh（severity=critical）

# 5) 恢复
docker compose start postgres
```

> 通知投递地址在 `deploy/.env` 的 `ALERTMANAGER_WEBHOOK_URL` /
> `ALERTMANAGER_ONCALL_WEBHOOK_URL` 配置（alertmanager 启动时 sed 渲染模板，值为
> `host:port`，不带 scheme）。**未配置时 alertmanager 拒绝启动**：不可达的占位地址
> 等于告警静默丢弃；本地无网关设 `host.docker.internal:5001`（告警进 AM UI，投递失败有日志）。
> 生产必须配置真实网关并按上方步骤实测收到告警与恢复通知（规则语法正确 ≠ 链路可用）。

### 告警链实测记录（生产就绪第 22 项，2026-11-16）

为验证"规则语法正确 ≠ 链路可用"，用真实 webhook 接收端（deploy_default 网络内临时容器，POST 内容落日志）跑通：

| 告警 | 触发方式 | 结果 |
| --- | --- | --- |
| `RedisDown`（critical） | `docker stop unideploy-redis` | 1 分钟内 firing，恢复 Redis 后收到 resolved |
| `DatabaseBackupJobFailed` / `DatabaseBackupNotSucceeding` | 临时 Prometheus 加载 `alerts-k8s.yml` + 假 kube-state-metrics 指标（`kube_job_status_failed=1`、`completion_time=27h 前`） | firing，指标恢复后 resolved |
| `DatabaseBackupStale`（warning） | `kube_cronjob_status_last_schedule_time=27h 前` | firing，恢复后 resolved |
| `DatabaseBackupMetricsMissing` / `DatabaseBackupJobsMissing`（absent） | 临时 Prometheus 指向不存在的 kube-state-metrics | firing，指标恢复后 resolved |

演练用临时 Prometheus 仅把 `for` 缩短为 5s（避免等待 10m/1h/15m/26h），表达式与生产 `alerts-k8s.yml` 相同；生产 `for` 未改动。
备份类告警依赖 kube-state-metrics，K8s 未部署 KSM 时 absent 守卫会告警（预期：指标缺失即灾备链路不可信）；
compose 形态不加载 `alerts-k8s.yml`，避免无备份 CronJob 时持续误报。

### 告警链实测记录（生产就绪 E4，UAT compose，2026-12-14）

补齐「真实投递链」实测：Alertmanager 的 webhook receiver 指向新增的 `alertgw` 适配层
（`deploy/docker/alertgw`，AM webhook JSON → 钉钉（含加签）/飞书（含签名）/企业微信 Markdown
群机器人；`ALERTGW_*_WEBHOOK` 全空时退化为日志接收端）。UAT 故障注入演练（生产 `for` 未改动）：

| 告警 | 触发方式 | 结果 |
| --- | --- | --- |
| `RedisDown`（critical，for 1m 生产值） | `docker stop unideploy-redis` | alertgw 收到 firing **103 s**（探针 10s + Prometheus 评估 15s + for 1m + critical group_wait 10s）；Redis 不可用连带 5xx 升高，`HTTPErrorRateHigh`（critical）同链送达；Redis 重启后收到 resolved（消息含持续时间） |

链路：backend redis_probe（10s）→ Prometheus（评估间隔 15s）→ Alertmanager（critical group_wait 10s）→ alertgw。
AM receiver 由 `deploy/.env` 的 `ALERTMANAGER_WEBHOOK_URL` / `ALERTMANAGER_ONCALL_WEBHOOK_URL` 渲染，
接入 alertgw 时设为 compose 内网名 `alertgw:8080`（UAT 2026-12-14 已切换）。

**接入真实值班接收端**（钉钉/飞书/企微群机器人）只需在 `deploy/.env` 配置 `ALERTGW_WECOM_WEBHOOK` /
`ALERTGW_DINGTALK_WEBHOOK`（+ `ALERTGW_DINGTALK_SECRET` 加签）/ `ALERTGW_FEISHU_WEBHOOK`
（+ `ALERTGW_FEISHU_SECRET` 签名）后 `docker compose up -d alertgw`，AM 与规则无需改动。
webhook 凭证不落 alertgw 日志（query 部分掩码）。

**真实接收端接入记录（E4 收尾，2026-12-14）**：企微群机器人 webhook 已配置 UAT `deploy/.env`
（`ALERTGW_WECOM_WEBHOOK`，key 不入 git），重建 alertgw 后双重复测通过：
①alertgw 直投 Markdown 群消息，企微返回 `{"errcode":0,"errmsg":"ok"}`；
②AM 格式 payload POST `/alertmanager` → alertgw 渲染 → 企微投递成功（日志掩码回显）。
值班负责人：薛彦君（升级路径未单列，以负责人为升级终点）。AM→alertgw 全链故障注入
（RedisDown 103 s 送达）已于同日早前实测，见上表。

## 备份恢复演练（K8s 方式）

备份由 `deploy/components/postgres/backup-cronjob.yaml` 承担：CronJob 每天 02:00（Asia/Shanghai）
执行 `pg_dump --format=custom` 到 PVC `unideploy-db-backup`，保留最近 7 份。

```bash
# 1) 手动触发一次备份
kubectl -n unideploy create job --from=cronjob/unideploy-db-backup db-backup-manual

# 2) 等待完成并确认日志输出"本地备份成功"（及"远端备份成功"= 已上对象存储）；失败时 Pod 非零退出，Job 标记 Failed
#    空文件 dump 同样按失败处理；S3 配了 endpoint/凭证但缺 bucket 会拒绝执行（防止静默丢失远端备份）
kubectl -n unideploy wait --for=condition=complete job/db-backup-manual --timeout=300s
kubectl -n unideploy logs job/db-backup-manual

# 3) 校验 dump 可读（列出归档内容即证明 custom 格式有效）
kubectl -n unideploy run db-restore-check --rm -it --restart=Never \
  --image=postgres:15 --overrides='{"spec":{"containers":[{"name":"db-restore-check","image":"postgres:15","command":["sh","-c","ls -lh /backups && pg_restore --list /backups/$(ls -1t /backups | head -1) | head -20"],"volumeMounts":[{"name":"backups","mountPath":"/backups"}]}],"volumes":[{"name":"backups","persistentVolumeClaim":{"claimName":"unideploy-db-backup"}}]}}'

# 4) 恢复到空库演练（先建空库，再 pg_restore；确认数据完整后删除演练库）
kubectl -n unideploy exec statefulset/unideploy-postgres -- \
  createdb -U unideploy unideploy_restore_test
kubectl -n unideploy run db-restore --rm -it --restart=Never \
  --image=postgres:15 \
  --env="PGPASSWORD=$(kubectl -n unideploy get secret unideploy-secrets -o jsonpath='{.data.DB_PASSWORD}' | base64 -d)" \
  --overrides='{"spec":{"containers":[{"name":"db-restore","image":"postgres:15","command":["sh","-c","pg_restore -h unideploy-postgres -U unideploy -d unideploy_restore_test /backups/$(ls -1t /backups | head -1)"],"volumeMounts":[{"name":"backups","mountPath":"/backups"}]}],"volumes":[{"name":"backups","persistentVolumeClaim":{"claimName":"unideploy-db-backup"}}]}}'

# 5) 清理演练资源
kubectl -n unideploy exec statefulset/unideploy-postgres -- dropdb -U unideploy unideploy_restore_test
kubectl -n unideploy delete job db-backup-manual
```

## /metrics 鉴权与网络隔离

`/metrics` 不使用用户 JWT。`release` 模式必须配置 `METRICS_TOKEN`，否则后端拒绝启动；配置令牌后，缺少匹配的 `Authorization: Bearer <token>` 的请求返回 401。不要通过 Ingress 对外暴露 `/metrics`。

- **ServiceMonitor（Operator）**：`bearerTokenSecret` 引用 ServiceMonitor 同命名空间的 Secret，键为 `METRICS_TOKEN`。在多副本环境检查每个后端 Pod 都被抓取。
- **手动抓取**：将同值令牌作为只读文件挂载到抓取器，例如 `/etc/prometheus/metrics_token`，用 `bearer_token_file` 引用，勿将真实值写入清单。跨命名空间需要在抓取器所在命名空间准备 Secret，并在每个目标命名空间单独授权 `list/watch pods`。
- **网络隔离**：现有 NetworkPolicy 允许 `monitoring` 与同命名空间访问后端 8080；Ingress Controller 访问是另一条规则。核对 CNI 实际执行策略，并按实际监控来源收紧。网络隔离不替代令牌校验。

逐 Pod 发现、同/跨命名空间配置与验收方式见 [Prometheus 接入说明](../deploy/prometheus/README.md)。

## 安全清单

- [ ] 修改初始管理员密码（默认 admin/admin123 仅首次登录）
- [ ] `JWT_SECRET` / `SECRET_ENCRYPT_KEY` / `DB_PASSWORD` 全部为随机值且已备份
- [ ] UFW 仅开放 22/80(/443)，8080 与 5432 不对公网暴露
- [ ] 生产环境 `APP_MODE=release`（Swagger 自动关闭）
- [ ] 配置 HTTPS（certbot）后更新 `CORS_ORIGINS`
- [ ] 集成密钥（ArgoCD Webhook Token / Jenkins Token / Git Webhook Secret）均为随机值
- [ ] 配置 `METRICS_TOKEN`（/metrics 端点鉴权，见上节）
- [ ] K8s 形态：TLS 材料与真实 Secret 值在 apply overlay 之前就位，apply 后逐键校验非空非占位并复验 TLS 握手（见「PostgreSQL 传输加密（K8s 方式）」生产必查；演练已复现占位值覆盖真值致 PG 重启即 CrashLoopBackOff）
- [ ] K8s 多副本：配「租约 `renewTime` 陈旧 > 15 s」与「无 leader」告警，**不要只用 `leaseTransitions` 计切换次数**（进程崩溃后同名重获，该计数不变，E5-2 发现 31，见 `MULTI_REPLICA_VERIFICATION.md` 验证 1）

## 常见问题

| 现象 | 排查 |
| --- | --- |
| 后端启动报 `SECRET_ENCRYPT_KEY 必须为 32 字节` | 密钥解码后必须恰好 32 字节 |
| 后端启动报 `SECRET_ENCRYPT_KEY 必须在 release 模式下显式配置` | `.env` 里该项是注释态（`# SECRET_ENCRYPT_KEY=`）——去掉注释填值；frontend 随 backend 起不来报 `host not found in upstream`，backend 修复后 1-2 分钟内自动恢复 |
| `docker compose build` 报 `failed to parse platform : ""` | 经典 builder 不支持 BuildKit 语法：安装 `docker-buildx-plugin`（华为云服务器用 `repo.huaweicloud.com/docker-ce` 源）后重试 |
| 登录"闪一下"回到登录页 | HTTP 访问下会话 Cookie 带了 `Secure` 标志被浏览器拒存：生产推荐配置 HTTPS 反代并透传 `proxy_set_header X-Forwarded-Proto $scheme`（`COOKIE_SECURE` 留空会自动识别 HTTPS）；若在纯 HTTP 内网环境运行，可在 `deploy/unideploy.yaml` 设 `platform.cookie_secure: "false"`（或环境变量 `COOKIE_SECURE=false`）后执行 `./deploy/unideployctl.sh upgrade` |
| 凭证验证报 `域名解析到内网/回环地址` | SSRF 防线拦截：release 模式默认拒绝内网端点；内网自建 Harbor 请在 `.env` 显式设置 `REGISTRY_ALLOW_PRIVATE_ENDPOINTS=1` 后重启（链路本地/云元数据地址任何模式都拒绝） |
| 保存通知/出站 Webhook 或流水线通知节点报 `出站目标地址不允许` | 出站 Webhook SSRF 防线（所有模式生效，无全局开关）：确需通知内网目标时在 `.env` 加 `OUTBOUND_WEBHOOK_ALLOWLIST=10.20.0.0/16,hook.corp.example.com`（逗号分隔 CIDR/IP/精确主机名，按最小范围放行；非法条目拒绝启动） |
| SSO 登录报 `该用户名已被现有账号占用，需管理员绑定 SSO 身份后登录` | SSO 身份按 `(issuer, subject)` 绑定，不再按同名账号自动合并（升级前经 SSO 开通的存量账号同样需绑定一次）。从后端 Warn 日志 `OAuth2 登录被拒` 取 `subject`，核实身份后由具备 `users:manage` 权限的管理员调用 `POST /api/v1/users/<用户ID>/oauth-identity`，请求体 `{"subject":"<subject>"}`（操作入审计；解绑用 `DELETE` 同路径）。issuer 默认取 `OAUTH2_AUTH_URL` 的 `scheme://host`，可用 `OAUTH2_ISSUER` 显式指定；**更换 issuer 后全部既有绑定失效**，需重新绑定 |
| 容器访问内网服务（Harbor/LDAP）超时 | Docker 网段与公司内网冲突：`ip addr`/`route -n` 比对，`daemon.json` 配 `bip` + `default-address-pools` 迁到未占用段，`docker compose down && systemctl restart docker && docker compose up -d` 重建（仅 `up -d` 不会迁移已存在网络） |
| Prometheus 抓取 `/metrics` 401 | 配置了 `METRICS_TOKEN` 后抓取侧需带同值：抓取配置 `unideploy-backend` job 加 `bearer_token` 后重启 prometheus |
| 保存 LDAP 报 `Unknown scheme '<host>'` | 旧版本缺陷（已修复），确认镜像包含 commit `6aff6bee` 之后 |
| 保存 LDAP 报 `Bind DN 认证失败 (49)` | Bind 密码不回显，每次保存需重新输入；用 `ldapsearch -x -H ldap://<host>:389 -D '<Bind DN>' -w '<密码>' -b '<Base DN>' '(uid=x)'` 独立验证凭据 |
| LDAP 报 `请先配置 LDAP 服务器地址` | 「测试连接」只测已保存配置（不带表单值）——先「保存」成功后再测试 |
| 登录后接口 401 | `JWT_SECRET` 与签发时不一致（更换后需重新登录） |
| 页面空白/路由 404 | nginx 未配置 `try_files ... /index.html` 回退 |
| CORS 报错 | `CORS_ORIGINS` 必须与浏览器访问地址完全一致（含协议/端口） |
| 镜像 Tag 拉取 401 | 检查 `REGISTRY_HARBOR_USERNAME/PASSWORD`（Harbor 机器人账号） |
| 构建触发报 Jenkins 认证失败 | 使用 API Token 而非登录密码，确认 `JENKINS_URL` 无尾斜杠也可 |
