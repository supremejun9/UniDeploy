# 任务包 04：部署层加固（R03+R04+R18，告警闭环/备份/SSL/容器基线）

## 目标

纯部署配置层修复，不改后端代码：让告警真正能发出来、数据库有自动备份、传输加密与容器安全基线达标。

## 任务

### R03 告警链路闭环

1. `deploy/prometheus/prometheus.yml` 补 `alerting:` 段，targets 指向 `alertmanager:9093`；`rule_files` 确认包含 alerts.yml。
2. `deploy/prometheus/prometheus.yml` 两个 job 的 target 从 docker-compose 服务名改为可配置形式：用环境变量占位或拆成 compose 专用与 k8s 专用两份文件（`prometheus-compose.yml` / `prometheus-k8s.yml`），k8s 版 backend target 写 `backend:8080` 并在文件头注释说明 K8s 下应改用 Service DNS 名。
3. `deploy/alertmanager/alertmanager.yml`：两个 receiver 的 `<WEBHOOK-URL>` 改为从环境变量读取（alertmanager 不支持 env 展开，则提供 `alertmanager.yml.example` + compose 里通过挂载脚本 sed 生成实际文件的 entrypoint 说明，选实现成本低的方案）；group_wait/group_interval 设 30s/5m；加一条 inhibit 规则：BackendPodRestarting 触发时抑制 HTTPErrorRateHigh。
4. alerts.yml 修正：DeploymentSuccessRateLow 的 1h rate() 窗口改为 `sum over` 6h 或 for 延长，注释说明低流量防误报。
5. `deploy/docker-compose.yml` 补 prometheus + alertmanager 服务（挂载上述配置与 rules），使监控栈成为部署拓扑一部分。

### R04 备份与传输加密

1. 新增 `deploy/k8s/backup-cronjob.yaml`：CronJob 每日 02:00 跑 `pg_dump --format=custom`（复用 `scripts/db-backup/backup.sh` 逻辑或直接内联命令），输出挂 PVC（`deploy/k8s/` 下补对应 PVC），保留 7 份（脚本内清理旧份），失败时 Pod 非零退出。
2. `deploy/k8s/backend-deployment.yaml`：删除 `DB_SSLMODE=disable`，改 `require`；`deploy/docker-compose.yml` 同步改（compose 内网可注明 `prefer`，不得 disable）。
3. `backend-deployment.yaml` 与 `frontend-deployment.yaml`、`postgres-statefulset.yaml` 补 securityContext：`runAsNonRoot: true`、`allowPrivilegeEscalation: false`、`seccompProfile: RuntimeDefault`、`capabilities.drop: [ALL]`；frontend Dockerfile（`frontend/Dockerfile:14-17` 附近）nginx 加 `USER`（nginx unprivileged 镜像 `nginxinc/nginx-unprivileged:1.27-alpine` 或自定义 USER 101，注意 8080 端口与前端 k8s Service targetPort 同步改）。
4. `deploy/k8s/postgres-statefulset.yaml` 补 liveness 探针（pg_isready，间隔与阈值参考 readiness）。

### R18 收尾

`deploy/k8s/kustomization.yaml` 纳入新增的 backup-cronjob 与 PVC；`docs/DEPLOYMENT.md` 增补"告警验证""备份恢复演练"两节（各 5 步以内操作清单）。

## 禁区

- 不改 backend/frontend 业务代码与镜像。
- 不引入 cert-manager、ExternalSecrets 等新组件。
- secrets.yaml 保持 placeholder 现状。

## 验收标准

- `promtool check config` 与 `promtool check rules` 对全部 prometheus/alertmanager 文件通过（promtool 可 docker run prom/prometheus 镜像执行）；
- `kubectl apply --dry-run=client -f deploy/k8s/` 全部资源通过；
- compose 形态 `docker compose up` 后：curl localhost:9090/-/healthy 正常、人工停掉 backend 触发 HTTPErrorRateHigh，alertmanager AM UI 能看到告警进入（本机验证步骤写进 DEPLOYMENT.md）；
- backup-cronjob 手动触发一次能在 PVC 中产出 dump 文件且旧份被清理。
