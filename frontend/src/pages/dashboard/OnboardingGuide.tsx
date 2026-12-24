import { ArrowRightOutlined, CheckCircleOutlined, LockOutlined } from '@ant-design/icons'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'

const ONBOARD_STEPS = [
  {
    key: 'env',
    title: '连接第一个集群环境',
    desc: '配置 K8s 集群访问，为后续部署提供目标环境',
    cta: '环境管理',
    to: '/environments',
    perm: PERM.EnvironmentsView,
  },
  {
    key: 'app',
    title: '注册第一个应用',
    desc: '接入 Git 仓库与构建配置，纳管应用全生命周期',
    cta: '创建应用',
    to: '/applications',
    perm: PERM.ApplicationsView,
  },
  {
    key: 'deploy',
    title: '发起第一次部署',
    desc: '选择镜像与目标环境，跑通从代码到集群的发布闭环',
    cta: '部署控制台',
    to: '/deployments',
    perm: PERM.DeploymentsCreate,
  },
] as const

export function OnboardingGuide({
  hasEnv,
  onNavigate,
}: {
  hasEnv: boolean
  onNavigate: (to: string) => void
}) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const doneMap: Record<string, boolean> = { env: hasEnv, app: false, deploy: false }
  const doneCount = Object.values(doneMap).filter(Boolean).length
  return (
    <div className="ud-onboard">
      <div className="ud-onboard-head">
        <div>
          <h2>开始使用 UniDeploy</h2>
          <p>按以下三步打通交付链路，完成后这里会呈现完整的发布大盘。</p>
        </div>
        <span className="ud-onboard-progress">{doneCount}/3 已完成</span>
      </div>
      <div className="ud-onboard-steps">
        {ONBOARD_STEPS.map((s, i) => {
          const done = doneMap[s.key]
          const permitted = !user || hasPerm(user, permissions, s.perm)
          return (
            <button
              key={s.key}
              type="button"
              disabled={!permitted}
              title={!permitted ? '当前账号暂无此操作权限，请联系管理员完成配置' : undefined}
              className={`ud-onboard-step${done ? ' is-done' : ''}${!permitted ? ' is-disabled' : ''}`}
              onClick={() => permitted && onNavigate(s.to)}
            >
              <span className="ud-onboard-index" aria-hidden="true">
                {done ? <CheckCircleOutlined /> : i + 1}
              </span>
              <span className="ud-onboard-copy">
                <strong>{s.title}</strong>
                <small>{s.desc}</small>
              </span>
              <span className="ud-onboard-cta">
                {permitted ? (
                  <>
                    {s.cta}
                    <ArrowRightOutlined />
                  </>
                ) : (
                  <>
                    <LockOutlined />
                    需权限
                  </>
                )}
              </span>
            </button>
          )
        })}
      </div>
    </div>
  )
}

// ============================================================
// 顶部 statline：今日节奏 4 格（构建/部署/平均构建/进行中）
// ============================================================
