import type { DocVisualKey } from '../components/portal/DocsVisuals'

export interface DocCodeBlock {
  title?: string
  lang: 'bash' | 'yaml' | 'json' | 'python' | 'http' | 'dockerfile'
  code: string
}

export interface DocCallout {
  tone: 'info' | 'warning' | 'success' | 'error'
  title: string
  body: string
}

export interface DocTable {
  title?: string
  headers: string[]
  rows: string[][]
}

export interface DocStep {
  title: string
  detail: string
  code?: string
}

export interface DocSection {
  id: string
  title: string
  visual?: DocVisualKey
  paragraphs?: string[]
  steps?: DocStep[]
  bullets?: string[]
  tables?: DocTable[]
  codeBlocks?: DocCodeBlock[]
  callout?: DocCallout
  action?: {
    label: string
    to: string
  }
}

export interface DocChapter {
  slug: string
  category: '入门与核心' | '交付与编排' | '治理与安全' | '运维与集成'
  title: string
  shortTitle: string
  description: string
  readingMinutes: number
  updatedAt: string
  keywords: string[]
  sections: DocSection[]
}

export interface PortalFAQItem {
  key: string
  question: string
  answer: string
  docSlug: string
}

export const PORTAL_APP_VERSION = import.meta.env.VITE_APP_VERSION ?? 'v2.0'

export const DOC_CHAPTERS: DocChapter[] = [
  {
    slug: 'quickstart',
    category: '入门与核心',
    title: '快速开始、核心概念与角色分工',
    shortTitle: '快速开始与概念',
    description:
      '系统理解 UniDeploy v2.0 原生 Kustomize GitOps 四层隔离模型、角色职责划分、快捷键体系，并在 5 分钟内跑通首个应用从源码构建到集群收敛的完整闭环。',
    readingMinutes: 7,
    updatedAt: '2026-12-30',
    keywords: ['快速开始', '概念', '架构', 'GitOps', 'Kustomize', '首次发布', '角色', '快捷键', 'krusty'],
    sections: [
      {
        id: 'core-model',
        title: '1. 核心交付模型：原生 Kustomize 四层强隔离',
        visual: 'gitops-arch',
        paragraphs: [
          'UniDeploy v2.0 彻底废除了共享公共 Helm 模板黑盒与旧版「接管→毕业」双轨状态机，统一收敛为透明、可读、可审计的原生 Kustomize GitOps 模型。',
          '每一个「应用 × 环境」绑定关系在数据库中以 application_gitops_bindings 表作为唯一事实源，在 GitLab 配置仓中严格对应独立的 envs/<env>/<app>/ 目录，所有变更在写入 GitLab 前均必须通过后端内嵌的官方 krusty 纯内存试渲染与 K8s 语义门禁。',
        ],
        tables: [
          {
            title: 'GitOps 配置仓标准目录结构与职责契约（envs/<env>/<app>/）',
            headers: ['文件路径', '是否必选', '托管职责', '平台安全约束'],
            rows: [
              [
                'kustomization.yaml',
                '必选',
                '声明 resources、容器级 Strategic Merge Patch 与 configMapGenerator',
                '严禁使用顶层 images:（防误改 Sidecar）与顶层 namespace: 转换器',
              ],
              [
                'deployment.yaml / statefulset.yaml / cronjob.yaml',
                '必选其一',
                '工作负载基线声明（含文件头环境身份横幅与显式 metadata.namespace）',
                '存量接管时 100% 保持原 spec.template，不注入 restartedAt，确保首同步 0 重启',
              ],
              [
                'configs/<filename>',
                '按需生成',
                '应用配置文件（如 application.yaml、nginx.conf），经 configMapGenerator 挂载',
                '内容变更自动更新 ConfigMap 哈希后缀，驱动业务 Pod 安全滚动',
              ],
              [
                'service.yaml / ingress.yaml',
                '可选伴生',
                '应用独占的集群内服务与外部域名路由配置',
                '存量接管默认不强制纳管；支持事后安全补录并硬拦截多服务共享网关 Ingress',
              ],
            ],
          },
        ],
        callout: {
          tone: 'info',
          title: '为什么禁止 kustomization.yaml 顶层 images:？',
          body: '若某 Pod 同时包含业务主容器与同镜像的工具 initContainer / Sidecar，顶层 images: 会无差别替换所有容器镜像。UniDeploy 统一通过 patches 精准锚定 target_container 更新镜像、配额、探针与环境变量。',
        },
      },
      {
        id: 'roles-and-views',
        title: '2. 角色职责划分与自适应控制台视图',
        paragraphs: [
          '平台内置四类基础角色并支持「项目组（Project Group）」批量成员继承，侧边栏与操作按钮按当前用户权限自动做减法：',
        ],
        tables: [
          {
            title: '平台角色职责与默认视图对比',
            headers: ['角色', '默认首页视图', '核心可执行操作', '典型边界限制'],
            rows: [
              [
                '管理员 (admin)',
                '全局运维仪表盘',
                '系统设置、LDAP/角色、环境与集群凭证、存量纳管、模板批量下发、紧急突破封网',
                '受生产环境 :latest 拦截与审批门禁（开启审批时）双重审计记录',
              ],
              [
                '运维人员 (ops)',
                '全局运维仪表盘',
                '部署控制台、环境管理、存量批量接管、组合发版单、漂移回填、审批放行',
                '默认不可修改全局用户/角色或重置平台级基础设施密钥',
              ],
              [
                '开发人员 (developer)',
                '研发个人工作台',
                '所属应用构建与发版、组合发版单、查看 Pod 只读日志（含 --previous）、配置申请',
                '生产变更自动进入审批单；隐藏存量纳管与全局环境管理等运维菜单',
              ],
              [
                '测试人员 (qa)',
                '研发个人工作台',
                '非生产环境发版验证、查看发布记录、构建日志与制品溯源',
                '生产环境只读，无权执行回滚、删除或生产 Pod Web Shell',
              ],
            ],
          },
        ],
      },
      {
        id: 'five-minute-sop',
        title: '3. 五分钟端到端上手 SOP',
        steps: [
          {
            title: '前置接入（管理员一次性配置）',
            detail:
              '进入「系统设置」依次配置：① GitOps 配置仓库（GitLab URL + 读写 Token）；② 镜像凭证（Harbor 或华为云 SWR）；③ 在「环境管理」新建环境（如 dev / uat / prod），绑定目标 K8s kubeconfig 与 ArgoCD 地址。',
          },
          {
            title: '创建或纳管应用',
            detail:
              '在「应用管理」点击「新建应用」填写应用名（RFC 1123 小写字母数字连字符）与源码 Git 地址，选择首个环境初始化目录；若现网已有运行中的服务，直接使用「存量纳管」一键 0 重启批量导入。',
          },
          {
            title: '配置环境构建与 DAG 流水线',
            detail:
              '进入应用详情 →「流水线」页签，选择套用标准模板（如 K8s 标准发布：源码克隆 → BuildKit 构建 → ArgoCD 部署），确认镜像仓库项目名与 Dockerfile 路径。',
          },
          {
            title: '一键发版与观测验证',
            detail:
              '点击应用详情左上角蓝色「发布」按钮，默认「从代码构建并发布」（选择分支/Tag），提交后实时查看 DAG 节点日志；部署完成后在「概览与实例」顶部查看 Pod 实时 CPU/内存水位，后台自动进入 5 分钟稳定观察窗。',
          },
        ],
        bullets: [
          '全局效率技巧：在控制台任意页面按 ⌘K（Windows/Linux 按 Ctrl+K）可唤起全局命令面板，秒级搜索跳转任意应用、环境、设置项或文档中心。',
        ],
        action: { label: '前往应用管理开始体验', to: '/applications' },
      },
    ],
  },
  {
    slug: 'onboarding',
    category: '入门与核心',
    title: '应用接入、Dockerfile 三种构建方式与多环境扩绑',
    shortTitle: '应用接入与构建配置',
    description:
      '详解接入前自查清单、全新初始化、异名工作负载 0 重启原地收编、伴生路由补录，以及仓库 Dockerfile / 平台构建模板 / 自定义内容三种方式与可选 HPA/PDB YAML 样例。',
    readingMinutes: 12,
    updatedAt: '2026-12-31',
    keywords: [
      '应用接入',
      'Onboarding',
      'Dockerfile',
      '自定义 Dockerfile',
      'inline',
      '构建模板',
      'BUILD_BASE_IMAGE',
      'RUNTIME_BASE_IMAGE',
      '环境',
      '异名',
      '收编',
      'Ingress',
      'Service',
      '补录',
      '克隆',
      'HPA',
      'PDB',
      'YAML',
    ],
    sections: [
      {
        id: 'onboarding-checklist',
        title: '1. 应用接入前自查清单',
        bullets: [
          '源码仓库已可被平台 Git 凭证（系统设置 → 构建凭证）读取，仓库内存在可用 Dockerfile（或计划选用平台托管构建模板）。',
          '明确应用服务形态：HTTP 服务需确认容器监听端口（containerPort）与就绪探针路径（如 /healthz）；后台 Worker / 消费服务可将端口模式设为「无端口 Worker」。',
          '若目标集群已存在人工部署的同名或异名负载，切勿删除重建——直接走「场景 B：0 重启原地收编」即可无损纳管。',
          '梳理敏感配置：数据库连接串、AK/SK、JWT 密钥等严禁写进 Dockerfile 或普通环境变量，准备好在接入后写入「配置与密钥 → 加密密钥 (Secret)」。',
        ],
      },
      {
        id: 'multi-env-bind',
        title: '2. 接入新环境的两种模式（初始化克隆 vs 0 重启原地收编）',
        visual: 'onboard-walkthrough',
        paragraphs: [
          '在应用详情页点击环境胶囊栏右侧的「+ 接入环境」，平台会对目标集群发起实时 Preflight 探测，智能推荐最安全的接入路径：',
        ],
        tables: [
          {
            title: '多环境接入模式对比与适用场景',
            headers: ['接入模式', '适用场景', '配置生成机制', '对现网集群影响'],
            rows: [
              [
                '场景 A1：从上游环境克隆（推荐新环境）',
                '应用已在 dev/uat 稳定运行，现需准入 uat/prod 且目标集群尚无该负载',
                '自动克隆上游环境的资源配额、探针、ConfigMap 结构，自动改写目标 Namespace、环境横幅与镜像 PullSecret',
                '新建独立 envs/<env>/<app>/ 目录与 ArgoCD App，待首次发布触发创建',
              ],
              [
                '场景 A2：空白标准初始化',
                '全新业务首次上云，尚无任何上游环境可参考',
                '按表单填写的副本数、Service 端口与可选 Ingress 域名生成标准 Kustomize 目录',
                '零冲突新建',
              ],
              [
                '场景 B：0 重启原地收编',
                '目标集群内已有存量运行中的 Deployment / StatefulSet / CronJob（支持同名或异名）',
                '同名/相似未纳管负载自动置顶高亮，支持按命名空间与关键词检索；选定 target_container 后原样清洗入库',
                '不注入 restartedAt、HPA 自动免管，首同步 100% 零 Pod 重启',
              ],
            ],
          },
        ],
      },
      {
        id: 'network-companions',
        title: '3. 访问入口来源识别与 Service / Ingress 事后安全补录',
        paragraphs: [
          '为避免存量接管误碰现网共享网关，接管与原地收编默认仅纳管工作负载（不自动勾选伴生 Service / Ingress）。当 GitOps 目录不含 service.yaml / ingress.yaml 时，详情页头部「访问入口」会自动从 K8s 集群只读探测匹配选择器或工作负载名的入口，并展示虚线标记「集群只读发现（未入 GitOps）」。',
          '当团队希望将某个应用独占的 Service 或 Ingress 一并纳入 GitOps 走版本审计与生产审批时，按以下步骤安全补录：',
        ],
        steps: [
          {
            title: '打开部署清单补录弹窗',
            detail:
              '进入应用详情 →「配置与密钥」→「部署清单 (YAML)」，点击工具栏「从集群补录 Service / Ingress」。',
          },
          {
            title: '自动冲突与共享网关安检',
            detail:
              '后端实时扫描目标命名空间：若某 Ingress 的 defaultBackend 或 rules 同时指向其他应用的 Service，将标记为「共享网关 · 禁止导入」并硬拦截；若已被其他 ArgoCD 应用托管，标记为「托管冲突 · 禁止导入」。',
          },
          {
            title: '清洗运行时脏字段并载入草稿',
            detail:
              '勾选「可安全补录」项点击「载入到编辑器草稿」，平台自动剥离 ClusterIP、IPFamilies、Finalizers 与旧追踪注解，生成 service.yaml / ingress.yaml 并自动追加到 kustomization.yaml 的 resources 列表。',
          },
          {
            title: '核对渲染 Diff 并提交审批',
            detail:
              '此时尚未改动线上！点击提交按钮核对 Unified Diff，免审批环境原子落库，生产/审批环境自动生成配置变更审批单。',
          },
        ],
        callout: {
          tone: 'error',
          title: '高危 Prune 断流防线',
          body: '一旦 Service / Ingress 纳入 GitOps 且环境开启了 ArgoCD 自动同步（默认带 prune: true），日后若从 kustomization.yaml 中移除该文件引用，ArgoCD 会直接删除现网路由！平台已在提交确认框内置红色高危 Prune 预警。',
        },
        action: { label: '打开应用管理', to: '/applications' },
      },
      {
        id: 'dockerfile-three-modes',
        title: '4. 应用构建配置：Dockerfile 三种方式使用说明与生产样例',
        paragraphs: [
          '在「新建应用」或「应用详情 → 目标环境 → 应用设置 / 配置与密钥 → 本环境构建配置」中，UniDeploy 支持按应用及按环境独立选择 Dockerfile 三种来源：仓库内文件（repo）、平台构建模板（template）与自定义内容（inline，存平台）。三种方式共享两大保留构建参数 ARG BUILD_BASE_IMAGE（编译基础镜像）与 ARG RUNTIME_BASE_IMAGE（运行基础镜像），可在 DAG buildkit 节点下拉一键覆盖升级基线，无需改写业务 Dockerfile。',
        ],
        tables: [
          {
            title: 'Dockerfile 三选一模式对比与适用场景',
            headers: ['方式', '存放位置与是否改代码仓', '参数与版本机制', '典型适用场景'],
            rows: [
              [
                '方式一：仓库内文件（repo，默认）',
                '业务 Git 仓库内（默认 /Dockerfile，支持填子目录如 /services/api/Dockerfile）',
                '支持 BUILD_BASE_IMAGE / RUNTIME_BASE_IMAGE 动态注入；随 Git 分支演化',
                '研发自主掌控构建逻辑、已有成熟 Dockerfile 或 Monorepo 多服务仓库',
              ],
              [
                '方式二：平台构建模板（template）',
                '「系统设置 → 构建模板」集中维护，业务代码仓零 Dockerfile',
                '按模板 Schema 声明的 ARG 自动渲染参数表单；应用钉住模板版本（v1/v2），模板升级不静默波及存量应用',
                '团队统一 Java / Node / Go 标准化镜像规范与安全合规基线',
              ],
              [
                '方式三：自定义内容（inline，存平台）',
                '直接保存在 UniDeploy 平台（按应用 × 环境独立存储），不改动业务代码仓',
                '平台自动扫描正文中的 ARG 声明生成表单：无默认值 ARG 为必填，带默认值 ARG 留空即沿用默认值',
                '老项目无 Dockerfile 且不便改代码仓、或 dev/uat/prod 环境构建脚本差异较大需按环境定制',
              ],
            ],
          },
        ],
        steps: [
          {
            title: '方式一（仓库内文件）操作步骤',
            detail:
              '在代码仓库提交 Dockerfile（建议顶部声明 ARG BUILD_BASE_IMAGE / RUNTIME_BASE_IMAGE 带默认值，确保本机 docker build 亦可直接运行）→ 构建配置选「仓库内文件」并填写路径（留空默认 /Dockerfile）。',
          },
          {
            title: '方式二（平台模板）操作步骤',
            detail:
              '管理员在「系统设置 → 构建模板」创建模板并定义参数 Schema（大写下划线如 MAIN_PKG / APP_PORT，且必须在正文声明 ARG）→ 应用构建配置选「平台模板」并填入参数；后续模板发布新版本可按需手动点击「升级到 vN」。',
          },
          {
            title: '方式三（自定义内容 inline）操作步骤',
            detail:
              '进入应用详情 → 选中目标环境 →「编辑本环境构建配置」→ 选择「自定义内容」粘贴 Dockerfile 正文（至少包含一条 FROM）→ 平台自动解析正文中的 ARG 并展示参数输入框（跳过保留键 BUILD_BASE_IMAGE / RUNTIME_BASE_IMAGE），保存即生效。',
          },
        ],
        callout: {
          tone: 'warning',
          title: '多阶段构建 ARG 作用域与保留键注意事项',
          body: '① BUILD_BASE_IMAGE 与 RUNTIME_BASE_IMAGE 为平台保留键，请在 Dockerfile 中声明 ARG 接收注入，但不要在模板参数 Schema 或 inline 参数中重复配置；② 多阶段构建中，每个 FROM 后的 ARG 仅在当前阶段有效，若编译与运行两阶段都需同一参数（如 MODULE_DIR），须在两个 FROM 下各声明一次 ARG。',
        },
        codeBlocks: [
          {
            title: '方式一样例（仓库内文件 repo）：Java Spring Boot 多阶段构建（协同 java_compile 免二次编译）',
            lang: 'dockerfile',
            code: `# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=maven:3.9-eclipse-temurin-17
ARG RUNTIME_BASE_IMAGE=eclipse-temurin:17-jre-alpine

FROM \${BUILD_BASE_IMAGE} AS builder
WORKDIR /src
COPY . .
# 上游若跑过 DevSecOps java_compile 节点，已产出 target/*.jar 将直接复用，跳过重复 mvn package
RUN if ! ls target/*.jar >/dev/null 2>&1; then \\
      mvn -B -DskipTests clean package; \\
    fi

FROM \${RUNTIME_BASE_IMAGE}
WORKDIR /app
ENV TZ=Asia/Shanghai JAVA_OPTS="-XX:MaxRAMPercentage=75.0 -XX:+UseG1GC"
COPY --from=builder /src/target/*.jar /app/app.jar
EXPOSE 8080
ENTRYPOINT ["sh", "-c", "exec java $JAVA_OPTS -jar /app/app.jar"]`,
          },
          {
            title: '方式二样例（平台模板 template）：Go 微服务标准构建模板（Schema 参数：MAIN_PKG / APP_PORT）',
            lang: 'dockerfile',
            code: `# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=golang:1.25-alpine
ARG RUNTIME_BASE_IMAGE=alpine:3.20

FROM \${BUILD_BASE_IMAGE} AS builder
ARG MAIN_PKG=./cmd/server
ARG GOPROXY_URL=https://goproxy.cn,direct
ENV GOPROXY=\${GOPROXY_URL} CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -trimpath -ldflags="-s -w" -o /out/app "\${MAIN_PKG}"

FROM \${RUNTIME_BASE_IMAGE}
ARG APP_PORT=8080
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app
ENV TZ=Asia/Shanghai
WORKDIR /app
COPY --from=builder /out/app /app/app
USER 10001:10001
EXPOSE \${APP_PORT}
ENTRYPOINT ["/app/app"]`,
          },
          {
            title: '方式三样例（自定义内容 inline，存平台）：多模块 Java 项目按环境独立构建（自动解析 ARG 表单）',
            lang: 'dockerfile',
            code: `# syntax=docker/dockerfile:1.7
ARG BUILD_BASE_IMAGE=maven:3.9-eclipse-temurin-17
ARG RUNTIME_BASE_IMAGE=eclipse-temurin:17-jre-alpine

FROM \${BUILD_BASE_IMAGE} AS builder
# 无默认值 -> 平台构建配置页自动渲染为「必填」参数框
ARG MODULE_DIR
# 有默认值 -> 平台渲染为「可选」参数框（留空自动沿用 uat）
ARG MAVEN_PROFILE=uat
WORKDIR /src
COPY . .
RUN mvn -B -pl "\${MODULE_DIR}" -am -P "\${MAVEN_PROFILE}" -DskipTests clean package

FROM \${RUNTIME_BASE_IMAGE}
ARG MODULE_DIR
ARG SERVER_PORT=8080
WORKDIR /app
ENV TZ=Asia/Shanghai
COPY --from=builder /src/\${MODULE_DIR}/target/*.jar /app/app.jar
EXPOSE \${SERVER_PORT}
ENTRYPOINT ["java", "-XX:MaxRAMPercentage=75.0", "-jar", "/app/app.jar"]`,
          },
        ],
      },
      {
        id: 'optional-k8s-yaml-templates',
        title: '5. 业务基础 YAML 模板说明：日常零手写 + 进阶按需扩展',
        paragraphs: [
          'UniDeploy v2.0 已内置原生 Kustomize 引擎：新建应用初始化环境时自动生成 deployment.yaml、service.yaml、ingress.yaml 与 kustomization.yaml；存量业务接管直接原地清洗集群现网清单落盘。因此日常无状态业务完全无需手工维护基础 K8s YAML 模板。',
          '仅在生产关键服务需要自动水平扩缩容（HPA）、防滚动中断预算（PDB）或 Prometheus 指标采集（ServiceMonitor）时，可在应用「配置与密钥 → 部署清单 (YAML)」新增以下片段并在同目录 kustomization.yaml 的 resources 中引用：',
        ],
        codeBlocks: [
          {
            title: '可选扩展样例：hpa.yaml + pdb.yaml（新增后追加至同目录 kustomization.yaml resources）',
            lang: 'yaml',
            code: `# 1) hpa.yaml（平台运行配置与接管自动识别 HPA 并保护 replicas 不被覆盖）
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
---
# 2) pdb.yaml（生产滚动更新至少保持 1 个健康实例在线）
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: my-app-pdb
spec:
  minAvailable: 1
  selector:
    matchLabels:
      app: my-app`,
          },
        ],
      },
    ],
  },
  {
    slug: 'pipelines',
    category: '交付与编排',
    title: 'DAG 流水线编排、11 大节点字典（含 DevSecOps 安全扫描）与模板批量下发',
    shortTitle: 'DAG 流水线与节点字典',
    description:
      '完整收录原生 DAG 引擎变量优先级、旁路告警（UNSTABLE）与条件直通跳过语义、全部 11 种节点（含 Java 编译采集、墨菲安全 SCA、CodeQL + MonkeyCode AI 审计、SonarQube）的 config 字段表，以及模板批量受控下发指南。',
    readingMinutes: 15,
    updatedAt: '2026-12-31',
    keywords: [
      'DAG',
      '流水线',
      'DevSecOps',
      '安全扫描',
      'java_compile',
      'murphysec_scan',
      'codeql_scan',
      'sonarqube_scan',
      'RUN_COMPONENT_SCAN',
      'RUN_SONARQUBE_SCAN',
      'ENABLE_CODEQL_SCAN',
      'SKIP_SECURITY_SCAN',
      'SARIF',
      'MonkeyCode',
      'UD_TRANSFER_TIMEOUT',
      '单应用独立记忆',
      'git_clone',
      'shell',
      'buildkit',
      'argocd_deploy',
      'ssh_deploy',
      'notify',
      'approval',
      'WORKSPACE_REF',
      'COMPILED_WORKSPACE_REF',
      'IMAGE_REF',
      '批量下发',
      'Monorepo',
    ],
    sections: [
      {
        id: 'dag-engine-rules',
        title: '1. DAG 调度引擎通用规则、旁路告警与条件直通跳过',
        visual: 'dag-pipeline-flow',
        bullets: [
          '变量插值与强校验：所有节点字符串字段统一支持 ${VAR_NAME} 插值；引用未定义变量在节点启动前立即报错并列出缺失变量名，杜绝空串带病执行。',
          '变量覆盖优先级（由低到高）：流水线全局变量（pipelines.variables） < 单次触发参数（GIT_REF / TAG / BRANCH / RUN_COMPONENT_SCAN / ENABLE_CODEQL_SCAN / RUN_SONARQUBE_SCAN / SKIP_SECURITY_SCAN 等） < 上游节点全部传递闭包产出（Outputs）。',
          '旁路告警终态（warning / 对齐 Jenkins UNSTABLE）与真实原因诊断：安全与代码质量节点默认采用 advisory 旁路策略，检出漏洞或扫描器异常时标为琥珀色「告警放行」，在运行检视面板直接展示真实告警原因卡片并保留 SARIF/看板外链，不阻断下游部署与组合发版单；亦支持切换为 enforcing 严格阻断门禁。',
          '单次触发三项精细开关 + 单应用独立记忆：在流水线「触发运行」弹窗中，支持按本次发布单独启停「墨菲安全 SCA」「CodeQL 深度审计（按分支自动 / 强制开启 / 本次跳过）」「SonarQube 代码质量」；平台按「用户 × 应用 × 环境 × 流水线」四维严格隔离记住上次选择（绝不跨应用串扰），且绝不记忆「紧急跳过扫描」，若节点策略升级为 enforcing 会对普通研发自动纠偏锁定，并提供一键「恢复默认」。',
          '条件直通跳过（Pass-Through Skip）与后置扫描抢占：当某分支未命中 CodeQL 自动规则或单次关闭了某项扫描，引擎自动直通跳过该节点并释放下游汇合节点（如 SonarQube）入度；若上一轮部署已完成仅剩后台旁路扫描在跑，新构建支持一键抢占终止后置扫描立即发版。',
          '分布式租约与崩溃续跑：每条运行记录由单副本持有数据库租约（Lease）心跳驱动；平台滚动升级或重启后自动认领续跑，buildkit / argocd_deploy / approval 节点凭 ExternalRef 幂等复用在途任务。',
        ],
      },
      {
        id: 'dag-nodes-dict',
        title: '2. 全部 11 种标准节点配置字段与输入输出字典',
        tables: [
          {
            title: '源码与构建类节点（git_clone / java_compile / shell / buildkit）字段参考',
            headers: ['节点类型', '核心 config 字段', '必填 / 默认值', '上游依赖与产出 Outputs'],
            rows: [
              [
                'git_clone',
                'git_ref (string), depth (int), submodules (bool), include_git_dir (bool)',
                '均选填；git_ref 留空按 GIT_REF → TAG → BRANCH → 默认分支解析；include_git_dir 开启时打包前自动剥离 OAuth 凭证保留提交历史',
                '产出 WORKSPACE_REF、GIT_COMMIT、GIT_REF、GIT_REPO_URL（脱敏仓库地址）、APP_NAME',
              ],
              [
                'java_compile',
                'maven_image, compile_cmd, maven_credential_id, jar_path, collect_codeql_db (bool), auto_enable_branches, policy (advisory|enforcing)',
                '零配置开箱即用；默认 mvn clean package -Dmaven.test.skip=true -B，通过 initContainer 无侵入注入 CodeQL CLI',
                '消费 WORKSPACE_REF；产出 COMPILED_WORKSPACE_REF（供下游 BuildKit 与 SonarQube 免二次编译复用）、JAR_PATH、CODEQL_DB_REF',
              ],
              [
                'shell',
                'script (string), image (string)',
                'script 必填；image 默认取平台 ALPINE_IMAGE（回退 alpine:3.20）',
                '可消费任意 ${VAR}；脚本经受控容器执行；默认 30m 硬超时',
              ],
              [
                'buildkit',
                'source (upstream|git), image_tag, context_dir, base_image, runtime_base_image, build_credential_ids, resource_profile (small|medium|large), disable_cache (bool)',
                '画布新建默认 source=upstream；resource_profile 默认 medium (1C/2Gi~2C/4Gi)',
                'upstream 模式优先消费 COMPILED_WORKSPACE_REF，未接入 java_compile 时回退 WORKSPACE_REF；产出 IMAGE_REF 与 DOCKERFILE_SNAPSHOT',
              ],
            ],
          },
          {
            title: '原生 DevSecOps 安全与质量类节点（murphysec_scan / codeql_scan / sonarqube_scan）字段参考',
            headers: ['节点类型', '核心 config 字段', '必填 / 默认值', '运行时治理与产出 Outputs'],
            rows: [
              [
                'murphysec_scan',
                'policy (advisory|enforcing), projects_name, maven_credential_id, deep_scan (bool), default_enabled (bool), branch_filter',
                '默认 policy=advisory（告警放行）；服务端与 API Token 继承「系统设置 → 安全扫描集成」全局加密配置',
                '消费 WORKSPACE_REF，短期 Secret 注入 API_TOKEN（不进命令行）；产出 MURPHYSEC_STATUS、MURPHYSEC_REPORT_URL',
              ],
              [
                'codeql_scan',
                'policy (advisory|enforcing), auto_enable_branches, enable_monkeycode (bool), max_allowed_issues (int), threads (2), ram_mb (4096)',
                '默认仅在 release/*,hotfix/*,master,main 或触发弹窗手动开启时运行；受多副本 Redis 分布式并发限流器保护（默认最多 2 个并发分析 Pod，支持单副本本地回退）',
                '优先复用 CODEQL_DB_REF（或独立从源码建库），校验并持久化归档 SARIF 2.1.0 至制品桶（支持运行详情页一键下载），同步上传 OBS 创建 MonkeyCode AI 审计任务；产出 SARIF_ARTIFACT_KEY、CODEQL_ISSUE_COUNT、MONKEYCODE_TASK_ID、MONKEYCODE_REPORT_URL',
              ],
              [
                'sonarqube_scan',
                'project_type (auto|java|frontend), policy (advisory|enforcing), project_key, sources, exclusions, wait_quality_gate (bool)',
                'project_key 留空时按历史公式 <git组:仓库名:应用名> 自动派生，无缝延续 Sonar 历史质量趋势线',
                '自动关联 Java 编译字节码（未前置 java_compile 时自动降级源码级分析避免中断），并在上游产出 SARIF_ARTIFACT_KEY 时挂载 -Dsonar.sarifReportPaths；产出 SONAR_PROJECT_KEY、SONAR_DASHBOARD_URL、SONAR_QUALITY_GATE',
              ],
            ],
          },
          {
            title: '审批、部署与通知类节点（approval / argocd_deploy / ssh_deploy / notify）字段参考',
            headers: ['节点类型', '核心 config 字段', '必填 / 默认值', '运行时门禁与产出 Outputs'],
            rows: [
              [
                'approval',
                'approvers (逗号分隔用户名或 role:<角色>), timeout_hours (int)',
                'approvers 必填；timeout_hours 默认 48 小时',
                '接入全局「待审批」中心与 SSE 实时角标；产出 APPROVED_BY、APPROVAL_COMMENT；组合发版单仅构建模式自动跳过构建后审批节点',
              ],
              [
                'argocd_deploy',
                'app_name, env_name, wait_timeout_hours (string), force ("true"|"false")',
                'app_name / env_name 必填且画布自动锁定当前应用与环境；wait_timeout_hours 默认 "24"',
                '消费上游 IMAGE_REF；强制校验跨应用/跨环境防篡改与生产环境审批门禁；幂等键 dag:<node_run_id>:<attempt>；产出 DEPLOYMENT_ID',
              ],
              [
                'ssh_deploy',
                'host_ids / host, port (22), username, auth_type (password|private_key), deploy_mode (docker_run|docker_compose), container_name, image',
                '默认通道 direct（后端直连 SSH），可选 job（集群跳板）；受 SSH_DEPLOY_ENABLED 控制',
                '自动临时登录私有镜像仓并在退出时 trap logout 清理；预登记 known_hosts 自动启用严格指纹校验',
              ],
              [
                'notify',
                'format (wecom|dingtalk|feishu), webhook_url, message',
                'webhook_url 与 message 必填（支持 ${IMAGE_REF} 等变量插值，超 4000 字截断）',
                'webhook_url AES-GCM 加密脱敏存储；出站经 netguard SSRF 校验（内网网关需配 OUTBOUND_WEBHOOK_ALLOWLIST）',
              ],
            ],
          },
        ],
      },
      {
        id: 'devsecops-topology',
        title: '3. 存量 3 节点流水线接入安全扫描的推荐拓扑与调优',
        paragraphs: [
          '如果存量应用当前只有「git_clone → buildkit → argocd_deploy」3 个基础节点，建议将安全与质量扫描挂在 argocd_deploy 之后，做到「先快速完成发版、再后台并行安全扫描」，零增加发布等待耗时：',
        ],
        steps: [
          {
            title: '在 argocd_deploy 后并行拉出两个安全节点',
            detail:
              '同时从 argocd-deploy-1 连线至 murphysec-1（墨菲安全 SCA）与 codeql-1（CodeQL 深度审计，默认含 MonkeyCode AI + 华为云 OBS 联动，无需单独加节点），两者在独立扫描 Pod 中并行执行。',
          },
          {
            title: '末端汇聚至 sonarqube-1 统一展示质量与安全报告',
            detail:
              '将 murphysec-1 与 codeql-1 的输出同时连向 sonarqube-1。无论 codeql-1 因分支未命中被跳过还是产出 SARIF 报告，sonarqube-1 都会自动汇聚执行；若 Java 应用暂未前置 java_compile 节点，SonarQube 会自动以空类目录降级执行源码级静态分析，不会中断。',
          },
          {
            title: '（Java 高阶）前置 java_compile 实现编译产物与 CodeQL 建库双复用',
            detail:
              '在 git_clone 与 buildkit 之间插入 java_compile 节点，一次 Maven 编译同时产出 COMPILED_WORKSPACE_REF 与 CODEQL_DB_REF，下游 BuildKit 与 SonarQube 免二次编译，CodeQL 跳过重编译直接进入深度分析。',
          },
        ],
        callout: {
          tone: 'info',
          title: '大仓库传输超时调优与触发开关记忆',
          body: '大仓库/大编译包经对象存储中转时，可通过环境变量 UD_TRANSFER_TIMEOUT（默认 300s）调整扫描容器内 ud-transfer 下载/上传超时；研发在「触发运行」弹窗中对某应用关闭的扫描项仅在本应用/环境内自动记忆，绝不影响其他应用，随时可点击「恢复默认」还原。',
        },
      },
      {
        id: 'template-batch-apply',
        title: '4. 流水线模板库与按环境批量受控下发',
        paragraphs: [
          '当接入了几十上百个微服务后，无需逐个应用手动画流水线。管理员在「系统设置 → 流水线模板」点击任一模板右侧「更多 → 批量下发」，即可按环境完成标准化治理：',
        ],
        steps: [
          {
            title: '选择匹配类型的活跃环境',
            detail:
              '系统自动按模板适用环境类型过滤：K8s 发布模板仅列出活跃 GitOps 环境，Docker 主机模板仅列出活跃主机环境，从源头杜绝下发错配。',
          },
          {
            title: '预览应用覆盖分类与保护策略',
            detail:
              '系统实时扫描环境下全部应用并分为四类：「未配置」「同源模板（可安全升级）」「手工自定义」「其他模板」。默认仅勾选前两类，绝不静默覆盖研发手工定制过的流水线（除非显式勾选允许覆盖）。',
          },
          {
            title: '智能保留各应用私有构建/部署参数',
            detail:
              '默认开启「智能保留私有参数」：更新拓扑结构与新增节点（如统一插入单测或通知节点）的同时，完整保留每个应用原有的 git_ref、context_dir、build_credential_ids、主机参数与自定义环境变量，并写入审计日志 pipeline_template.batch_apply。',
          },
        ],
        action: { label: '前往流水线模板设置', to: '/settings?tab=pipeline-templates' },
      },
    ],
  },
  {
    slug: 'delivery',
    category: '交付与编排',
    title: '发版控制台、轻量金丝雀、组合发版单与双模式回滚',
    shortTitle: '发版、金丝雀与发版单',
    description:
      '深入掌握单应用双模式发版、1-Pod 金丝雀验证、Harbor→SWR 跨仓无特权晋升、多服务「先构建再按波次发」组合发版单状态机与上线 5 分钟观察窗。',
    readingMinutes: 10,
    updatedAt: '2026-12-30',
    keywords: ['发布', '金丝雀', 'Canary', '组合发版单', 'Release Train', '先构建再按波次发', '回滚', '晋升', 'crane', '观察窗'],
    sections: [
      {
        id: 'single-app-publish',
        title: '1. 单应用发版：代码构建 vs 已有镜像 + 多重前置门禁',
        steps: [
          {
            title: '进入应用详情并切换目标环境',
            detail:
              '左侧菜单进入「应用管理」点开目标服务，在顶部环境胶囊栏点击要发布的环境（如 dev / uat / prod），核对当前镜像版本与 Pod 运行健康态。',
          },
          {
            title: '点击顶部「发布」选择发布方式',
            detail:
              '弹窗默认停留在「从代码构建并发布」（自动拉取分支/Tag 并生成规范版本号），也可切换「已有镜像」直接选择历史构建制品或远端仓库实时 Tag。',
          },
          {
            title: '实时追踪日志与 Pod 排障四件套',
            detail:
              '提交后可实时查看 DAG 构建日志与 ArgoCD 同步收敛进度；上线后在「概览与实例」的运行实例表格内，一键打开「日志（含崩溃前 --previous）」「Web Shell」「网络测试（curl/nc/nslookup）」或「重建 Pod」。',
          },
        ],
        bullets: [
          '从代码构建并发布（默认推荐）：自动拉取 Git 分支/Tag 列表并生成默认时间戳版本 Tag，一键触发当前环境的独立流水线并跳转实时日志页。',
          '选择已有镜像版本：实时聚合「平台构建制品（带 Git Commit 溯源）」与「远端镜像仓库实时 Tag（带 Digest 与推送时间）」分组下拉。',
          '发版写 Git 前的四大硬门禁：① 目标仓库轻量 HEAD Manifest 真实存在性预检（Tag 不存在立即拦截，绝不把坏 Tag 写进 GitLab）；② 生产环境硬性拦截 :latest 浮动标签；③ 环境封网（is_frozen）期自动阻断；④ 同一「应用 × 环境」在途发布并发互斥保护。',
        ],
      },
      {
        id: 'release-train-deep-dive',
        title: '2. 组合发版单（Release Train）：先构建再按波次发完整状态机',
        visual: 'release-train-walkthrough',
        paragraphs: [
          '涉及上下游依赖的多服务大版本升级（例如：Wave 1 先发基础核心服务 → Wave 2 发业务聚合层 → Wave 3 发 API 网关），使用「组合发版单」可彻底消除人工盯屏串行点构建、漏发或顺序错乱风险：',
        ],
        tables: [
          {
            title: '组合发版单阶段流转与异常处理语义',
            headers: ['阶段 / 状态', '当前进度标识', '平台自动调度行为', '异常与人工干预机制'],
            rows: [
              [
                '草稿 (draft)',
                '未启动 (Wave 0)',
                '支持按服务独立选「已有镜像（实时下拉）」或「代码构建（选分支/Tag）」，支持一键「全部先构建」切换；创建期强校验构建服务在目标环境已配流水线',
                '可随时查看或删除草稿',
              ],
              [
                '并行构建 (building)',
                '构建阶段 (Wave 0)',
                '点击「开始构建并发布」后并行触发所有「代码构建」服务流水线，自动注入 UNIDEPLOY_BUILD_ONLY=true 跳过流水线内自动部署与构建后审批节点',
                '任一服务构建失败：立即 CAS 熔断整单为 failed 并取消其余在途构建，Wave 1 永不启动（零集群变更）；支持构建期一键暂停',
              ],
              [
                '波次发布 (running)',
                '第 N 批 / 共 M 批',
                '全量构建完成后自动提取 BuildKit 产出的 IMAGE_REF 回填镜像 Tag，原子切入 Wave 1 部署；开启「波次自动推进」后每波全部成功自动推进下一波',
                '当前波次任一服务部署失败或审批驳回：自动切换为 paused 止损，绝不盲目推进下一波',
              ],
              [
                '联动回滚 (rolled_back)',
                '终态',
                '按 Wave 逆序（先退网关再退底层）自动撤回待审/在途子单释放互斥锁，并将已执行服务逐一回滚至发版前稳定版本（previous_deployment_id）',
                '若单服务回滚异常，准确标记 failed 并保留错误明细供定向处置',
              ],
            ],
          },
        ],
        action: { label: '进入组合发版单编排', to: '/release-trains' },
      },
      {
        id: 'canary-promote-rollback',
        title: '3. 轻量 1-Pod 金丝雀、跨仓 crane 晋升与双模式回滚',
        bullets: [
          '轻量 1-Pod 金丝雀（零 ServiceMesh 依赖）：支持两处入口开启——① 应用详情 → 顶部「发布」→ 切换「已有镜像」→ 打开「先发 1 台金丝雀验证」；② 左侧「部署控制台」→ 选 K8s Deployment 应用/环境/镜像 → 打开「先发 1 台金丝雀验证」。开启后平台在同命名空间创建 1 副本 <workload>-canary 共享 Service 流量接入点；观察无误后在部署详情页点「全量放行」推进主负载并自动清理金丝雀，发现异常点「中止回退」秒级摘除、主负载零影响。',
          '跨环境无特权镜像晋升：在应用详情点击「晋升」（如 uat → prod），若两环境使用不同镜像仓（如内网自建 Harbor 晋升至华为云 SWR），后端通过 crane 纯内存流式同步镜像层并强校验源目 sha256 Digest 一致，同时自动对比提示目标环境缺失的环境变量 Key。',
          '双模式回滚：在「发布记录」对任意历史成功版本点回滚，可选 ①「仅回滚镜像」（保留最近一次修改的配额/环境变量/配置文件，仅回退主容器镜像 Tag）或 ②「整目录完整还原」（基于双向 Git Tree Diff 将 envs/<env>/<app>/ 完整还原至目标历史 Commit），提交前均提供 krusty 最终渲染态 Diff 预览。',
          '上线 5 分钟稳定观察窗 + 一句话根因诊断：发版收敛变绿并不代表高枕无忧——后台观察器会持续盯防 5 分钟，一旦检测到新 Pod OOMKilled、CrashLoopBackOff 或重启突增，立即发出高优 IM 卡片告警；发版失败时自动聚合 K8s Events 与退出码生成「一句话根因诊断」（如镜像拉取认证失败、探针端口不通、OOM 内存超限）。',
        ],
      },
    ],
  },
  {
    slug: 'takeover',
    category: '治理与安全',
    title: '存量业务 0 重启批量纳管、漂移回填与无损退场手册',
    shortTitle: '存量纳管与退场 SOP',
    description:
      '运维级存量 K8s 集群批量接管 SOP：覆盖前置 RBAC、深度兼容护栏、首同步零差异验证、跨页全选批量同步、漂移双层回填以及非级联安全退场。',
    readingMinutes: 9,
    updatedAt: '2026-12-30',
    keywords: ['存量纳管', '接管', '0 重启', 'HPA', '批量同步', '漂移回填', '解绑', '退场', 'cascade'],
    sections: [
      {
        id: 'takeover-guardrails',
        title: '1. 存量纳管核心护栏与兼容矩阵',
        visual: 'takeover-walkthrough',
        paragraphs: [
          'UniDeploy v2.0 存量纳管直接生成标准 envs/<env>/<app>/ 原生 Kustomize 目录，接管完成即具备全量能力，无需任何二次「毕业转换」：',
        ],
        tables: [
          {
            title: '存量工作负载特征识别与平台处置策略',
            headers: ['现网负载特征', '扫描预检标记', '平台自动化处置策略'],
            rows: [
              [
                '标准单容器 / 多容器 Deployment',
                '可导入（多容器提示选主容器）',
                '原样提取 deployment.yaml，剥离 uid/resourceVersion/managedFields/finalizers，不注入 restartedAt，VerifyZeroPodTemplateDiff 强校验零重启',
              ],
              [
                '绑定了 HPA 自动扩缩容',
                'HPA 免管 (hpa_managed)',
                '自动省略 kustomization.yaml 静态 replicas 补丁，并向 ArgoCD 注入 /spec/replicas ignoreDifferences，永不与 HPA 抢夺副本数',
              ],
              [
                'Pod 模板含 checksum/* 注解',
                '自动免管注解',
                '自动提取 spec.template.metadata.annotations/checksum/* 注入 ArgoCD ignoreDifferences，避免外部控制器哈希引发假漂移',
              ],
              [
                '容器 env 含明文密码 / 带口令 URI',
                '高危告警 / 阻断提示',
                '精准定位如 main/DB_PASSWORD 或 JVM -Dpassword=...，引导先迁移为 K8s Secret 引用再纳管，防止敏感口令流入 Git 历史',
              ],
              [
                '同应用含 StatefulSet / CronJob',
                '伴生工作负载提示',
                '支持按 Deployment / StatefulSet / CronJob 独立纳管并完整保留 volumeClaimTemplates 与调度周期',
              ],
            ],
          },
        ],
      },
      {
        id: 'batch-takeover-sop',
        title: '2. 批量扫描 → 预览 → 导入 → 跨页批量同步 SOP',
        steps: [
          {
            title: '选择目标环境并扫描集群',
            detail:
              '进入「存量纳管」，选择目标 GitOps 环境与命名空间范围发起扫描（自动过滤 kube-system、argocd、cert-manager 等系统命名空间与已纳管应用）。',
          },
          {
            title: '核对清单预览（krusty 零差异校验）',
            detail:
              '勾选待纳管负载进入「清单预览」，逐项查看生成的 kustomization.yaml 与 deployment.yaml，确认多容器应用的 target_container 选择无误后提交异步纳管任务。',
          },
          {
            title: '纳管任务明细页跨页批量同步',
            detail:
              '导入任务默认以手动同步模式创建 ArgoCD Application（让你先确认 Diff）。确认 OutOfSync 无 Pod 模板变更后，可在任务详情页切换 20/50/100 条分页，使用「全选待同步」或「一键同步全部」由后台按 5 并发安全推进 Sync（审计记录 takeover.batch_sync）。若某应用在接管后已发生过配置修改，平台会提前高亮「含后续变更，同步将触发滚动更新」预警。',
          },
        ],
        action: { label: '打开存量纳管工作台', to: '/takeover' },
      },
      {
        id: 'drift-and-safe-exit',
        title: '3. 漂移双层回填与非级联安全退场（解绑）',
        bullets: [
          '漂移一键回填（Live → Git）：当运维通过 kubectl 临时扩容或调参导致集群实态与 Git 不一致时，在应用概览「期望配置 vs 集群实际」可执行双层回填——同步更新 kustomization.yaml 与基线工作负载清单，且 100% 保留同目录已有的 service.yaml、ingress.yaml 与 configs/*。',
          '非级联无损退场（解绑环境 / 删除应用）：在应用详情解绑环境或删除应用时，平台严格遵守「先以 cascade=false 删除 ArgoCD Application 摘除托管控制权，确认成功后再清理绑定记录」铁律（除非管理员显式勾选级联销毁工作负载并二次输入应用名确认），确保现网业务 Pod 100% 原地存活、零流量抖动。',
        ],
        codeBlocks: [
          {
            title: '应急运维 CLI：手工确认 ArgoCD 非级联摘除（保留线上业务 Pod 不受影响）',
            lang: 'bash',
            code: `# 仅移除 ArgoCD Application 对象本身（--cascade=false），线上 Deployment 与 Pod 毫发无损
argocd app delete <app>-<env> --cascade=false --yes`,
          },
        ],
      },
    ],
  },
  {
    slug: 'config-secrets',
    category: '治理与安全',
    title: '配置文件、零读权限加密 Secret、审批封网与 FinOps',
    shortTitle: '配置、密钥与安全治理',
    description:
      '详解 ConfigMap 与加密 Secret 的选型边界、零读权限 SSA 下发原理、9 表主密钥轮换、生产变更审批 Diff、大促封网与非生产定时休眠。',
    readingMinutes: 8,
    updatedAt: '2026-12-30',
    keywords: ['ConfigMap', 'Secret', 'SSA', '加密', 'SECRET_ENCRYPT_KEY', '轮换', '审批', '封网', '休眠', 'FinOps', 'RBAC'],
    sections: [
      {
        id: 'configmap-vs-secret',
        title: '1. 配置文件（ConfigMap）与加密密钥（Secret）架构对比',
        visual: 'secret-ssa-arch',
        tables: [
          {
            title: '两类配置管理机制与安全边界对照表',
            headers: ['维度', '配置文件 (ConfigMap)', '加密密钥 (Secret)'],
            rows: [
              ['适用数据', '非敏感业务配置（application.yaml、log4j2.xml、nginx.conf）', '高敏凭据（DB 密码、Redis 口令、第三方 API Key、私钥）'],
              ['存储位置', 'GitLab 配置仓 envs/<env>/<app>/configs/*', '平台数据库 application_secrets 表（AES-256-GCM 加密，严禁入 Git）'],
              ['前端可见性', '可读可在线编辑，展示版本 Diff', '只写不回显（仅显示键名、更新时间与掩码状态）'],
              ['集群下发通道', 'Kustomize configMapGenerator + ArgoCD 同步', '后端直连目标 K8s 执行零读权限 Server-Side Apply (Force: false)'],
              ['目标集群 RBAC', 'ArgoCD 常规同步', '平台 SA 对 secrets 零 get/list/watch 读权限，仅 create/patch'],
              ['更新生效方式', 'ConfigMap 名称带内容哈希后缀，变更自动触发滚动更新', '更新 Secret 后可勾选联动触发目标负载安全滚动重启'],
            ],
          },
        ],
        callout: {
          tone: 'success',
          title: '全量 9 张加密表一键主密钥轮换（cmd/reencrypt）',
          body: '合规要求定期轮换 SECRET_ENCRYPT_KEY 时，平台内置 cmd/reencrypt 工具可在单事务内原子重加密全部 9 张含密表（应用业务 Secret、环境 Kubeconfig/ArgoCD Token、GitLab Token、镜像仓库密码、构建凭证、部署主机 SSH 密钥、DAG 节点密文、Webhook 密钥、LDAP Bind 密码）。',
        },
      },
      {
        id: 'approval-freeze-finops',
        title: '2. 生产配置审批闭环、大促封网与 FinOps 定时休眠',
        steps: [
          {
            title: '在线修改运行参数 / 配置文件（触发生产 Diff 审批）',
            detail:
              '在应用详情点击顶部「运行配置」抽屉调整副本数、CPU/内存配额、探针或环境变量，或在「配置与密钥」在线编辑 ConfigMap / 部署清单；若目标环境已开审批，系统自动生成带 krusty 渲染态 Unified Diff 的审批单，批准前不污染 GitLab。',
          },
          {
            title: '审批中心一键核对并放行',
            detail:
              '审批人进入左侧「审批中心」，逐行核对红绿渲染 Diff 与变更原因，点击「通过」后后端携带 base_commit_sha 乐观锁原子提交 GitLab 并触发 ArgoCD 同步。',
          },
          {
            title: '环境管理开启封网或 FinOps 定时休眠',
            detail:
              '管理员在「环境管理」点击目标环境的「封网设置」可立即冻结常规发布；在非生产环境勾选「定时休眠/唤醒」填入 Cron（如 21:00 休眠、08:30 唤醒），也可在单应用右上角「更多 → 停机休眠」随时一键缩容至 0 并无损恢复。',
          },
        ],
        bullets: [
          '生产配置变更审批（Config-Change Deployment）：在开启审批的环境通过「运行配置抽屉」调副本/配额/探针/环境变量，或修改配置文件与多文件 YAML 时，系统不会提前改写 GitLab，而是生成 change_type=config/restart 的待审批单，附带 krusty 最终渲染态 Unified Diff 与 base_commit_sha 乐观锁；审批人点击通过瞬间原子写入 GitLab 并触发同步。',
          '变更封网（Environment Freeze）：在「环境管理」一键开启封网并填写原因（如「双十一核心封网」），该环境下所有常规镜像发布、配置保存与晋升立即阻断；仅平台管理员在紧急故障止血时可通过二次显式确认临时突破封网（全链路写高优审计日志）。',
          '一键停机休眠与 Cron 定时休眠/唤醒（FinOps）：非生产环境支持在应用详情点「更多 → 停机休眠」（自动记录休眠前副本数 last_nonzero_replicas 并将副本缩至 0，一键唤醒即刻恢复原副本）；更可在环境级配置如「每晚 21:00 自动休眠、工作日上午 08:30 自动唤醒」Cron 策略，大幅节省研发测试集群算力成本。',
        ],
        action: { label: '前往环境管理配置护栏', to: '/environments' },
      },
    ],
  },
  {
    slug: 'deployment',
    category: '运维与集成',
    title: '平台一键部署、纯内网离线装机、备份恢复与升级',
    shortTitle: '一键部署与灾备升级',
    description:
      '平台自身运维全手册：唯一主配置 unideploy.yaml 说明、unideployctl.sh 全命令速查、纯离线包导入、常驻 BuildKit 池部署与生产安全基线清单。',
    readingMinutes: 10,
    updatedAt: '2026-12-30',
    keywords: [
      '部署',
      'unideploy.yaml',
      'unideployctl',
      'Docker Compose',
      'K8s',
      '离线',
      'offline-bundle',
      'buildkitd',
      'backup',
      'restore',
      'TRUSTED_PROXIES',
      '镜像封装',
      '便携镜像',
      '换环境',
      '安全扫描镜像',
      'prepare-images',
    ],
    sections: [
      {
        id: 'unideployctl-reference',
        title: '1. unideployctl.sh 生命周期 CLI 全命令参考',
        visual: 'deploy-topology',
        paragraphs: [
          '所有部署配置统一收敛于 deploy/unideploy.yaml（跨升级自定义扩展变量可写入 deploy/.env.local 自动持久化保留），通过 deploy/unideployctl.sh 一套命令驱动单机 Docker Compose 与高可用 K8s 双形态：',
        ],
        tables: [
          {
            title: 'deploy/unideployctl.sh 核心子命令字典',
            headers: ['子命令', '主要参数', '功能说明与生产安全机制'],
            rows: [
              ['preflight', '[--config <file>]', '检查宿主机端口冲突、磁盘空间、Docker/kubectl 版本、密钥长度及必填配置合法性'],
              ['install', '[--build] [--render-only]', '渲染 Compose 或 K8s 清单并一键拉起全套服务，后端启动自动幂等执行 89+ 个内嵌 SQL 迁移'],
              ['upgrade', '[--build]', '零配置丢失平滑升级镜像与配置，自动保留 deploy/.env.local 扩展项并校验 /healthz & /readyz'],
              ['status / logs', '[service_name]', '输出控制面、数据库、Redis、对象存储与监控组件健康状态或实时跟踪容器日志'],
              ['backup', '[--output <dir>]', '一致性导出 PostgreSQL 备份（支持本地卷与 rclone 自动上传 S3/OSS/COS 对象存储）'],
              ['restore', '<backup_file>', '恢复前自动生成 pre_restore_<ts>.dump 回滚保险并暂停后端释放连接锁，恢复后自动校验核心表'],
              ['offline-bundle', '--output / --load <tar.gz>', '联网机一键打包全套业务与基础设施镜像；离线内网机自动识别 docker / nerdctl -n k8s.io / ctr -n k8s.io 导入'],
              ['install-buildkitd', '[--storage-class <sc>] [--size 50Gi]', '在构建集群部署常驻 StatefulSet/buildkitd 守护池并自动放宽命名空间 PVC 配额，构建 Job 降为完全非特权'],
            ],
          },
        ],
        codeBlocks: [
          {
            title: '标准生产装机与全离线交付命令流',
            lang: 'bash',
            code: `# 1. 复制并编辑唯一主配置文件（修改域名、管理员初始密码、JWT_SECRET 与 32 字节 SECRET_ENCRYPT_KEY）
cp deploy/unideploy.yaml.example deploy/unideploy.yaml
vim deploy/unideploy.yaml

# 2. 执行环境预检并一键安装
./deploy/unideployctl.sh preflight
./deploy/unideployctl.sh install

# 3. [可选] 纯离线内网环境：联网机打包，拷入内网后一键导入安装
./deploy/unideployctl.sh offline-bundle /tmp/unideploy-v2-offline.tar.gz
./deploy/unideployctl.sh offline-bundle --load /tmp/unideploy-v2-offline.tar.gz
./deploy/unideployctl.sh install`,
          },
        ],
      },
      {
        id: 'prod-security-env',
        title: '2. 生产必查环境变量与安全基线清单',
        tables: [
          {
            title: '关键运行与网络边界环境变量速查',
            headers: ['配置项 / 环境变量', '推荐生产值', '作用与踩坑提示'],
            rows: [
              ['SECRET_ENCRYPT_KEY', '64 位 hex（32 字节随机高熵密钥）', '全站 9 张凭证表 AES-256-GCM 主密钥；release 模式下弱密钥或空值启动直接 fail-fast 拒绝运行'],
              ['TRUSTED_PROXIES', '反代/Ingress 真实 IP 或 CIDR（如 127.0.0.1,10.233.0.0/16）', '还原真实客户端 IP，防止 Nginx/Ingress 后所有人共享同一 IP 触发 429 登录限流误锁；严禁填 0.0.0.0/0'],
              ['REGISTRY_ALLOW_PRIVATE_ENDPOINTS', '1（内网自建 Harbor 必开）', '允许镜像仓库客户端访问私网 Harbor 地址（云元数据 169.254.169.254 仍恒拒绝）'],
              ['OUTBOUND_WEBHOOK_ALLOWLIST', '内网机器人/网关 IP 或域名（逗号分隔）', '按最小白名单放行出站 Webhook 与 DAG notify 节点访问企业内网告警网关'],
              ['COOKIE_SECURE', 'HTTPS 设 true；纯 HTTP 内网设 false', '若在纯 HTTP 内网误设为 true，浏览器会丢弃会话 Cookie 导致登录后立刻闪回登录页'],
              ['POD_PROD_OPERATIONS_ENABLED', 'false（默认按单环境 allow_pod_exec 细粒度开启）', '关闭生产全局 Web Shell/网络测试，生产只读 Pod 日志（pods:logs）不受影响照常可用'],
            ],
          },
        ],
      },
      {
        id: 'portable-images-matrix',
        title: '3. 跨环境迁移镜像清单与本地 Dockerfile 封装核查',
        paragraphs: [
          'UniDeploy 不依赖任何隐藏私有仓库或历史旧机镜像：所有平台自研镜像、辅助执行器镜像与 4 个 DevSecOps 安全扫描器镜像均已在代码仓提供独立可移植 Dockerfile，换全新环境可通过联网一键制备或离线 tar.gz 归档 100% 完整复现全部功能。',
        ],
        tables: [
          {
            title: '跨环境部署全量镜像与本地封装路径核查表',
            headers: ['镜像分类', '镜像名称（默认）', '本地 Dockerfile / 制备方式', '跨环境缺省影响与替换策略'],
            rows: [
              [
                '平台控制面（必选）',
                'unideploy/backend、unideploy/frontend、unideploy/alertgw',
                'backend/Dockerfile、frontend/Dockerfile、deploy/docker/alertgw/Dockerfile',
                '源码一键构建；支持 --build-arg 覆盖 GOPROXY / NPM_REGISTRY / APK_MIRROR',
              ],
              [
                '内置辅助与执行器（必选）',
                'unideploy/minio:RELEASE.2025-04-22T22-12-26Z、unideploy/git-curl:v1、unideploy/alpine-ssh:v1',
                'deploy/docker/{minio,git-curl,alpine-ssh}.Dockerfile + deploy/prepare-images.sh',
                'install/offline-bundle 自动制备（MinIO 上游不可用时自动源码交叉编译）；s3.external=true 时可省 MinIO',
              ],
              [
                '官方锁版本组件（按需）',
                'moby/buildkit:buildx-stable-1(-rootless)、postgres:15、redis:7-alpine、rclone/rclone:1.76.0、prometheus/alertmanager/grafana',
                'unideployctl.sh offline-bundle 自动拉取打包，--load 自动导入 docker/nerdctl/ctr',
                'postgres/redis/s3/monitoring 均支持 external: true 直连外部已有中间件；buildkit 镜像可在 unideploy.yaml 替换私仓地址',
              ],
              [
                'DevSecOps 安全扫描（可选）',
                'unideploy-scanner-murphysec:v1、unideploy-scanner-sonar:v1、unideploy-codeql-bundle:v2.25.6、unideploy-scanner-codeql:v1',
                'deploy/docker/scanners/*.Dockerfile + deploy/docker/scanners/build-and-push.sh',
                '已全部改为官方通用基础镜像（ubuntu/temurin/alpine/maven），脚本支持全新环境公网自动下载 CLI/Bundle 与 --export 离线导出；不启用安全节点不影响核心构建部署',
              ],
            ],
          },
        ],
        codeBlocks: [
          {
            title: '跨全新环境封装与离线迁移 4 个 DevSecOps 安全扫描镜像',
            lang: 'bash',
            code: `# 1) 联网新环境：自动下载官方工具并构建推送至新环境 Harbor
SCANNER_REGISTRY_PREFIX=harbor.new-env.local/base \\
  bash deploy/docker/scanners/build-and-push.sh

# 2) 纯内网（Air-gapped）环境：联网机本地封装并导出离线 tar.gz
SCANNER_REGISTRY_PREFIX=harbor.airgap.local/base \\
  bash deploy/docker/scanners/build-and-push.sh --local-only \\
  --export ./unideploy-scanners-offline.tar.gz

# 3) 拷入内网导入（或推送至内网 Harbor 后在「系统设置 → 安全扫描集成」更新镜像前缀）
./deploy/unideployctl.sh offline-bundle --load ./unideploy-scanners-offline.tar.gz`,
          },
        ],
      },
    ],
  },
  {
    slug: 'troubleshooting',
    category: '运维与集成',
    title: '故障排查字典、OpenAPI Token 与出站 Webhook 契约',
    shortTitle: '排障字典与 API/Webhook',
    description:
      '按症状速查高频网络/LDAP/RBAC/多副本/备份故障，并提供个人 API Token 调用示例、出站 Webhook 事件清单与 HMAC-SHA256 验签代码。',
    readingMinutes: 10,
    updatedAt: '2026-12-30',
    keywords: [
      '排障',
      '403',
      '409',
      '429',
      'LDAP',
      'Docker 网段',
      'Multi-Attach',
      'Lease',
      'API Token',
      'Webhook',
      'HMAC',
      'X-UniDeploy-Signature',
      'SSE',
    ],
    sections: [
      {
        id: 'symptom-lookup',
        title: '1. 高频故障按症状速查表（运维急救字典）',
        tables: [
          {
            title: '线上高频症状 → 根因定位 → 标准处置方案',
            headers: ['故障症状 / 报错码', '真实根因', '标准处置命令 / 操作'],
            rows: [
              [
                '容器内访问公司内网 GitLab / Harbor / LDAP 超时，宿主机却能通',
                'Docker 默认网桥（172.17~172.31）与企业内网真实网段重叠，回包掉入本机网桥黑洞',
                '修改 /etc/docker/daemon.json 的 bip 与 default-address-pools 避开内网段，执行 docker compose down && systemctl restart docker && docker compose up -d',
              ],
              [
                '纯 HTTP 内网环境登录接口 200，但页面瞬间跳回 /login',
                'Secure Cookie 在非 HTTPS 下被浏览器拒收',
                '在 deploy/unideploy.yaml 设置 platform.cookie_secure: "false" 后执行 ./deploy/unideployctl.sh upgrade',
              ],
              [
                '某人输错密码后全公司用户登录均报 429 锁定 15 分钟',
                '反向代理后未配 TRUSTED_PROXIES，所有请求源 IP 被识别为反代 IP',
                '配置 TRUSTED_PROXIES 为反代/Ingress CIDR 并重启后端；用 redis-cli DEL "rl-lock:*" 解除误锁',
              ],
              [
                '保存 YAML 报 409 Conflict（乐观锁冲突）',
                '编辑期间他人或外部 Git 提交已更新该环境目录，base_commit_sha 不一致',
                '先复制暂存当前编辑内容 → 点击页面「刷新最新基线」→ 合并修改后重新提交',
              ],
              [
                '1-Pod 金丝雀、手动触发 CronJob 或存量扫描 HPA 报 403 Forbidden',
                '目标集群 ServiceAccount 仍使用旧版只读 RBAC',
                '在目标集群幂等执行 kubectl apply -f deploy/k8s/target-cluster-rbac.yaml（构建集群同步 apply native-builder-rbac.yaml）',
              ],
              [
                '生产环境能看 Pod 日志，但点 Web Shell / 网络测试报 403',
                '设计行为：生产排障读写分离，pods:logs 独立放行，高危 exec 默认关闭',
                '具备管理员权限者在「环境管理」按需临时开启该环境的 allow_pod_exec，排障后关闭',
              ],
              [
                '已删除的 LDAP 员工账号重新登录仍提示失败，定时同步也未恢复',
                'LDAP 软删防复活保护（Unscoped 查重），防止已离职/禁用账号自动复活',
                '确认需恢复权限时，由管理员核对审计记录后在用户管理中按规范恢复或新建',
              ],
              [
                'K8s 更新内置 Redis 时新 Pod 卡在 ContainerCreating (Multi-Attach)',
                'RWO PVC 不支持跨节点 RollingUpdate 双挂载',
                '保持 deploy/components/redis/redis.yaml 默认的 strategy.type: Recreate',
              ],
            ],
          },
        ],
      },
      {
        id: 'webhook-and-api',
        title: '2. 个人 API Token、SSE 实时流与出站 Webhook HMAC 验签',
        paragraphs: [
          'UniDeploy 提供完整的自动化集成接口：① 点击右上角头像 →「API Token」签发个人访问令牌调用 OpenAPI；② 通过「系统设置 → 通知与 Webhook」订阅事务级平台事件总线（at-least-once 投递，失败按 1m → 5m → 15m → 30m 最多退避重试 5 次）。',
        ],
        tables: [
          {
            title: '核心出站 Webhook 事件主题（Topic）契约',
            headers: ['事件 Topic', '触发时机', '核心 Payload 字段'],
            rows: [
              ['deployment.created / started / succeeded / failed', '部署创建、开始下发、live 收敛成功或失败超时', 'deployment_id, application_name, environment_name, image_tag, operator, status, namespace'],
              ['deployment.rolled_back / synced', '触发回滚（带 rollback_from）或手动重发同步', '同上 + rollback_from'],
              ['approval.requested / approved / rejected / expired', '部署审批单、配置变更审批单或 DAG 审批节点流转', 'approval_id, status, approvers, actor, comment'],
              ['pipeline.succeeded / failed / aborted', '流水线运行进入终态（每次重试产生新事件 ID）', 'run_id, application_id, status'],
            ],
          },
        ],
        codeBlocks: [
          {
            title: '出站 Webhook 接收端 HMAC-SHA256 验签与按 id 幂等示例（Python）',
            lang: 'python',
            code: `import hashlib
import hmac

def verify_unideploy_webhook(secret: str, raw_body: bytes, sig_header: str) -> bool:
    """校验 X-UniDeploy-Signature: sha256=<hex>（仅对原始请求体签名）"""
    if not sig_header or not sig_header.startswith("sha256="):
        return False
    expected = hmac.new(secret.encode("utf-8"), raw_body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, sig_header.removeprefix("sha256="))`,
          },
          {
            title: '使用个人 API Token 调用 REST OpenAPI',
            lang: 'bash',
            code: `# 查询应用列表
curl -fsS -H "Authorization: Bearer ud_pat_xxxxxxxxxxxxxxxx" \\
  https://<unideploy-host>/api/v1/applications

# 查询指定组合发版单波次进度
curl -fsS -H "Authorization: Bearer ud_pat_xxxxxxxxxxxxxxxx" \\
  https://<unideploy-host>/api/v1/release-trains/<train_id>`,
          },
        ],
        action: { label: '配置通知与出站 Webhook', to: '/settings?tab=notifications' },
      },
    ],
  },
]

export const HOME_FAQ_ITEMS: PortalFAQItem[] = [
  {
    key: 'zero-restart',
    question: '存量 K8s 业务批量纳管后，首次同步会导致线上 Pod 重启吗？',
    answer:
      '不会。UniDeploy 严格遵循「首同步零差异铁律」：清洗现网 Deployment 时不注入 restartedAt、不修改 Pod 模板标签、对 HPA 托管负载自动省略静态 replicas 并注入 ArgoCD ignoreDifferences，并通过 VerifyZeroPodTemplateDiff 门禁拦截任何会导致滚动重启的差异。',
    docSlug: 'takeover',
  },
  {
    key: 'ingress-readonly',
    question: '为什么应用头部显示了外部域名，但「部署清单 (YAML)」里没有 ingress.yaml？',
    answer:
      '这是为了最小化爆炸半径的刻意设计：存量接管默认仅纳管工作负载，避免把多服务共享网关 Ingress 纳入 ArgoCD 引发抢占冲突或误 Prune 断流；头部「访问入口」通过集群只读发现实时展示地址。若确需托管独占 Service / Ingress，可在「配置与密钥 → 部署清单 (YAML)」一键安全补录。',
    docSlug: 'onboarding',
  },
  {
    key: 'release-train-build',
    question: '组合发版单（Release Train）支持从代码先构建再按波次发布吗？',
    answer:
      '支持。创建组合发版单时可按服务切换「代码构建」或「已有镜像」混编。启动后平台先进入并行构建阶段（自动注入 UNIDEPLOY_BUILD_ONLY=true 跳过流水线内的部署与审批节点），任一构建失败直接熔断绝不触碰集群；全部构建成功后自动提取产物 Tag 并严格按 Wave 1 → 2 → … 顺序发布。',
    docSlug: 'delivery',
  },
  {
    key: 'secret-security',
    question: '业务密钥（Secret）会明文写入 GitLab 仓库吗？平台权限边界如何保证？',
    answer:
      '绝不会。krusty 渲染门禁硬性拦截明文 Kind: Secret 入 Git。业务 Secret 经 AES-256-GCM 加密落库、只写不回显，通过目标集群零读权限 Server-Side Apply 下发（平台 SA 对集群 secrets 无 get/list/watch 读权限），且支持 cmd/reencrypt 全量 9 张含密表一键主密钥轮换。',
    docSlug: 'config-secrets',
  },
  {
    key: 'prod-pod-logs',
    question: '生产环境关闭了高危容器终端（exec），研发还能自己看线上崩溃日志吗？',
    answer:
      '完全可以。v2.0 实现了生产排障读写分离：只读 Pod 实时日志、InitContainer 日志与上次崩溃日志（--previous）已彻底解绑全局 exec 开关，具备 pods:logs 权限即可随时查看；仅交互式 Web Shell 与网络测试受 allow_pod_exec 门禁保护。',
    docSlug: 'troubleshooting',
  },
  {
    key: 'devsecops-scan',
    question: '开启墨菲安全 / CodeQL / SonarQube 扫描会拖慢或阻断正常发版吗？能否按应用单独开关？',
    answer:
      '不会拖慢或误阻断。推荐将安全扫描后置在 argocd_deploy 之后异步并行运行，且默认采用 advisory 旁路告警策略（检出风险标黄 UNSTABLE 放行并在节点详情直出具体原因）。每次触发构建都可单独切换三项扫描开关，平台按「应用 × 环境 × 流水线」独立记忆上次选择（绝不跨应用串扰），也支持一键恢复默认。',
    docSlug: 'pipelines',
  },
  {
    key: 'offline-deploy',
    question: '支持纯内网无公网（Air-gapped）环境部署 UniDeploy 平台本身吗？',
    answer:
      '完全支持。通过 deploy/unideployctl.sh offline-bundle 可在联网环境一键打包全量镜像与部署包，内网自动适配 docker / nerdctl / ctr 导入，同时支持单机 Docker Compose 与多副本 Leader 选举 K8s 高可用形态。',
    docSlug: 'deployment',
  },
]

export const RELEASE_HIGHLIGHTS = [
  {
    version: 'v2.0',
    tag: '旗舰架构大版本',
    title: '原生 Kustomize GitOps 与企业级交付闭环全面落地',
    items: [
      '彻底去 Helm 化，收敛为 envs/<env>/<app>/ 四层物理隔离与内嵌 krusty 毫秒级纯内存试渲染门禁',
      '11 节点原生 DAG 编排内置 DevSecOps 安全扫描（墨菲 SCA / CodeQL + MonkeyCode AI / SonarQube SARIF 汇聚），彻底脱离 Jenkins 并支持单应用独立记忆扫描开关',
      '组合发版单支持「先构建再按波次发」混编、构建失败零影响熔断、波次自动推进与逆序联动回滚',
      '新增零读权限 SSA 加密业务 Secret、生产配置变更审批 Diff、1-Pod 金丝雀与 5 分钟稳定观察窗',
      '新增存量跨页批量同步、伴生 Service/Ingress 共享网关防冲突补录与发布模板按环境智能批量下发',
    ],
  },
] as const
