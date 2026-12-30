import { type MouseEvent as ReactMouseEvent, useEffect, useRef, useState } from 'react'
import { Link, useLocation, useNavigate } from 'react-router-dom'
import {
  ApiOutlined,
  ArrowRightOutlined,
  AuditOutlined,
  BookOutlined,
  BranchesOutlined,
  CheckCircleFilled,
  CheckCircleOutlined,
  CloseCircleFilled,
  CloudServerOutlined,
  CodeOutlined,
  CopyOutlined,
  DashboardOutlined,
  DeploymentUnitOutlined,
  ExperimentOutlined,
  LockOutlined,
  LoginOutlined,
  MonitorOutlined,
  PauseCircleOutlined,
  PlayCircleOutlined,
  RocketOutlined,
  SafetyCertificateOutlined,
  SyncOutlined,
  TeamOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'
import { Button, Collapse, Segmented, Space, Tag, Typography, message } from 'antd'
import PortalNavbar from '../components/portal/PortalNavbar'
import {
  DOC_CHAPTERS,
  HOME_FAQ_ITEMS,
  PORTAL_APP_VERSION,
  RELEASE_HIGHLIGHTS,
} from '../data/docsCatalog'
import { useAuthStore } from '../stores/authStore'
import { fontMono } from '../theme/tokens'
import '../theme/portal.css'

type SandboxStageKey = 'build' | 'gate' | 'wave' | 'drift'
type ArchFlowKey = 'gitops' | 'train' | 'takeover' | 'host'
type CliModeKey = 'compose' | 'k8s' | 'offline'
type GuardrailLabKey = 'patch' | 'block' | 'diff'

const STAGE_ORDER: SandboxStageKey[] = ['build', 'gate', 'wave', 'drift']

const SANDBOX_STAGES: Record<
  SandboxStageKey,
  {
    num: string
    short: string
    tab: string
    badge: string
    badgeColor: string
    title: string
    subtitle: string
    code: string
    footer: string
  }
> = {
  build: {
    num: 'STAGE 01',
    short: '代码构建',
    tab: '01 代码构建',
    badge: 'BuildKit 零特权池',
    badgeColor: 'cyan',
    title: '源码克隆 → 单元测试 → 常驻 BuildKit 缓存构建',
    subtitle: '生产集群 0 特权构建 Pod，Harbor/SWR 自适应远端层缓存，自动产出不可变 Digest。',
    code: `$ dag-engine run --pipeline order-api-uat --ref release/2.0
[clone-1]    ✓ git clone --depth 1 release/2.0 (commit 9f4c2a1)
[unit-test]  ✓ go test ./... passed in 14.2s (coverage 84.6%)
[buildkit-1] ✓ cache hit 88% (50Gi PVC) · pushed harbor/uat/order-api:train-1230
             → IMAGE_REF=zh-harbor.dev/uat/order-api:train-1230@sha256:6b8e...`,
    footer: '支持 small / medium / large 三档规格与构建模板历史快照钉住',
  },
  gate: {
    num: 'STAGE 02',
    short: '门禁审批',
    tab: '02 门禁审批',
    badge: 'krusty 1.8ms 门禁',
    badgeColor: 'geekblue',
    title: '毫秒级 Kustomize 内存试渲染 + 生产变更审批 Diff',
    subtitle: '写入 GitLab 前硬拦截语法错误、503 空转 Selector、明文 Secret 与跨命名空间越权。',
    code: `$ krusty-gate validate envs/prod/order-api/
[contract]   ✓ 4-layer isolation · namespace=prod-core · 0 top-level images
[lint]       ✓ Service.selector matched · 0 plaintext Kind:Secret (1.8ms)
[manifest]   ✓ HEAD registry manifest verified before Git write
[approval]   ● pending_approval #dep-8f3c (base_commit_sha optimistic lock)`,
    footer: '审批通过瞬间原子提交 GitLab，批准前零配置落库',
  },
  wave: {
    num: 'STAGE 03',
    short: '波次发布',
    tab: '03 波次发布',
    badge: 'Release Train',
    badgeColor: 'blue',
    title: '多服务「先构建再按波次发」+ 1-Pod 金丝雀验证',
    subtitle: '先并行构建并自动跳过流水线内自动部署节点，全绿后按 Wave 1 → 2 → 3 有序推进。',
    code: `$ release-train start "2026-12 支付链路升级" --auto-advance
[Phase 0]    ✓ Parallel Build (3/3 built · UNIDEPLOY_BUILD_ONLY=true)
[Wave 1]     ✓ order-core (train-1230) · 2/2 Ready · 5m watch green
[Wave 2]     ● api-gateway (train-1230) · 1-Pod Canary verifying...
[Rollback]   ✓ Reverse-wave baseline pinned (previous_deployment_id)`,
    footer: '任一服务构建失败直接熔断，Wave 1 永不启动，零半发布风险',
  },
  drift: {
    num: 'STAGE 04',
    short: '漂移自愈',
    tab: '04 漂移自愈',
    badge: 'Live ↔ Git 闭环',
    badgeColor: 'green',
    title: '5 分钟稳定观察窗、HPA 副本免管与双向漂移回填',
    subtitle: '发版变绿后持续巡检 OOM / CrashLoop，紧急 kubectl 变更可一键双层回填 Git。',
    code: `$ gitops-reconciler watch --env prod --app order-core --window 5m
[workload]   ✓ Deployment/order-core · 4/4 Ready · Synced & Healthy
[hpa-guard]  ✓ /spec/replicas ignored (HPA min=2 max=8 active)
[watch-5m]   ✓ 0 restarts · 0 OOMKilled · CPU 142m / Mem 612Mi
[audit]      ✓ Archive Git tag release-prod-20261230 pushed`,
    footer: '生产只读 Pod 日志（含 --previous）独立放行，高危 Web Shell 按环境门禁保护',
  },
}

const MARQUEE_ITEMS = [
  'Kubernetes Multi-Cluster',
  'Native Kustomize (krusty)',
  'ArgoCD Declarative GitOps',
  'Rootless BuildKit Pool (50Gi PVC)',
  'Release Train Wave Orchestration',
  '0-Restart Workload Takeover',
  'Harbor & HuaweiCloud SWR (crane)',
  'AES-256-GCM Zero-Read SSA Secret',
  '1-Pod Lightweight Canary',
  '5-Minute Post-Deploy Watchdog',
  'Docker Host SSH Resource Pool',
  'FinOps Scheduled Auto-Sleep',
] as const

const GUARDRAIL_LAB_CASES: Record<
  GuardrailLabKey,
  {
    label: string
    inputTitle: string
    inputCode: string
    verdictTag: string
    verdictColor: string
    outputTitle: string
    outputCode: string
  }
> = {
  patch: {
    label: '容器级精准改镜像（保护 Sidecar）',
    inputTitle: 'envs/prod/order-api/kustomization.yaml',
    inputCode: `apiVersion: kustomize.config.k8s.io/v1beta1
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
              - name: order-api   # 仅锚定 target_container
                image: harbor.corp/prod/order-api:v2.4.0`,
    verdictTag: 'PASS · 1.6ms 通过渲染校验',
    verdictColor: 'success',
    outputTitle: 'krusty 纯内存合并输出（Sidecar 容器 100% 原样保留）',
    outputCode: `[Contract]  ✓ 未检测到违规顶层 images: / namespace:
[Container] ✓ 主容器 order-api -> harbor.corp/prod/order-api:v2.4.0
[Sidecar]   ✓ 伴生容器 envoy-proxy -> envoy:v1.29.2 (未被误改)
[Selector]  ✓ Service/order-api selector (app=order-api) 命中 Pod 模板`,
  },
  block: {
    label: '秒级拦截明文 Secret 与 503 空转',
    inputTitle: '违规提交模拟（含明文 Secret 与错误 Selector）',
    inputCode: `apiVersion: v1
kind: Secret
metadata:
  name: db-plain-secret
stringData:
  DB_PASSWORD: "PlaintextPassword123!"   # 触犯平台红线
---
apiVersion: v1
kind: Service
metadata:
  name: order-api
spec:
  selector:
    app: typo-wrong-name                 # 与 Pod 标签失配`,
    verdictTag: 'BLOCKED · 0.8ms 写入前硬拦截',
    verdictColor: 'error',
    outputTitle: 'krusty + K8s 语义门禁拦截报告（零 GitLab 污染）',
    outputCode: `[ Security Block ] 禁止将明文 Kind: Secret 提交至 Git 仓库！
  → 请改用「配置与密钥 -> 加密密钥 (Secret)」经零读权限 SSA 安全下发。

[ Traffic Block ]  Service "order-api" 的 spec.selector (app=typo-wrong-name)
  → 无法匹配目录内任何工作负载 Pod 标签，上线将导致 503 流量空转，已拒绝提交！`,
  },
  diff: {
    label: '生产配置变更审批 Unified Diff',
    inputTitle: '生产环境「运行配置抽屉」扩容 + 调配额提交',
    inputCode: `# 操作人: dev-zhang · 目标: envs/prod/order-api
# base_commit_sha: 2dc2afd8 (乐观锁已锁定，批准前不改写 GitLab)
change_type: config
status: pending_approval`,
    verdictTag: 'PENDING APPROVAL · 乐观锁保护中',
    verdictColor: 'warning',
    outputTitle: '审批中心展示的 krusty 最终渲染态 Unified Diff',
    outputCode: `--- a/envs/prod/order-api/rendered.yaml (commit 2dc2afd8)
+++ b/envs/prod/order-api/rendered.yaml (pending #dep-91a4)
@@ -14,7 +14,7 @@
 spec:
-  replicas: 2
+  replicas: 4
   template:
     spec:
       containers:
         - name: order-api
           resources:
             limits:
-              memory: 2Gi
+              memory: 4Gi`,
  },
}

const COMPARE_ROWS = [
  {
    bad: '存量接入靠手工重写 Chart，首同步触发全量 Pod 重启与线上抖动',
    good: '首同步零差异铁律 + HPA 动态免管，扫描 188+ 存量负载 100% 零重启纳管',
  },
  {
    bad: '共享公共 Helm 模板牵一发而动全身，多环境 Values 极易串改误伤生产',
    good: '原生 Kustomize envs/<env>/<app>/ 四层物理隔离 + krusty 毫秒级语义门禁',
  },
  {
    bad: '多服务发版靠人工盯屏点构建、按文档顺序手发，漏发或顺序错乱难回滚',
    good: '组合发版单支持「先构建再按波次发」，构建失败零影响熔断，一键逆序联动回滚',
  },
  {
    bad: '业务密码混在 Git 仓库或给平台集群级 Secret 通读权限，存在拖库风险',
    good: 'AES-256-GCM 落库 + 目标集群零读权限 SSA 直推，9 张含密表一键原子轮换',
  },
  {
    bad: '生产集群跑 Docker-in-Docker 特权构建 Pod，容器逃逸风险高且缓存慢',
    good: '跨环境借用常驻 buildkitd 构建池（50Gi PVC），构建 Pod 完全非特权，生产 0 构建负载',
  },
] as const

const CLI_SNIPPETS: Record<CliModeKey, { label: string; title: string; code: string }> = {
  compose: {
    label: '单机 Docker Compose',
    title: 'deploy/unideployctl.sh · 3 分钟完成单机全栈部署',
    code: `# 1. 预检宿主机端口冲突、磁盘、Docker 与 unideploy.yaml 密钥强度
./deploy/unideployctl.sh preflight

# 2. 一键拉起控制面、PostgreSQL、Redis、MinIO 与 Prometheus/Grafana
./deploy/unideployctl.sh install

# 3. 巡检健康状态并打首份一致性数据库备份
./deploy/unideployctl.sh status && ./deploy/unideployctl.sh backup`,
  },
  k8s: {
    label: '高可用 K8s 集群',
    title: 'deploy/unideploy.yaml (mode: k8s) · 多副本 Leader 选举高可用',
    code: `# 1. 切换 mode: k8s 并预览 Kustomize 清单（支持内外置 PG/Redis/S3 可插拔）
./deploy/unideployctl.sh install --render-only

# 2. 部署控制面多副本与常驻无特权 BuildKit 守护池（50Gi 本地缓存 PVC）
./deploy/unideployctl.sh install
./deploy/unideployctl.sh install-buildkitd --storage-class standard --size 50Gi`,
  },
  offline: {
    label: '纯内网离线交付',
    title: 'Air-gapped 全离线镜像包导出与一键自适应导入',
    code: `# 联网环境：打包全套业务与基础设施镜像（含 rclone / buildkit / alpine）
./deploy/unideployctl.sh offline-bundle --output unideploy-v2-offline.tar.gz

# 纯内网环境：自动适配 docker / nerdctl -n k8s.io / ctr -n k8s.io 导入并安装
./deploy/unideployctl.sh offline-bundle --load unideploy-v2-offline.tar.gz
./deploy/unideployctl.sh install`,
  },
}

function ArchitectureDiagram({ flow }: { flow: ArchFlowKey }) {
  const isTrain = flow === 'train'
  const isTakeover = flow === 'takeover'
  const isHost = flow === 'host'

  return (
    <div className="ud-arch-svg-wrap">
      <svg
        viewBox="0 0 1080 286"
        width="100%"
        style={{ minWidth: 780, display: 'block' }}
        role="img"
        aria-label="UniDeploy 平台动态光纤架构全景图"
      >
        <defs>
          <linearGradient id="udFlowBlue" x1="0%" y1="0%" x2="100%" y2="0%">
            <stop offset="0%" stopColor="#2563eb" />
            <stop offset="100%" stopColor="#22d3ee" />
          </linearGradient>
          <linearGradient id="udFlowEmerald" x1="0%" y1="0%" x2="100%" y2="0%">
            <stop offset="0%" stopColor="#0ea5e9" />
            <stop offset="100%" stopColor="#34d399" />
          </linearGradient>
          <marker id="udArrow" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto">
            <path d="M0,1 L7,4 L0,7 z" fill="#38bdf8" />
          </marker>
        </defs>

        {/* Step 1: Source / Entry */}
        <rect x="18" y="64" width="184" height="156" rx="15" fill="#0d1b36" stroke="#3b82f6" strokeOpacity="0.6" />
        <text x="110" y="96" textAnchor="middle" fill="#7dd3fc" fontSize="11" fontWeight="700">
          {isTakeover ? 'LIVE CLUSTER SCAN' : isTrain ? 'RELEASE TRAIN' : 'TRIGGER & SOURCE'}
        </text>
        <text x="110" y="124" textAnchor="middle" fill="#ffffff" fontSize="15" fontWeight="800">
          {isTakeover ? '现网存量集群' : isTrain ? '多服务组合发版单' : 'GitLab / 控制台'}
        </text>
        <text x="110" y="150" textAnchor="middle" fill="#cbd5e1" fontSize="11.5">
          {isTakeover
            ? 'Deployment / STS / CronJob'
            : isTrain
              ? '代码构建 + 已有镜像混编'
              : '分支 / Tag / Monorepo 过滤'}
        </text>
        <text x="110" y="174" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          {isTakeover
            ? 'HPA 探测 · 共享网关安检'
            : isTrain
              ? 'Wave 0 并行构建 → Wave 1..N'
              : 'OpenAPI Token / Webhook'}
        </text>

        {/* Fiber Line 1 -> 2 (Base + Animated Pulse) */}
        <line x1="202" y1="142" x2="262" y2="142" stroke="rgba(56,189,248,0.25)" strokeWidth="2" />
        <line
          x1="202"
          y1="142"
          x2="262"
          y2="142"
          stroke="url(#udFlowBlue)"
          strokeWidth="2.5"
          className="ud-fiber-pulse"
          markerEnd="url(#udArrow)"
        />

        {/* Step 2: UniDeploy Control Plane */}
        <rect x="270" y="30" width="250" height="222" rx="18" fill="#102244" stroke="#38bdf8" strokeWidth="1.6" />
        <text x="395" y="60" textAnchor="middle" fill="#38bdf8" fontSize="11" fontWeight="800">
          UNIDEPLOY CONTROL PLANE
        </text>
        <text x="395" y="86" textAnchor="middle" fill="#ffffff" fontSize="16" fontWeight="800">
          统一交付控制面 ({PORTAL_APP_VERSION})
        </text>
        <rect x="290" y="102" width="210" height="34" rx="8" fill="#091326" stroke="#334155" />
        <text x="395" y="123" textAnchor="middle" fill="#e2e8f0" fontSize="12">
          {isHost
            ? '原生 DAG 租约引擎 · 崩溃续跑'
            : isTrain
              ? 'UNIDEPLOY_BUILD_ONLY 波次状态机'
              : 'krusty 内存试渲染 · 审批 Diff'}
        </text>
        <rect x="290" y="146" width="210" height="34" rx="8" fill="#091326" stroke="#334155" />
        <text x="395" y="167" textAnchor="middle" fill="#e2e8f0" fontSize="12">
          {isTakeover
            ? 'VerifyZeroPodTemplateDiff 门禁'
            : 'RBAC 项目组 · 封网 · 加密 Secret'}
        </text>
        <rect x="290" y="190" width="210" height="34" rx="8" fill="#091326" stroke="#334155" />
        <text x="395" y="211" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          PG 事务事件总线 · Redis 分支锁 · SSE
        </text>

        {/* Fiber Curves 2 -> 3 */}
        <path d="M520,104 C552,104 552,82 586,82" fill="none" stroke="rgba(56,189,248,0.22)" strokeWidth="2" />
        <path
          d="M520,104 C552,104 552,82 586,82"
          fill="none"
          stroke="url(#udFlowBlue)"
          strokeWidth="2.4"
          className="ud-fiber-pulse"
          markerEnd="url(#udArrow)"
        />
        <path d="M520,180 C552,180 552,200 586,200" fill="none" stroke="rgba(52,211,153,0.22)" strokeWidth="2" />
        <path
          d="M520,180 C552,180 552,200 586,200"
          fill="none"
          stroke="url(#udFlowEmerald)"
          strokeWidth="2.4"
          className="ud-fiber-pulse"
          markerEnd="url(#udArrow)"
        />

        {/* Step 3A: BuildKit / Registry / SSA */}
        <rect x="594" y="32" width="204" height="100" rx="14" fill="#0d1b36" stroke="#06b6d4" strokeOpacity="0.65" />
        <text x="696" y="60" textAnchor="middle" fill="#67e8f9" fontSize="11" fontWeight="700">
          {isTakeover ? 'ZERO-READ SSA CHANNEL' : 'ROOTLESS BUILD & REGISTRY'}
        </text>
        <text x="696" y="86" textAnchor="middle" fill="#ffffff" fontSize="14" fontWeight="700">
          {isTakeover ? '零读权限加密 Secret' : 'buildkitd 池 + Harbor/SWR'}
        </text>
        <text x="696" y="109" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          {isTakeover ? 'AES-256-GCM · 严禁入 Git' : 'crane 跨仓晋升 · Manifest 预检'}
        </text>

        {/* Step 3B: GitOps Repo or SSH Pool */}
        <rect x="594" y="150" width="204" height="100" rx="14" fill="#0d1b36" stroke="#38bdf8" strokeOpacity="0.65" />
        <text x="696" y="178" textAnchor="middle" fill="#93c5fd" fontSize="11" fontWeight="700">
          {isHost ? 'SSH TRANSPORT' : '4-LAYER GITOPS REPO'}
        </text>
        <text x="696" y="204" textAnchor="middle" fill="#ffffff" fontSize="14" fontWeight="700">
          {isHost ? 'SSH 部署主机资源池' : 'envs/<env>/<app>/'}
        </text>
        <text x="696" y="227" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          {isHost ? '临时登录镜像仓 · 容器滚动替换' : 'kustomization + deployment.yaml'}
        </text>

        {/* Fiber Curves 3 -> 4 */}
        <path d="M798,82 C828,82 830,122 856,122" fill="none" stroke="url(#udFlowBlue)" strokeWidth="2.4" className="ud-fiber-pulse" markerEnd="url(#udArrow)" />
        <path d="M798,200 C828,200 830,162 856,162" fill="none" stroke="url(#udFlowEmerald)" strokeWidth="2.4" className="ud-fiber-pulse" markerEnd="url(#udArrow)" />

        {/* Step 4: Target Runtime */}
        <rect x="864" y="50" width="198" height="182" rx="16" fill="#092230" stroke="#10b981" strokeWidth="1.5" />
        <text x="963" y="82" textAnchor="middle" fill="#6ee7b7" fontSize="11" fontWeight="800">
          {isHost ? 'DOCKER HOST RUNTIME' : 'ARGOCD & LIVE K8S'}
        </text>
        <text x="963" y="112" textAnchor="middle" fill="#ffffff" fontSize="15" fontWeight="800">
          {isHost ? 'Docker 主机集群' : '多套 K8s 生产/测试集群'}
        </text>
        <text x="963" y="140" textAnchor="middle" fill="#e2e8f0" fontSize="11.5">
          {isTrain
            ? 'Wave 1 → 2 → 3 自动推进/回滚'
            : isTakeover
              ? '跨页批量同步 · 首同步 0 重启'
              : isHost
                ? '容器实时日志与秒级替换'
                : '1-Pod 金丝雀 · 自动归档 Git Tag'}
        </text>
        <text x="963" y="165" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          5 分钟稳定观察窗 + IM 高优卡片
        </text>
        <text x="963" y="190" textAnchor="middle" fill="#6ee7b7" fontSize="11.5">
          Pod 排障四件套 · FinOps 定时休眠
        </text>
      </svg>
    </div>
  )
}

export default function HomePage() {
  const navigate = useNavigate()
  const location = useLocation()
  const user = useAuthStore((s) => s.user)
  const heroRef = useRef<HTMLElement | null>(null)
  const sandboxRef = useRef<HTMLDivElement | null>(null)

  const [stage, setStage] = useState<SandboxStageKey>('build')
  const [autoCycle, setAutoCycle] = useState<boolean>(true)
  const [sandboxHover, setSandboxHover] = useState<boolean>(false)
  const [archFlow, setArchFlow] = useState<ArchFlowKey>('gitops')
  const [cliMode, setCliMode] = useState<CliModeKey>('compose')
  const [labCase, setLabCase] = useState<GuardrailLabKey>('patch')

  useEffect(() => {
    document.title = 'UniDeploy — 统一云原生交付平台'
  }, [])

  // 四拍自动轮播演练（悬停或手动暂停时停止）
  useEffect(() => {
    if (!autoCycle || sandboxHover) return
    if (
      typeof window !== 'undefined' &&
      window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
    ) {
      return
    }
    const timer = window.setInterval(() => {
      setStage((cur) => {
        const idx = STAGE_ORDER.indexOf(cur)
        return STAGE_ORDER[(idx + 1) % STAGE_ORDER.length]
      })
    }, 4800)
    return () => window.clearInterval(timer)
  }, [autoCycle, sandboxHover, stage])

  useEffect(() => {
    if (!location.hash) return
    const targetId = location.hash.replace(/^#/, '')
    const el = document.getElementById(targetId)
    if (el && typeof el.scrollIntoView === 'function') {
      window.setTimeout(() => el.scrollIntoView({ behavior: 'smooth', block: 'start' }), 60)
    }
  }, [location.hash])

  const handleHeroMouseMove = (e: ReactMouseEvent<HTMLElement>) => {
    const el = heroRef.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    if (!rect.width || !rect.height) return
    el.style.setProperty('--hx', `${(e.clientX - rect.left).toFixed(1)}px`)
    el.style.setProperty('--hy', `${(e.clientY - rect.top).toFixed(1)}px`)
  }

  const handleSandboxMouseMove = (e: ReactMouseEvent<HTMLDivElement>) => {
    const card = sandboxRef.current
    if (!card) return
    if (
      typeof window !== 'undefined' &&
      window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
    ) {
      return
    }
    const rect = card.getBoundingClientRect()
    if (!rect.width || !rect.height) return
    const nx = (e.clientX - rect.left) / rect.width - 0.5
    const ny = (e.clientY - rect.top) / rect.height - 0.5
    card.style.setProperty('--rx', `${(-ny * 5).toFixed(2)}deg`)
    card.style.setProperty('--ry', `${(nx * 6).toFixed(2)}deg`)
  }

  const handleSandboxMouseLeave = () => {
    setSandboxHover(false)
    const card = sandboxRef.current
    if (!card) return
    card.style.setProperty('--rx', '0deg')
    card.style.setProperty('--ry', '0deg')
  }

  const handleBentoMouseMove = (e: ReactMouseEvent<HTMLDivElement>) => {
    const el = e.currentTarget
    const rect = el.getBoundingClientRect()
    el.style.setProperty('--bx', `${(e.clientX - rect.left).toFixed(0)}px`)
    el.style.setProperty('--by', `${(e.clientY - rect.top).toFixed(0)}px`)
  }

  const copySnippet = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text)
      message.success('已复制到剪贴板')
    } catch {
      message.info('请手动选中复制命令')
    }
  }

  const currentStage = SANDBOX_STAGES[stage]
  const currentCli = CLI_SNIPPETS[cliMode]
  const currentLab = GUARDRAIL_LAB_CASES[labCase]

  return (
    <div className="ud-portal-root">
      <PortalNavbar heroOverlay />

      {/* 1. 旗舰动态极光 Hero + 3D 视差全链路演练舱 */}
      <section ref={heroRef} className="ud-hero" onMouseMove={handleHeroMouseMove}>
        <div className="ud-hero-orb is-blue" aria-hidden="true" />
        <div className="ud-hero-orb is-cyan" aria-hidden="true" />
        <div className="ud-hero-grid-bg" aria-hidden="true" />
        <div className="ud-hero-spotlight" aria-hidden="true" />
        <div className="ud-hero-laser" aria-hidden="true" />

        <div className="ud-hero-inner">
          <div>
            <div className="ud-hero-badge">
              <span className="ud-hero-badge-dot" aria-hidden="true" />
              <span>UniDeploy {PORTAL_APP_VERSION} · 原生 Kustomize GitOps 旗舰控制面</span>
            </div>
            <h1 className="ud-hero-title">
              把复杂留给平台，
              <br />
              <span className="ud-hero-title-gradient">把确定性交付给每一次发布</span>
            </h1>
            <p className="ud-hero-subtitle">
              告别手写 Jenkinsfile 与共享 Helm 黑盒。内嵌{' '}
              <code style={{ fontFamily: fontMono, color: '#7dd3fc' }}>krusty</code>{' '}
              毫秒级渲染门禁、常驻无特权 BuildKit 构建池、存量业务 0 重启批量纳管与「先构建再按波次发」组合发版单，构筑企业级零漂移云原生交付底座。
            </p>

            <div className="ud-hero-cta">
              {user ? (
                <Button
                  type="primary"
                  size="large"
                  icon={<DashboardOutlined />}
                  className="ud-hero-cta-primary"
                  onClick={() => navigate('/dashboard')}
                >
                  进入控制台
                </Button>
              ) : (
                <Button
                  type="primary"
                  size="large"
                  icon={<LoginOutlined />}
                  className="ud-hero-cta-primary"
                  onClick={() => navigate('/login')}
                >
                  登录控制台
                </Button>
              )}
              <Button
                size="large"
                icon={<BookOutlined />}
                className="ud-hero-cta-secondary"
                onClick={() => navigate('/docs')}
              >
                深度使用文档（8 章全手册）
              </Button>
              <Button
                size="large"
                icon={<ExperimentOutlined />}
                className="ud-hero-cta-secondary"
                onClick={() => {
                  const el = document.getElementById('guardrail-lab')
                  el?.scrollIntoView({ behavior: 'smooth', block: 'start' })
                }}
              >
                体验门禁实验室
              </Button>
            </div>

            <div className="ud-hero-metrics">
              <div className="ud-hero-metric-card">
                <div className="ud-hero-metric-val">0 Pod 重启</div>
                <div className="ud-hero-metric-label">存量首同步零差异铁律</div>
              </div>
              <div className="ud-hero-metric-card">
                <div className="ud-hero-metric-val">&lt; 2ms</div>
                <div className="ud-hero-metric-label">krusty 纯内存语义门禁</div>
              </div>
              <div className="ud-hero-metric-card">
                <div className="ud-hero-metric-val">7 种节点</div>
                <div className="ud-hero-metric-label">原生租约式可视化 DAG</div>
              </div>
              <div className="ud-hero-metric-card">
                <div className="ud-hero-metric-val">100% 离线</div>
                <div className="ud-hero-metric-label">Compose / K8s 双形态</div>
              </div>
            </div>
          </div>

          {/* 右侧：3D 视差四拍自动演练舱 */}
          <div
            className="ud-sandbox-stage-wrap"
            onMouseEnter={() => setSandboxHover(true)}
            onMouseMove={handleSandboxMouseMove}
            onMouseLeave={handleSandboxMouseLeave}
          >
            <div className="ud-sandbox-float-pill" aria-hidden="true">
              <SafetyCertificateOutlined />
              <span>krusty Gate · Zero-Read SSA Active</span>
            </div>

            <div ref={sandboxRef} className="ud-sandbox-card" data-testid="home-delivery-sandbox">
              <div className="ud-sandbox-header">
                <Space size={10}>
                  <span className="ud-sandbox-dots" aria-hidden="true">
                    <span style={{ background: '#fb7185' }} />
                    <span style={{ background: '#fbbf24' }} />
                    <span style={{ background: '#34d399' }} />
                  </span>
                  <span style={{ fontSize: 12.5, color: '#cbd5e1', fontFamily: fontMono }}>
                    unideploy://live-delivery-pipeline
                  </span>
                </Space>
                <Space size={6}>
                  <Tag color={currentStage.badgeColor} style={{ marginInlineEnd: 0 }}>
                    {currentStage.badge}
                  </Tag>
                  <Button
                    type="text"
                    size="small"
                    aria-label={autoCycle ? '暂停自动轮播' : '开启自动轮播'}
                    icon={autoCycle ? <PauseCircleOutlined /> : <PlayCircleOutlined />}
                    onClick={() => setAutoCycle((v) => !v)}
                    style={{ color: '#94a3b8' }}
                  />
                </Space>
              </div>

              <div className="ud-sandbox-chain" role="tablist" aria-label="交付链路阶段">
                {STAGE_ORDER.map((key) => {
                  const item = SANDBOX_STAGES[key]
                  const active = stage === key
                  return (
                    <button
                      key={key}
                      type="button"
                      role="tab"
                      aria-selected={active}
                      className={`ud-chain-node${active ? ' is-active' : ''}`}
                      onClick={() => setStage(key)}
                    >
                      <span className="ud-chain-step-num" style={{ fontFamily: fontMono }}>
                        {item.num}
                      </span>
                      <span className="ud-chain-step-label">{item.tab}</span>
                      {active && autoCycle && !sandboxHover && (
                        <span key={`${key}-bar`} className="ud-chain-progress" aria-hidden="true" />
                      )}
                    </button>
                  )
                })}
              </div>

              <div className="ud-sandbox-body">
                <div style={{ fontSize: 15.5, fontWeight: 750, color: '#ffffff' }}>
                  {currentStage.title}
                </div>
                <div style={{ fontSize: 12.5, color: '#94a3b8', marginTop: 4, lineHeight: 1.6 }}>
                  {currentStage.subtitle}
                </div>
                <pre className="ud-sandbox-code" style={{ fontFamily: fontMono }}>
                  {currentStage.code}
                </pre>
                <div
                  style={{
                    marginTop: 12,
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 8,
                    fontSize: 12,
                    color: '#94a3b8',
                  }}
                >
                  <span>
                    <CheckCircleOutlined style={{ color: '#34d399', marginRight: 6 }} />
                    {currentStage.footer}
                  </span>
                  <Link to="/docs/delivery" style={{ color: '#7dd3fc', whiteSpace: 'nowrap' }}>
                    深入阅读 →
                  </Link>
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* 1.5 云原生技术栈与能力流无限跑马灯 */}
      <div className="ud-marquee-bar" aria-label="核心技术栈">
        <div className="ud-marquee-track">
          {[...MARQUEE_ITEMS, ...MARQUEE_ITEMS].map((label, idx) => (
            <span key={`${label}-${idx}`} className="ud-marquee-chip">
              <span className="ud-marquee-dot" aria-hidden="true" />
              {label}
            </span>
          ))}
        </div>
      </div>

      {/* 2. 鼠标跟随聚光灯 Bento 旗舰能力矩阵 */}
      <section id="capabilities" className="ud-portal-section">
        <div className="ud-portal-section-head">
          <span className="ud-portal-eyebrow">FLAGSHIP CAPABILITIES</span>
          <h2 className="ud-portal-h2">打通构建、门禁、波次编排与自愈的全栈底座</h2>
          <p className="ud-portal-desc">
            每一项能力都针对真实生产事故场景打磨：防误改 Sidecar、防共享网关抢占、防明文密钥泄露、防多服务半发布。
          </p>
        </div>

        <div className="ud-bento-grid">
          {/* Wide Card 1: Release Train Wave Engine */}
          <div className="ud-bento-card is-wide" onMouseMove={handleBentoMouseMove}>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <span
                className="ud-bento-icon"
                style={{ background: 'rgba(37, 99, 235, 0.12)', color: '#2563eb' }}
              >
                <DeploymentUnitOutlined />
              </span>
              <Tag color="blue" style={{ marginInlineEnd: 0, borderRadius: 999 }}>
                组合发版单 · 先构建再按波次发
              </Tag>
            </div>
            <h3 className="ud-bento-title">多服务协同波次编排（Release Train）与构建熔断</h3>
            <p className="ud-bento-text">
              同一张发版单支持按服务混编「代码构建」与「已有镜像实时下拉」。启动后先并行构建全部代码服务（自动注入{' '}
              <code style={{ fontFamily: fontMono }}>UNIDEPLOY_BUILD_ONLY=true</code>{' '}
              跳过流水线自动部署），任一构建失败直接熔断绝不触碰集群；全绿后自动回填产物 Tag 并按 Wave 1 → 2 → 3 自动推进或一键逆序回滚。
            </p>
            <div className="ud-mini-waves" style={{ fontFamily: fontMono }}>
              <div className="ud-mini-wave-step is-highlight">
                <div style={{ color: '#6ee7b7', fontWeight: 700 }}>Wave 0 · 并行构建</div>
                <div style={{ color: '#94a3b8', marginTop: 2 }}>3/3 Built · 跳过自动部署</div>
              </div>
              <div className="ud-mini-wave-step is-highlight">
                <div style={{ color: '#7dd3fc', fontWeight: 700 }}>Wave 1 · 核心底座</div>
                <div style={{ color: '#94a3b8', marginTop: 2 }}>user-svc / pay-core ✓</div>
              </div>
              <div className="ud-mini-wave-step">
                <div style={{ color: '#e2e8f0', fontWeight: 700 }}>Wave 2 · 聚合业务</div>
                <div style={{ color: '#94a3b8', marginTop: 2 }}>order-agg · 自动推进</div>
              </div>
              <div className="ud-mini-wave-step">
                <div style={{ color: '#e2e8f0', fontWeight: 700 }}>Wave 3 · 边缘网关</div>
                <div style={{ color: '#94a3b8', marginTop: 2 }}>api-gw · 5m 观察窗</div>
              </div>
            </div>
            <div style={{ marginTop: 'auto', paddingTop: 4 }}>
              <Link to="/docs/delivery" style={{ fontSize: 13, fontWeight: 600, color: 'var(--portal-accent)' }}>
                查看组合发版单与金丝雀手册 <ArrowRightOutlined style={{ fontSize: 11 }} />
              </Link>
            </div>
          </div>

          {/* Standard Card: 0-Restart Takeover */}
          <div className="ud-bento-card" onMouseMove={handleBentoMouseMove}>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <span
                className="ud-bento-icon"
                style={{ background: 'rgba(6, 182, 212, 0.12)', color: '#0891b2' }}
              >
                <SyncOutlined />
              </span>
              <Tag color="cyan" style={{ marginInlineEnd: 0, borderRadius: 999 }}>
                0 Pod 重启
              </Tag>
            </div>
            <h3 className="ud-bento-title">存量业务无损批量纳管</h3>
            <p className="ud-bento-text">
              扫描集群 188+ 存量负载，HPA 动态免管、首同步零差异强校验、跨页批量受控同步，支持独占 Service / Ingress 安全补录并硬拦截多服务共享网关。
            </p>
            <div style={{ marginTop: 'auto', paddingTop: 4 }}>
              <Link to="/docs/takeover" style={{ fontSize: 13, fontWeight: 600, color: 'var(--portal-accent)' }}>
                阅读存量纳管 SOP <ArrowRightOutlined style={{ fontSize: 11 }} />
              </Link>
            </div>
          </div>

          {/* Standard Card: DAG & Template Batch Apply */}
          <div className="ud-bento-card" onMouseMove={handleBentoMouseMove}>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <span
                className="ud-bento-icon"
                style={{ background: 'rgba(14, 165, 233, 0.12)', color: '#0284c7' }}
              >
                <BranchesOutlined />
              </span>
              <Tag style={{ marginInlineEnd: 0, borderRadius: 999 }}>7 大节点 + 批量下发</Tag>
            </div>
            <h3 className="ud-bento-title">可视化 DAG 与模板批量治理</h3>
            <p className="ud-bento-text">
              内置租约式 DAG 引擎与常驻无特权 BuildKit 构建池，支持标准发布模板按环境批量受控下发，自动保护自定义流水线并智能保留应用私有构建参数。
            </p>
            <div style={{ marginTop: 'auto', paddingTop: 4 }}>
              <Link to="/docs/pipelines" style={{ fontSize: 13, fontWeight: 600, color: 'var(--portal-accent)' }}>
                查阅 7 大节点参数字典 <ArrowRightOutlined style={{ fontSize: 11 }} />
              </Link>
            </div>
          </div>

          {/* Wide Card 2: Native Kustomize + Zero-Read SSA + Pod Diagnostics */}
          <div className="ud-bento-card is-wide" onMouseMove={handleBentoMouseMove}>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <Space size={10}>
                <span
                  className="ud-bento-icon"
                  style={{ background: 'rgba(16, 185, 129, 0.12)', color: '#059669' }}
                >
                  <SafetyCertificateOutlined />
                </span>
                <span
                  className="ud-bento-icon"
                  style={{ background: 'rgba(245, 158, 11, 0.14)', color: '#d97706' }}
                >
                  <MonitorOutlined />
                </span>
              </Space>
              <Tag color="green" style={{ marginInlineEnd: 0, borderRadius: 999 }}>
                零读权限 SSA · 5m 观察窗 · FinOps
              </Tag>
            </div>
            <h3 className="ud-bento-title">
              零读权限加密 Secret、Pod 排障四件套与非生产定时休眠
            </h3>
            <p className="ud-bento-text">
              业务 Secret 经 AES-256-GCM 加密落库并以零读权限 Server-Side Apply 直推集群（严禁入 Git）；生产只读 Pod 日志（含{' '}
              <code style={{ fontFamily: fontMono }}>--previous</code>{' '}
              崩溃日志）与高危 Web Shell 权限解耦；内置实时 CPU/内存水位、失败一句话根因诊断、上线 5 分钟稳定观察窗 IM 告警及非生产 Cron 定时自动休眠/唤醒。
            </p>
            <Space size={18} wrap style={{ marginTop: 'auto', paddingTop: 4 }}>
              <Link to="/docs/config-secrets" style={{ fontSize: 13, fontWeight: 600, color: 'var(--portal-accent)' }}>
                配置、密钥与安全治理 <ArrowRightOutlined style={{ fontSize: 11 }} />
              </Link>
              <Link to="/docs/troubleshooting" style={{ fontSize: 13, fontWeight: 600, color: 'var(--portal-accent)' }}>
                排障字典与 Webhook 契约 <ArrowRightOutlined style={{ fontSize: 11 }} />
              </Link>
            </Space>
          </div>
        </div>
      </section>

      {/* 3. 交互式 krusty 安全门禁实验室 */}
      <section id="guardrail-lab" className="ud-portal-section" style={{ paddingTop: 8 }}>
        <div className="ud-lab-panel">
          <div
            style={{
              display: 'flex',
              alignItems: 'flex-end',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: 16,
            }}
          >
            <div>
              <span className="ud-portal-eyebrow">INTERACTIVE KRUSTY GUARDRAIL LAB</span>
              <h2 className="ud-portal-h2" style={{ marginBottom: 6 }}>
                内嵌 krusty 纯内存门禁实验室：把线上事故拦在写 Git 之前
              </h2>
              <p className="ud-portal-desc">
                点击切换典型生产变更场景，直观查看平台如何在毫秒级拦截违规配置并生成精确审批 Diff。
              </p>
            </div>
            <Segmented
              value={labCase}
              onChange={(v) => setLabCase(v as GuardrailLabKey)}
              options={(Object.keys(GUARDRAIL_LAB_CASES) as GuardrailLabKey[]).map((k) => ({
                value: k,
                label: GUARDRAIL_LAB_CASES[k].label,
              }))}
            />
          </div>

          <div className="ud-lab-split">
            <div className="ud-lab-pane">
              <div className="ud-lab-pane-head">
                <Space size={6}>
                  <CodeOutlined style={{ color: '#38bdf8' }} />
                  <span style={{ fontFamily: fontMono }}>{currentLab.inputTitle}</span>
                </Space>
                <Tag style={{ marginInlineEnd: 0 }}>提交输入</Tag>
              </div>
              <pre className="ud-lab-pre" style={{ fontFamily: fontMono }}>
                {currentLab.inputCode}
              </pre>
            </div>

            <div className="ud-lab-pane">
              <div className="ud-lab-pane-head">
                <Space size={6}>
                  <SafetyCertificateOutlined style={{ color: '#34d399' }} />
                  <span style={{ fontFamily: fontMono }}>{currentLab.outputTitle}</span>
                </Space>
                <Tag color={currentLab.verdictColor} style={{ marginInlineEnd: 0 }}>
                  {currentLab.verdictTag}
                </Tag>
              </div>
              <pre className="ud-lab-pre" style={{ fontFamily: fontMono }}>
                {currentLab.outputCode}
              </pre>
            </div>
          </div>
        </div>
      </section>

      {/* 4. 动态光纤脉冲架构全景图 */}
      <section id="architecture" className="ud-portal-section" style={{ paddingTop: 12 }}>
        <div className="ud-arch-panel">
          <div
            style={{
              display: 'flex',
              alignItems: 'flex-end',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: 16,
            }}
          >
            <div>
              <span className="ud-portal-eyebrow">LIVE FIBER ARCHITECTURE</span>
              <h2 className="ud-portal-h2" style={{ marginBottom: 6 }}>
                一套控制面，统管四类核心企业交付拓扑
              </h2>
              <p className="ud-portal-desc">
                切换下方拓扑视角，追踪从代码/存量扫描到多集群收敛的实时数据流与安全边界。
              </p>
            </div>
            <Segmented
              value={archFlow}
              onChange={(v) => setArchFlow(v as ArchFlowKey)}
              options={[
                { value: 'gitops', label: 'K8s GitOps 交付流' },
                { value: 'train', label: '组合发版单波次流' },
                { value: 'takeover', label: '存量 0 重启接管流' },
                { value: 'host', label: 'Docker 主机交付流' },
              ]}
            />
          </div>

          <ArchitectureDiagram flow={archFlow} />
        </div>
      </section>

      {/* 5. 架构代际对比：为什么升级到 UniDeploy v2.0 */}
      <section className="ud-portal-section" style={{ paddingTop: 12 }}>
        <div className="ud-portal-section-head">
          <span className="ud-portal-eyebrow">WHY UNIDEPLOY V2.0</span>
          <h2 className="ud-portal-h2">从「脚本拼装与共享 Helm 黑盒」到「确定性工程底座」</h2>
        </div>

        <div className="ud-compare-grid">
          <div className="ud-compare-col">
            <Tag color="default" style={{ marginBottom: 12 }}>
              传统 CI 脚本 / 旧版共享 Helm 方案
            </Tag>
            <Space direction="vertical" size={12} style={{ width: '100%' }}>
              {COMPARE_ROWS.map((row, idx) => (
                <div key={idx} style={{ display: 'flex', gap: 10, fontSize: 13.5, color: 'var(--portal-text-secondary)' }}>
                  <CloseCircleFilled style={{ color: '#ef4444', marginTop: 4, flexShrink: 0 }} />
                  <span>{row.bad}</span>
                </div>
              ))}
            </Space>
          </div>

          <div className="ud-compare-col is-modern">
            <Tag color="blue" style={{ marginBottom: 12 }}>
              UniDeploy {PORTAL_APP_VERSION} 原生 Kustomize 控制面
            </Tag>
            <Space direction="vertical" size={12} style={{ width: '100%' }}>
              {COMPARE_ROWS.map((row, idx) => (
                <div key={idx} style={{ display: 'flex', gap: 10, fontSize: 13.5, color: 'var(--portal-text)', fontWeight: 500 }}>
                  <CheckCircleFilled style={{ color: '#10b981', marginTop: 4, flexShrink: 0 }} />
                  <span>{row.good}</span>
                </div>
              ))}
            </Space>
          </div>
        </div>
      </section>

      {/* 6. 按角色快速上手 */}
      <section className="ud-portal-section" style={{ paddingTop: 12 }}>
        <div className="ud-portal-section-head">
          <span className="ud-portal-eyebrow">PLAYBOOKS BY ROLE</span>
          <h2 className="ud-portal-h2">按角色定制的最短上手路径</h2>
          <p className="ud-portal-desc">
            菜单与权限按身份自动收敛，新成员入职 5 分钟即可参照对应角色手册安全发版。
          </p>
        </div>

        <div className="ud-role-grid">
          <div className="ud-bento-card" onMouseMove={handleBentoMouseMove}>
            <Space size={10}>
              <span
                className="ud-bento-icon"
                style={{ background: 'rgba(37,99,235,0.12)', color: '#2563eb' }}
              >
                <RocketOutlined />
              </span>
              <div>
                <h3 className="ud-bento-title">研发工程师</h3>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  日常自服务构建、组合发版与日志排障
                </Typography.Text>
              </div>
            </Space>
            <ul style={{ margin: '4px 0 0', paddingLeft: 18, color: 'var(--portal-text-secondary)', fontSize: 13.5, lineHeight: 1.8 }}>
              <li>应用详情一键「从代码构建并发布」或选已有镜像</li>
              <li>用组合发版单编排多服务「先构建再按波次发」</li>
              <li>自助查看 Pod 实时水位、崩溃前日志与 5 分钟观察状态</li>
            </ul>
            <Space size={8} style={{ marginTop: 'auto', paddingTop: 8 }}>
              <Button size="small" type="primary" onClick={() => navigate('/docs/delivery')}>
                发版手册
              </Button>
              <Button size="small" onClick={() => navigate(user ? '/applications' : '/login')}>
                {user ? '打开应用管理' : '去登录'}
              </Button>
            </Space>
          </div>

          <div className="ud-bento-card" onMouseMove={handleBentoMouseMove}>
            <Space size={10}>
              <span
                className="ud-bento-icon"
                style={{ background: 'rgba(8,145,178,0.12)', color: '#0891b2' }}
              >
                <CloudServerOutlined />
              </span>
              <div>
                <h3 className="ud-bento-title">SRE / 运维工程师</h3>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  存量纳管、模板治理、灾备与 FinOps
                </Typography.Text>
              </div>
            </Space>
            <ul style={{ margin: '4px 0 0', paddingLeft: 18, color: 'var(--portal-text-secondary)', fontSize: 13.5, lineHeight: 1.8 }}>
              <li>批量 0 重启接管存量集群负载与跨页批量同步</li>
              <li>按环境批量下发标准发布模板并智能保留私有参数</li>
              <li>配置大促封网、定时自动休眠（FinOps）与漂移回填</li>
            </ul>
            <Space size={8} style={{ marginTop: 'auto', paddingTop: 8 }}>
              <Button size="small" type="primary" onClick={() => navigate('/docs/takeover')}>
                纳管 SOP
              </Button>
              <Button size="small" onClick={() => navigate('/docs/deployment')}>
                装机与灾备
              </Button>
            </Space>
          </div>

          <div className="ud-bento-card" onMouseMove={handleBentoMouseMove}>
            <Space size={10}>
              <span
                className="ud-bento-icon"
                style={{ background: 'rgba(16,185,129,0.12)', color: '#059669' }}
              >
                <LockOutlined />
              </span>
              <div>
                <h3 className="ud-bento-title">安全与审计负责人</h3>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  身份治理、零读权限密钥与事件审计
                </Typography.Text>
              </div>
            </Space>
            <ul style={{ margin: '4px 0 0', paddingLeft: 18, color: 'var(--portal-text-secondary)', fontSize: 13.5, lineHeight: 1.8 }}>
              <li>LDAP / OAuth2 企业身份对接 + 三级 RBAC 项目组继承</li>
              <li>生产发布与配置修改强制审批 Diff + 全链路审计日志</li>
              <li>加密业务 Secret 零读权限下发 + 出站 Webhook HMAC 验签</li>
            </ul>
            <Space size={8} style={{ marginTop: 'auto', paddingTop: 8 }}>
              <Button size="small" type="primary" onClick={() => navigate('/docs/config-secrets')}>
                安全治理
              </Button>
              <Button size="small" onClick={() => navigate('/docs/troubleshooting')}>
                排障与 Webhook
              </Button>
            </Space>
          </div>
        </div>
      </section>

      {/* 7. 一键部署 CLI 与版本亮点 */}
      <section id="cli-deploy" className="ud-portal-section" style={{ paddingTop: 12 }}>
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: 'repeat(auto-fit, minmax(340px, 1fr))',
            gap: 24,
            alignItems: 'stretch',
          }}
        >
          <div className="ud-cli-card">
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                flexWrap: 'wrap',
                gap: 8,
                padding: '12px 16px',
                borderBottom: '1px solid rgba(148,163,184,0.16)',
                background: 'rgba(2, 6, 23, 0.5)',
              }}
            >
              <Space size={8}>
                <ApiOutlined style={{ color: '#38bdf8' }} />
                <span style={{ fontSize: 12.5, color: '#cbd5e1', fontFamily: fontMono }}>
                  {currentCli.title}
                </span>
              </Space>
              <Button
                size="small"
                type="text"
                icon={<CopyOutlined />}
                style={{ color: '#94a3b8' }}
                onClick={() => void copySnippet(currentCli.code)}
              >
                复制命令
              </Button>
            </div>
            <div style={{ padding: '12px 16px 0' }}>
              <Segmented
                size="small"
                value={cliMode}
                onChange={(v) => setCliMode(v as CliModeKey)}
                options={[
                  { value: 'compose', label: CLI_SNIPPETS.compose.label },
                  { value: 'k8s', label: CLI_SNIPPETS.k8s.label },
                  { value: 'offline', label: CLI_SNIPPETS.offline.label },
                ]}
              />
            </div>
            <pre className="ud-cli-pre" style={{ fontFamily: fontMono }}>
              {currentCli.code}
            </pre>
          </div>

          <div className="ud-bento-card" style={{ justifyContent: 'space-between' }} onMouseMove={handleBentoMouseMove}>
            <div>
              <Space size={8} style={{ marginBottom: 10 }}>
                <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                  {RELEASE_HIGHLIGHTS[0].version}
                </Tag>
                <Tag color="cyan" style={{ marginInlineEnd: 0 }}>
                  {RELEASE_HIGHLIGHTS[0].tag}
                </Tag>
              </Space>
              <h3 className="ud-bento-title" style={{ fontSize: 19, marginBottom: 10 }}>
                {RELEASE_HIGHLIGHTS[0].title}
              </h3>
              <ul
                style={{
                  margin: 0,
                  paddingLeft: 18,
                  color: 'var(--portal-text-secondary)',
                  fontSize: 13.5,
                  lineHeight: 1.85,
                }}
              >
                {RELEASE_HIGHLIGHTS[0].items.map((line) => (
                  <li key={line}>{line}</li>
                ))}
              </ul>
            </div>
            <div
              style={{
                paddingTop: 14,
                borderTop: '1px solid var(--portal-border)',
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                flexWrap: 'wrap',
                gap: 10,
              }}
            >
              <Space size={6}>
                <TeamOutlined style={{ color: 'var(--portal-accent)' }} />
                <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
                  内置 {DOC_CHAPTERS.length} 大章节参数表、SOP 与排障字典，支持按 <kbd>/</kbd> 秒级检索
                </Typography.Text>
              </Space>
              <Button type="link" style={{ padding: 0 }} onClick={() => navigate('/docs')}>
                进入文档中心 →
              </Button>
            </div>
          </div>
        </div>
      </section>

      {/* 8. 高频问题 FAQ */}
      <section id="faq" className="ud-portal-section" style={{ paddingTop: 12 }}>
        <div className="ud-portal-section-head">
          <span className="ud-portal-eyebrow">FREQUENTLY ASKED QUESTIONS</span>
          <h2 className="ud-portal-h2">高频实战问题速答</h2>
          <p className="ud-portal-desc">
            围绕存量 0 重启接管、路由补录、组合发版单、生产日志权限与密钥安全的真实高频解答。
          </p>
        </div>

        <Collapse
          accordion
          size="large"
          style={{
            background: 'var(--portal-surface-strong)',
            borderColor: 'var(--portal-border)',
            borderRadius: 14,
          }}
          items={HOME_FAQ_ITEMS.map((item) => ({
            key: item.key,
            label: <span style={{ fontWeight: 600 }}>{item.question}</span>,
            children: (
              <Space direction="vertical" size={8}>
                <Typography.Paragraph style={{ marginBottom: 0, color: 'var(--portal-text-secondary)' }}>
                  {item.answer}
                </Typography.Paragraph>
                <Link to={`/docs/${item.docSlug}`} style={{ fontSize: 13, fontWeight: 600 }}>
                  查看对应完整章节与操作步骤 →
                </Link>
              </Space>
            ),
          }))}
        />
      </section>

      {/* 9. 底部极光收口行动横幅 */}
      <section className="ud-portal-section" style={{ paddingTop: 8, paddingBottom: 56 }}>
        <div className="ud-closing-cta">
          <div style={{ maxWidth: 640 }}>
            <Tag color="cyan" style={{ marginBottom: 10 }}>
              <ThunderboltOutlined /> READY FOR PRODUCTION
            </Tag>
            <h2 style={{ margin: '0 0 8px', fontSize: 'clamp(22px, 2.5vw, 30px)', fontWeight: 800, color: '#ffffff' }}>
              即刻开启零重启、零漂移的云原生交付体验
            </h2>
            <p style={{ margin: 0, color: 'rgba(226,232,240,0.84)', fontSize: 14.5, lineHeight: 1.7 }}>
              无论是接管上百个存量 K8s 微服务，还是编排跨团队多波次联合发版，UniDeploy 都能为你提供安全兜底的工程闭环。
            </p>
          </div>
          <Space size={12} wrap>
            <Button
              type="primary"
              size="large"
              icon={user ? <DashboardOutlined /> : <LoginOutlined />}
              className="ud-hero-cta-primary"
              onClick={() => navigate(user ? '/dashboard' : '/login')}
            >
              {user ? '立即返回控制台' : '登录控制台'}
            </Button>
            <Button
              size="large"
              icon={<BookOutlined />}
              className="ud-hero-cta-secondary"
              onClick={() => navigate('/docs/quickstart')}
            >
              阅读 5 分钟快速开始
            </Button>
          </Space>
        </div>
      </section>

      {/* 10. 页脚 */}
      <footer className="ud-portal-footer">
        <div className="ud-portal-footer-inner">
          <Space size={10}>
            <AuditOutlined style={{ color: 'var(--portal-accent)', fontSize: 18 }} />
            <Typography.Text strong>UniDeploy {PORTAL_APP_VERSION}</Typography.Text>
            <Typography.Text type="secondary" style={{ fontSize: 13 }}>
              · 统一云原生交付平台（Native Kustomize · DAG · Release Train）
            </Typography.Text>
          </Space>
          <Space size={16} wrap>
            <Link to="/docs">文档总览</Link>
            <Link to="/docs/pipelines">7 大节点字典</Link>
            <Link to="/docs/takeover">存量纳管 SOP</Link>
            <Link to="/docs/deployment">一键/离线部署</Link>
            <Link to="/docs/troubleshooting">排障与 Webhook</Link>
            <Link to={user ? '/dashboard' : '/login'}>
              {user ? '进入控制台' : '控制台登录'}
            </Link>
          </Space>
        </div>
      </footer>
    </div>
  )
}
