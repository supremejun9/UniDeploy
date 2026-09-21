# UniDeploy Prometheus 接入说明

本目录包含 UniDeploy 后端业务指标的抓取配置与告警规则。

## 文件清单

| 文件 | 用途 |
| :--- | :--- |
| `prometheus-compose.yml` | 抓取配置（Docker Compose 形态）：target 用 compose 服务名，`alerting` 段指向 compose 内 alertmanager |
| `prometheus-k8s.yml` | 抓取配置（Kubernetes 形态）：K8s 部署时使用，上线前将 target 改为 Service DNS 名 |
| `alerts.yml` | 6 条业务告警规则（通知积压、成功率、外部/HTTP 错误率、approved 滞留、Pod 重启） |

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
2. `rule_files` 追加 `alerts.yml`（或将其纳入既有规则目录）。
3. `alerting` 段指向实际 alertmanager 地址。
4. `kubectl rollout restart` 或向 Prometheus 发送 `/-/reload`（需启动时带 `--web.enable-lifecycle`）。

### 方式四：Kubernetes

使用 `prometheus-k8s.yml`（K8s 下应把 target 改为 Service DNS 名后再上线），
与 `alerts.yml` 一起制作成 ConfigMap 挂载到 Prometheus Pod：

```bash
kubectl -n unideploy create configmap unideploy-prometheus \
  --from-file=prometheus-k8s.yml --from-file=alerts.yml
```

若使用 kube-prometheus-stack，也可将 `alerts.yml` 中的规则组转写为 `PrometheusRule` CRD。

## 配置校验

```bash
docker run --rm -v $(pwd):/check:ro prom/prometheus:latest \
  promtool check config /check/prometheus-compose.yml
docker run --rm -v $(pwd):/check:ro prom/prometheus:latest \
  promtool check rules /check/alerts.yml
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

标签约定：仅使用 `status/target/kind/method/route` 等低基数标签，不含应用 ID、环境 ID 等用户数据维度。

## 告警依赖说明

- 第 1-5 条告警仅依赖本服务指标。
- 第 6 条（Pod 重启）依赖 [kube-state-metrics](https://github.com/kubernetes/kube-state-metrics)，
  未部署时该规则不产生数据、不会误报；按需删除或保留。
- 除法类规则在无流量时分母为 0、结果为 NaN，Prometheus 视为不触发，无需额外防护。

## 安全提示

后端 `/metrics` 端点不做 JWT 鉴权（抓取器无法携带凭证），依靠网络层隔离：
仅允许 Prometheus 所在内网/127.0.0.1 访问，不要通过 Ingress 暴露到公网。
