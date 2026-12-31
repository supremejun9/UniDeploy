import { type MouseEvent as ReactMouseEvent, useEffect, useState } from 'react'
import { Link, useLocation, useNavigate } from 'react-router-dom'
import {
  ArrowRightOutlined,
  CheckCircleFilled,
  CheckOutlined,
  CopyOutlined,
  LockOutlined,
  PauseOutlined,
  PlayCircleOutlined,
} from '@ant-design/icons'
import { message } from 'antd'
import CodeBlock, { type CodeTabItem } from '../components/portal/CodeBlock'
import PortalNavbar from '../components/portal/PortalNavbar'
import { HOME_FAQ_ITEMS, PORTAL_APP_VERSION } from '../data/docsCatalog'
import { useAuthStore } from '../stores/authStore'
import '../theme/portal.css'

type WorkbenchViewKey = 'wave' | 'gate' | 'devsecops' | 'takeover' | 'pods'
type GuardrailKey = 'patch' | 'block' | 'diff'
type ArchModeKey = 'gitops' | 'devsecops' | 'train' | 'takeover' | 'host'
type RoleViewKey = 'dev' | 'sre' | 'admin'

const WORKBENCH_ORDER: WorkbenchViewKey[] = ['wave', 'gate', 'devsecops', 'takeover', 'pods']

const WORKBENCH_TABS: Record<
  WorkbenchViewKey,
  {
    num: string
    name: string
    sub: string
    url: string
    title: string
    desc: string
    chip: string
    footerText: string
    docLink: string
  }
> = {
  wave: {
    num: '01',
    name: '波次发版单',
    sub: '先构建再按波次发',
    url: 'console.unideploy.internal/release-trains/rt-202612',
    title: '多服务「先构建再按波次发」与自动熔断编排',
    desc: 'Wave 0 并行触发 BuildKit 镜像构建并自动跳过流水线内自动部署，全绿后按 Wave 1 → 2 → 3 顺序推进。',
    chip: 'UNIDEPLOY_BUILD_ONLY=true',
    footerText: '任一服务构建失败即刻熔断，Wave 1 永不启动；支持一键按波次逆序联动回滚',
    docLink: '/docs/delivery',
  },
  gate: {
    num: '02',
    name: 'Kustomize 门禁',
    sub: 'krusty 1.6ms 试渲染',
    url: 'console.unideploy.internal/apps/order-api/yaml?env=prod',
    title: 'envs/<env>/<app>/ 四层目录隔离 + 写入前语义门禁',
    desc: '每次配置保存或镜像更新写入 GitLab 前，后端内嵌 krusty 纯内存试渲染并校验容器锚点、Selector 与明文红线。',
    chip: 'PASS · 1.6ms',
    footerText: '严禁顶层 images: 与 namespace:，100% 保护伴生 Sidecar 容器与多环境目录隔离',
    docLink: '/docs/quickstart',
  },
  devsecops: {
    num: '03',
    name: 'DevSecOps 扫描',
    sub: 'SCA · CodeQL · Sonar',
    url: 'console.unideploy.internal/pipelines/dag-runs/run-803a63d2',
    title: '11 节点原生 DAG 安全扫描，彻底脱离 Jenkins 运行时',
    desc: '墨菲安全 SCA 与 CodeQL 深度数据流审计并行执行，SARIF 2.1.0 自动归档并汇聚至 SonarQube，支持旁路告警放行与单应用独立记忆开关。',
    chip: 'Advisory · UNSTABLE',
    footerText: '默认旁路告警放行不阻断发版，运行详情直出具体告警原因，支持按应用独立记忆每次扫描开关',
    docLink: '/docs/pipelines',
  },
  takeover: {
    num: '04',
    name: '存量 0 重启纳管',
    sub: '188 负载原地收编',
    url: 'console.unideploy.internal/takeover/jobs/tk-9042',
    title: '现网存量业务原地接入 GitOps，首同步 0 Pod 重启',
    desc: '原样提取线上 Deployment/StatefulSet/CronJob，剥离运行时噪声字段、自动免管 HPA 副本，跨页一键批量同步。',
    chip: 'VerifyZeroPodTemplateDiff ✓',
    footerText: '退场解绑严格执行 --cascade=false 先摘除 ArgoCD 控制权，现网 Pod 100% 原地存活',
    docLink: '/docs/takeover',
  },
  pods: {
    num: '05',
    name: '实时排障与水位',
    sub: '5 分钟稳定观察窗',
    url: 'console.unideploy.internal/apps/order-core/pods?env=prod',
    title: '实时 CPU/内存水位、Pod 排障四件套与上线观察窗',
    desc: '发版收敛后后台自动盯防 5 分钟，实时捕获 OOMKilled / CrashLoopBackOff 并发送 IM 高优告警卡片。',
    chip: 'Watchdog · 04:18 / 05:00',
    footerText: '生产只读日志（含 --previous）独立放行，高危 Web Shell 按环境独立授权与审计',
    docLink: '/docs/delivery',
  },
}

const GUARDRAIL_CASES: Record<
  GuardrailKey,
  {
    label: string
    statusKind: 'pass' | 'block' | 'warn'
    statusText: string
    summary: string
    leftTitle: string
    leftLang: 'yaml' | 'bash'
    leftCode: string
    rightTitle: string
    rightLang: 'bash' | 'diff'
    rightCode: string
  }
> = {
  patch: {
    label: '容器级精准补丁（保护 Sidecar）',
    statusKind: 'pass',
    statusText: 'PASS · 1.6ms 通过语义门禁',
    summary: '只锚定 target_container 更新业务主容器镜像，伴生 envoy-proxy / log-agent 100% 保持原样。',
    leftTitle: 'envs/prod/order-api/kustomization.yaml',
    leftLang: 'yaml',
    leftCode: `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - deployment.yaml
  - service.yaml
patches:
  - patch: |-
      apiVersion: apps/v1
      kind: Deployment
      metadata:
        name: order-api
      spec:
        template:
          spec:
            containers:
              - name: order-api  # 精确锚定主容器
                image: harbor.corp/prod/order-api:v2.4.0`,
    rightTitle: 'krusty 纯内存试渲染与契约审计输出',
    rightLang: 'bash',
    rightCode: `# krusty.MakeKustomizer().Run(memFS, "envs/prod/order-api")
[Contract]  PASS  无顶层 images: / namespace: 越界转换器
[Container] PASS  order-api   -> harbor.corp/prod/order-api:v2.4.0
[Sidecar]   LOCK  envoy-proxy -> envoy:v1.29.2 (未受影响)
[Selector]  PASS  Service/order-api 命中 Pod 模板标签 (app=order-api)
[Registry]  PASS  Manifest HEAD 校验通过 (sha256:6b8e...4a2c)`,
  },
  block: {
    label: '阻断明文 Secret 与 503 空转',
    statusKind: 'block',
    statusText: 'BLOCKED · 0.8ms 写入前硬拦截',
    summary: '在写入 GitLab 前直接拦截明文 Secret 落库与错误 Service Selector，防止敏感凭据泄露和线上 503。',
    leftTitle: '违规清单提交模拟（含明文凭据与失配 Selector）',
    leftLang: 'yaml',
    leftCode: `apiVersion: v1
kind: Secret
metadata:
  name: db-plain-secret
stringData:
  DB_PASSWORD: "PlaintextPassword123!"  # 红线：明文入库
---
apiVersion: v1
kind: Service
metadata:
  name: order-api
spec:
  selector:
    app: typo-wrong-service  # 红线：与 Pod 标签失配`,
    rightTitle: '门禁硬拦截报告（GitLab 零脏提交）',
    rightLang: 'bash',
    rightCode: `# 门禁拦截：本次提交已拒绝写入 GitLab 仓库
[BLOCK · Security] 检测到明文 Kind: Secret
  → 对象 db-plain-secret 严禁入 Git 历史
  → 请改用「加密密钥 (Secret)」零读 SSA 下发

[BLOCK · Traffic]  Service selector 失配
  → selector (app=typo-wrong-service) 无法命中 Pod
  → 上线将导致 503 流量空转，已硬拦截`,
  },
  diff: {
    label: '生产变更审批 Unified Diff',
    statusKind: 'warn',
    statusText: 'PENDING APPROVAL · base_commit_sha 乐观锁',
    summary: '生产环境调副本、配额或 YAML 时先生成渲染态审批单，审批通过瞬间原子提交 GitLab，批准前零改写。',
    leftTitle: '审批工单上下文（change_type=config）',
    leftLang: 'yaml',
    leftCode: `deployment_id: dep-91a4c8
environment: prod
application: order-api
change_type: config
base_commit_sha: 2dc2afd8  # 防止并发覆盖的 Git 乐观锁
status: pending_approval
requested_by: dev-zhang`,
    rightTitle: '审批中心展示的 krusty 最终渲染态 Diff',
    rightLang: 'diff',
    rightCode: `--- a/envs/prod/order-api/rendered.yaml (2dc2afd8)
+++ b/envs/prod/order-api/rendered.yaml (pending #dep-91a4c8)
@@ -14,12 +14,12 @@ spec:
-  replicas: 2
+  replicas: 4
   template:
     spec:
       containers:
         - name: order-api
           resources:
             limits:
-              cpu: "1"
-              memory: 2Gi
+              cpu: "2"
+              memory: 4Gi`,
  },
}

const ARCH_MODES: Record<
  ArchModeKey,
  {
    label: string
    caption: string
    nodes: { kicker: string; title: string; items: string[]; variant?: 'core' | 'runtime' }[]
  }
> = {
  gitops: {
    label: '标准 GitOps 交付流',
    caption: '开发提交代码 → BuildKit 非特权构建 → krusty 语义门禁 → GitLab 四层隔离目录 → ArgoCD 多集群收敛与 5 分钟观察。',
    nodes: [
      {
        kicker: '01 · ENTRY',
        title: '开发者与自动化入口',
        items: ['Web 控制台 / ⌘K', 'Git Webhook 触发', 'OpenAPI Token'],
      },
      {
        kicker: '02 · CONTROL PLANE',
        title: 'UniDeploy 控制面',
        items: ['11 节点 DAG 编排引擎', 'krusty 内存语义门禁', 'RBAC / 审批 / 封网'],
        variant: 'core',
      },
      {
        kicker: '03 · ARTIFACT & GITOPS',
        title: '制品与四层配置仓',
        items: ['BuildKit 池 · Harbor/SWR', 'envs/<env>/<app>/', 'AES-256-GCM 零读 SSA'],
      },
      {
        kicker: '04 · RUNTIME',
        title: 'ArgoCD 与多套 K8s',
        items: ['1-Pod 轻量金丝雀', '5 分钟稳定观察窗', '自动归档发布 Tag'],
        variant: 'runtime',
      },
    ],
  },
  devsecops: {
    label: 'DevSecOps 安全扫描流',
    caption: '完全脱离 Jenkins 运行时：编译建库与发版解耦，墨菲 SCA ∥ CodeQL 深度审计并行推进，SARIF 2.1.0 自动汇聚至 SonarQube。',
    nodes: [
      {
        kicker: '01 · COMPILE & DB',
        title: '源码克隆与无侵入建库',
        items: ['git_clone 工作区打包', 'java_compile 免二次编译', 'InitContainer 注入 CodeQL'],
      },
      {
        kicker: '02 · BUILD & DEPLOY',
        title: '快速发版不阻塞主干',
        items: ['BuildKit 复用编译产物', 'ArgoCD 零停机先行上线', '新构建可抢占旧后置扫描'],
      },
      {
        kicker: '03 · PARALLEL AUDIT',
        title: '墨菲 SCA ∥ CodeQL 审计',
        items: ['墨菲开源组件漏洞扫描', 'CodeQL Redis 分布式限流', 'SARIF 归档 + MonkeyCode'],
        variant: 'core',
      },
      {
        kicker: '04 · QUALITY GATE',
        title: 'SonarQube 汇聚与治理',
        items: ['自动挂载 SARIF 安全报告', 'advisory 告警放行 / 阻断', '单应用独立记忆扫描开关'],
        variant: 'runtime',
      },
    ],
  },
  train: {
    label: '组合发版单波次流',
    caption: '一张发版单编排 N 个微服务：Phase 0 先并行构建并自动屏蔽部署节点，全绿后按 Wave 1 → 2 → 3 有序发布与逆序回滚。',
    nodes: [
      {
        kicker: 'PHASE 0 · BUILD',
        title: '并行镜像构建',
        items: ['UNIDEPLOY_BUILD_ONLY=true', '自动跳过部署/审批节点', '任一失败立即熔断'],
      },
      {
        kicker: 'COORDINATOR',
        title: '波次状态机引擎',
        items: ['building → running CAS', '逐波次推进 / 一键暂停', '记录每服务回滚基线'],
        variant: 'core',
      },
      {
        kicker: 'WAVE 1 → WAVE N',
        title: '有序分批发布',
        items: ['Wave 1：基础核心服务', 'Wave 2：业务聚合服务', 'Wave 3：网关与前端'],
      },
      {
        kicker: 'GUARD & ROLLBACK',
        title: '健康收敛与逆序回滚',
        items: ['每波次健康门禁校验', '5 分钟观察窗自动巡检', '一键逆序全量回滚'],
        variant: 'runtime',
      },
    ],
  },
  takeover: {
    label: '存量 0 重启纳管流',
    caption: '一键扫描现网存量 K8s 工作负载，自动清洗运行时噪声并生成原生 Kustomize 目录，首同步严格验证 0 Pod 重启。',
    nodes: [
      {
        kicker: 'DISCOVERY',
        title: '集群存量扫描',
        items: ['自动过滤系统命名空间', '识别多容器主容器', 'HPA / 明文口令预检'],
      },
      {
        kicker: 'SANITIZER',
        title: '零重启清洗引擎',
        items: ['剥离 uid/finalizers', 'VerifyZeroPodTemplateDiff', '不注入 restartedAt'],
        variant: 'core',
      },
      {
        kicker: 'BATCH SYNC',
        title: '跨页批量同步',
        items: ['手动模式安全建 Application', '20/50/100 分页全选', '后台 5 并发安全推进'],
      },
      {
        kicker: 'SAFE EXIT',
        title: '漂移回填与无损解绑',
        items: ['Live → Git 双层回填', 'cascade=false 安全退场', '现网业务 Pod 零中断'],
        variant: 'runtime',
      },
    ],
  },
  host: {
    label: 'Docker 主机池部署',
    caption: '非 Kubernetes 传统业务同样纳入统一发布单、镜像构建、审计轨迹与容器实时排障，告别手工 SSH 登机脚本。',
    nodes: [
      {
        kicker: 'BUILD',
        title: '统一制品产出',
        items: ['同套 DAG 流水线构建', '推送 Harbor / SWR', '镜像 Digest 精确锁定'],
      },
      {
        kicker: 'HOST POOL',
        title: 'SSH 部署主机资源池',
        items: ['AES-256-GCM 密钥托管', '在线连通性探测', '按环境/项目组隔离'],
        variant: 'core',
      },
      {
        kicker: 'ROLLOUT',
        title: '受控容器替换',
        items: ['临时登录镜像仓库', 'docker pull && run 替换', '标准端口/卷/环境变量'],
      },
      {
        kicker: 'OBSERVE',
        title: '统一运维闭环',
        items: ['容器实时日志查看', '发布历史与审批留痕', '一键回滚上一版本'],
        variant: 'runtime',
      },
    ],
  },
}

const COMPARE_ROWS = [
  {
    dim: '配置模板架构',
    old: '共享公共 Helm Chart 模板黑盒，多环境 Values 极易串改误伤生产',
    now: '原生 Kustomize envs/<env>/<app>/ 四层物理隔离 + krusty 毫秒级语义门禁',
  },
  {
    dim: '存量业务接入',
    old: '手工重写 YAML/Chart，首次同步几乎必然触发线上 Pod 批量重启与抖动',
    now: '首同步零差异强校验 + HPA 副本自动免管，存量负载 100% 零重启原地收编',
  },
  {
    dim: '多服务协同发版',
    old: '人工盯屏逐个点构建、按文档手工顺序发版，漏发或顺序错乱极难回滚',
    now: '组合发版单支持「先构建再按波次发」，构建失败零影响熔断，支持逆序一键回滚',
  },
  {
    dim: '业务密钥管理',
    old: '明文密码混入 Git 仓库，或赋予平台集群级 Secret 通读权限带来拖库风险',
    now: 'AES-256-GCM 加密落库 + 零读权限 SSA 直推，9 张含密表支持单事务主密钥轮换',
  },
  {
    dim: '安全与质量扫描',
    old: '依赖重型 Jenkins 节点硬编码脚本，扫描失败阻塞发版且多项目开关极易串扰',
    now: '11 大原生 DAG 节点彻底脱离 Jenkins，墨菲 / CodeQL / Sonar 旁路告警放行且按应用独立记忆开关',
  },
  {
    dim: '镜像构建安全',
    old: '在生产 K8s 跑 Docker-in-Docker 特权构建 Pod，容器逃逸风险高且无共享缓存',
    now: '跨环境借用非特权常驻 buildkitd 池（50Gi PVC 缓存），生产集群 0 构建负载',
  },
] as const

const CLI_TABS: CodeTabItem[] = [
  {
    key: 'compose',
    label: 'Docker Compose 单机',
    lang: 'bash',
    code: `# 1. 准备唯一主配置（填入域名、JWT_SECRET 与 32 字节 SECRET_ENCRYPT_KEY）
cp deploy/unideploy.yaml.example deploy/unideploy.yaml

# 2. 环境预检（端口冲突、磁盘水位、Docker 与密钥强度）
./deploy/unideployctl.sh preflight

# 3. 一键拉起全套控制面（后端自动幂等执行 89+ 数据库迁移）
./deploy/unideployctl.sh install`,
  },
  {
    key: 'k8s',
    label: 'Kubernetes 高可用',
    lang: 'bash',
    code: `# 1. 在 deploy/unideploy.yaml 设置 mode: k8s 并渲染生产清单
./deploy/unideployctl.sh install --render-only

# 2. 一键部署控制面（多副本 Lease 选主 + PodDisruptionBudget + NetworkPolicy）
./deploy/unideployctl.sh install

# 3. 在研发构建集群一键安装常驻非特权 buildkitd 缓存池（50Gi PVC）
./deploy/unideployctl.sh install-buildkitd --storage-class local-path --size 50Gi`,
  },
  {
    key: 'offline',
    label: '纯内网离线交付',
    lang: 'bash',
    code: `# 1. 在联网机器导出全套业务与基础设施离线镜像包
./deploy/unideployctl.sh offline-bundle --output /tmp/unideploy-v2-offline.tar.gz

# 2. 拷入纯内网目标机，自动识别 docker / nerdctl / ctr 导入并一键安装
./deploy/unideployctl.sh offline-bundle --load /tmp/unideploy-v2-offline.tar.gz
./deploy/unideployctl.sh install`,
  },
]

const FINOPS_HEIGHTS = [16, 16, 16, 16, 72, 86, 94, 90, 88, 76, 16, 16]

const ROLE_VIEWS: Record<
  RoleViewKey,
  {
    label: string
    headline: string
    summary: string
    points: { title: string; desc: string }[]
    docLabel: string
    docTo: string
  }
> = {
  dev: {
    label: '研发工程师',
    headline: '专注业务代码，无需手写 Jenkinsfile 与 K8s 复杂 YAML',
    summary: '只看自己负责的项目组与应用，按选分支、点构建、看实时日志与 Pod 排障四件套的极简闭环自助交付。',
    points: [
      { title: '一键代码构建与独立扫描记忆', desc: '自动拉取分支/Tag 生成规范版本，按应用独立记忆墨菲 / CodeQL / Sonar 开关，缓存命中率高达 88%。' },
      { title: '可视化运行配置抽屉', desc: '副本数、CPU/内存配额、健康探针与环境变量表单化修改，提交前自动试渲染。' },
      { title: '只读日志直接排障', desc: '生产环境独立放行只读 Pod 日志（含崩溃前 --previous），无需向运维反复要日志。' },
    ],
    docLabel: '查看研发 5 分钟上手指南',
    docTo: '/docs/quickstart',
  },
  sre: {
    label: 'SRE / 发布运维',
    headline: '批量 0 重启纳管存量集群，用波次与观察窗守住生产稳定',
    summary: '告别手工盯屏发版与脆弱脚本，用标准组合发版单、1-Pod 金丝雀和漂移双层回填把发布风险降到最低。',
    points: [
      { title: '188+ 存量负载 0 重启接管', desc: '自动剥离运行时噪声、免管 HPA 副本，任务明细页支持跨页全选批量 Sync。' },
      { title: '先构建再按波次有序发版', desc: '构建失败直接熔断绝不进入 Wave 1，发版后自动盯防 5 分钟并支持逆序一键回滚。' },
      { title: '紧急变更双向漂移闭环', desc: 'kubectl 救火后可一键双层回填 Git；无损退场严格执行 --cascade=false 零中断。' },
    ],
    docLabel: '查看存量纳管与波次发版 SOP',
    docTo: '/docs/takeover',
  },
  admin: {
    label: '平台与安全管理员',
    headline: '把权限隔离、零读密钥与合规审计沉淀为默认开启的系统护栏',
    summary: '从基础集群/GitLab/Harbor/LDAP 接入，到生产审批、大促封网与全站 9 张密表轮换，全部在控制面可管可控。',
    points: [
      { title: '零读权限 SSA 加密 Secret', desc: '业务密码 AES-256-GCM 落库直推，平台 SA 对目标集群 Secret 仅写不读，杜绝拖库。' },
      { title: '审批 Unified Diff + 封网红线', desc: '生产配置变更批准前绝不写库；大促一键封网，突破封网需二次显式确认并记高优审计。' },
      { title: '一键部署与 FinOps 降本', desc: '一套 unideployctl.sh 支持 Compose / HA K8s / 纯离线，非生产按 Cron 自动休眠省算力。' },
    ],
    docLabel: '查看安全治理与一键部署手册',
    docTo: '/docs/config-secrets',
  },
}

const DOC_VISUAL_HIGHLIGHTS = [
  {
    tag: '动态架构图',
    title: '全链路 GitOps 光纤闭环图',
    desc: '点选控制面、krusty 门禁、BuildKit 池与多集群运行时各层查看职责。',
    to: '/docs/quickstart#core-model',
  },
  {
    tag: '交互操作动图',
    title: '组合发版单波次与失败熔断演练',
    desc: '亲手触发「模拟构建失败熔断」，直观理解 Wave 1 零半发布保护机制。',
    to: '/docs/delivery#release-train-deep-dive',
  },
  {
    tag: '流程对比动图',
    title: '存量 0 重启纳管与无损退场流',
    desc: '一键切换查看 0 重启清洗流与 --cascade=false 安全解绑顺序。',
    to: '/docs/takeover#takeover-guardrails',
  },
  {
    tag: '安全双通道图',
    title: 'ConfigMap vs 零读权限 Secret 隔离',
    desc: '清晰对照 GitOps 配置流与 AES-256-GCM 零读 SSA 密钥直推通道。',
    to: '/docs/config-secrets#configmap-vs-secret',
  },
] as const

export default function HomePage() {
  const navigate = useNavigate()
  const location = useLocation()
  const user = useAuthStore((s) => s.user)

  const [wbView, setWbView] = useState<WorkbenchViewKey>('wave')
  const [autoCycle, setAutoCycle] = useState(true)
  const [wbHover, setWbHover] = useState(false)
  const [guardKey, setGuardKey] = useState<GuardrailKey>('patch')
  const [archMode, setArchMode] = useState<ArchModeKey>('gitops')
  const [roleView, setRoleView] = useState<RoleViewKey>('dev')
  const [openFaq, setOpenFaq] = useState<string>(HOME_FAQ_ITEMS[0]?.key ?? '1')
  const [cliCopied, setCliCopied] = useState(false)

  useEffect(() => {
    document.title = 'UniDeploy — 统一云原生交付平台'
  }, [])

  useEffect(() => {
    if (!autoCycle || wbHover) return
    if (
      typeof window !== 'undefined' &&
      window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
    ) {
      return
    }
    const id = window.setTimeout(() => {
      setWbView((cur) => {
        const idx = WORKBENCH_ORDER.indexOf(cur)
        return WORKBENCH_ORDER[(idx + 1) % WORKBENCH_ORDER.length]
      })
    }, 5500)
    return () => window.clearTimeout(id)
  }, [autoCycle, wbHover, wbView])

  useEffect(() => {
    if (!location.hash) return
    const targetId = location.hash.replace(/^#/, '')
    const el = document.getElementById(targetId)
    if (el && typeof el.scrollIntoView === 'function') {
      window.setTimeout(() => el.scrollIntoView({ behavior: 'smooth', block: 'start' }), 60)
    }
  }, [location.hash])

  const handleTileMouseMove = (e: ReactMouseEvent<HTMLDivElement>) => {
    const el = e.currentTarget
    const rect = el.getBoundingClientRect()
    el.style.setProperty('--bx', `${(e.clientX - rect.left).toFixed(0)}px`)
    el.style.setProperty('--by', `${(e.clientY - rect.top).toFixed(0)}px`)
  }

  const copyInstallCmd = async () => {
    try {
      await navigator.clipboard.writeText('./deploy/unideployctl.sh install')
      setCliCopied(true)
      message.success('安装命令已复制')
      window.setTimeout(() => setCliCopied(false), 1800)
    } catch {
      message.info('请手动复制安装命令')
    }
  }

  const currentWb = WORKBENCH_TABS[wbView]
  const currentGuard = GUARDRAIL_CASES[guardKey]
  const currentArch = ARCH_MODES[archMode]
  const currentRole = ROLE_VIEWS[roleView]

  return (
    <div className="ud-portal-root">
      <PortalNavbar showDocsSearch />

      <main className="ud-frame">
        {/* ==================== 1. Architectural Hero + Live Product Workbench ==================== */}
        <section className="ud-band ud-hero">
          <span className="ud-crosshair is-bl" aria-hidden="true" />
          <span className="ud-crosshair is-br" aria-hidden="true" />

          <Link to="/docs/quickstart" className="ud-hero-pill">
            <span className="ud-live-dot" aria-hidden="true" />
            <span>UniDeploy {PORTAL_APP_VERSION} · 原生 Kustomize GitOps · DevSecOps 安全闭环</span>
            <ArrowRightOutlined style={{ fontSize: 11 }} />
          </Link>

          <h1 className="ud-hero-h1">
            让每一次云原生发布
            <br />
            <span className="ud-hero-h1-muted">都可验证、零停机、可回滚。</span>
          </h1>

          <p className="ud-hero-sub">
            面向多集群 Kubernetes 与主机集群的企业级自服务交付平台。以原生 Kustomize 替代共享模板黑盒，内置{' '}
            <code>krusty</code> 毫秒级语义门禁、11 节点原生 DAG 安全扫描（SCA / CodeQL / SonarQube）、组合发版单波次编排与存量业务 0 重启纳管。
          </p>

          <div className="ud-hero-actions">
            <button
              type="button"
              className="ud-btn-ink is-lg"
              onClick={() => navigate('/docs/quickstart')}
            >
              5 分钟快速上手
              <ArrowRightOutlined style={{ fontSize: 12 }} />
            </button>

            <button
              type="button"
              className="ud-cli-pill"
              onClick={copyInstallCmd}
              aria-label="复制一键安装命令"
            >
              <span className="ud-cli-pill-dollar">$</span>
              <span>./deploy/unideployctl.sh install</span>
              {cliCopied ? (
                <CheckOutlined style={{ color: '#10b981' }} />
              ) : (
                <CopyOutlined style={{ opacity: 0.7 }} />
              )}
            </button>
          </div>

          {/* Full-Width Interactive Obsidian Product Workbench */}
          <div
            className="ud-workbench"
            data-testid="home-delivery-sandbox"
            onMouseEnter={() => setWbHover(true)}
            onMouseLeave={() => setWbHover(false)}
          >
            <div className="ud-wb-topbar">
              <span className="ud-wb-dots" aria-hidden="true">
                <span />
                <span />
                <span />
              </span>
              <span className="ud-wb-url">{currentWb.url}</span>
              <div className="ud-wb-controls">
                <span className="ud-wb-livebadge">
                  <span className="ud-live-dot" aria-hidden="true" />
                  Synced · Healthy
                </span>
                <button
                  type="button"
                  className="ud-wb-playbtn"
                  aria-label={autoCycle ? '暂停自动轮播' : '开启自动轮播'}
                  onClick={() => setAutoCycle((v) => !v)}
                >
                  {autoCycle ? <PauseOutlined /> : <PlayCircleOutlined />}
                  <span>{autoCycle ? '自动演练' : '已暂停'}</span>
                </button>
              </div>
            </div>

            <div className="ud-wb-body">
              <div className="ud-wb-sidebar" role="tablist" aria-label="控制台实景切换">
                <div className="ud-wb-sidelabel">LIVE WORKBENCH</div>
                {WORKBENCH_ORDER.map((key) => {
                  const item = WORKBENCH_TABS[key]
                  const active = wbView === key
                  return (
                    <button
                      key={key}
                      type="button"
                      role="tab"
                      aria-selected={active}
                      className={`ud-wb-tab${active ? ' is-active' : ''}`}
                      onClick={() => setWbView(key)}
                    >
                      <span className="ud-wb-tab-num">{item.num}</span>
                      <span className="ud-wb-tab-name">{item.name}</span>
                      <span className="ud-wb-tab-sub">{item.sub}</span>
                      {active && autoCycle && !wbHover && (
                        <span key={`${key}-bar`} className="ud-wb-tab-bar" aria-hidden="true" />
                      )}
                    </button>
                  )
                })}
              </div>

              <div className="ud-wb-stage">
                <div>
                  <div className="ud-wb-stage-head">
                    <div>
                      <div className="ud-wb-stage-title">{currentWb.title}</div>
                      <div className="ud-wb-stage-desc">{currentWb.desc}</div>
                    </div>
                    <span className="ud-wb-chip">{currentWb.chip}</span>
                  </div>

                  <div style={{ marginTop: 18 }}>
                    {wbView === 'wave' && (
                      <div className="ud-wave-grid">
                        <div className="ud-wave-col">
                          <div className="ud-wave-head">
                            <span>PHASE 0 · BUILD</span>
                            <span className="ud-wave-status is-ok">3/3 ✓</span>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">order-core</div>
                            <div className="ud-wave-svc-meta">train-1230 · 88% cache</div>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">pay-ledger</div>
                            <div className="ud-wave-svc-meta">train-1230 · 14.2s</div>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">api-gateway</div>
                            <div className="ud-wave-svc-meta">train-1230 · Digest pinned</div>
                          </div>
                        </div>

                        <div className="ud-wave-col">
                          <div className="ud-wave-head">
                            <span>WAVE 1 · CORE</span>
                            <span className="ud-wave-status is-ok">Healthy</span>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">order-core</div>
                            <div className="ud-wave-svc-meta">4/4 Ready · 0 restarts</div>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">pay-ledger</div>
                            <div className="ud-wave-svc-meta">2/2 Ready · 5m green</div>
                          </div>
                        </div>

                        <div className="ud-wave-col is-active">
                          <div className="ud-wave-head">
                            <span>WAVE 2 · CANARY</span>
                            <span className="ud-wave-status is-run">1-Pod</span>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">api-gateway</div>
                            <div className="ud-wave-svc-meta">canary 1/1 Ready · 0 5xx</div>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">回滚基线已锁定</div>
                            <div className="ud-wave-svc-meta">prev: release-20261228</div>
                          </div>
                        </div>

                        <div className="ud-wave-col">
                          <div className="ud-wave-head">
                            <span>WAVE 3 · EDGE</span>
                            <span className="ud-wave-status is-wait">自动待推进</span>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">web-portal</div>
                            <div className="ud-wave-svc-meta">等待 Wave 2 观察窗通过</div>
                          </div>
                        </div>
                      </div>
                    )}

                    {wbView === 'gate' && (
                      <div className="ud-wb-split">
                        <div className="ud-wb-tree">
                          <div style={{ color: '#71717a', marginBottom: 6 }}>envs/prod/order-api/</div>
                          <div className="ud-wb-tree-row is-active">kustomization.yaml</div>
                          <div className="ud-wb-tree-row">deployment.yaml</div>
                          <div className="ud-wb-tree-row">service.yaml</div>
                          <div className="ud-wb-tree-row">configs/app.yaml</div>
                          <div className="ud-wb-tree-row" style={{ color: '#52525b' }}>
                            rendered.yaml (只读)
                          </div>
                        </div>

                        <CodeBlock
                          compact
                          lang="yaml"
                          title="kustomization.yaml"
                          code={`patches:
  - patch: |-
      kind: Deployment
      metadata: { name: order-api }
      spec:
        template:
          spec:
            containers:
              - name: order-api
                image: harbor/prod/order-api:v2.4.0`}
                        />

                        <div className="ud-wb-audit">
                          <div style={{ color: '#6ee7b7', fontWeight: 600, marginBottom: 6 }}>
                            KRUSTY GATE · 1.6ms
                          </div>
                          <div className="ud-wb-audit-item">
                            <CheckCircleFilled style={{ color: '#10b981', marginTop: 2 }} />
                            <span>四层目录强隔离，无跨命名空间越权</span>
                          </div>
                          <div className="ud-wb-audit-item">
                            <CheckCircleFilled style={{ color: '#10b981', marginTop: 2 }} />
                            <span>伴生 Sidecar 容器版本 100% 锁定保护</span>
                          </div>
                          <div className="ud-wb-audit-item">
                            <CheckCircleFilled style={{ color: '#10b981', marginTop: 2 }} />
                            <span>0 明文 Secret · Service Selector 精确命中</span>
                          </div>
                        </div>
                      </div>
                    )}

                    {wbView === 'devsecops' && (
                      <div className="ud-wave-grid">
                        <div className="ud-wave-col">
                          <div className="ud-wave-head">
                            <span>01 · BUILD &amp; DEPLOY</span>
                            <span className="ud-wave-status is-ok">3/3 ✓</span>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">git_clone → buildkit</div>
                            <div className="ud-wave-svc-meta">非特权构建 · 免二次编译</div>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">argocd-deploy-1</div>
                            <div className="ud-wave-svc-meta">office-bpm / uat · 55s 上线</div>
                          </div>
                        </div>

                        <div className="ud-wave-col is-active">
                          <div className="ud-wave-head">
                            <span>02 · PARALLEL SCAN</span>
                            <span className="ud-wave-status is-run">并行 ×2</span>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">murphysec-1 · SCA</div>
                            <div className="ud-wave-svc-meta">开源依赖扫描 · 短期 Secret 注入</div>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">codeql-1 · 深度审计</div>
                            <div className="ud-wave-svc-meta">Redis 分布式限流 · SARIF 归档</div>
                          </div>
                        </div>

                        <div className="ud-wave-col">
                          <div className="ud-wave-head">
                            <span>03 · AGGREGATION</span>
                            <span className="ud-wave-status is-ok">WARN 放行</span>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">sonarqube-1</div>
                            <div className="ud-wave-svc-meta">汇聚 SARIF + Java 源码降级兼容</div>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">告警诊断直出</div>
                            <div className="ud-wave-svc-meta">节点详情直接展示真实异常原因</div>
                          </div>
                        </div>

                        <div className="ud-wave-col">
                          <div className="ud-wave-head">
                            <span>04 · PER-APP MEMORY</span>
                            <span className="ud-wave-status is-ok">隔离记忆</span>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">按应用独立记忆开关</div>
                            <div className="ud-wave-svc-meta">A 应用跳过不串扰 B 应用</div>
                          </div>
                          <div className="ud-wave-svc">
                            <div className="ud-wave-svc-name">策略兜底保护</div>
                            <div className="ud-wave-svc-meta">enforcing 自动锁定 · 一键恢复默认</div>
                          </div>
                        </div>
                      </div>
                    )}

                    {wbView === 'takeover' && (
                      <div className="ud-takeover-kpis">
                        <div className="ud-takeover-kpi">
                          <div className="ud-takeover-kpi-num">188</div>
                          <div className="ud-takeover-kpi-lbl">已原地收编存量工作负载</div>
                        </div>
                        <div className="ud-takeover-kpi">
                          <div className="ud-takeover-kpi-num" style={{ color: '#6ee7b7' }}>
                            0
                          </div>
                          <div className="ud-takeover-kpi-lbl">首同步触发 Pod 重启次数</div>
                        </div>
                        <div className="ud-takeover-kpi">
                          <div className="ud-takeover-kpi-num" style={{ color: '#7dd3fc' }}>
                            100%
                          </div>
                          <div className="ud-takeover-kpi-lbl">HPA / checksum 注解自动免管</div>
                        </div>
                      </div>
                    )}

                    {wbView === 'pods' && (
                      <div className="ud-mini-podtable">
                        <div className="ud-mini-podrow is-head">
                          <span>POD INSTANCE</span>
                          <span>STATUS</span>
                          <span>CPU / MEMORY</span>
                          <span>WATCHDOG</span>
                        </div>
                        {[
                          { name: 'order-core-7fc6585dfb-652n4', cpu: '142m / 1000m', pct: 28, state: '0 重启' },
                          { name: 'order-core-7fc6585dfb-9k2xm', cpu: '118m / 1000m', pct: 22, state: '0 重启' },
                          { name: 'api-gateway-5b46cb4f6b-f87xz', cpu: '86m / 500m', pct: 34, state: '金丝雀绿灯' },
                        ].map((row) => (
                          <div key={row.name} className="ud-mini-podrow">
                            <span style={{ color: '#fafafa', fontWeight: 600 }}>{row.name}</span>
                            <span style={{ color: '#6ee7b7' }}>● Running</span>
                            <span>
                              <span style={{ color: '#d4d4d8', fontSize: 11 }}>{row.cpu}</span>
                              <span className="ud-mini-bar">
                                <span style={{ width: `${row.pct}%` }} />
                              </span>
                            </span>
                            <span style={{ color: '#7dd3fc' }}>{row.state}</span>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                </div>

                <div className="ud-wb-footer">
                  <span>
                    <CheckCircleFilled style={{ color: '#10b981', marginRight: 7 }} />
                    {currentWb.footerText}
                  </span>
                  <Link to={currentWb.docLink}>查看对应技术文档 →</Link>
                </div>
              </div>
            </div>
          </div>
        </section>

        {/* ==================== 2. Surgical 4-Column Metrics Strip ==================== */}
        <section className="ud-band" aria-label="核心工程指标">
          <span className="ud-crosshair is-bl" aria-hidden="true" />
          <span className="ud-crosshair is-br" aria-hidden="true" />
          <div className="ud-metrics-grid">
            <div className="ud-metric-cell">
              <div className="ud-metric-num">0 次</div>
              <div className="ud-metric-label">存量首同步 Pod 重启</div>
              <div className="ud-metric-sub">
                强制执行 VerifyZeroPodTemplateDiff 门禁，现网业务原地平滑入库。
              </div>
            </div>
            <div className="ud-metric-cell">
              <div className="ud-metric-num">&lt; 2 ms</div>
              <div className="ud-metric-label">krusty 语义安全门禁</div>
              <div className="ud-metric-sub">
                写入 GitLab 前纯内存试渲染，硬拦截明文 Secret、语法错与 503 空转。
              </div>
            </div>
            <div className="ud-metric-cell">
              <div className="ud-metric-num">4 层</div>
              <div className="ud-metric-label">原生 Kustomize 目录隔离</div>
              <div className="ud-metric-sub">
                envs/&lt;env&gt;/&lt;app&gt;/ 物理隔离，彻底终结共享模板误伤生产事故。
              </div>
            </div>
            <div className="ud-metric-cell">
              <div className="ud-metric-num">9 张表</div>
              <div className="ud-metric-label">全站凭据加密与一键轮换</div>
              <div className="ud-metric-sub">
                AES-256-GCM 密文存储 + 目标集群零读权限 SSA 业务 Secret 下发。
              </div>
            </div>
          </div>
        </section>

        {/* ==================== 3. Asymmetric Hairline Bento Matrix ==================== */}
        <section id="capabilities" className="ud-band">
          <span className="ud-crosshair is-bl" aria-hidden="true" />
          <span className="ud-crosshair is-br" aria-hidden="true" />

          <div className="ud-band-pad-tight">
            <div className="ud-sec-eyebrow">CORE CAPABILITIES</div>
            <h2 className="ud-sec-h2">为高可靠工程团队打磨的交付底座</h2>
            <p className="ud-sec-lead">
              不止于封装按钮——从底层的声明式目录契约、内存试渲染校验，到多服务波次与零读权限密钥通道，每一层都有硬核工程护栏。
            </p>
          </div>

          <div className="ud-bento-grid">
            {/* Tile 1: Span 7 */}
            <div className="ud-bento-tile span-7" onMouseMove={handleTileMouseMove}>
              <div className="ud-bento-visual">
                <div className="ud-micro-row">
                  <span>order-api (target_container)</span>
                  <span className="ud-micro-pill is-blue">v2.3.1 → v2.4.0</span>
                </div>
                <div className="ud-micro-row">
                  <span>
                    <LockOutlined style={{ marginRight: 6, opacity: 0.6 }} />
                    envoy-proxy (sidecar)
                  </span>
                  <span className="ud-micro-pill is-green">v1.29.2 · 已锁定保护</span>
                </div>
                <div className="ud-micro-row">
                  <span>configs/application.yaml</span>
                  <span className="ud-micro-pill">configMapGenerator hash</span>
                </div>
              </div>
              <div>
                <h3 className="ud-bento-title">原生 Kustomize 隔离与容器级精准更新</h3>
                <p className="ud-bento-desc">
                  通过 Strategic Merge Patch 精准锚定主容器镜像，禁用危险的顶层 images 转换器；配合 configMapGenerator 自动滚动挂载配置文件。
                </p>
              </div>
            </div>

            {/* Tile 2: Span 5 */}
            <div className="ud-bento-tile span-5 no-right" onMouseMove={handleTileMouseMove}>
              <div className="ud-bento-visual">
                <div className="ud-micro-row">
                  <span>application_secrets</span>
                  <span className="ud-micro-pill is-blue">AES-256-GCM</span>
                </div>
                <div className="ud-micro-row">
                  <span>K8s RBAC · get/list</span>
                  <span className="ud-micro-pill">DENY（零读权限）</span>
                </div>
                <div className="ud-micro-row">
                  <span>K8s RBAC · patch (SSA)</span>
                  <span className="ud-micro-pill is-green">ALLOW · Force:false</span>
                </div>
              </div>
              <div>
                <h3 className="ud-bento-title">零读权限 SSA 加密 Secret 通道</h3>
                <p className="ud-bento-desc">
                  业务口令严禁进入 Git，前端只写不回显；平台 SA 对目标集群 Secret 仅写不读，从权限根部杜绝越权拖库。
                </p>
              </div>
            </div>

            {/* Tile 3: Span 5 */}
            <div className="ud-bento-tile span-5" onMouseMove={handleTileMouseMove}>
              <div className="ud-bento-visual">
                <div className="ud-micro-row">
                  <span>Phase 0 · Parallel Build</span>
                  <span className="ud-micro-pill is-green">失败即熔断</span>
                </div>
                <div className="ud-micro-row">
                  <span>Wave 1 → Wave 2 → Wave 3</span>
                  <span className="ud-micro-pill is-blue">自动推进 / 暂停</span>
                </div>
                <div className="ud-micro-row">
                  <span>Reverse Rollback</span>
                  <span className="ud-micro-pill">逆序一键回滚</span>
                </div>
              </div>
              <div>
                <h3 className="ud-bento-title">组合发版单：先构建再按波次发</h3>
                <p className="ud-bento-desc">
                  同单混排「已有镜像」与「源码现构建」微服务；构建阶段自动屏蔽部署节点，全部产出后按依赖波次有序发版。
                </p>
              </div>
            </div>

            {/* Tile 4: Span 7 */}
            <div className="ud-bento-tile span-7 no-right" onMouseMove={handleTileMouseMove}>
              <div className="ud-bento-visual">
                <div style={{ display: 'flex', justifyContent: 'space-between', fontSize: 12, color: 'var(--p-ink-muted)' }}>
                  <span>非生产环境 FinOps 定时休眠策略（21:00 缩至 0 · 08:30 唤醒）</span>
                  <span style={{ color: 'var(--p-emerald)', fontWeight: 600 }}>-62% 闲置算力</span>
                </div>
                <div className="ud-finops-bars" aria-hidden="true">
                  {FINOPS_HEIGHTS.map((h, i) => (
                    <span
                      key={i}
                      className={`ud-finops-bar${h <= 20 ? ' is-sleep' : ''}`}
                      style={{ height: `${h}%` }}
                    />
                  ))}
                </div>
              </div>
              <div>
                <h3 className="ud-bento-title">FinOps 自动休眠与上线 5 分钟观察窗</h3>
                <p className="ud-bento-desc">
                  测试/开发环境按 Cron 自动缩容至 0 并记住原始副本数，一键唤醒原样恢复；发版后持续巡检 5 分钟即时捕获 OOM 与崩溃重启。
                </p>
              </div>
            </div>

            {/* Tile 5: Span 6 */}
            <div className="ud-bento-tile span-6 no-bottom" onMouseMove={handleTileMouseMove}>
              <div className="ud-bento-visual">
                <div className="ud-micro-row">
                  <span>Prod K8s Cluster</span>
                  <span className="ud-micro-pill is-green">0 特权构建 Pod</span>
                </div>
                <div className="ud-micro-row">
                  <span>Shared buildkitd Pool</span>
                  <span className="ud-micro-pill is-blue">50Gi PVC · 88% 缓存命中</span>
                </div>
              </div>
              <div>
                <h3 className="ud-bento-title">跨环境借用非特权常驻 BuildKit 池</h3>
                <p className="ud-bento-desc">
                  生产发布自动借用研发构建集群常驻 buildkitd 守护池，构建 Job 降为完全非特权容器，构建速度翻倍且隔离安全面。
                </p>
              </div>
            </div>

            {/* Tile 6: Span 6 */}
            <div className="ud-bento-tile span-6 no-right no-bottom" onMouseMove={handleTileMouseMove}>
              <div className="ud-bento-visual">
                <div className="ud-micro-row">
                  <span>Kubernetes Multi-Cluster</span>
                  <span className="ud-micro-pill is-blue">ArgoCD GitOps</span>
                </div>
                <div className="ud-micro-row">
                  <span>Linux Docker Host Pool</span>
                  <span className="ud-micro-pill">SSH 受控滚动替换</span>
                </div>
              </div>
              <div>
                <h3 className="ud-bento-title">云原生 + 传统主机统一交付平面</h3>
                <p className="ud-bento-desc">
                  无论是多集群 K8s 工作负载还是独立 Linux Docker 主机，均共享同一套应用目录、DAG 构建、审批流与完整审计日志。
                </p>
              </div>
            </div>
          </div>
        </section>

        {/* ==================== 4. Interactive krusty Security Studio ==================== */}
        <section id="guardrail-lab" className="ud-band ud-band-pad">
          <span className="ud-crosshair is-bl" aria-hidden="true" />
          <span className="ud-crosshair is-br" aria-hidden="true" />

          <div
            style={{
              display: 'flex',
              alignItems: 'flex-end',
              justifyContent: 'space-between',
              gap: 20,
              flexWrap: 'wrap',
            }}
          >
            <div>
              <div className="ud-sec-eyebrow">KRUSTY GUARDRAIL STUDIO</div>
              <h2 className="ud-sec-h2">写入 GitLab 前的毫秒级安全拦截</h2>
              <p className="ud-sec-lead">
                点击切换 3 种线上高频真实场景，直观感受平台如何在代码落库前守住生产底线。
              </p>
            </div>

            <div className="ud-seg-tabs" role="tablist" aria-label="安全门禁场景切换">
              {(Object.keys(GUARDRAIL_CASES) as GuardrailKey[]).map((key) => (
                <button
                  key={key}
                  type="button"
                  role="tab"
                  aria-selected={guardKey === key}
                  className={`ud-seg-tab${guardKey === key ? ' is-active' : ''}`}
                  onClick={() => setGuardKey(key)}
                >
                  {GUARDRAIL_CASES[key].label}
                </button>
              ))}
            </div>
          </div>

          <div className="ud-verdict-banner">
            <span className={`ud-verdict-pill is-${currentGuard.statusKind}`}>
              {currentGuard.statusText}
            </span>
            <span style={{ color: 'var(--p-ink-secondary)' }}>{currentGuard.summary}</span>
          </div>

          <div className="ud-studio-grid">
            <CodeBlock
              showLineNumbers
              lang={currentGuard.leftLang}
              title={currentGuard.leftTitle}
              code={currentGuard.leftCode}
            />
            <CodeBlock
              showLineNumbers
              lang={currentGuard.rightLang}
              title={currentGuard.rightTitle}
              code={currentGuard.rightCode}
            />
          </div>
        </section>

        {/* ==================== 5. Dot-Grid System Architecture Canvas ==================== */}
        <section id="architecture" className="ud-band ud-band-pad">
          <span className="ud-crosshair is-bl" aria-hidden="true" />
          <span className="ud-crosshair is-br" aria-hidden="true" />

          <div
            style={{
              display: 'flex',
              alignItems: 'flex-end',
              justifyContent: 'space-between',
              gap: 20,
              flexWrap: 'wrap',
            }}
          >
            <div>
              <div className="ud-sec-eyebrow">SYSTEM TOPOLOGY</div>
              <h2 className="ud-sec-h2">全链路透明、可追溯的系统架构</h2>
              <p className="ud-sec-lead">{currentArch.caption}</p>
            </div>

            <div className="ud-seg-tabs" role="tablist" aria-label="架构视图切换">
              {(Object.keys(ARCH_MODES) as ArchModeKey[]).map((key) => (
                <button
                  key={key}
                  type="button"
                  role="tab"
                  aria-selected={archMode === key}
                  className={`ud-seg-tab${archMode === key ? ' is-active' : ''}`}
                  onClick={() => setArchMode(key)}
                >
                  {ARCH_MODES[key].label}
                </button>
              ))}
            </div>
          </div>

          <div className="ud-arch-canvas">
            <div className="ud-arch-flow">
              {currentArch.nodes.map((node, idx) => (
                <div key={node.title} style={{ display: 'contents' }}>
                  <div
                    className={`ud-arch-node${node.variant === 'core' ? ' is-core' : node.variant === 'runtime' ? ' is-runtime' : ''}`}
                  >
                    <div className="ud-arch-kicker">{node.kicker}</div>
                    <div className="ud-arch-title">{node.title}</div>
                    <div className="ud-arch-items">
                      {node.items.map((it) => (
                        <div key={it} className="ud-arch-item">
                          {it}
                        </div>
                      ))}
                    </div>
                  </div>
                  {idx < currentArch.nodes.length - 1 && (
                    <div className="ud-arch-arrow" aria-hidden="true">
                      <svg width="34" height="16" viewBox="0 0 34 16" fill="none">
                        <line x1="1" y1="8" x2="27" y2="8" stroke="currentColor" strokeOpacity="0.32" strokeWidth="1.5" />
                        <line x1="1" y1="8" x2="27" y2="8" stroke="var(--p-accent)" strokeWidth="2" className="ud-arch-beam" />
                        <polyline points="23,4 28,8 23,12" stroke="var(--p-accent)" strokeWidth="1.6" fill="none" strokeLinecap="round" strokeLinejoin="round" />
                      </svg>
                    </div>
                  )}
                </div>
              ))}
            </div>
          </div>
        </section>

        {/* ==================== 5.5 Role-Based Value Switcher ==================== */}
        <section className="ud-band ud-band-pad">
          <span className="ud-crosshair is-bl" aria-hidden="true" />
          <span className="ud-crosshair is-br" aria-hidden="true" />

          <div
            style={{
              display: 'flex',
              alignItems: 'flex-end',
              justifyContent: 'space-between',
              gap: 20,
              flexWrap: 'wrap',
            }}
          >
            <div>
              <div className="ud-sec-eyebrow">BUILT FOR EVERY ROLE</div>
              <h2 className="ud-sec-h2">研发、运维与安全管理员，各得其所</h2>
              <p className="ud-sec-lead">
                控制台视图与权限按角色自适应收敛——既让研发丝滑自助，又让运维与安全团队高枕无忧。
              </p>
            </div>

            <div className="ud-seg-tabs" role="tablist" aria-label="角色视角切换">
              {(Object.keys(ROLE_VIEWS) as RoleViewKey[]).map((key) => (
                <button
                  key={key}
                  type="button"
                  role="tab"
                  aria-selected={roleView === key}
                  className={`ud-seg-tab${roleView === key ? ' is-active' : ''}`}
                  onClick={() => setRoleView(key)}
                >
                  {ROLE_VIEWS[key].label}
                </button>
              ))}
            </div>
          </div>

          <div className="ud-role-panel">
            <div className="ud-role-head">
              <div>
                <h3 className="ud-role-title">{currentRole.headline}</h3>
                <p className="ud-role-sub">{currentRole.summary}</p>
              </div>
              <Link to={currentRole.docTo} className="ud-btn-outline" style={{ height: 38, fontSize: 13 }}>
                {currentRole.docLabel}
                <ArrowRightOutlined style={{ fontSize: 11 }} />
              </Link>
            </div>

            <div className="ud-role-grid">
              {currentRole.points.map((pt, i) => (
                <div key={pt.title} className="ud-role-card">
                  <span className="ud-role-idx">0{i + 1}</span>
                  <div className="ud-role-ctitle">{pt.title}</div>
                  <div className="ud-role-cdesc">{pt.desc}</div>
                </div>
              ))}
            </div>
          </div>
        </section>

        {/* ==================== 6. Evolution Comparison ==================== */}
        <section className="ud-band ud-band-pad">
          <div className="ud-sec-eyebrow">WHY UNIDEPLOY V2.0</div>
          <h2 className="ud-sec-h2">告别脆弱的胶水脚本与黑盒模板</h2>
          <p className="ud-sec-lead">
            把过去靠人工口头约定和经验兜底的高危发布环节，沉淀为默认开启的系统级安全契约。
          </p>

          <div className="ud-cmp-table">
            <div className="ud-cmp-row is-head">
              <div className="ud-cmp-cell">关键维度</div>
              <div className="ud-cmp-cell">传统脚本 / 共享 Helm 方案</div>
              <div className="ud-cmp-cell">UniDeploy v2.0 工程实践</div>
            </div>
            {COMPARE_ROWS.map((row) => (
              <div key={row.dim} className="ud-cmp-row">
                <div className="ud-cmp-cell is-dim">{row.dim}</div>
                <div className="ud-cmp-cell is-old">{row.old}</div>
                <div className="ud-cmp-cell is-new">{row.now}</div>
              </div>
            ))}
          </div>
        </section>

        {/* ==================== 7. 3-Minute CLI Quickstart ==================== */}
        <section id="cli-deploy" className="ud-band ud-band-pad">
          <div className="ud-sec-eyebrow">QUICK DEPLOYMENT</div>
          <h2 className="ud-sec-h2">一套 CLI，覆盖单机、高可用 K8s 与纯内网离线</h2>
          <p className="ud-sec-lead" style={{ marginBottom: 24 }}>
            所有部署参数收敛于唯一主配置 <code>deploy/unideploy.yaml</code>，自动幂等迁移数据库并提供一键灾备恢复。
          </p>

          <CodeBlock tabs={CLI_TABS} showLineNumbers />
        </section>

        {/* ==================== 8. Minimalist FAQ Accordion ==================== */}
        <section className="ud-band ud-band-pad">
          <div className="ud-sec-eyebrow">FAQ</div>
          <h2 className="ud-sec-h2">架构与落地常见问题</h2>

          <div className="ud-faq-list">
            {HOME_FAQ_ITEMS.map((item) => {
              const isOpen = openFaq === item.key
              return (
                <div key={item.key} className={`ud-faq-item${isOpen ? ' is-open' : ''}`}>
                  <button
                    type="button"
                    className="ud-faq-trigger"
                    aria-expanded={isOpen}
                    onClick={() => setOpenFaq(isOpen ? '' : item.key)}
                  >
                    <span>{item.question}</span>
                    <span className="ud-faq-plus" aria-hidden="true">
                      +
                    </span>
                  </button>
                  {isOpen && (
                    <div className="ud-faq-body">
                      <div>{item.answer}</div>
                      <Link to={`/docs/${item.docSlug}`} className="ud-faq-link">
                        阅读详细章节 →
                      </Link>
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        </section>

        {/* ==================== 8.5 Illustrated Docs Showcase ==================== */}
        <section className="ud-band ud-band-pad">
          <div className="ud-sec-eyebrow">INTERACTIVE DOCUMENTATION</div>
          <h2 className="ud-sec-h2">边看动态图解，边按步骤落地</h2>
          <p className="ud-sec-lead">
            文档中心内置 7 套可交互架构图与页面操作演练动图，支持暂停定格、模拟失败熔断与 <code>⌘K</code> 全局参数直达。
          </p>

          <div className="ud-docspot-grid">
            {DOC_VISUAL_HIGHLIGHTS.map((item) => (
              <Link key={item.title} to={item.to} className="ud-docspot-card">
                <span className="ud-docspot-tag">{item.tag}</span>
                <div className="ud-docspot-title">
                  <span>{item.title}</span>
                  <ArrowRightOutlined style={{ fontSize: 12, color: 'var(--p-ink-muted)' }} />
                </div>
                <div className="ud-docspot-desc">{item.desc}</div>
              </Link>
            ))}
          </div>
        </section>

        {/* ==================== 9. Closing CTA ==================== */}
        <section className="ud-band ud-cta-band">
          <h2 className="ud-sec-h2" style={{ maxWidth: 680, margin: '0 auto' }}>
            准备好升级团队的云原生交付体验了吗？
          </h2>
          <p className="ud-sec-lead" style={{ margin: '14px auto 30px', textAlign: 'center' }}>
            登录控制台立即体验组合发版单、存量 0 重启纳管与实时排障工作台，或深入查阅 8 章节全量操作手册。
          </p>
          <div style={{ display: 'flex', justifyContent: 'center', gap: 12, flexWrap: 'wrap' }}>
            <button
              type="button"
              className="ud-btn-ink is-lg"
              onClick={() => navigate(user ? '/dashboard' : '/login')}
            >
              {user ? '进入控制台' : '立即登录控制台'}
              <ArrowRightOutlined style={{ fontSize: 12 }} />
            </button>
            <Link to="/docs" className="ud-btn-outline">
              浏览完整文档中心
            </Link>
          </div>
        </section>
      </main>

      {/* ==================== 10. Structured Multi-Column Footer ==================== */}
      <footer className="ud-footer">
        <div className="ud-footer-grid">
          <div>
            <div className="ud-brand" style={{ marginBottom: 10 }}>
              <span className="ud-portal-mark is-sm" aria-hidden="true">
                <svg width="14" height="14" viewBox="0 0 36 36" fill="none">
                  <path
                    d="M11 9v10.5a7 7 0 0 0 14 0V9h-3.8v10.5a3.2 3.2 0 0 1-6.4 0V9Z"
                    fill="currentColor"
                  />
                </svg>
              </span>
              <span className="ud-brand-name">UniDeploy</span>
              <span className="ud-brand-ver">{PORTAL_APP_VERSION}</span>
            </div>
            <p style={{ margin: 0, fontSize: 13, lineHeight: 1.65, color: 'var(--p-ink-muted)', maxWidth: 280 }}>
              原生 Kustomize GitOps 与多集群自服务交付平台。为生产级确定性发布与安全治理而构建。
            </p>
          </div>

          <div>
            <div className="ud-footer-col-title">核心能力</div>
            <div className="ud-footer-links">
              <Link to="/docs/quickstart">Kustomize 四层隔离</Link>
              <Link to="/docs/delivery">组合发版单与金丝雀</Link>
              <Link to="/docs/takeover">存量 0 重启批量纳管</Link>
              <Link to="/docs/config-secrets">零读权限加密 Secret</Link>
            </div>
          </div>

          <div>
            <div className="ud-footer-col-title">运维与集成</div>
            <div className="ud-footer-links">
              <Link to="/docs/pipelines">DAG 流水线与 BuildKit</Link>
              <Link to="/docs/deployment">一键部署与离线交付</Link>
              <Link to="/docs/troubleshooting">线上故障急救字典</Link>
              <Link to="/docs/troubleshooting#openapi-webhook">API Token & Webhook</Link>
            </div>
          </div>

          <div>
            <div className="ud-footer-col-title">平台入口</div>
            <div className="ud-footer-links">
              <Link to={user ? '/dashboard' : '/login'}>
                {user ? '控制台仪表盘' : '登录控制台'}
              </Link>
              <Link to="/applications">应用中心</Link>
              <Link to="/release-trains">组合发版单</Link>
              <Link to="/takeover">存量纳管工作台</Link>
            </div>
          </div>
        </div>

        <div className="ud-footer-bottom">
          <span>UniDeploy Cloud-Native Delivery Platform · {PORTAL_APP_VERSION}</span>
          <span>Native Kustomize · ArgoCD · DevSecOps DAG · Rootless BuildKit · Zero-Read SSA</span>
        </div>
      </footer>
    </div>
  )
}
