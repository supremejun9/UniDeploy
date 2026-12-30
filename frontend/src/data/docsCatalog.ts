export interface DocCodeBlock {
  title?: string
  lang: 'bash' | 'yaml' | 'json' | 'http'
  code: string
}

export interface DocCallout {
  tone: 'info' | 'warning' | 'success'
  title: string
  body: string
}

export interface DocSection {
  id: string
  title: string
  summary?: string
  paragraphs?: string[]
  bullets?: string[]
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
    title: '快速开始与平台总览',
    shortTitle: '快速开始',
    description: '理解 UniDeploy v2.0 原生 Kustomize GitOps 核心模型，5 分钟完成首次应用构建与零漂移发布。',
    readingMinutes: 4,
    keywords: ['快速开始', '概念', '架构', 'GitOps', 'Kustomize', '首次发布', '角色'],
    sections: [
      {
        id: 'core-model',
        title: '核心交付模型：把复杂留给平台',
        paragraphs: [
          'UniDeploy v2.0 全面废除黑盒 Helm 模板，围绕「应用 × 环境」建立统一的原生 Kustomize GitOps 控制面。所有变更沉淀为目标配置仓中可读、可审、可回滚的 envs/<env>/<app>/ 独立目录，并由内嵌的 krusty 纯内存渲染引擎在写入 GitLab 前完成毫秒级校验。',
          '无论团队交付的是 Kubernetes 微服务（Deployment / StatefulSet / CronJob）还是传统 Docker 主机服务，均可使用同一套可视化 DAG 流水线、审批门禁、制品晋升与审计体系。',
        ],
        bullets: [
          '4 层强隔离目录规范：envs/<env>/<app>/ 独立存放 kustomization.yaml 与工作负载清单，文件顶部携带环境身份横幅与显式 metadata.namespace。',
          '唯一绑定事实源：application_gitops_bindings 统一记录环境、命名空间、实际 workload_name、主容器 target_container 与同步策略。',
          '角色自适应视图：普通研发进入「工作台」聚焦自身应用发版与排障；运维/管理员自动拥有「仪表盘」「部署控制台」「存量纳管」「环境管理」等全局入口。',
        ],
        callout: {
          tone: 'info',
          title: '无需手写 Jenkinsfile 或复杂 ArgoCD YAML',
          body: '平台自动完成 GitLab 配置提交、krusty 语义校验（防 503 空转、禁明文 Secret 入 Git、防跨命名空间写入）、ArgoCD Application 编排与上线后 5 分钟稳定观察窗巡检。',
        },
      },
      {
        id: 'five-minute-flow',
        title: '5 分钟完成首次发版',
        bullets: [
          '第 1 步：在「系统设置」完成 GitLab 配置仓、镜像仓库凭证（Harbor / 华为云 SWR）与目标 K8s 集群/环境接入。',
          '第 2 步：在「应用管理」新建应用并关联源码仓，选择目标环境（支持无存量新建或 0 重启原地收编现网负载）。',
          '第 3 步：在应用详情「流水线」页套用内置模板（源码克隆 → BuildKit 构建 → ArgoCD 部署），或由管理员按环境批量下发标准模板。',
          '第 4 步：点击头部蓝色「发布」按钮，选择「从代码构建并发布」或「选择已有镜像版本」，实时追踪构建日志、K8s 滚动进度与 Pod 健康状态。',
        ],
        action: { label: '前往应用管理', to: '/applications' },
      },
    ],
  },
  {
    slug: 'onboarding',
    category: '入门与核心',
    title: '应用接入与多环境治理',
    shortTitle: '应用接入',
    description: '覆盖新建应用、多环境增量接入、异名工作负载 0 重启收编以及伴生 Service/Ingress 安全补录。',
    readingMinutes: 5,
    keywords: ['应用接入', '环境', '异名', '收编', 'Ingress', 'Service', '补录', '克隆'],
    sections: [
      {
        id: 'multi-env-bind',
        title: '多环境接入：全新初始化 vs 0 重启原地收编',
        paragraphs: [
          '在应用详情页环境胶囊栏点击「+ 接入环境」，平台会自动对目标集群执行前置探测（Preflight）：',
        ],
        bullets: [
          '场景 A（无存量全新初始化）：支持一键「从已有上游环境克隆基线配置」（如从 uat 克隆到 prod），自动重写目录、命名空间与 PullSecret；也支持空白模板初始化 HTTP/Worker 服务。',
          '场景 B（0 重启原地收编）：自动探测集群内未纳管 Deployment，同名负载强制置顶并带「同名精准匹配」徽章，同时支持按名称/命名空间搜索绑定异名负载（写入 workload_name）。',
          '多容器主容器锚定：若 Pod 包含 Sidecar，收编时显式选定 target_container，后续镜像更新与配额调整仅精确作用于目标主容器，绝不误改 Sidecar。',
        ],
      },
      {
        id: 'network-companions',
        title: '访问入口与伴生 Service / Ingress 安全补录',
        paragraphs: [
          '存量接管与原地收编默认仅纳管工作负载（Deployment），避免把网关团队维护的共享 Ingress 强行纳入 ArgoCD 造成注解漂移或误 Prune 断流。当 GitOps 目录不含 service.yaml / ingress.yaml 时，应用头部「访问入口」会自动从目标集群只读发现并标注「集群只读发现（未入 GitOps）」。',
          '如确需将独占 Service / Ingress 纳入平台 GitOps 审批流，可在「配置与密钥 → 部署清单 (YAML)」点击「从集群补录 Service / Ingress」：',
        ],
        bullets: [
          '自动剥离 ClusterIP、IPFamilies、Finalizers 与旧 ArgoCD 追踪注解，防止首同步漂移。',
          '内置共享网关硬拦截：若某 Ingress 同时指向多个不同后端服务，或已被其他 ArgoCD 应用托管，平台将禁止单应用接管并明确展示冲突原因。',
          '补录结果仅载入编辑器草稿并自动追加至 kustomization.yaml 的 resources 列表，需核对完整渲染 Diff 后走统一的提交/审批闭环。',
        ],
        callout: {
          tone: 'warning',
          title: 'Prune 断流防线',
          body: '若后续编辑部署清单时移除了 kustomization.yaml 中既有的 service.yaml 或 ingress.yaml 引用，确认弹窗会弹出红色高危 Prune 预警，提醒防范自动同步删除线上路由。',
        },
        action: { label: '进入应用列表', to: '/applications' },
      },
    ],
  },
  {
    slug: 'pipelines',
    category: '交付与编排',
    title: 'DAG 流水线编排与发布模板',
    shortTitle: 'DAG 流水线',
    description: '可视化编排 7 种标准节点、BuildKit 零特权构建池、Git 触发规则与模板按环境批量下发。',
    readingMinutes: 6,
    keywords: ['DAG', '流水线', 'BuildKit', '模板', '批量下发', 'Webhook', 'Monorepo', 'SSH'],
    sections: [
      {
        id: 'dag-nodes',
        title: '7 种内置 DAG 节点与变量透传',
        paragraphs: [
          'UniDeploy 内置无外部 Jenkins 依赖的原生 DAG 调度引擎（分布式租约 + 重启续跑 + 节点级超时与日志脱敏），支持上游节点产出（如 WORKSPACE_REF、GIT_COMMIT、IMAGE_REF）沿传递闭包自动注入下游节点变量：',
        ],
        bullets: [
          'git_clone：集群内拉取源码并打包上传对象存储，支持 GIT_REF / TAG / BRANCH 触发覆盖与浅克隆深度控制。',
          'shell：运行单元测试、代码扫描或自定义构建脚本，支持挂载上游工作区。',
          'buildkit：对接无特权 BuildKit Job 或常驻 buildkitd 守护池（50Gi 缓存 PVC），支持 Harbor/SWR 自适应远端层缓存、三档资源规格（small/medium/large）与平台托管 Dockerfile 模板。',
          'approval：流水线级人工审批门禁，支持指定审批人、超时收敛与 IM 通知。',
          'argocd_deploy：消费 IMAGE_REF 复用完整 DeploymentService 部署闭环，生产环境强制校验审批开关。',
          'ssh_deploy：直连或跳板 Job 发布至 Docker 主机资源池，自动临时登录私有镜像仓并执行 docker run / docker compose 滚动替换。',
          'notify：发布完成或异常时向企业微信、飞书、钉钉或自定义 Webhook 发送结构化卡片。',
        ],
      },
      {
        id: 'template-batch-apply',
        title: '发布模板库与按环境批量受控下发',
        paragraphs: [
          '运维可在「系统设置 → 流水线模板」维护企业级标准拓扑，并点击「批量下发」一键同步到指定环境下的多个应用：',
        ],
        bullets: [
          '环境类型强校验：K8s 模板仅匹配 K8s 环境，Docker 主机模板仅匹配主机环境，杜绝错配。',
          '快照复制机制：自动回填 ${APP_NAME} 与 ${ENV_NAME}，后续修改模板不会隐式破坏存量应用流水线。',
          '安全默认保护：默认仅覆盖「未配置」与「同源模板」应用，自动跳过已手工自定义或其他模板的应用；开启「智能保留私有参数」可完整保留各应用的 Dockerfile 路径、构建参数、凭据与主机配置。',
        ],
        codeBlocks: [
          {
            title: '典型 K8s 生产流水线拓扑（支持组合发版单自动跳过部署/审批节点）',
            lang: 'yaml',
            code: `# 源码克隆 -> 单元测试 -> BuildKit 构建 -> 人工审批 -> ArgoCD 部署 -> 群消息通知
git_clone(clone-1)
  -> shell(unit-test)
  -> buildkit(buildkit-1)       # 产出 IMAGE_REF
  -> approval(prod-approval)    # 组合发版单仅构建模式自动跳过
  -> argocd_deploy(deploy-prod) # 组合发版单仅构建模式自动跳过
  -> notify(im-notify)`,
          },
        ],
        action: { label: '管理流水线模板', to: '/settings?tab=pipeline-templates' },
      },
    ],
  },
  {
    slug: 'delivery',
    category: '交付与编排',
    title: '发版控制台、金丝雀与组合发版单',
    shortTitle: '发版与组合发版单',
    description: '掌握单应用发布、轻量 1-Pod 金丝雀验证、多服务「先构建再按波次发」以及双模式回滚。',
    readingMinutes: 6,
    keywords: ['发布', '金丝雀', '组合发版单', 'Release Train', '波次', '回滚', '观察窗', '晋升'],
    sections: [
      {
        id: 'release-trains',
        title: '组合发版单（Release Train）：先构建再按波次发',
        paragraphs: [
          '多服务联动升级时，可在「组合发版单」中按 Wave 1 / 2 / 3 编排发布依赖顺序，并支持在同一张发版单内自由混编「代码构建」与「已有镜像」：',
        ],
        bullets: [
          '先构建阶段（Wave 0）：点击启动后，平台先并行触发所有「代码构建」服务在目标环境的流水线，并自动注入 UNIDEPLOY_BUILD_ONLY=true 跳过流水线内自动部署与审批节点。',
          '构建失败零影响熔断：任一服务构建失败，发版单立即熔断为 failed 并取消其余在途构建，Wave 1 绝不启动，零半发布风险。',
          '自动回填与波次推进：全部构建完成后自动从 BuildKit 节点产出提取精确镜像 Tag，切换至 Wave 1 发起部署；开启「波次自动推进」后，每波成功自动推进至下一波，运行中可随时暂停或一键逆序联动回滚。',
        ],
        action: { label: '打开组合发版单', to: '/release-trains' },
      },
      {
        id: 'canary-and-rollback',
        title: '轻量 1-Pod 金丝雀、跨仓晋升与 5 分钟观察窗',
        bullets: [
          '1-Pod 金丝雀验证：发布 K8s Deployment 时勾选金丝雀，先拉起 1 个带金丝雀标签的隔离副本验证日志与接口，确认无误后一键全量转正，异常则一键清理终止。',
          '跨仓无特权晋升：支持从内网 Harbor 经 crane 纯内存流式同步镜像至华为云 SWR（强校验 sha256 Digest），并自动提示跨环境缺失的环境变量 Key。',
          '双模式回滚：支持「仅回滚镜像」与「整目录配置完整还原」，提交前展示 krusty 最终渲染态 Unified Diff。',
          '上线 5 分钟稳定观察窗：发布变绿后后台持续巡检 5 分钟，一旦捕获 CrashLoopBackOff、OOMKilled 或高频重启，立即推送高优 IM 告警卡片并附带失败一句话根因诊断。',
        ],
      },
    ],
  },
  {
    slug: 'takeover',
    category: '治理与安全',
    title: '存量业务 0 重启批量纳管',
    shortTitle: '存量纳管',
    description: '安全将存量 Kubernetes 集群中的 Deployment / StatefulSet / CronJob 无损接入 GitOps 托管。',
    readingMinutes: 5,
    keywords: ['存量纳管', '接管', '0 重启', 'HPA', '批量同步', '漂移回填'],
    sections: [
      {
        id: 'zero-restart-iron-law',
        title: '首同步零差异铁律与 HPA 兼容',
        paragraphs: [
          '存量纳管的最大痛点是「刚接管就把线上业务 Pod 全滚了一遍」。UniDeploy 在接管引擎层内置严格校验：',
        ],
        bullets: [
          '不注入 restartedAt、不篡改既有环境变量/资源配额/Pod 模板标签，生成清单后通过 VerifyZeroPodTemplateDiff 强制校验 spec.template 零实质差异。',
          'HPA 副本动态托管：自动探测绑定 HPA 的工作负载，省略静态 replicas 字段并向 ArgoCD 注入 /spec/replicas ignoreDifferences，永不与 HPA 抢副本数。',
          '跨页全选与受控批量同步：纳管任务详情页支持「全选待同步」与「一键同步全部」（后台 5 并发限流 + 审计留痕），若某应用在接管后已发生过配置变更，同步前会高亮滚动更新提醒。',
        ],
        action: { label: '进入存量纳管工作台', to: '/takeover' },
      },
      {
        id: 'drift-backfill',
        title: '漂移巡检与双层回填（Live → Git）',
        paragraphs: [
          '当有人通过 kubectl 紧急修改了集群线上配额或副本数导致 GitOps 与集群实态漂移时，可在应用详情页「期望配置 vs 集群实际」卡片查看逐字段对比，并按需选择「以 Git 为准同步覆盖」或「漂移一键回填」（双层协同回填 kustomization.yaml 与基线清单，同时完整保留既有 Service/Ingress 与配置文件）。',
        ],
      },
    ],
  },
  {
    slug: 'config-secrets',
    category: '治理与安全',
    title: '配置管理、加密 Secret 与安全治理',
    shortTitle: '配置与安全治理',
    description: '配置文件哈希滚动、零读权限 SSA 加密 Secret、生产审批 Diff、变更封网与 FinOps 定时休眠。',
    readingMinutes: 5,
    keywords: ['ConfigMap', 'Secret', 'SSA', '加密', '审批', '封网', '休眠', 'FinOps', 'RBAC'],
    sections: [
      {
        id: 'config-and-secret',
        title: '配置文件（ConfigMap）与加密密钥（Secret）',
        bullets: [
          '受管配置文件：在「配置与密钥 → 配置文件」维护 application.yaml / nginx.conf 等文件，平台通过 Kustomize configMapGenerator 自动生成内容哈希后缀，修改配置后自动触发 Pod 滚动更新。',
          '零读权限加密 Secret：业务密钥经 AES-256-GCM 加密落库（只写不回显、严禁写入 Git 仓库），通过目标集群零读权限 Server-Side Apply（FieldManager: unideploy-app-<id>）安全下发至集群 Secret 并挂载环境变量。',
          '多层安全门禁：krusty 引擎强制阻断明文 Kind: Secret 入 Git，并拦截跨 Namespace 资源写入与无效 Service.selector（防止上线后 503 空转）。',
        ],
        callout: {
          tone: 'success',
          title: '最小 RBAC 原则',
          body: '目标集群 ServiceAccount 对 secrets 与 configmaps 保持零 get/list/watch 读权限，仅授予 create/patch 写权限，平台侧无法反向窃取集群内已有业务密钥。',
        },
      },
      {
        id: 'governance-and-finops',
        title: '生产审批闭环、封网保护与非生产定时休眠',
        bullets: [
          '生产配置变更审批：在生产或开启审批的环境修改副本数、CPU/内存、环境变量、配置文件或 YAML 时，自动生成含 krusty 渲染态 Diff 与乐观锁的 pending_approval 审批单，批准瞬间才写入 GitLab。',
          '大促/发版窗口封网：环境管理支持一键开启「变更封网（is_frozen）」，阻断常规发布与配置写入（管理员可在紧急止血时二次确认强行放行）。',
          'FinOps 定时自动休眠/唤醒：非生产环境支持一键休眠（Scale to 0 并记忆原副本数）与按 Cron 定时下班休眠、上班唤醒，显著降低测试集群算力开销。',
        ],
        action: { label: '查看环境治理设置', to: '/environments' },
      },
    ],
  },
  {
    slug: 'deployment',
    category: '运维与集成',
    title: '一键部署、离线交付与灾备升级',
    shortTitle: '部署与运维',
    description: '使用 unideployctl.sh 在单机 Docker Compose 或高可用 K8s 集群中完成一键安装、离线交付与备份恢复。',
    readingMinutes: 5,
    keywords: ['部署', '安装', 'unideployctl', '离线', 'Docker Compose', 'K8s', '备份', '升级'],
    sections: [
      {
        id: 'unideployctl-cli',
        title: '唯一配置驱动的 unideployctl.sh 一键运维',
        paragraphs: [
          '平台提供统一部署主配置 deploy/unideploy.yaml 与交互式 CLI deploy/unideployctl.sh，原生支持 Docker Compose 与 K8s 双形态，PostgreSQL / Redis / S3 / 监控四大基础设施均支持内外置可插拔。',
        ],
        codeBlocks: [
          {
            title: '单机 Docker Compose 一键预检、安装与状态巡检',
            lang: 'bash',
            code: `# 1. 宿主机端口、磁盘、依赖与配置预检
./deploy/unideployctl.sh preflight

# 2. 一键渲染配置并拉起全套服务（自动执行 SQL 迁移）
./deploy/unideployctl.sh install

# 3. 查看健康状态与日志
./deploy/unideployctl.sh status
./deploy/unideployctl.sh logs backend`,
          },
          {
            title: '纯内网离线交付、安全升级与数据库备份恢复',
            lang: 'bash',
            code: `# 在联网机导出全量离线镜像包与部署包
./deploy/unideployctl.sh offline-bundle --output unideploy-offline.tar.gz

# 在纯内网环境导入镜像（自动适配 docker / nerdctl / ctr）
./deploy/unideployctl.sh offline-bundle --load unideploy-offline.tar.gz

# 版本升级前打基线备份，支持一键安全回滚与恢复
./deploy/unideployctl.sh backup
./deploy/unideployctl.sh upgrade --build`,
          },
        ],
      },
      {
        id: 'buildkitd-pool',
        title: '可选常驻 BuildKit 守护池部署',
        paragraphs: [
          '高频构建场景下，可在构建集群部署常驻 StatefulSet/buildkitd 池（默认挂载 50Gi 本地缓存 PVC），业务构建 Job Pod 将降级为完全非特权容器，构建提速 3~5 倍且零特权安全暴露：',
        ],
        codeBlocks: [
          {
            title: '一键安装常驻 buildkitd 构建池',
            lang: 'bash',
            code: `./deploy/unideployctl.sh install-buildkitd --storage-class standard --size 50Gi`,
          },
        ],
      },
    ],
  },
  {
    slug: 'troubleshooting',
    category: '运维与集成',
    title: '排障指南、OpenAPI 与 Webhook 集成',
    shortTitle: '排障与集成',
    description: 'Pod 排障四件套、高频报错速查、个人 API Token 与出站 Webhook HMAC 验签规范。',
    readingMinutes: 4,
    keywords: ['排障', 'Pod', '日志', 'Web Shell', '409', 'API Token', 'Webhook', 'HMAC'],
    sections: [
      {
        id: 'pod-diagnostics',
        title: 'Pod 排障四件套与常见异常速查',
        bullets: [
          '只读日志 & 上次崩溃日志（--previous）：生产环境解绑高危 exec 开关，具备 pods:logs 权限即可随时查看容器实时日志、InitContainer 日志与崩溃前日志。',
          'Web Shell 与网络连通性测试：支持 Pod 内交互式终端与 TCP/HTTP/DNS 探测，受环境 allow_pod_exec 严格门禁与完整审计保护。',
          '409 乐观锁冲突：表示 GitLab 目标目录在您编辑期间已被他人更新，先复制草稿 → 点击「刷新最新基线」→ 合并提交即可。',
          'ImagePullBackOff 排查：核对目标环境的镜像仓库凭证与「集群 PullSecret 一键重推」状态，确认对应 Tag 已存在于目标环境仓库。',
        ],
      },
      {
        id: 'api-and-webhook',
        title: '个人 API Token 与出站 Webhook 验签',
        paragraphs: [
          '点击右上角用户菜单中的「API Token」即可签发带过期时间与作用域的个人访问令牌，用于在 CI 脚本或内部工具中调用 UniDeploy OpenAPI；在「系统设置 → 通知与 Webhook」可配置发布/审批/告警事件出站 Webhook（携带 X-UniDeploy-Signature HMAC-SHA256 签名头）。',
        ],
        codeBlocks: [
          {
            title: '使用 API Token 查询应用列表或触发组合发版单',
            lang: 'bash',
            code: `curl -fsS -H "Authorization: Bearer ud_pat_xxxxxxxxxxxx" \\
  https://<your-unideploy-host>/api/v1/applications`,
          },
        ],
        action: { label: '前往系统设置', to: '/settings?tab=notifications' },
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
      '这是为了最小化爆炸半径的刻意设计：存量接管默认仅纳管工作负载，避免把共享网关 Ingress 纳入 ArgoCD 引发冲突或误 Prune 断流；头部「访问入口」通过集群只读发现实时展示地址。若确需托管独占 Service / Ingress，可在「配置与密钥 → 部署清单 (YAML)」一键安全补录。',
    docSlug: 'onboarding',
  },
  {
    key: 'release-train-build',
    question: '组合发版单（Release Train）支持从代码先构建再按波次发布吗？',
    answer:
      '支持。创建组合发版单时可按服务切换「代码构建」或「已有镜像」混编。启动后平台会先并行构建所有「代码构建」服务（自动跳过流水线内的部署与审批节点），任一构建失败直接熔断绝不触碰集群；全部构建成功后自动提取产物 Tag 并严格按 Wave 1 → 2 → … 顺序发布。',
    docSlug: 'delivery',
  },
  {
    key: 'secret-security',
    question: '业务密钥（Secret）会明文写入 GitLab 仓库吗？',
    answer:
      '绝不会。平台 krusty 渲染门禁硬性拦截明文 Kind: Secret 入 Git。所有业务 Secret 在「配置与密钥 → 加密密钥」中经 AES-256-GCM 加密落库、只写不回显，通过目标集群零读权限 Server-Side Apply 直接安全下发至集群。',
    docSlug: 'config-secrets',
  },
  {
    key: 'offline-deploy',
    question: '支持纯内网无公网环境部署 UniDeploy 平台本身吗？',
    answer:
      '完全支持。通过 deploy/unideployctl.sh offline-bundle 可在联网环境打包全量离线镜像与部署包，内网一键导入（兼容 docker / nerdctl / ctr），同时支持单机 Docker Compose 与高可用 K8s 两种运行形态。',
    docSlug: 'deployment',
  },
]

export const RELEASE_HIGHLIGHTS = [
  {
    version: 'v2.0',
    tag: '架构大版本',
    title: '原生 Kustomize GitOps 全面落地',
    items: [
      '废除共享 Helm 黑盒模板，收敛为 envs/<env>/<app>/ 四层隔离与内嵌 krusty 毫秒级试渲染门禁',
      '组合发版单支持「先构建再按波次发」、自动熔断、波次自动推进与逆序联动回滚',
      '新增零读权限 SSA 加密业务 Secret、生产配置变更审批 Diff、1-Pod 金丝雀与 5 分钟稳定观察窗',
      '新增存量跨页批量同步、伴生 Service/Ingress 共享网关拦截补录与发布模板按环境受控批量下发',
    ],
  },
] as const
