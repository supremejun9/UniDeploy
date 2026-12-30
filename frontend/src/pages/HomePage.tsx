import { type MouseEvent as ReactMouseEvent, useEffect, useRef, useState } from 'react'
import { Link, useLocation, useNavigate } from 'react-router-dom'
import {
  ApiOutlined,
  ArrowRightOutlined,
  AuditOutlined,
  BookOutlined,
  BranchesOutlined,
  CheckCircleOutlined,
  CloudServerOutlined,
  CodeOutlined,
  CopyOutlined,
  DashboardOutlined,
  DeploymentUnitOutlined,
  LockOutlined,
  LoginOutlined,
  MonitorOutlined,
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
type ArchFlowKey = 'gitops' | 'takeover' | 'host'
type CliModeKey = 'compose' | 'k8s' | 'offline'

const SANDBOX_STAGES: Record<
  SandboxStageKey,
  {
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
    tab: '01 代码构建',
    badge: 'BuildKit 无特权池',
    badgeColor: 'cyan',
    title: '源码克隆 → 单元测试 → BuildKit 缓存构建',
    subtitle: '跨集群借用常驻 buildkitd 池，生产集群 0 特权 Pod，自动产出不可变镜像 Digest。',
    code: `$ dag-engine run --pipeline order-api-uat --ref release/2.0
[clone-1]    ✓ git clone --depth 1 release/2.0 (commit 9f4c2a1)
[unit-test]  ✓ go test ./... passed in 14.2s
[buildkit-1] ✓ cache hit 86% · pushed harbor/uat/order-api:train-1230
             → IMAGE_REF=zh-harbor.dev/uat/order-api:train-1230`,
    footer: '支持 Harbor / 华为云 SWR 自适应远端层缓存与三档资源规格',
  },
  gate: {
    tab: '02 门禁审批',
    badge: 'krusty + 审批流',
    badgeColor: 'purple',
    title: '毫秒级 Kustomize 试渲染 + 生产配置变更审批 Diff',
    subtitle: '写入 GitLab 前拦截语法错误、503 空转选择器、明文 Secret 与跨命名空间越权。',
    code: `$ krusty-gate validate envs/prod/order-api/
[contract]   ✓ 4-layer env isolation · namespace=prod-core
[lint]       ✓ Service.selector matched · 0 plaintext Secret
[approval]   ● pending_approval #dep-8f3c (base_commit_sha locked)
  - replicas: 2   ->  + replicas: 4
  - image: v2.1.0 ->  + image: v2.2.0-rc1`,
    footer: '审批通过瞬间原子提交 GitLab，批准前零配置写入',
  },
  wave: {
    tab: '03 波次发布',
    badge: '组合发版单',
    badgeColor: 'blue',
    title: '多服务「先构建再按波次发」+ 5 分钟稳定观察窗',
    subtitle: '先并行构建并跳过自动部署节点，全绿后按 Wave 1 → 2 → 3 有序推进，失败一键逆序回滚。',
    code: `$ release-train start "2026-12 支付链路升级" --auto-advance
[Phase 0]    ✓ Parallel Build (3/3 services built, deploy skipped)
[Wave 1]     ✓ order-core (v2.2.0) · 2/2 Ready · 5m watch green
[Wave 2]     ● api-gateway (v2.2.0) · Canary 1-Pod verifying...
[Guardrail]  ✓ Auto-rollback baseline pinned for all waves`,
    footer: '任一构建失败直接熔断，Wave 1 永不启动，零半发布风险',
  },
  drift: {
    tab: '04 漂移自愈',
    badge: 'Live ↔ Git',
    badgeColor: 'green',
    title: '集群实态巡检、0 重启纳管与双向漂移回填',
    subtitle: '实时比对 Git 期望与集群实际，HPA 副本自动免管，紧急 kubectl 变更可一键回填 Git。',
    code: `$ gitops-reconciler audit --env prod --app order-core
[workload]   ✓ Deployment/order-core · 4/4 Ready · Synced
[hpa-guard]  ✓ /spec/replicas ignored (HPA min=2 max=8 active)
[watch-5m]   ✓ 0 restarts · 0 OOMKilled · CPU 142m / Mem 612Mi
[backfill]   ✓ kustomization.yaml + deployment.yaml in sync`,
    footer: '支持一键只读 Pod 日志（含 --previous）、Web Shell 与网络诊断',
  },
}

const CAPABILITIES = [
  {
    icon: <CodeOutlined />,
    iconBg: 'rgba(37, 99, 235, 0.12)',
    iconColor: '#2563eb',
    tag: '去 Helm 化',
    title: '原生 Kustomize GitOps',
    desc: 'envs/<env>/<app>/ 四层环境物理隔离，内嵌 krusty 纯内存试渲染门禁，容器级 Strategic Merge Patch 与 configMapGenerator 哈希滚动，全面覆盖 Deployment / StatefulSet / CronJob。',
    docSlug: 'quickstart',
  },
  {
    icon: <SyncOutlined />,
    iconBg: 'rgba(6, 182, 212, 0.12)',
    iconColor: '#0891b2',
    tag: '0 Pod 重启',
    title: '存量集群无损批量纳管',
    desc: '一键扫描集群存量负载，HPA 副本动态免管、首同步零差异铁律、跨页受控批量同步，并支持独占伴生 Service / Ingress 安全补录与共享网关防冲突硬拦截。',
    docSlug: 'takeover',
  },
  {
    icon: <BranchesOutlined />,
    iconBg: 'rgba(124, 58, 237, 0.12)',
    iconColor: '#7c3aed',
    tag: '7 种标准节点',
    title: '可视化 DAG 与模板批量下发',
    desc: '无 Jenkins 强依赖的原生 DAG 引擎，支持 BuildKit 常驻构建池、分支/Tag/Monorepo 过滤触发，以及标准发布模板按环境批量受控下发并智能保留应用私有参数。',
    docSlug: 'pipelines',
  },
  {
    icon: <DeploymentUnitOutlined />,
    iconBg: 'rgba(14, 165, 233, 0.12)',
    iconColor: '#0284c7',
    tag: 'Release Train',
    title: '组合发版单与轻量金丝雀',
    desc: '多服务支持「先构建再按波次发」与已有镜像混编，支持波次自动推进、一键逆序联动回滚、1-Pod 轻量金丝雀验证以及 Harbor → 华为云 SWR 跨仓无特权晋升。',
    docSlug: 'delivery',
  },
  {
    icon: <SafetyCertificateOutlined />,
    iconBg: 'rgba(16, 185, 129, 0.12)',
    iconColor: '#059669',
    tag: '零读权限 SSA',
    title: '企业级审批、封网与加密 Secret',
    desc: '生产配置变更自动生成含 krusty 渲染 Diff 的审批单；AES-256-GCM 加密业务 Secret 经零读权限 SSA 直推集群（严禁入 Git）；支持大促封网与三级 RBAC 项目组继承。',
    docSlug: 'config-secrets',
  },
  {
    icon: <MonitorOutlined />,
    iconBg: 'rgba(245, 158, 11, 0.14)',
    iconColor: '#d97706',
    tag: '可观测 + FinOps',
    title: 'Pod 排障四件套与定时休眠',
    desc: '内置实时 CPU/内存水位、只读日志（含 --previous）、Web Shell、网络测试、失败一句话根因诊断、5 分钟上线观察窗告警及非生产 Cron 定时休眠/唤醒省算力。',
    docSlug: 'troubleshooting',
  },
] as const

const CLI_SNIPPETS: Record<CliModeKey, { label: string; title: string; code: string }> = {
  compose: {
    label: '单机 Docker Compose',
    title: 'deploy/unideployctl.sh · 3 分钟完成单机全栈部署',
    code: `# 1. 检查端口、Docker 与 unideploy.yaml 配置
./deploy/unideployctl.sh preflight

# 2. 一键拉起控制面、PostgreSQL、Redis、MinIO 与监控告警
./deploy/unideployctl.sh install

# 3. 巡检运行态与数据库备份
./deploy/unideployctl.sh status && ./deploy/unideployctl.sh backup`,
  },
  k8s: {
    label: '高可用 K8s 集群',
    title: 'deploy/unideploy.yaml (mode: k8s) · 多副本 Leader 选举高可用',
    code: `# 1. 切换 mode: k8s 并渲染 Kustomize 清单（支持内外置 PG/Redis/S3）
./deploy/unideployctl.sh install --render-only

# 2. 部署控制面多副本与可选常驻 BuildKit 守护池（50Gi 缓存 PVC）
./deploy/unideployctl.sh install
./deploy/unideployctl.sh install-buildkitd --size 50Gi`,
  },
  offline: {
    label: '纯内网离线交付',
    title: 'Air-gapped 全离线镜像包导出与一键导入',
    code: `# 联网侧：打包全套镜像（含辅助组件与数据库）
./deploy/unideployctl.sh offline-bundle --output unideploy-v2-offline.tar.gz

# 离线内网侧：自动识别 docker / nerdctl / ctr 导入并部署
./deploy/unideployctl.sh offline-bundle --load unideploy-v2-offline.tar.gz
./deploy/unideployctl.sh install`,
  },
}

function ArchitectureDiagram({ flow }: { flow: ArchFlowKey }) {
  const isGitOps = flow === 'gitops'
  const isTakeover = flow === 'takeover'
  const isHost = flow === 'host'

  return (
    <div className="ud-arch-svg-wrap">
      <svg
        viewBox="0 0 1080 280"
        width="100%"
        style={{ minWidth: 760, display: 'block' }}
        role="img"
        aria-label="UniDeploy 平台交付架构全景图"
      >
        <defs>
          <linearGradient id="udFlowBlue" x1="0%" y1="0%" x2="100%" y2="0%">
            <stop offset="0%" stopColor="#3b82f6" />
            <stop offset="100%" stopColor="#22d3ee" />
          </linearGradient>
          <linearGradient id="udFlowViolet" x1="0%" y1="0%" x2="100%" y2="0%">
            <stop offset="0%" stopColor="#8b5cf6" />
            <stop offset="100%" stopColor="#38bdf8" />
          </linearGradient>
          <marker id="udArrow" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto">
            <path d="M0,1 L7,4 L0,7 z" fill="#38bdf8" />
          </marker>
        </defs>

        {/* Step 1: Source / Entry */}
        <rect x="20" y="64" width="180" height="148" rx="14" fill="#0f1d38" stroke="#3b82f6" strokeOpacity="0.55" />
        <text x="110" y="96" textAnchor="middle" fill="#7dd3fc" fontSize="11" fontWeight="700">
          {isTakeover ? '存量集群探测' : '源码与触发源'}
        </text>
        <text x="110" y="124" textAnchor="middle" fill="#ffffff" fontSize="15" fontWeight="700">
          {isTakeover ? 'K8s 现网负载' : 'GitLab / 手动'}
        </text>
        <text x="110" y="150" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          {isTakeover ? 'Deployment / HPA' : '分支 / Tag / Monorepo'}
        </text>
        <text x="110" y="172" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          {isTakeover ? '独占 Service / Ingress' : '组合发版单 / Webhook'}
        </text>

        {/* Arrow 1 -> 2 */}
        <line x1="200" y1="138" x2="258" y2="138" stroke="url(#udFlowBlue)" strokeWidth="2.2" markerEnd="url(#udArrow)" />

        {/* Step 2: UniDeploy Control Plane */}
        <rect x="266" y="34" width="248" height="208" rx="16" fill="#112242" stroke="#38bdf8" strokeWidth="1.5" />
        <text x="390" y="64" textAnchor="middle" fill="#38bdf8" fontSize="11.5" fontWeight="700">
          UNIDEPLOY CONTROL PLANE
        </text>
        <text x="390" y="90" textAnchor="middle" fill="#ffffff" fontSize="16" fontWeight="800">
          统一交付控制面 (v2.0)
        </text>
        <rect x="286" y="106" width="208" height="32" rx="8" fill="#0b152a" stroke="#334155" />
        <text x="390" y="126" textAnchor="middle" fill="#e2e8f0" fontSize="12">
          {isHost ? 'DAG 引擎 · 租约调度 · 审计' : 'krusty 试渲染门禁 · 审批 Diff'}
        </text>
        <rect x="286" y="148" width="208" height="32" rx="8" fill="#0b152a" stroke="#334155" />
        <text x="390" y="168" textAnchor="middle" fill="#e2e8f0" fontSize="12">
          {isTakeover ? '首同步零差异清洗 · 跨页同步' : 'RBAC 隔离 · 封网 · 加密 Secret'}
        </text>
        <rect x="286" y="190" width="208" height="32" rx="8" fill="#0b152a" stroke="#334155" />
        <text x="390" y="210" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          PostgreSQL · Redis 锁 · S3 · SSE
        </text>

        {/* Arrow 2 -> 3 (Upper: Build/Registry, Lower: GitOps) */}
        <path d="M514,104 C548,104 546,84 584,84" fill="none" stroke="url(#udFlowBlue)" strokeWidth="2" markerEnd="url(#udArrow)" />
        <path d="M514,174 C548,174 546,194 584,194" fill="none" stroke="url(#udFlowViolet)" strokeWidth="2" markerEnd="url(#udArrow)" />

        {/* Step 3A: BuildKit / Registry */}
        <rect x="592" y="34" width="204" height="96" rx="14" fill="#0f1d38" stroke="#06b6d4" strokeOpacity="0.6" />
        <text x="694" y="62" textAnchor="middle" fill="#67e8f9" fontSize="11" fontWeight="700">
          {isTakeover ? '零读权限 SSA 通道' : '无特权构建与制品仓'}
        </text>
        <text x="694" y="88" textAnchor="middle" fill="#ffffff" fontSize="14" fontWeight="700">
          {isTakeover ? '加密业务 Secret' : 'BuildKit 池 + Harbor/SWR'}
        </text>
        <text x="694" y="110" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          {isTakeover ? 'AES-256-GCM · 严禁入 Git' : 'crane 跨仓晋升 · Digest 校验'}
        </text>

        {/* Step 3B: GitOps Repo or SSH Pool */}
        <rect x="592" y="148" width="204" height="96" rx="14" fill="#0f1d38" stroke="#8b5cf6" strokeOpacity="0.65" />
        <text x="694" y="176" textAnchor="middle" fill="#c4b5fd" fontSize="11" fontWeight="700">
          {isHost ? '主机直连 / 跳板通道' : '四层强隔离 GitOps 配置仓'}
        </text>
        <text x="694" y="202" textAnchor="middle" fill="#ffffff" fontSize="14" fontWeight="700">
          {isHost ? 'SSH 主机资源池' : 'envs/<env>/<app>/'}
        </text>
        <text x="694" y="224" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          {isHost ? 'docker run / compose 滚动替换' : 'kustomization + deployment.yaml'}
        </text>

        {/* Arrows 3 -> 4 */}
        <path d="M796,84 C826,84 828,120 854,120" fill="none" stroke="url(#udFlowBlue)" strokeWidth="2" markerEnd="url(#udArrow)" />
        <path d="M796,194 C826,194 828,158 854,158" fill="none" stroke="url(#udFlowViolet)" strokeWidth="2" markerEnd="url(#udArrow)" />

        {/* Step 4: Target Runtime */}
        <rect x="862" y="54" width="198" height="168" rx="16" fill="#0c2433" stroke="#10b981" strokeOpacity="0.7" />
        <text x="961" y="86" textAnchor="middle" fill="#6ee7b7" fontSize="11" fontWeight="700">
          {isHost ? '目标运行态' : 'ArgoCD 声明式收敛'}
        </text>
        <text x="961" y="116" textAnchor="middle" fill="#ffffff" fontSize="15" fontWeight="800">
          {isHost ? 'Docker 主机集群' : '多套 K8s 目标集群'}
        </text>
        <text x="961" y="144" textAnchor="middle" fill="#cbd5e1" fontSize="11.5">
          {isGitOps ? '1-Pod 金丝雀 · 波次发布' : isTakeover ? '首同步 0 Pod 重启' : '容器实时日志与启停'}
        </text>
        <text x="961" y="168" textAnchor="middle" fill="#94a3b8" fontSize="11.5">
          5 分钟稳定观察窗 + IM 告警
        </text>
        <text x="961" y="192" textAnchor="middle" fill="#6ee7b7" fontSize="11.5">
          Pod 排障四件套 · 漂移回填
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
  const [stage, setStage] = useState<SandboxStageKey>('build')
  const [archFlow, setArchFlow] = useState<ArchFlowKey>('gitops')
  const [cliMode, setCliMode] = useState<CliModeKey>('compose')

  useEffect(() => {
    document.title = 'UniDeploy — 统一云原生交付平台'
  }, [])

  // 支持 /home#capabilities 等锚点直达滚动
  useEffect(() => {
    if (!location.hash) return
    const targetId = location.hash.replace(/^#/, '')
    const el = document.getElementById(targetId)
    if (el) {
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

  const copySnippet = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text)
      message.success('命令已复制到剪贴板')
    } catch {
      message.info('请手动选中复制命令')
    }
  }

  const currentStage = SANDBOX_STAGES[stage]
  const currentCli = CLI_SNIPPETS[cliMode]

  return (
    <div className="ud-portal-root">
      <PortalNavbar heroOverlay />

      {/* 1. 旗舰 Hero 视窗 */}
      <section ref={heroRef} className="ud-hero" onMouseMove={handleHeroMouseMove}>
        <div className="ud-hero-grid-bg" aria-hidden="true" />
        <div className="ud-hero-spotlight" aria-hidden="true" />

        <div className="ud-hero-inner">
          <div>
            <div className="ud-hero-badge">
              <span className="ud-hero-badge-dot" aria-hidden="true" />
              <span>UniDeploy {PORTAL_APP_VERSION} · 原生 Kustomize GitOps 统一交付控制面</span>
            </div>
            <h1 className="ud-hero-title">
              把复杂留给平台，
              <br />
              <span className="ud-hero-title-gradient">把确定性交付给每一次发布</span>
            </h1>
            <p className="ud-hero-subtitle">
              面向多集群 Kubernetes 与 Docker 主机的企业级云原生交付平台。内嵌{' '}
              <code style={{ fontFamily: fontMono, color: '#7dd3fc' }}>krusty</code>{' '}
              渲染门禁、BuildKit 无特权构建池、0 重启存量批量纳管与多服务波次组合发版单，让每次上线可审计、可观测、可秒级回滚。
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
                浏览使用文档
              </Button>
              <Button
                size="large"
                icon={<ThunderboltOutlined />}
                className="ud-hero-cta-secondary"
                onClick={() => {
                  const el = document.getElementById('cli-deploy')
                  el?.scrollIntoView({ behavior: 'smooth', block: 'start' })
                }}
              >
                一键部署指南
              </Button>
            </div>

            <div className="ud-hero-metrics">
              <div>
                <div className="ud-hero-metric-val">0 重启</div>
                <div className="ud-hero-metric-label">存量首同步零差异铁律</div>
              </div>
              <div>
                <div className="ud-hero-metric-val">4 层隔离</div>
                <div className="ud-hero-metric-label">envs/&lt;env&gt;/&lt;app&gt;/</div>
              </div>
              <div>
                <div className="ud-hero-metric-val">7 种节点</div>
                <div className="ud-hero-metric-label">原生可视化 DAG 编排</div>
              </div>
              <div>
                <div className="ud-hero-metric-val">100% 离线</div>
                <div className="ud-hero-metric-label">Compose / K8s 双形态</div>
              </div>
            </div>
          </div>

          {/* 右侧：交互式全链路交付演练视窗 */}
          <div className="ud-sandbox-card" data-testid="home-delivery-sandbox">
            <div className="ud-sandbox-header">
              <Space size={10}>
                <span className="ud-sandbox-dots" aria-hidden="true">
                  <span style={{ background: '#fb7185' }} />
                  <span style={{ background: '#fbbf24' }} />
                  <span style={{ background: '#34d399' }} />
                </span>
                <span style={{ fontSize: 12.5, color: '#cbd5e1', fontFamily: fontMono }}>
                  unideploy://delivery-loop
                </span>
              </Space>
              <Tag color={currentStage.badgeColor} style={{ marginInlineEnd: 0 }}>
                {currentStage.badge}
              </Tag>
            </div>

            <div className="ud-sandbox-tabs" role="tablist" aria-label="交付链路阶段">
              {(Object.keys(SANDBOX_STAGES) as SandboxStageKey[]).map((key) => (
                <button
                  key={key}
                  type="button"
                  role="tab"
                  aria-selected={stage === key}
                  className={`ud-sandbox-tab${stage === key ? ' is-active' : ''}`}
                  onClick={() => setStage(key)}
                >
                  {SANDBOX_STAGES[key].tab}
                </button>
              ))}
            </div>

            <div className="ud-sandbox-body">
              <div style={{ fontSize: 15, fontWeight: 700, color: '#ffffff' }}>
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
                <Link to="/docs/quickstart" style={{ color: '#7dd3fc', whiteSpace: 'nowrap' }}>
                  查看原理 →
                </Link>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* 2. 六大核心能力 Bento Matrix */}
      <section id="capabilities" className="ud-portal-section">
        <div className="ud-portal-section-head">
          <span className="ud-portal-eyebrow">CORE CAPABILITIES</span>
          <h2 className="ud-portal-h2">覆盖研发、运维与安全的全生命周期交付能力</h2>
          <p className="ud-portal-desc">
            从源码构建到多环境 GitOps 收敛，从存量集群无损接管到生产审批与 5 分钟稳定观察窗，一站式闭环无需拼装脚本。
          </p>
        </div>

        <div className="ud-bento-grid">
          {CAPABILITIES.map((cap) => (
            <div key={cap.title} className="ud-bento-card">
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                <span
                  className="ud-bento-icon"
                  style={{ background: cap.iconBg, color: cap.iconColor }}
                >
                  {cap.icon}
                </span>
                <Tag style={{ marginInlineEnd: 0, borderRadius: 999 }}>{cap.tag}</Tag>
              </div>
              <h3 className="ud-bento-title">{cap.title}</h3>
              <p className="ud-bento-text">{cap.desc}</p>
              <div style={{ marginTop: 'auto', paddingTop: 4 }}>
                <Link
                  to={`/docs/${cap.docSlug}`}
                  style={{ fontSize: 13, fontWeight: 600, color: 'var(--portal-accent)' }}
                >
                  阅读详细文档 <ArrowRightOutlined style={{ fontSize: 11 }} />
                </Link>
              </div>
            </div>
          ))}
        </div>
      </section>

      {/* 3. 架构全景（交互切换三种交付流） */}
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
              <span className="ud-portal-eyebrow">ARCHITECTURE</span>
              <h2 className="ud-portal-h2" style={{ marginBottom: 6 }}>
                清晰可控的企业级架构全景
              </h2>
              <p className="ud-portal-desc">
                支持原生 K8s GitOps、存量负载 0 重启接管与 Docker 主机直连三种交付拓扑。
              </p>
            </div>
            <Segmented
              value={archFlow}
              onChange={(v) => setArchFlow(v as ArchFlowKey)}
              options={[
                { value: 'gitops', label: 'K8s GitOps 交付流' },
                { value: 'takeover', label: '存量 0 重启接管流' },
                { value: 'host', label: 'Docker 主机交付流' },
              ]}
            />
          </div>

          <ArchitectureDiagram flow={archFlow} />
        </div>
      </section>

      {/* 4. 按角色快速上手（研发 / SRE / 安全治理） */}
      <section className="ud-portal-section" style={{ paddingTop: 12 }}>
        <div className="ud-portal-section-head">
          <span className="ud-portal-eyebrow">PLAYBOOKS BY ROLE</span>
          <h2 className="ud-portal-h2">按角色快速上手，每个人都有最短路径</h2>
          <p className="ud-portal-desc">
            平台按角色自动收敛菜单复杂度，新成员入职 5 分钟即可参照对应手册安全操作。
          </p>
        </div>

        <div className="ud-role-grid">
          <div className="ud-bento-card">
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
                  高频发版、组合发版与线上排障
                </Typography.Text>
              </div>
            </Space>
            <ul style={{ margin: '4px 0 0', paddingLeft: 18, color: 'var(--portal-text-secondary)', fontSize: 13.5, lineHeight: 1.8 }}>
              <li>应用详情一键「从代码构建并发布」或选已有镜像</li>
              <li>用组合发版单编排多服务「先构建再按波次发」</li>
              <li>查看 Pod 实时日志、崩溃前日志与 5 分钟观察状态</li>
            </ul>
            <Space size={8} style={{ marginTop: 'auto', paddingTop: 8 }}>
              <Button size="small" type="primary" onClick={() => navigate('/docs/delivery')}>
                发版指南
              </Button>
              <Button size="small" onClick={() => navigate(user ? '/applications' : '/login')}>
                {user ? '打开应用管理' : '去登录'}
              </Button>
            </Space>
          </div>

          <div className="ud-bento-card">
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
                  存量接管、模板治理与成本优化
                </Typography.Text>
              </div>
            </Space>
            <ul style={{ margin: '4px 0 0', paddingLeft: 18, color: 'var(--portal-text-secondary)', fontSize: 13.5, lineHeight: 1.8 }}>
              <li>批量 0 重启接管存量集群负载与跨页批量同步</li>
              <li>按环境批量下发标准发布模板并智能保留私有参数</li>
              <li>配置大促封网、定时休眠（FinOps）与漂移回填</li>
            </ul>
            <Space size={8} style={{ marginTop: 'auto', paddingTop: 8 }}>
              <Button size="small" type="primary" onClick={() => navigate('/docs/takeover')}>
                纳管手册
              </Button>
              <Button size="small" onClick={() => navigate('/docs/deployment')}>
                部署运维
              </Button>
            </Space>
          </div>

          <div className="ud-bento-card">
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
                  权限矩阵、零读权限密钥与合规留痕
                </Typography.Text>
              </div>
            </Space>
            <ul style={{ margin: '4px 0 0', paddingLeft: 18, color: 'var(--portal-text-secondary)', fontSize: 13.5, lineHeight: 1.8 }}>
              <li>LDAP / OAuth2 企业身份对接 + 三级 RBAC 项目组继承</li>
              <li>生产发布与配置修改强制审批 Diff + 完整审计日志</li>
              <li>加密业务 Secret 零读权限下发 + 出站 Webhook HMAC 验签</li>
            </ul>
            <Space size={8} style={{ marginTop: 'auto', paddingTop: 8 }}>
              <Button size="small" type="primary" onClick={() => navigate('/docs/config-secrets')}>
                安全治理
              </Button>
              <Button size="small" onClick={() => navigate('/docs/troubleshooting')}>
                OpenAPI / Webhook
              </Button>
            </Space>
          </div>
        </div>
      </section>

      {/* 5. 一键部署 CLI 与版本亮点 */}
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

          <div className="ud-bento-card" style={{ justifyContent: 'space-between' }}>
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
                  内置 {DOC_CHAPTERS.length} 篇完整实战手册，支持全文实时检索
                </Typography.Text>
              </Space>
              <Button type="link" style={{ padding: 0 }} onClick={() => navigate('/docs')}>
                进入文档中心 →
              </Button>
            </div>
          </div>
        </div>
      </section>

      {/* 6. 高频问题 FAQ */}
      <section id="faq" className="ud-portal-section" style={{ paddingTop: 12 }}>
        <div className="ud-portal-section-head">
          <span className="ud-portal-eyebrow">FAQ</span>
          <h2 className="ud-portal-h2">常见问题速答</h2>
          <p className="ud-portal-desc">
            围绕存量 0 重启接管、路由补录、组合发版单与密钥安全的真实高频疑问。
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
                  查看对应完整章节 →
                </Link>
              </Space>
            ),
          }))}
        />
      </section>

      {/* 7. 页脚 */}
      <footer className="ud-portal-footer">
        <div className="ud-portal-footer-inner">
          <Space size={10}>
            <AuditOutlined style={{ color: 'var(--portal-accent)', fontSize: 18 }} />
            <Typography.Text strong>UniDeploy {PORTAL_APP_VERSION}</Typography.Text>
            <Typography.Text type="secondary" style={{ fontSize: 13 }}>
              · 统一云原生交付平台（Kustomize GitOps · DAG · Release Train）
            </Typography.Text>
          </Space>
          <Space size={16} wrap>
            <Link to="/docs">使用文档</Link>
            <Link to="/docs/quickstart">快速开始</Link>
            <Link to="/docs/deployment">一键部署</Link>
            <Link to="/docs/troubleshooting">排障与 API</Link>
            <Link to={user ? '/dashboard' : '/login'}>
              {user ? '返回控制台' : '控制台登录'}
            </Link>
          </Space>
        </div>
      </footer>
    </div>
  )
}
