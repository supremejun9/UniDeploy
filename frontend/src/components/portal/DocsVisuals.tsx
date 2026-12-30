import { useEffect, useState } from 'react'
import {
  CheckCircleFilled,
  CloseCircleFilled,
  LockOutlined,
  PauseOutlined,
  PlayCircleOutlined,
  SafetyCertificateOutlined,
  SyncOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'

export type DocVisualKey =
  | 'gitops-arch'
  | 'onboard-walkthrough'
  | 'dag-pipeline-flow'
  | 'release-train-walkthrough'
  | 'takeover-walkthrough'
  | 'secret-ssa-arch'
  | 'deploy-topology'

function useAutoStep(total: number, intervalMs = 3400) {
  const [step, setStep] = useState(0)
  const [playing, setPlaying] = useState(true)

  useEffect(() => {
    if (!playing) return
    if (
      typeof window !== 'undefined' &&
      window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
    ) {
      return
    }
    const id = window.setInterval(() => {
      setStep((s) => (s + 1) % total)
    }, intervalMs)
    return () => window.clearInterval(id)
  }, [playing, total, intervalMs])

  return { step, setStep, playing, setPlaying }
}

/* ============================================================================
   1. 全链路 GitOps 动态架构图（点击任意层节点查看工程保障）
   ============================================================================ */
const ARCH_DETAILS = [
  {
    id: 'entry',
    label: '01 · 触发与权限层',
    title: 'Web 控制台 / Git Webhook / OpenAPI Token',
    desc: '支持本地账号与 LDAP/AD 登录，按项目组与环境矩阵实施 RBAC 细粒度鉴权；开发在控制台点击发布、GitLab Push 回调或外部脚本携带个人 API Token 均可发起标准交付单。',
  },
  {
    id: 'control',
    label: '02 · UniDeploy 控制面',
    title: 'DAG 引擎 · krusty 语义门禁 · 审批与封网',
    desc: '所有配置与镜像变更写入 GitLab 前必经后端内嵌 krusty 纯内存试渲染（<2ms），拦截语法错、明文 Secret 与 503 Selector；生产变更自动挂起审批并附加 base_commit_sha 乐观锁。',
  },
  {
    id: 'gitops',
    label: '03 · 制品与四层隔离仓',
    title: 'envs/<env>/<app>/ + 非特权 BuildKit 池 + 零读 SSA',
    desc: '代码经跨集群常驻 buildkitd 池（50Gi PVC）构建推送 Harbor/SWR；非敏配置与容器级镜像补丁写入独立目录，敏感业务密钥走 AES-256-GCM 密文直推通道，永不落入 Git。',
  },
  {
    id: 'runtime',
    label: '04 · 运行态收敛与巡检',
    title: 'ArgoCD 多集群收敛 · 1-Pod 金丝雀 · 5 分钟观察窗',
    desc: 'ArgoCD 拉取目录声明收敛至目标 K8s 集群（非 K8s 业务走 SSH 主机池）；发版变绿后后台持续巡检 5 分钟捕获 OOM/CrashLoop 并推送 IM 告警卡片，同时自动归档发布 Tag。',
  },
] as const

function GitOpsArchVisual() {
  const { step, setStep, playing, setPlaying } = useAutoStep(ARCH_DETAILS.length, 4200)
  const active = ARCH_DETAILS[step]

  return (
    <div className="ud-dv-card" data-testid="doc-visual-gitops-arch">
      <div className="ud-dv-head">
        <div className="ud-dv-head-left">
          <span className="ud-dv-badge">LIVE ARCHITECTURE</span>
          <span className="ud-dv-title">UniDeploy v2.0 全链路闭环架构图（点击节点查看详情）</span>
        </div>
        <button
          type="button"
          className="ud-dv-play"
          onClick={() => setPlaying((v) => !v)}
          aria-label={playing ? '暂停动画演示' : '播放动画演示'}
        >
          {playing ? <PauseOutlined /> : <PlayCircleOutlined />}
          <span>{playing ? '自动巡检中' : '已暂停'}</span>
        </button>
      </div>

      <div className="ud-dv-stage">
        <svg viewBox="0 0 920 220" className="ud-dv-svg" role="img" aria-label="UniDeploy 全链路架构图">
          <defs>
            <linearGradient id="dvBeamBlue" x1="0" y1="0" x2="1" y2="0">
              <stop offset="0%" stopColor="#3b82f6" stopOpacity="0.2" />
              <stop offset="50%" stopColor="#60a5fa" stopOpacity="1" />
              <stop offset="100%" stopColor="#38bdf8" stopOpacity="0.3" />
            </linearGradient>
            <linearGradient id="dvBeamGreen" x1="0" y1="0" x2="1" y2="0">
              <stop offset="0%" stopColor="#38bdf8" stopOpacity="0.2" />
              <stop offset="50%" stopColor="#34d399" stopOpacity="1" />
              <stop offset="100%" stopColor="#10b981" stopOpacity="0.4" />
            </linearGradient>
          </defs>

          {/* Animated connector rails */}
          <path d="M186,110 L238,110" stroke="rgba(148,163,184,0.28)" strokeWidth="2" />
          <path d="M186,110 L238,110" stroke="url(#dvBeamBlue)" strokeWidth="2.5" className="ud-dv-flowline" />

          <path d="M446,84 C476,84 476,62 508,62" fill="none" stroke="rgba(148,163,184,0.25)" strokeWidth="2" />
          <path d="M446,84 C476,84 476,62 508,62" fill="none" stroke="url(#dvBeamBlue)" strokeWidth="2.5" className="ud-dv-flowline" />

          <path d="M446,138 C476,138 476,162 508,162" fill="none" stroke="rgba(148,163,184,0.25)" strokeWidth="2" />
          <path d="M446,138 C476,138 476,162 508,162" fill="none" stroke="url(#dvBeamGreen)" strokeWidth="2.5" className="ud-dv-flowline" />

          <path d="M700,62 C724,62 724,96 746,96" fill="none" stroke="rgba(148,163,184,0.25)" strokeWidth="2" />
          <path d="M700,62 C724,62 724,96 746,96" fill="none" stroke="url(#dvBeamBlue)" strokeWidth="2.5" className="ud-dv-flowline" />

          <path d="M700,162 C724,162 724,126 746,126" fill="none" stroke="rgba(148,163,184,0.25)" strokeWidth="2" />
          <path d="M700,162 C724,162 724,126 746,126" fill="none" stroke="url(#dvBeamGreen)" strokeWidth="2.5" className="ud-dv-flowline" />

          {/* Node 1: Entry */}
          <g className="ud-dv-svgnode" onClick={() => { setStep(0); setPlaying(false) }}>
            <rect
              x="16"
              y="48"
              width="170"
              height="124"
              rx="12"
              fill={step === 0 ? '#111c33' : '#0c111d'}
              stroke={step === 0 ? '#60a5fa' : 'rgba(255,255,255,0.14)'}
              strokeWidth={step === 0 ? 1.8 : 1}
            />
            <text x="32" y="76" fill="#60a5fa" fontSize="10" fontWeight="700" fontFamily="monospace">01 · ENTRY</text>
            <text x="32" y="102" fill="#f8fafc" fontSize="13.5" fontWeight="700">研发与自动化入口</text>
            <text x="32" y="126" fill="#94a3b8" fontSize="11">Web / ⌘K / LDAP</text>
            <text x="32" y="146" fill="#94a3b8" fontSize="11">Webhook · API Token</text>
          </g>

          {/* Node 2: Control Plane */}
          <g className="ud-dv-svgnode" onClick={() => { setStep(1); setPlaying(false) }}>
            <rect
              x="238"
              y="32"
              width="208"
              height="156"
              rx="14"
              fill={step === 1 ? '#11203d' : '#0d1424'}
              stroke={step === 1 ? '#38bdf8' : 'rgba(56,189,248,0.35)'}
              strokeWidth={step === 1 ? 1.8 : 1.2}
            />
            <text x="256" y="60" fill="#38bdf8" fontSize="10" fontWeight="700" fontFamily="monospace">02 · CONTROL PLANE</text>
            <text x="256" y="84" fill="#ffffff" fontSize="14" fontWeight="700">UniDeploy 控制面</text>
            <rect x="254" y="98" width="176" height="24" rx="6" fill="rgba(255,255,255,0.05)" />
            <text x="264" y="114" fill="#e2e8f0" fontSize="11">krusty 内存门禁 (&lt;2ms)</text>
            <rect x="254" y="128" width="176" height="24" rx="6" fill="rgba(255,255,255,0.05)" />
            <text x="264" y="144" fill="#e2e8f0" fontSize="11">DAG 编排 · 波次 · 审批封网</text>
            <text x="256" y="172" fill="#64748b" fontSize="10.5">PG 事务总线 · Redis 分支锁</text>
          </g>

          {/* Node 3A + 3B: Build/SSA & GitOps Repo */}
          <g className="ud-dv-svgnode" onClick={() => { setStep(2); setPlaying(false) }}>
            <rect
              x="508"
              y="22"
              width="192"
              height="82"
              rx="11"
              fill={step === 2 ? '#11203d' : '#0c111d'}
              stroke={step === 2 ? '#60a5fa' : 'rgba(255,255,255,0.14)'}
              strokeWidth={step === 2 ? 1.8 : 1}
            />
            <text x="524" y="46" fill="#67e8f9" fontSize="10" fontWeight="700" fontFamily="monospace">03A · BUILD &amp; SSA</text>
            <text x="524" y="68" fill="#f8fafc" fontSize="12.5" fontWeight="700">buildkitd 池 + Harbor</text>
            <text x="524" y="88" fill="#94a3b8" fontSize="10.5">AES-256-GCM 零读 Secret</text>

            <rect
              x="508"
              y="118"
              width="192"
              height="82"
              rx="11"
              fill={step === 2 ? '#11203d' : '#0c111d'}
              stroke={step === 2 ? '#60a5fa' : 'rgba(255,255,255,0.14)'}
              strokeWidth={step === 2 ? 1.8 : 1}
            />
            <text x="524" y="142" fill="#93c5fd" fontSize="10" fontWeight="700" fontFamily="monospace">03B · GITOPS REPO</text>
            <text x="524" y="164" fill="#f8fafc" fontSize="12.5" fontWeight="700">envs/&lt;env&gt;/&lt;app&gt;/</text>
            <text x="524" y="184" fill="#94a3b8" fontSize="10.5">kustomization + configs/*</text>
          </g>

          {/* Node 4: Runtime */}
          <g className="ud-dv-svgnode" onClick={() => { setStep(3); setPlaying(false) }}>
            <rect
              x="746"
              y="40"
              width="158"
              height="142"
              rx="12"
              fill={step === 3 ? '#0a2520' : '#091817'}
              stroke={step === 3 ? '#34d399' : 'rgba(16,185,129,0.4)'}
              strokeWidth={step === 3 ? 1.8 : 1.2}
            />
            <text x="760" y="66" fill="#34d399" fontSize="10" fontWeight="700" fontFamily="monospace">04 · RUNTIME</text>
            <text x="760" y="92" fill="#ffffff" fontSize="13.5" fontWeight="700">多集群 K8s / 主机</text>
            <text x="760" y="116" fill="#cbd5e1" fontSize="11">ArgoCD 声明收敛</text>
            <text x="760" y="136" fill="#cbd5e1" fontSize="11">1-Pod 轻量金丝雀</text>
            <text x="760" y="156" fill="#6ee7b7" fontSize="11">5 分钟观察 + IM 告警</text>
          </g>
        </svg>

        <div className="ud-dv-caption">
          <span className="ud-dv-caption-tag">{active.label}</span>
          <div>
            <div className="ud-dv-caption-title">{active.title}</div>
            <div className="ud-dv-caption-desc">{active.desc}</div>
          </div>
        </div>
      </div>
    </div>
  )
}

/* ============================================================================
   2. 应用接入新环境（存量 0 重启原地收编）动画操作演练
   ============================================================================ */
const ONBOARD_STEPS = [
  {
    short: '1. 点击接入环境',
    hint: '在应用详情页环境标签栏点击「+ 接入新环境」，选择目标集群环境（如 dev / uat / prod）。',
  },
  {
    short: '2. 同名精准置顶',
    hint: '系统自动扫描目标集群并把「同名精准匹配」的未纳管工作负载置顶，默认过滤已纳管负载。',
  },
  {
    short: '3. 核对 0 重启选项',
    hint: '确认目标主容器（target_container），伴生 Service / Ingress 默认不强制勾选（避免误纳管共享网关）。',
  },
  {
    short: '4. 事后安全补录网络',
    hint: '接管后若发现「集群只读发现（未入 GitOps）」徽章，可在部署清单页一键安全补录独占 Service / Ingress。',
  },
] as const

function OnboardWalkthroughVisual() {
  const { step, setStep, playing, setPlaying } = useAutoStep(ONBOARD_STEPS.length, 3600)

  return (
    <div className="ud-dv-card" data-testid="doc-visual-onboard">
      <div className="ud-dv-head">
        <div className="ud-dv-head-left">
          <span className="ud-dv-badge">INTERACTIVE SOP</span>
          <span className="ud-dv-title">页面操作演练：应用接入新环境与 0 重启原地收编</span>
        </div>
        <button type="button" className="ud-dv-play" onClick={() => setPlaying((v) => !v)}>
          {playing ? <PauseOutlined /> : <PlayCircleOutlined />}
          <span>{playing ? '演练播放中' : '已暂停'}</span>
        </button>
      </div>

      <div className="ud-dv-stepbar" role="tablist">
        {ONBOARD_STEPS.map((s, idx) => (
          <button
            key={s.short}
            type="button"
            role="tab"
            aria-selected={step === idx}
            className={`ud-dv-stepbtn${step === idx ? ' is-active' : ''}`}
            onClick={() => { setStep(idx); setPlaying(false) }}
          >
            {s.short}
          </button>
        ))}
      </div>

      <div className="ud-dv-stage">
        <div className="ud-dv-mockup">
          {/* Mock App Detail Topbar */}
          <div className="ud-dv-mockbar">
            <span className="ud-dv-mock-app">order-api</span>
            <span className="ud-dv-mock-pill is-green">● uat 2/2</span>
            <span className={`ud-dv-mock-pill${step === 0 ? ' is-pulse' : ''}`}>
              + 接入环境 {step === 0 ? '← 点击此处' : ''}
            </span>
            {step === 3 && (
              <span className="ud-dv-mock-pill is-amber">集群只读发现（未入 GitOps）</span>
            )}
          </div>

          {step <= 2 ? (
            <div className="ud-dv-mockbody">
              <div className="ud-dv-mockrow is-head">
                <span>目标集群存量工作负载（默认仅看未纳管）</span>
                <span>匹配度</span>
                <span>状态</span>
              </div>
              <div className={`ud-dv-mockrow${step >= 1 ? ' is-highlight' : ''}`}>
                <span>
                  <strong style={{ color: '#fafafa' }}>order-api</strong>{' '}
                  <span style={{ color: '#71717a' }}>ns: kr-local · 2/2</span>
                </span>
                <span className="ud-dv-tag is-blue">同名精准匹配</span>
                <span className="ud-dv-tag is-green">可 0 重启收编</span>
              </div>
              <div className="ud-dv-mockrow">
                <span style={{ color: '#a1a1aa' }}>order-api-worker · ns: kr-local</span>
                <span className="ud-dv-tag">相似名称</span>
                <span className="ud-dv-tag">可收编</span>
              </div>
              {step === 2 && (
                <div className="ud-dv-mockfoot">
                  <span>
                    <CheckCircleFilled style={{ color: '#10b981', marginRight: 6 }} />
                    主容器：<code>order-api</code> · 首同步 0 Pod 重启
                  </span>
                  <span style={{ color: '#94a3b8' }}>☐ 同步导入伴生 Service / Ingress（默认关闭防误改）</span>
                </div>
              )}
            </div>
          ) : (
            <div className="ud-dv-mockbody">
              <div className="ud-dv-mockrow is-highlight">
                <span>
                  <strong style={{ color: '#fafafa' }}>Service / order-api</strong> (ClusterIP · :8080)
                </span>
                <span className="ud-dv-tag is-green">独占安全 · 可补录</span>
                <span className="ud-dv-tag is-blue">已选中</span>
              </div>
              <div className="ud-dv-mockrow">
                <span>
                  <strong style={{ color: '#fda4af' }}>Ingress / shared-gateway</strong> (指向 4 个服务)
                </span>
                <span className="ud-dv-tag is-red">共享网关 · 门禁阻断</span>
                <span className="ud-dv-tag">禁止导入</span>
              </div>
            </div>
          )}
        </div>

        <div className="ud-dv-caption">
          <span className="ud-dv-caption-tag">操作说明</span>
          <div className="ud-dv-caption-desc">{ONBOARD_STEPS[step].hint}</div>
        </div>
      </div>
    </div>
  )
}

/* ============================================================================
   3. DAG 流水线编排与 BUILD_ONLY 跳过模式对比动图
   ============================================================================ */
function DagPipelineVisual() {
  const [buildOnly, setBuildOnly] = useState(false)

  return (
    <div className="ud-dv-card" data-testid="doc-visual-dag">
      <div className="ud-dv-head">
        <div className="ud-dv-head-left">
          <span className="ud-dv-badge">INTERACTIVE DAG</span>
          <span className="ud-dv-title">DAG 节点执行流：切换对比「常规运行」与「组合发版单只构建」</span>
        </div>
        <div className="ud-dv-toggle">
          <button
            type="button"
            className={`ud-dv-togbtn${!buildOnly ? ' is-active' : ''}`}
            onClick={() => setBuildOnly(false)}
          >
            常规 CI/CD 运行
          </button>
          <button
            type="button"
            className={`ud-dv-togbtn${buildOnly ? ' is-active' : ''}`}
            onClick={() => setBuildOnly(true)}
          >
            UNIDEPLOY_BUILD_ONLY=true
          </button>
        </div>
      </div>

      <div className="ud-dv-stage">
        <div className="ud-dv-dag">
          <div className="ud-dv-dagnode is-ok">
            <span className="ud-dv-dagtype">git_clone</span>
            <strong>拉取源码</strong>
            <span>GIT_REF 优先</span>
          </div>
          <span className="ud-dv-dagarrow">→</span>
          <div className="ud-dv-dagstack">
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">shell</span>
              <strong>单元测试</strong>
              <span>go test / vitest</span>
            </div>
            <div className="ud-dv-dagnode is-active">
              <span className="ud-dv-dagtype">buildkit</span>
              <strong>非特权构建</strong>
              <span>50Gi PVC · 88% 命中</span>
            </div>
          </div>
          <span className="ud-dv-dagarrow">→</span>
          <div className={`ud-dv-dagnode${buildOnly ? ' is-skip' : ' is-warn'}`}>
            <span className="ud-dv-dagtype">approval</span>
            <strong>发布审批</strong>
            <span>{buildOnly ? '已自动跳过' : '审批人确认'}</span>
          </div>
          <span className="ud-dv-dagarrow">→</span>
          <div className={`ud-dv-dagnode${buildOnly ? ' is-skip' : ' is-ok'}`}>
            <span className="ud-dv-dagtype">argocd_deploy</span>
            <strong>GitOps 写仓收敛</strong>
            <span>{buildOnly ? '交由波次单接管' : 'krusty 门禁提交'}</span>
          </div>
          <span className="ud-dv-dagarrow">→</span>
          <div className="ud-dv-dagnode is-ok">
            <span className="ud-dv-dagtype">notify</span>
            <strong>IM 结果通知</strong>
            <span>{buildOnly ? '产出 IMAGE_REF' : '附带深链卡片'}</span>
          </div>
        </div>

        <div className="ud-dv-caption">
          <span className="ud-dv-caption-tag">{buildOnly ? '组合发版单模式' : '单应用标准模式'}</span>
          <div className="ud-dv-caption-desc">
            {buildOnly
              ? '组合发版单 Phase 0 自动注入 UNIDEPLOY_BUILD_ONLY=true：只跑代码拉取、单测与 BuildKit 镜像推送并回传 IMAGE_REF，自动跳过审批与部署节点，严防某服务提前绕过波次上线。'
              : '日常单应用发版按完整 DAG 拓扑自动执行：并行执行单测与常驻 buildkitd 缓存构建，经审批与 krusty 门禁写入 GitLab，最终由 ArgoCD 收敛并推送 IM 卡片。'}
          </div>
        </div>
      </div>
    </div>
  )
}

/* ============================================================================
   4. 组合发版单「先构建再按波次发」+ 一键模拟失败熔断交互动图
   ============================================================================ */
function ReleaseTrainVisual() {
  const [simulateFail, setSimulateFail] = useState(false)
  const { step, setStep, playing, setPlaying } = useAutoStep(4, 3200)
  const activePhase = simulateFail ? 0 : step

  return (
    <div className="ud-dv-card" data-testid="doc-visual-train">
      <div className="ud-dv-head">
        <div className="ud-dv-head-left">
          <span className="ud-dv-badge">STATE MACHINE DEMO</span>
          <span className="ud-dv-title">组合发版单执行演示：先构建再按波次发 &amp; 失败熔断</span>
        </div>
        <div className="ud-dv-toggle">
          <button
            type="button"
            className={`ud-dv-togbtn${!simulateFail ? ' is-active' : ''}`}
            onClick={() => { setSimulateFail(false); setPlaying(true) }}
          >
            正常波次演练
          </button>
          <button
            type="button"
            className={`ud-dv-togbtn is-danger${simulateFail ? ' is-active' : ''}`}
            onClick={() => { setSimulateFail(true); setPlaying(false) }}
          >
            模拟构建失败熔断
          </button>
        </div>
      </div>

      <div className="ud-dv-stage">
        <div className="ud-dv-waves">
          <div
            className={`ud-dv-wcol${simulateFail ? ' is-fail' : activePhase === 0 ? ' is-cur' : ' is-done'}`}
            onClick={() => { setSimulateFail(false); setStep(0); setPlaying(false) }}
          >
            <div className="ud-dv-whead">
              <span>Phase 0 · 并行构建</span>
              <span>{simulateFail ? '熔断终止' : activePhase === 0 ? '构建中…' : '3/3 ✓'}</span>
            </div>
            <div className="ud-dv-witem">order-core · 代码构建 (main)</div>
            <div className="ud-dv-witem" style={simulateFail ? { borderColor: 'rgba(244,63,94,0.6)', color: '#fda4af' } : undefined}>
              pay-ledger · {simulateFail ? '✗ 单测失败 (熔断)' : '代码构建 (release)'}
            </div>
            <div className="ud-dv-witem">web-fe · 已有镜像 (v2.4.0)</div>
          </div>

          <div
            className={`ud-dv-wcol${simulateFail ? ' is-blocked' : activePhase === 1 ? ' is-cur' : activePhase > 1 ? ' is-done' : ''}`}
            onClick={() => { setSimulateFail(false); setStep(1); setPlaying(false) }}
          >
            <div className="ud-dv-whead">
              <span>Wave 1 · 核心底层</span>
              <span>{simulateFail ? '未启动' : activePhase === 1 ? '发布中…' : activePhase > 1 ? 'Healthy' : '待命'}</span>
            </div>
            <div className="ud-dv-witem">order-core · 2/2 Ready</div>
            <div className="ud-dv-witem">pay-ledger · 2/2 Ready</div>
          </div>

          <div
            className={`ud-dv-wcol${simulateFail ? ' is-blocked' : activePhase === 2 ? ' is-cur' : activePhase > 2 ? ' is-done' : ''}`}
            onClick={() => { setSimulateFail(false); setStep(2); setPlaying(false) }}
          >
            <div className="ud-dv-whead">
              <span>Wave 2 · 网关金丝雀</span>
              <span>{simulateFail ? '未启动' : activePhase === 2 ? '1-Pod 验证' : activePhase > 2 ? 'Healthy' : '待命'}</span>
            </div>
            <div className="ud-dv-witem">api-gateway · 1-Pod Canary</div>
            <div className="ud-dv-witem">5 分钟观察窗自动巡检</div>
          </div>

          <div
            className={`ud-dv-wcol${simulateFail ? ' is-blocked' : activePhase === 3 ? ' is-cur' : ''}`}
            onClick={() => { setSimulateFail(false); setStep(3); setPlaying(false) }}
          >
            <div className="ud-dv-whead">
              <span>Wave 3 · 边缘前端</span>
              <span>{simulateFail ? '未启动' : activePhase === 3 ? '已全量绿灯' : '待命'}</span>
            </div>
            <div className="ud-dv-witem">web-fe · v2.4.0 收敛完成</div>
            <div className="ud-dv-witem">支持 Wave 3→2→1 逆序回滚</div>
          </div>
        </div>

        <div className="ud-dv-caption">
          <span className="ud-dv-caption-tag">
            {simulateFail ? '熔断保护已触发' : `演练状态 · ${playing ? '自动循环' : '已定格'}`}
          </span>
          <div className="ud-dv-caption-desc">
            {simulateFail
              ? 'pay-ledger 在 Phase 0 构建失败后，发版单立刻标记 failed 并熔断：Wave 1 / 2 / 3 绝不触发任何发布操作，线上保持 100% 零半发布状态。'
              : '全部代码构建成功后，发版单通过原子 CAS 切入 running，逐波次发布并锁定每个服务的 previous_deployment_id；异常时一键按 Wave 3 → 2 → 1 逆序回滚。'}
          </div>
        </div>
      </div>
    </div>
  )
}

/* ============================================================================
   5. 存量 0 重启批量纳管 & 无损退场演练图
   ============================================================================ */
function TakeoverWalkthroughVisual() {
  const [mode, setMode] = useState<'onboard' | 'exit'>('onboard')

  return (
    <div className="ud-dv-card" data-testid="doc-visual-takeover">
      <div className="ud-dv-head">
        <div className="ud-dv-head-left">
          <span className="ud-dv-badge">ZERO-RESTART SOP</span>
          <span className="ud-dv-title">存量工作负载「0 重启纳管」与「无损解绑退场」机制图解</span>
        </div>
        <div className="ud-dv-toggle">
          <button
            type="button"
            className={`ud-dv-togbtn${mode === 'onboard' ? ' is-active' : ''}`}
            onClick={() => setMode('onboard')}
          >
            0 重启批量纳管流
          </button>
          <button
            type="button"
            className={`ud-dv-togbtn${mode === 'exit' ? ' is-active' : ''}`}
            onClick={() => setMode('exit')}
          >
            --cascade=false 无损退场
          </button>
        </div>
      </div>

      <div className="ud-dv-stage">
        {mode === 'onboard' ? (
          <div className="ud-dv-dag">
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">STEP 1</span>
              <strong>集群存量扫描</strong>
              <span>过滤系统 NS · 识别 HPA</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-active">
              <span className="ud-dv-dagtype">STEP 2</span>
              <strong>清洗 + 零差异校验</strong>
              <span>剥离 uid/finalizers</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">STEP 3</span>
              <strong>跨页全选批量 Sync</strong>
              <span>100 条/页 · 5 并发推进</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">RESULT</span>
              <strong>首同步 0 Pod 重启</strong>
              <span>HPA 自动免管副本</span>
            </div>
          </div>
        ) : (
          <div className="ud-dv-dag">
            <div className="ud-dv-dagnode is-warn">
              <span className="ud-dv-dagtype">ACTION</span>
              <strong>点击解绑环境</strong>
              <span>默认不勾选销毁集群负载</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-active">
              <span className="ud-dv-dagtype">STEP 1 (强顺序)</span>
              <strong>非级联删 ArgoCD App</strong>
              <span>cascade=false 先摘权</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">STEP 2</span>
              <strong>清理平台绑定记录</strong>
              <span>保留 Git 历史可溯源</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">GUARANTEE</span>
              <strong>线上 Pod 100% 存活</strong>
              <span>零重启 · 零流量抖动</span>
            </div>
          </div>
        )}

        <div className="ud-dv-caption">
          <span className="ud-dv-caption-tag">{mode === 'onboard' ? '零重启铁律' : '非级联铁律'}</span>
          <div className="ud-dv-caption-desc">
            {mode === 'onboard'
              ? '接管不注入 restartedAt、不篡改 Pod 模板标签，并自动把 HPA 副本与 checksum/* 注解注入 ArgoCD ignoreDifferences；后续在任务详情页切 100 条/页可一键跨页批量同步。'
              : '解绑或删除应用时，后端先调用 ArgoCD API 以 cascade=false 摘除托管控制权，确认成功后再删数据库绑定，彻底杜绝级联误删现网业务容器。'}
          </div>
        </div>
      </div>
    </div>
  )
}

/* ============================================================================
   6. ConfigMap vs 零读权限 SSA Secret 双通道安全架构图
   ============================================================================ */
function SecretSsaArchVisual() {
  return (
    <div className="ud-dv-card" data-testid="doc-visual-secret">
      <div className="ud-dv-head">
        <div className="ud-dv-head-left">
          <span className="ud-dv-badge">ZERO-READ SECURITY</span>
          <span className="ud-dv-title">配置文件（ConfigMap）与加密密钥（Secret）双通道物理隔离图</span>
        </div>
      </div>

      <div className="ud-dv-stage">
        <div className="ud-dv-dual">
          <div className="ud-dv-lane">
            <div className="ud-dv-lanetitle">
              <SyncOutlined style={{ color: '#60a5fa' }} />
              <span>通道 A · 非敏感配置文件（ConfigMap）</span>
            </div>
            <div className="ud-dv-laneflow">
              <span>在线编辑 configs/app.yaml</span>
              <em>→</em>
              <span>GitLab + configMapGenerator</span>
              <em>→</em>
              <span>哈希后缀自动滚动 Pod</span>
            </div>
          </div>

          <div className="ud-dv-lane is-secure">
            <div className="ud-dv-lanetitle">
              <SafetyCertificateOutlined style={{ color: '#34d399' }} />
              <span>通道 B · 高敏加密密钥（零读权限 SSA 直推）</span>
            </div>
            <div className="ud-dv-laneflow">
              <span>前端只写不回显</span>
              <em>→</em>
              <span>
                <LockOutlined style={{ marginRight: 4 }} />
                AES-256-GCM 密文落库
              </span>
              <em>→</em>
              <span style={{ borderColor: 'rgba(16,185,129,0.45)', color: '#6ee7b7' }}>
                K8s SSA (get/list=DENY · patch=ALLOW)
              </span>
            </div>
          </div>
        </div>

        <div className="ud-dv-caption">
          <span className="ud-dv-caption-tag">红线防线</span>
          <div className="ud-dv-caption-desc">
            明文 Kind: Secret 若尝试写入通道 A 会被 krusty 门禁 0.8ms 硬拦截；通道 B 全程不经过 GitLab，且目标集群 ServiceAccount 对 secrets 零读权限，配合 cmd/reencrypt 支持 9 张含密表一键主密钥轮换。
          </div>
        </div>
      </div>
    </div>
  )
}

/* ============================================================================
   7. 三形态部署拓扑切换图（Compose / HA K8s / 纯离线）
   ============================================================================ */
function DeployTopologyVisual() {
  const [topo, setTopo] = useState<'compose' | 'k8s' | 'offline'>('compose')

  return (
    <div className="ud-dv-card" data-testid="doc-visual-deploy">
      <div className="ud-dv-head">
        <div className="ud-dv-head-left">
          <span className="ud-dv-badge">DEPLOYMENT TOPOLOGY</span>
          <span className="ud-dv-title">平台部署架构拓扑切换（一套 unideploy.yaml 驱动三形态）</span>
        </div>
        <div className="ud-dv-toggle">
          <button
            type="button"
            className={`ud-dv-togbtn${topo === 'compose' ? ' is-active' : ''}`}
            onClick={() => setTopo('compose')}
          >
            Compose 单机
          </button>
          <button
            type="button"
            className={`ud-dv-togbtn${topo === 'k8s' ? ' is-active' : ''}`}
            onClick={() => setTopo('k8s')}
          >
            K8s 高可用
          </button>
          <button
            type="button"
            className={`ud-dv-togbtn${topo === 'offline' ? ' is-active' : ''}`}
            onClick={() => setTopo('offline')}
          >
            纯内网离线
          </button>
        </div>
      </div>

      <div className="ud-dv-stage">
        {topo === 'compose' && (
          <div className="ud-dv-dag">
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">GATEWAY</span>
              <strong>Nginx (unprivileged)</strong>
              <span>:80 / :443 统一反代</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-active">
              <span className="ud-dv-dagtype">CONTROL PLANE</span>
              <strong>unideploy-backend</strong>
              <span>自动执行 89+ 迁移</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">DATA &amp; BACKUP</span>
              <strong>PG 16 + Redis 7</strong>
              <span>定时备份 + pre_restore 保险</span>
            </div>
          </div>
        )}

        {topo === 'k8s' && (
          <div className="ud-dv-dag">
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">INGRESS</span>
              <strong>Ingress + TLS</strong>
              <span>TRUSTED_PROXIES 还原 IP</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-active">
              <span className="ud-dv-dagtype">HA REPLICAS</span>
              <strong>Backend × 2+ (Lease)</strong>
              <span>PDB + NetworkPolicy</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">BUILD POOL</span>
              <strong>StatefulSet buildkitd</strong>
              <span>50Gi PVC · 非特权构建</span>
            </div>
          </div>
        )}

        {topo === 'offline' && (
          <div className="ud-dv-dag">
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">ONLINE HOST</span>
              <strong>offline-bundle --output</strong>
              <span>导出全栈 tar.gz 镜像包</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-active">
              <span className="ud-dv-dagtype">AIR-GAPPED</span>
              <strong>offline-bundle --load</strong>
              <span>自动适配 docker/nerdctl/ctr</span>
            </div>
            <span className="ud-dv-dagarrow">→</span>
            <div className="ud-dv-dagnode is-ok">
              <span className="ud-dv-dagtype">READY</span>
              <strong>unideployctl install</strong>
              <span>零外网依赖 3 分钟拉起</span>
            </div>
          </div>
        )}

        <div className="ud-dv-caption">
          <span className="ud-dv-caption-tag">
            <ThunderboltOutlined style={{ marginRight: 4 }} />
            运维提示
          </span>
          <div className="ud-dv-caption-desc">
            {topo === 'compose'
              ? '升级或自定义参数写入 deploy/.env.local 可跨版本持久保留；restore 恢复前自动生成 pre_restore_<ts>.dump 回滚快照。'
              : topo === 'k8s'
                ? '多副本部署自动启用 Kubernetes Lease 选主机制（仅 Leader 跑后台巡检与定时休眠调度器），全副本并发响应 API 请求。'
                : '彻底脱离公网 Docker Hub 与 npm/Go Proxy 依赖，适合金融内网与政企物理隔离机房交付。'}
          </div>
        </div>
      </div>
    </div>
  )
}

export default function DocsVisual({ visual }: { visual: DocVisualKey }) {
  switch (visual) {
    case 'gitops-arch':
      return <GitOpsArchVisual />
    case 'onboard-walkthrough':
      return <OnboardWalkthroughVisual />
    case 'dag-pipeline-flow':
      return <DagPipelineVisual />
    case 'release-train-walkthrough':
      return <ReleaseTrainVisual />
    case 'takeover-walkthrough':
      return <TakeoverWalkthroughVisual />
    case 'secret-ssa-arch':
      return <SecretSsaArchVisual />
    case 'deploy-topology':
      return <DeployTopologyVisual />
    default:
      return null
  }
}

export function DocsVisualErrorIcon() {
  return <CloseCircleFilled />
}
