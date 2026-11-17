# UniDeploy Prometheus 接入说明

本目录包含 UniDeploy 后端业务指标的抓取配置与告警规则。

## 文件清单

| 文件 | 用途 |
| :--- | :--- |
| `prometheus-compose.yml` | 抓取配置（Docker Compose 形态）：target 用 compose 服务名，`alerting` 段指向 compose 内 alertmanager |
| `prometheus-k8s.yml` | 抓取配置（Kubernetes 形态）：K8s 部署时使用，上线前将 target 改为 Service DNS 名 |
| `prometheus-scrape.yml` | 抓取配置（K8s 无 Operator 手动方案）：kubernetes_sd 服务发现，直连 Pod IP |
| `servicemonitor.yaml` | ServiceMonitor CR（Prometheus Operator 生态自动发现，未装 Operator 时不可用） |
| `alerts.yml` | 14 条业务告警规则（通知积压、平台事件积压/滞留/派发失败、成功率、外部/HTTP 错误率、approved 滞留、Pod 重启、配置漂移、Redis 连通性），compose/k8s 通用 |
| `alerts-k8s.yml` | 5 条 K8s 专用备份告警（Job 失败、26h 未调度/未成功、absent 守卫），依赖 kube-state-metrics；compose 不加载（否则 absent 守卫持续误报） |

`docker-compose.yml` 已将 prometheus + alertmanager 纳入部署拓扑（R03 告警闭环），
`docker compose up -d` 即启动完整监控栈。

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

```bash
cd deploy/prometheus
docker run -d --name unideploy-prometheus -p 9090:9090 \
  --network unideploy_default \
  -v $(pwd)/prometheus-compose.yml:/etc/prometheus/prometheus.yml:ro \
  -v $(pwd)/alerts.yml:/etc/prometheus/alerts.yml:ro \
  prom/prometheus:latest
```

> `--network` 指向 UniDeploy 的 compose 网络以便解析 `unideploy-backend` 主机名；
> 目标地址不在该网络时，把 `prometheus-compose.yml` 中的 target 改为可达地址（如 `host.docker.internal:8080`）。

### 方式三：接入已有 Prometheus

把本目录文件内容合并进现有配置：

1. `scrape_configs` 追加 `unideploy-backend` job（target 指向实际后端地址）。
2. `rule_files` 追加 `alerts.yml`（K8s 形态同时追加 `alerts-k8s.yml`，或将其纳入既有规则目录）。
3. `alerting` 段指向实际 alertmanager 地址。
4. `kubectl rollout restart` 或向 Prometheus 发送 `/-/reload`（需启动时带 `--web.enable-lifecycle`）。

### 方式四：Kubernetes（接入现有监控栈，不自建）

按集群现状三选一。前提：backend 已按 `deploy/overlays/prod` 部署（Service 端口名 `http`，`/metrics` 无鉴权，仅限内网抓取）。

#### 接入方式 1：有 kube-prometheus-stack（Prometheus Operator）→ ServiceMonitor

```bash
kubectl apply -f deploy/prometheus/servicemonitor.yaml -n unideploy   # dev/prod 换对应 namespace
```

- Operator 自动发现并按 30s 间隔抓取；Pod 扩缩自动跟随，无需维护 target 列表
- 文件内两处按实际环境调整：`metadata.labels["release"]`（须与 helm 安装 kube-prometheus-stack 的 release 名一致，否则 Operator 的 serviceMonitorSelector 匹配不到）、`namespaceSelector.matchNames`
- **未安装 Operator（CRD 不存在）时本文件无法创建**，改用接入方式 2

#### 接入方式 2：无 Operator → 手动抓取配置（kubernetes_sd）

`prometheus-scrape.yml` 是可直接加载的完整配置（pod 角色服务发现，直连 Pod IP:8080，relabel 附加 pod/namespace 标签）：

- 自建 Prometheus：把 `scrape_configs` 段并入主配置后 reload（需 `--web.enable-lifecycle`）或重启
- kube-prometheus-stack 但不想用 ServiceMonitor：写入 `additionalScrapeConfigs` Secret

  ```bash
  # 追加到已有的 additional-scrape-configs（存在则先取出合并）
  kubectl -n monitoring create secret generic additional-scrape-configs \
    --from-file=prometheus-additional.yaml=prometheus-scrape.yml \
    --dry-run=client -o yaml | kubectl apply -f -
  # 并确认 Helm values 中 prometheus.prometheusSpec.additionalScrapeConfigs 已挂载该 Secret
  ```

#### 接入方式 3：集群完全没有监控栈

建议先部署 kube-prometheus-stack（自带 Prometheus + Alertmanager + Operator + 常用告警），一行 Helm：

```bash
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm repo update
helm install kube-prometheus-stack prometheus-community/kube-prometheus-stack \
  -n monitoring --create-namespace
```

部署后回到接入方式 1。本仓库不交付监控栈部署清单。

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
    groups: [] # 粘贴 alerts.yml 的 groups 内容
  ```

- **自建 Prometheus**：`rule_files` 追加 `alerts.yml` 与 `alerts-k8s.yml`（ConfigMap 挂载，见下），`alerting` 段指向实际 Alertmanager 地址（钉钉/飞书经 webhook 适配层，模板见 `deploy/alertmanager/alertmanager.yml.example`）

```bash
kubectl -n unideploy create configmap unideploy-prometheus \
  --from-file=prometheus-scrape.yml --from-file=alerts.yml --from-file=alerts-k8s.yml
```

### 验证抓取

```bash
# 1) 后端指标端点可达性（集群内）：
kubectl -n unideploy run curl --rm -it --image=curlimages/curl --restart=Never -- \
  curl -s http://unideploy-backend:8080/metrics | grep unideploy_

# 2) Prometheus UI（kube-prometheus-stack）→ Status/Targets：
#    出现 unideploy-backend 且 State=Up；Graph 查询 unideploy_redis_up 应返回 1
```

主要指标速览：`unideploy_redis_up`（Redis 连通性，驱动 RedisDown 告警）、`unideploy_http_requests_total`（驱动 5xx 告警）、`unideploy_deployment_result_total`（部署成功率）、`unideploy_outbox_pending`（通知积压）、`unideploy_argocd_drift_apps`（配置漂移）。完整清单见下表。

## 配置校验

```bash
docker run --rm -v $(pwd):/check:ro prom/prometheus:latest \
  promtool check config /check/prometheus-compose.yml
docker run --rm --entrypoint promtool -v $(pwd):/check:ro \
  prom/prometheus:latest check config /check/prometheus-scrape.yml
docker run --rm --entrypoint promtool -v $(pwd):/check:ro \
  prom/prometheus:latest check rules /check/alerts.yml
```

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
| `unideploy_active_pollers{kind}` | Gauge | 在途部署状态轮询 goroutine 数（异常增长=泄漏信号） |
| `unideploy_http_requests_total{method,route,status}` | Counter | HTTP 请求总数（route 为路由模板，无高基数） |
| `unideploy_http_request_duration_seconds{method,route}` | Histogram | HTTP 请求耗时 |
| `unideploy_http_requests_inflight` | Gauge | 处理中 HTTP 请求数 |
| `unideploy_redis_up` | Gauge | Redis 连通性（1=正常，0=异常；未配置 Redis 时恒为 1），驱动 `RedisDown` 告警，每副本独立暴露 |
| `unideploy_argocd_drift_apps` | Gauge | ArgoCD OutOfSync 应用数，驱动 `ArgoCDDriftDetected` 告警 |

标签约定：仅使用 `status/target/kind/method/route` 等低基数标签，不含应用 ID、环境 ID 等用户数据维度。

## 告警依赖说明

- 第 1-5 条告警仅依赖本服务指标。
- 第 6 条（Pod 重启）依赖 [kube-state-metrics](https://github.com/kubernetes/kube-state-metrics)，
  未部署时该规则不产生数据、不会误报；按需删除或保留。
- `alerts-k8s.yml` 的备份规则全部依赖 kube-state-metrics（`kube_job_*` / `kube_cronjob_*`）。
  K8s 未部署 KSM 时 absent 守卫会告警（指标缺失本身即灾备链路不可信），这是预期行为；
  compose 形态没有备份 CronJob，故不加载该文件，避免持续误报。
- 除法类规则在无流量时分母为 0、结果为 NaN，Prometheus 视为不触发，无需额外防护。

## 安全提示

后端 `/metrics` 端点不做 JWT 鉴权（抓取器无法携带凭证），依靠网络层隔离：
仅允许 Prometheus 所在内网/127.0.0.1 访问，不要通过 Ingress 暴露到公网。
