# UniDeploy 部署文档（Ubuntu 24.04）

本文提供两种部署方式：

| 方式 | 适用场景 | 复杂度 |
| --- | --- | --- |
| 方式一：Docker Compose（推荐） | 单机快速上线、小团队 | 低 |
| 方式二：原生二进制 + systemd + Nginx | 需要自定义目录/已有 PG 集群/离线环境 | 中 |

> macOS 本地开发/演示环境不需要本手册：运行 `./deploy/start-local.sh` 一键构建并启动（自动拉起 Docker、构建前后端、等待健康检查、打开浏览器），自检用 `./deploy/check-frontend.sh`。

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

### 2. 获取代码并配置

```bash
sudo mkdir -p /opt/unideploy && sudo chown $USER /opt/unideploy
git clone <你的仓库地址> /opt/unideploy/app
cd /opt/unideploy/app/deploy

cp .env.example .env
```

编辑 `deploy/.env`，**必须**修改以下项：

```bash
# 生成随机密钥（各执行一次，输出分别填入）
openssl rand -hex 32   # -> JWT_SECRET
openssl rand -hex 16   # -> SECRET_ENCRYPT_KEY（32 字符原文）
```

- `DB_PASSWORD`：数据库强密码
- `JWT_SECRET`：JWT 签名密钥
- `SECRET_ENCRYPT_KEY`：kubeconfig / ArgoCD Token 的加密密钥（**一旦有环境数据后不可更换**，请妥善备份）
- `INIT_ADMIN_PASSWORD`：初始管理员密码（仅首次启动生效）
- `CORS_ORIGINS`：浏览器访问地址，如 `http://10.0.0.10` 或 `https://unideploy.example.com`

### 3. 构建并启动

```bash
docker compose up -d --build

# 查看状态与日志
docker compose ps
docker compose logs -f unideploy-backend
```

首次启动后端会自动建表（GORM AutoMigrate）并创建初始管理员（`INIT_ADMIN_USERNAME` / `INIT_ADMIN_PASSWORD`）。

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
sudo -u postgres psql <<'SQL'
CREATE USER unideploy WITH PASSWORD 'change-me-strong-password';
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
sudo mkdir -p /etc/unideploy
sudo tee /etc/unideploy/unideploy.env >/dev/null <<'EOF'
APP_MODE=release
SERVER_PORT=8080
LOG_LEVEL=info
CORS_ORIGINS=https://unideploy.example.com

DB_HOST=127.0.0.1
DB_PORT=5432
DB_USER=unideploy
DB_PASSWORD=change-me-strong-password
DB_NAME=unideploy
DB_SSLMODE=disable
DB_AUTO_MIGRATE=true

JWT_SECRET=<openssl rand -hex 32 的输出>
SECRET_ENCRYPT_KEY=<32 字符随机串>
INIT_ADMIN_USERNAME=admin
INIT_ADMIN_PASSWORD=change-me-admin-password

NOTIFICATION_PROVIDER=none
APPROVAL_EXPIRE_HOURS=48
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

## 升级

```bash
cd /opt/unideploy/app
git pull

# Compose 方式
cd deploy && docker compose up -d --build

# 原生方式
cd backend && CGO_ENABLED=0 go build -ldflags="-s -w" -o /opt/unideploy/unideploy ./cmd/server
sudo systemctl restart unideploy
cd ../frontend && npm ci && npm run build && sudo cp -r dist/* /var/www/unideploy/
```

数据库结构变更在启动时自动执行（`DB_AUTO_MIGRATE=true`）；生产 `DB_AUTO_MIGRATE=false` 时，先按文件名顺序手动执行 `backend/migrations/`（当前 0001~0036，全部幂等脚本，可重复执行）中新增的 SQL。0033 起的索引迁移使用 `CREATE INDEX CONCURRENTLY`（不锁写），**必须逐文件单语句执行、不能包在事务块中**，建议低峰执行。迁移与 GORM 模型有漂移门禁测试（`migration_drift_test`），CI 强制比对。

## K8s 镜像发布（CI 自举，R26）

镜像由 CI 构建：`main` 分支测试全绿后自动构建并推送 GHCR，tag 为 commit SHA，`main` 为 dev 跟随别名。**手工 docker build / 改 yaml tag 的旧流程作废**，任何镜像变更都必须经由 CI 产出。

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
```

- `<org>` 为 GitHub 组织/用户名的小写形式（GHCR 路径必须全小写）。
- base 清单（`deploy/k8s/`）中的 `IMAGE_TAG_PLACEHOLDER` 仅为占位，禁止直接 apply base。
- CI 的 `build-images` job 仅在 `main` 分支 push 触发；PR 阶段只跑测试与配置扫描，不产镜像。

## 备份与恢复

```bash
# 每日备份（crontab 示例：凌晨 2 点）
0 2 * * * docker exec unideploy-postgres pg_dump -U unideploy unideploy | gzip > /var/backups/unideploy-$(date +\%F).sql.gz

# 恢复
gunzip -c unideploy-2026-09-01.sql.gz | docker exec -i unideploy-postgres psql -U unideploy unideploy
```

> 务必另行备份 `SECRET_ENCRYPT_KEY`：丢失后环境中已加密的 kubeconfig / ArgoCD Token 将无法解密。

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

## 告警验证（Docker Compose 形态）

监控栈随 `docker compose up -d` 一起启动（prometheus:9090 / alertmanager:9093，均仅绑定 127.0.0.1）。
在测试环境按以下步骤验证告警能真正发出（会短暂中断数据库，勿在生产执行）：

```bash
# 1) 启动监控栈并确认两个组件健康
cd deploy && docker compose up -d prometheus alertmanager
curl -s http://127.0.0.1:9090/-/healthy && curl -s http://127.0.0.1:9093/-/healthy

# 2) Prometheus UI（http://127.0.0.1:9090/alerts）确认 6 条规则处于 inactive/pending 状态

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
> `ALERTMANAGER_ONCALL_WEBHOOK_URL` 配置（alertmanager 启动时 sed 渲染模板）；
> 未配置时告警仅进入 AM UI，不送达外部。

## 备份恢复演练（K8s 方式）

备份由 `deploy/k8s/backup-cronjob.yaml` 承担：CronJob 每天 02:00（Asia/Shanghai）
执行 `pg_dump --format=custom` 到 PVC `unideploy-db-backup`，保留最近 7 份。

```bash
# 1) 手动触发一次备份
kubectl -n unideploy create job --from=cronjob/unideploy-db-backup db-backup-manual

# 2) 等待完成并确认日志输出"备份完成: ... .dump"及保留份数（失败时 Pod 非零退出，Job 标记 Failed）
kubectl -n unideploy wait --for=condition=complete job/db-backup-manual --timeout=300s
kubectl -n unideploy logs job/db-backup-manual

# 3) 校验 dump 可读（列出归档内容即证明 custom 格式有效）
kubectl -n unideploy run db-restore-check --rm -it --restart=Never \
  --image=postgres:15 --overrides='{"spec":{"containers":[{"name":"db-restore-check","image":"postgres:15","command":["sh","-c","ls -lh /backups && pg_restore --list /backups/$(ls -1t /backups | head -1) | head -20"],"volumeMounts":[{"name":"backups","mountPath":"/backups"}]}],"volumes":[{"name":"backups","persistentVolumeClaim":{"claimName":"unideploy-db-backup"}}]}}'

# 4) 恢复到空库演练（先建空库，再 pg_restore；确认数据完整后删除演练库）
kubectl -n unideploy exec statefulset/unideploy-postgres -- \
  createdb -U unideploy unideploy_restore_test
kubectl -n unideploy run db-restore --rm -it --restart=Never \
  --image=postgres:15 --env=PGPASSWORD='<DB_PASSWORD>' \
  --overrides='{"spec":{"containers":[{"name":"db-restore","image":"postgres:15","command":["sh","-c","pg_restore -h unideploy-postgres -U unideploy -d unideploy_restore_test /backups/$(ls -1t /backups | head -1)"],"volumeMounts":[{"name":"backups","mountPath":"/backups"}]}],"volumes":[{"name":"backups","persistentVolumeClaim":{"claimName":"unideploy-db-backup"}}]}}'

# 5) 清理演练资源
kubectl -n unideploy exec statefulset/unideploy-postgres -- dropdb -U unideploy unideploy_restore_test
kubectl -n unideploy delete job db-backup-manual
```

## 安全清单

- [ ] 修改初始管理员密码（默认 admin/admin123 仅首次登录）
- [ ] `JWT_SECRET` / `SECRET_ENCRYPT_KEY` / `DB_PASSWORD` 全部为随机值且已备份
- [ ] UFW 仅开放 22/80(/443)，8080 与 5432 不对公网暴露
- [ ] 生产环境 `APP_MODE=release`（Swagger 自动关闭）
- [ ] 配置 HTTPS（certbot）后更新 `CORS_ORIGINS`
- [ ] 集成密钥（ArgoCD Webhook Token / Jenkins Token / Git Webhook Secret）均为随机值

## 常见问题

| 现象 | 排查 |
| --- | --- |
| 后端启动报 `SECRET_ENCRYPT_KEY 必须为 32 字节` | 密钥解码后必须恰好 32 字节 |
| 登录后接口 401 | `JWT_SECRET` 与签发时不一致（更换后需重新登录） |
| 页面空白/路由 404 | nginx 未配置 `try_files ... /index.html` 回退 |
| CORS 报错 | `CORS_ORIGINS` 必须与浏览器访问地址完全一致（含协议/端口） |
| 镜像 Tag 拉取 401 | 检查 `REGISTRY_HARBOR_USERNAME/PASSWORD`（Harbor 机器人账号） |
| 构建触发报 Jenkins 认证失败 | 使用 API Token 而非登录密码，确认 `JENKINS_URL` 无尾斜杠也可 |
