# UniDeploy Prometheus 接入说明

本目录包含 UniDeploy 后端业务指标的抓取配置与告警规则。

## 文件清单

| 文件 | 用途 |
| :--- | :--- |
| `prometheus-compose.yml` | 抓取配置（Docker Compose 形态）：target 用 compose 服务名，`alerting` 段指向 compose 内 alertmanager |
| `prometheus-k8s.yml` | Kubernetes 完整配置：发现同命名空间的后端 Pod，包含 Alertmanager 与规则加载；跨命名空间时调整 Alertmanager 和 kube-state-metrics 的 Service 地址 |
| `prometheus-scrape.yml` | 手动抓取配置：发现指定命名空间的后端 Pod，直连 Pod IP |
| `prometheus-pod-discovery.yaml` | 同命名空间发现所需的 ServiceAccount、Role、RoleBinding；仅授予 `list/watch pods` |
| `servicemonitor.yaml` | ServiceMonitor CR（Prometheus Operator 自动发现，未装 Operator 时不可用） |
| `alerts.yml` | 14 条业务告警规则（通知积压、平台事件积压/滞留/派发失败、成功率、外部/HTTP 错误率、approved 滞留、Pod 重启、配置漂移、Redis 连通性），compose/k8s 通用 |
| `alerts-k8s.yml` | 5 条 K8s 专用备份告警（Job 失败、26h 未调度/未成功、absent 守卫），依赖 kube-state-metrics；compose 不加载（否则 absent 守卫持续误报） |

`docker-compose.yml`（`builtin-monitoring` profile）与 K8s `deploy/components/monitoring/` 已将 Prometheus + Alertmanager + Grafana（含自动供应数据源与「UniDeploy 总览」仪表盘）纳入内置可插拔监控组件：当 `deploy/unideploy.yaml` 中 `monitoring.external: false`（默认）时，`./deploy/unideployctl.sh install` 自动部署完整监控栈；当 `monitoring.external: true` 时，可按本目录清单对接企业已有 Prometheus / `kube-prometheus-stack`。

## 快速接入

### 方式一：Docker Compose（随平台一起部署，推荐）

```bash
cd deploy
docker compose up -d prometheus alertmanager
```

- Prometheus UI：http://127.0.0.1:9090（仅绑定本机回环地址）
- Alertmanager UI：http://127.0.0.1:9093（仅绑定本机回环地址）
- 告警通知地址在 `deploy/.env` 中配置 `ALERTMANAGER_WEBHOOK_URL` /
  `ALERTMANAGER_ONCALL_WEBHOOK_URL`，alertmanager 启动时以 sed 渲染模板生成实际配置。

### 方式二：Docker 独立实例（体验/小规模）

以 `prometheus-compose.yml` 为模板，创建本地运行配置。将 `authorization.credentials` 的占位符改为 `credentials_file: /etc/prometheus/metrics_token`，用只读文件挂载同一个后端 `METRICS_TOKEN`；不得把真实令牌写入仓库。将后端和 Alertmanager 目标改为容器可达的地址，再挂载运行配置和 `alerts.yml`，UI 仅绑定本机回环地址。直接挂载仓库原模板不会注入令牌。

### 方式三：接入已有 Prometheus

把本目录的配置合并进现有 Prometheus：

1. `scrape_configs` 追加 `unideploy-backend` job，target 指向实际后端地址。使用只读令牌文件提供同一个 `METRICS_TOKEN`；不要原样复制 Compose 的 `__METRICS_TOKEN__` 占位符。K8s 有多个副本时，按下文发现每个 Pod，不要用负载均衡 Service 作为唯一静态目标。
2. `rule_files` 加载 `alerts.yml`；有备份 CronJob 与 kube-state-metrics 的 K8s 环境同时加载 `alerts-k8s.yml`。
3. `alerting` 段指向实际 Alertmanager 地址。用 `promtool` 检查合并后的配置和规则，通过后按现有运维流程重载（`/-/reload` 需开启 `--web.enable-lifecycle`）。

### 方式四：Kubernetes

后端 Service 端口名为 `http`（8080）。Release 模式要求 `METRICS_TOKEN`；抓取器必须向 `/metrics` 发送匹配的 Bearer 令牌。后端 NetworkPolicy 允许同命名空间和 `monitoring` 命名空间访问 8080；如果监控部署在其他命名空间，须核对受信来源及相应策略。

#### 接入方式 1：有 kube-prometheus-stack（Prometheus Operator）→ ServiceMonitor

在后端所在命名空间创建 `servicemonitor.yaml`，令 `spec.namespaceSelector.matchNames` 指向该命名空间（例如 `unideploy-dev` 或 `unideploy-prod`）。`bearerTokenSecret` 引用 **ServiceMonitor 同命名空间**的 `unideploy-secrets` 中的 `METRICS_TOKEN` 键。Prometheus 的 `serviceMonitorNamespaceSelector` 要包含该命名空间；`serviceMonitorSelector` 要匹配 `metadata.labels.release` 等实际选择条件。

Operator 每 30 秒按后端 Service 端点抓取，随副本变化自动更新。不把此 CR 纳入平台基础 Kustomize；无 Operator CRD 时改用手动抓取。

#### 接入方式 2：手动抓取配置（`kubernetes_sd`）

两份配置都发现 `Running` 的 `backend` 容器的 `http:8080` 端口，直连每个 Pod IP，并附加 `pod`、`namespace` 标签。

- **同命名空间**：`prometheus-k8s.yml` 是完整配置。让 Prometheus 使用 `prometheus-pod-discovery.yaml` 提供的 `unideploy-prometheus` ServiceAccount；按实际部署调整 Alertmanager 与 kube-state-metrics 的 Service 地址。
- **跨命名空间或合并已有配置**：在 `prometheus-scrape.yml` 的 `namespaces.names` 中填入目标命名空间。每个目标命名空间仅为 Prometheus 实际使用的 ServiceAccount 绑定 `list/watch pods` 的 Role；RoleBinding 的 `subjects[].namespace` 指向该 ServiceAccount 所在命名空间。不需要给集群范围的读权限。
- **令牌文件**：在 Prometheus 所在命名空间准备同值 Secret，只读挂载其 `METRICS_TOKEN` 键为 `/etc/prometheus/metrics_token`，或将 `bearer_token_file` 改成实际挂载路径。跨命名空间不能直接挂载后端的 Secret。
- **配置格式**：自建 Prometheus 将 `scrape_configs` 下的 job 合并进主配置。Operator 的 `additionalScrapeConfigs` Secret 只接收 YAML job 列表（从 `- job_name: unideploy-backend` 开始），**不是**包含 `global` 或 `scrape_configs` 的完整文件；它不会自动创建令牌挂载或发现所需的 RBAC。

#### 接入方式 3：集群没有外部监控栈（推荐直接使用内置 `deploy/components/monitoring`）

若集群尚未部署 `kube-prometheus-stack`，在 `deploy/unideploy.yaml` 保持默认 `monitoring.external: false` 执行 `./deploy/unideployctl.sh install`（或使用 `deploy/overlays/{dev,prod}`），平台会自动部署原生 K8s API 形态的 `unideploy-prometheus`、`unideploy-alertmanager` 与预置数据源/总览大盘的 `unideploy-grafana`（无第三方 CRD 依赖）。如需在集群全局独立安装 `kube-prometheus-stack`，也可使用 Helm：

```bash
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm repo update
helm install kube-prometheus-stack prometheus-community/kube-prometheus-stack \
  -n monitoring --create-namespace
```

部署后将 `monitoring.external: true` 并回到接入方式 1。

### 告警规则加载（K8s）

- **kube-prometheus-stack**：把 `alerts.yml` 与 `alerts-k8s.yml` 的规则组转写为 `PrometheusRule` CRD（`spec.groups` 内容与两个文件的 `groups` 合并一致），并确认其 `release` 标签与 Operator 的 `ruleSelector` 匹配：

  ```yaml
  apiVersion: monitoring.coreos.com/v1
  kind: PrometheusRule
  metadata:
    name: unideploy-alerts
    labels:
      release: kube-prometheus-stack # 与 ServiceMonitor 同规则
  spec:
    groups: [] # 替换为两个文件的 groups 列表；按本实例监控范围设置命名空间过滤
  ```

- **自建 Prometheus**：把规则文件以 ConfigMap 挂载到 `rule_files` 指定的位置。配置中的规则文件相对路径以配置文件目录为基准。`alerting` 指向实际 Alertmanager；通知网关模板见 `deploy/alertmanager/alertmanager.yml.example`。

接入 kube-state-metrics 后，按目标环境调整 `BackendPodRestarting` 的 `namespace` 过滤。共享监控实例也要为备份规则明确环境范围，尤其不要让跨命名空间的 `max` 或 `absent` 用另一环境的正常备份掩盖本环境故障。

### 验证抓取

1. 在 Prometheus 的 **Status → Targets** 确认每个预期后端 Pod 都有一个健康目标，不只验证其中一个。手动配置查 `unideploy-backend` job；Operator 按 ServiceMonitor 名称查找生成的目标组。
2. 若无目标，查选择器、命名空间、发现 RBAC；若目标返回 401，查令牌一致性与挂载路径；若连接超时，核对 Pod IP、端口和网络策略。不要在终端或日志输出令牌。
3. 查询 `unideploy_redis_up` 验证预期副本均有数据，已启用的 Redis 正常时为 1；未配置 Redis 时也为 1。K8s 再查询 `kube_cronjob_status_last_schedule_time`，按命名空间确认 `unideploy-db-backup` 有数据。抓取成功不等于告警投递成功。

## 配置校验

在仓库根目录运行。使用临时目录放示例配置和占位令牌，不挂载实际 Secret：

```bash
(
  set -eu
  check_dir=$(mktemp -d)
  trap 'rm -r "$check_dir"' EXIT
  image=prom/prometheus:v3.14.0
  cp deploy/prometheus/{prometheus-compose,prometheus-k8s,prometheus-scrape,alerts,alerts-k8s}.yml "$check_dir/"
  printf '%s\n' dummy-token-for-config-check > "$check_dir/metrics_token"
  chmod 0755 "$check_dir"
  chmod 0644 "$check_dir"/*
  for config in prometheus-compose.yml prometheus-k8s.yml prometheus-scrape.yml; do
    docker run --rm --network none --entrypoint promtool -v "$check_dir:/etc/prometheus:ro" \
      "$image" check config "/etc/prometheus/$config"
  done
  docker run --rm --network none --entrypoint promtool -v "$check_dir:/etc/prometheus:ro" \
    "$image" check rules /etc/prometheus/alerts.yml /etc/prometheus/alerts-k8s.yml
)
```

这是语法和引用文件校验，不验证集群抓取权限、网络连通性或告警投递。

## 指标清单（unideploy_*）

| 指标 | 类型 | 说明 |
| :--- | :--- | :--- |
| `unideploy_deployment_duration_seconds` | Histogram | 部署 started_at → 终态耗时分布 |
| `unideploy_deployment_result_total{status}` | Counter | 部署终态计数（success/failed/rollback/rejected），覆盖轮询、Webhook、审批失败、超时收敛全部路径 |
| `unideploy_deployment_stale_approved_total` | Counter | approved 滞留超执行窗口（30 分钟）被收敛为 failed 的记录数，正常恒为 0 |
| `unideploy_external_api_duration_seconds{target}` | Histogram | ArgoCD/Jenkins API 调用耗时 |
| `unideploy_external_api_errors_total{target}` | Counter | ArgoCD/Jenkins API 失败计数 |
| `unideploy_outbox_pending` | Gauge | 通知发件箱待派发条数 |
| `unideploy_outbox_oldest_pending_age_seconds` | Gauge | 最老待派发消息滞留时长 |
| `unideploy_outbox_dispatch_failures_total` | Counter | 通知派发失败次数（含重试） |
| `unideploy_outbox_failed` | Gauge | 重试耗尽的通知数量 |
| `unideploy_audit_outbox_pending` | Gauge | 待投递的审计事件数 |
| `unideploy_audit_outbox_oldest_pending_age_seconds` | Gauge | 最老待投递审计事件的滞留时长 |
| `unideploy_audit_outbox_dispatch_failures_total` | Counter | 审计投递失败次数（含重试） |
| `unideploy_audit_outbox_failed` | Gauge | 重试耗尽的审计事件数量 |
| `unideploy_platform_events_pending` | Gauge | 待分发的平台事件数 |
| `unideploy_platform_events_oldest_pending_age_seconds` | Gauge | 最老待分发平台事件的滞留时长 |
| `unideploy_platform_events_dispatch_failures_total` | Counter | 平台事件分发失败次数（含重试） |
| `unideploy_active_pollers{kind}` | Gauge | 在途部署或构建轮询 goroutine 数 |
| `unideploy_retention_deleted_total{table}` | Counter | 保留策略删除的过期记录数 |
| `unideploy_pipeline_run_result_total{status}` | Counter | 流水线构建终态计数 |
| `unideploy_pipeline_run_duration_seconds` | Histogram | 构建从开始到终态的耗时 |
| `unideploy_approval_wait_seconds` | Histogram | 审批从创建到通过、拒绝或超时的等待时间 |
| `unideploy_db_pool_in_use` | Gauge | 使用中的数据库连接数 |
| `unideploy_db_pool_wait_count_total` | Counter | 等待空闲数据库连接的累计次数 |
| `unideploy_db_pool_max_open` | Gauge | 数据库连接池打开连接上限 |
| `unideploy_sse_clients` | Gauge | 当前活跃 SSE 连接数 |
| `unideploy_sse_events_dropped_total` | Counter | SSE 分发、重放或桥接中丢弃的事件数 |
| `unideploy_artifact_download_corruption_total` | Counter | 下载流校验和与登记值不一致的次数 |
| `unideploy_artifact_storage_bytes` | Gauge | 制品本地存储占用字节数 |
| `unideploy_http_requests_total{method,route,status}` | Counter | HTTP 请求总数（route 为路由模板，无高基数） |
| `unideploy_http_request_duration_seconds{method,route}` | Histogram | HTTP 请求耗时 |
| `unideploy_http_requests_inflight` | Gauge | 处理中 HTTP 请求数 |
| `unideploy_redis_up` | Gauge | Redis 连通性（1=正常，0=异常；未配置 Redis 时恒为 1），驱动 `RedisDown` 告警，每副本独立暴露 |
| `unideploy_argocd_drift_apps` | Gauge | ArgoCD OutOfSync 应用数，驱动 `ArgoCDDriftDetected` 告警 |

应用自身的指标只用 `status`、`target`、`kind`、`method`、`route`、`table` 等有限取值标签，不含应用 ID 或环境 ID。`pod`、`namespace` 等是抓取端附加的目标标签。

## 告警依赖说明

- `alerts.yml` 中除 `BackendPodRestarting` 外的规则使用后端指标。`BackendPodRestarting` 依赖 kube-state-metrics 的 `kube_pod_container_status_restarts_total`；指标缺失时该规则不触发。
- `alerts-k8s.yml` 的 5 条备份规则使用 kube-state-metrics 的 `kube_job_*`、`kube_cronjob_*` 指标。缺失守卫最终会在指标不可用时报警。Compose 没有备份 CronJob，不加载该文件。
- 无足够流量或缺少序列时，比率规则可能无数据或得到 NaN，不能用「无告警」推断链路健康。

## 安全提示

`/metrics` 不使用用户 JWT，但 release 模式强制抓取令牌。令牌和网络隔离同时保留；不要通过 Ingress 将 `/metrics` 暴露到公网。
